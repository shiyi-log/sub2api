package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"sub2api-manager/server/remote"
)

func TestAdminChangesPreserveRemoteFields(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	ratios := map[string]float64{"default": 1.2, "partner": 4}
	channel := map[string]any{"id": 7, "type": 1, "name": "relay", "group": "default", "models": "model-a", "key": "sensitive-channel-key", "weight": 13, "status": 1}
	adminToken := "admin-test-token"
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if req.Header.Get("Authorization") != "Bearer "+adminToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		success := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
		}
		switch req.Method + " " + req.URL.Path {
		case "GET /api/option/":
			success([]map[string]any{{"key": "Unrelated", "value": "keep"}, {"key": "GroupRatio", "value": string(jsonData(ratios))}})
		case "PUT /api/option/":
			var patch struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			}
			if err := json.NewDecoder(req.Body).Decode(&patch); err != nil || patch.Key != "GroupRatio" {
				t.Errorf("invalid ratio write")
				w.WriteHeader(400)
				return
			}
			if err := json.Unmarshal([]byte(patch.Value), &ratios); err != nil {
				t.Errorf("invalid ratio value: %v", err)
			}
			success(nil)
		case "GET /api/channel/7":
			success(channel)
		case "PUT /api/channel/":
			var fields map[string]any
			if err := json.NewDecoder(req.Body).Decode(&fields); err != nil {
				t.Errorf("invalid channel patch: %v", err)
			}
			if len(fields) != 3 || fields["id"] != float64(7) {
				t.Error("channel write includes fields outside the narrow model/group update")
			}
			channel["group"], channel["models"] = fields["group"], fields["models"]
			success(channel)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer relay.Close()
	client, err := remote.New(remote.Config{Kind: remote.KindNewAPI, BaseURL: relay.URL,
		AllowPrivate: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
	if err != nil {
		t.Fatal(err)
	}
	site := Site{Kind: remote.KindNewAPI}
	auth := remote.Auth{Token: adminToken}
	ratio := 0.0
	edit := adminInput{Kind: "group_ratio", ResourceID: "default", Ratio: &ratio}
	first, err := stageAdmin(ctx, site, client, auth, edit)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	ratios["partner"] = 5
	mu.Unlock()
	current, err := stageAdmin(ctx, site, client, auth, edit)
	if err != nil {
		t.Fatal(err)
	}
	if first.stamp == current.stamp {
		t.Fatal("concurrent unrelated ratio change must invalidate the previous preview")
	}
	if err := current.apply(); err != nil {
		t.Fatal(err)
	}
	if _, err := current.check(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	changedDefault, keptPartner := ratios["default"], ratios["partner"]
	mu.Unlock()
	if changedDefault != 0 || keptPartner != 5 {
		t.Fatalf("ratio write lost group data: default=%v partner=%v", changedDefault, keptPartner)
	}
	stagedChannel, err := stageAdmin(ctx, site, client, auth, adminInput{
		Kind: "channel_models", ResourceID: "7", Groups: []string{"partner"}, Models: []string{"model-b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stagedChannel.before), "sensitive-channel-key") {
		t.Fatal("preview exposed a channel credential")
	}
	if err := stagedChannel.apply(); err != nil {
		t.Fatal(err)
	}
	out, err := stagedChannel.check()
	if err != nil {
		t.Fatal(err)
	}
	var changed managedChannel
	if json.Unmarshal(out, &changed) != nil || !slices.Equal(changed.Groups, []string{"partner"}) ||
		!slices.Equal(changed.Models, []string{"model-b"}) {
		t.Fatal("remote channel didn't apply the selected models and group")
	}
	mu.Lock()
	defer mu.Unlock()
	if channel["weight"] != 13 || channel["key"] != "sensitive-channel-key" {
		t.Fatal("channel update changed unrelated settings")
	}
}

func TestNativeBindingBasesAndCycle(t *testing.T) {
	cases := []struct{ url, protocol, want string }{
		{"https://relay.example/prefix/v1/messages", "anthropic", "https://relay.example/prefix"},
		{"https://relay.example/antigravity/v1beta", "gemini_native", "https://relay.example/antigravity"},
		{"https://relay.example/prefix/v1/responses", "openai_responses", "https://relay.example/prefix/v1"},
	}
	for _, c := range cases {
		result, err := nativeBindingURL(c.url, c.protocol)
		if err != nil || result != c.want {
			t.Fatalf("base for %s = %s (%v), want %s", c.protocol, result, err, c.want)
		}
	}
	origin := siteOrigin("https://Relay.Example.:443/prefix")
	graph := map[string][]string{"a.example": {"b.example"}, "b.example": {origin}}
	if origin != "relay.example" || !reachesOrigin(graph, "a.example", origin) ||
		reachesOrigin(graph, origin, "outside.example") || !reachesOrigin(graph, origin, origin) {
		t.Fatal("loop detection did not normalize and traverse registered origins")
	}
	if !remoteWriteIsUncertain(errors.New("request context dropped")) ||
		remoteWriteIsUncertain(&remote.Error{Status: 403, Kind: "permission"}) {
		t.Fatal("definite rejections and unknown write outcomes classified incorrectly")
	}
}

func TestBindingWorkflow(t *testing.T) {
	dsn := os.Getenv("MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MANAGER_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	source := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(source.Close)
	var mu sync.Mutex
	upstream := map[string]any{}
	var creates int
	var mismatchedDetail bool
	const apiKey = "sk-binding-test"
	const admin = "admin-binding-test"
	const accountPath = subAccountsPath + "/81"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if req.Header.Get("x-api-key") != admin {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		success := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
		}
		switch req.Method + " " + req.URL.Path {
		case "GET " + subGroupsPath + "/all":
			success([]any{map[string]any{"id": 6, "name": "api", "platform": "openai", "status": "active"}})
		case "POST " + subAccountsPath:
			creates++
			if err := json.NewDecoder(req.Body).Decode(&upstream); err != nil {
				t.Errorf("invalid account create: %v", err)
			}
			credentials, _ := upstream["credentials"].(map[string]any)
			if credentials["api_key"] != apiKey || credentials["base_url"] != source.URL ||
				req.Header.Get("Idempotency-Key") == "" || upstream["type"] != "apikey" {
				t.Error("unexpected account creation payload")
			}
			upstream["id"] = 81
			upstream["status"] = "active"
			upstream["schedulable"] = true
			// The target saved the account but the client lost the response.
			// Keep the marker + account list available for reconciliation.
			w.WriteHeader(http.StatusBadGateway)
		case "GET " + subAccountsPath:
			items := make([]any, 0, 1)
			if len(upstream) > 0 {
				items = append(items, upstream)
			}
			success(map[string]any{"items": items, "total": len(items)})
		case "GET " + accountPath:
			if mismatchedDetail {
				original := upstream["platform"]
				upstream["platform"] = "grok"
				success(upstream)
				upstream["platform"] = original
				return
			}
			success(upstream)
		case "PUT " + accountPath:
			var patch map[string]any
			if err := json.NewDecoder(req.Body).Decode(&patch); err != nil {
				t.Errorf("invalid scheduler update: %v", err)
			}
			if credentials, ok := patch["credentials"].(map[string]any); ok {
				if credentials["api_key"] != apiKey || credentials["base_url"] != source.URL {
					t.Error("unexpected legacy binding update credentials")
				}
			} else if len(patch) != 3 {
				t.Error("scheduler update sent unrelated fields")
			}
			for k, v := range patch {
				if k == "load_factor" && v == float64(0) {
					v = nil
				}
				upstream[k] = v
			}
			success(map[string]any{"id": 81})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(target.Close)
	row, err := store.Insert(ctx, Record{Kind: "site", Key: "owner-" + randomID(8), Data: jsonData(Site{
		Kind: remote.KindSub2API, Name: "Binding target", BaseURL: target.URL, Owned: true,
	}), Secret: jsonData(remote.Auth{Token: admin, AdminKey: true})})
	if err != nil {
		t.Fatal(err)
	}
	key, err := store.Insert(ctx, Record{Kind: gatewayKeyKind, Data: jsonData(GatewayKey{
		Name: "Binding source", Endpoint: source.URL, Protocol: "openai_chat", Status: "imported", Enabled: true,
	}), Secret: []byte(apiKey)})
	if err != nil {
		t.Fatal(err)
	}
	sourceSite := Site{Kind: remote.KindSub2API, Name: "Legacy source role", BaseURL: source.URL}
	sourceRow, err := store.Insert(ctx, Record{Kind: "site", Key: "source-" + randomID(8), Data: jsonData(sourceSite)})
	if err != nil {
		t.Fatal(err)
	}
	s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	mux := http.NewServeMux()
	s.registerSites(mux)
	s.registerAdmin(mux)
	call := func(method, route string, body any, code int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, route, strings.NewReader(string(jsonData(body))))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%s %s got %d, want %d, body %s", method, route, w.Code, code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), apiKey) || strings.Contains(w.Body.String(), admin) {
			t.Fatal("response contained an upstream credential")
		}
		var reply map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &reply)
		return reply
	}
	priority, factor := 3, 7
	input := bindingInput{SiteID: row.ID, KeyID: key.ID, GroupIDs: []string{"6"},
		Protocol: "openai_chat", Priority: &priority, LoadFactor: &factor}
	result := call("POST", "/api/v1/bindings/preview", input, 200)
	apply := applyInput{PreviewID: result["id"].(string)}
	sourceSite.Owned = true
	call("PUT", "/api/v1/sites/"+sourceRow.ID, sourceSite, 200)
	result = call("POST", "/api/v1/bindings/preview", input, 400)
	if result["error"].(map[string]any)["code"] != "owned_upstream_source" {
		t.Fatalf("owned endpoint alias was not rejected: %v", result)
	}
	call("POST", "/api/v1/bindings/apply", apply, 400)
	sourceSite.Owned = false
	call("PUT", "/api/v1/sites/"+sourceRow.ID, sourceSite, 200)
	call("POST", "/api/v1/bindings/apply", apply, 409)
	sourceSite.Owned = true
	call("PUT", "/api/v1/sites/"+sourceRow.ID, sourceSite, 200)
	// 创建响应丢失后，详情平台即使兼容协议，也必须与列表中找到的平台一致。
	mu.Lock()
	mismatchedDetail = true
	mu.Unlock()
	call("POST", "/api/v1/bindings/apply", apply, 409)
	mu.Lock()
	mismatchedDetail = false
	mu.Unlock()
	result = call("POST", "/api/v1/bindings/apply", apply, 200)
	if result["status"] != "bound" || result["account_id"] != "81" {
		t.Fatal("failed to recover the account from the original operation")
	}
	bindingID := result["id"].(string)
	call("POST", "/api/v1/bindings/preview", input, 400)
	input.BindingID = bindingID
	legacyUpdate := call("POST", "/api/v1/bindings/preview", input, 200)
	call("POST", "/api/v1/bindings/apply", applyInput{PreviewID: legacyUpdate["id"].(string)}, 200)
	sourceSite.Owned = false
	call("PUT", "/api/v1/sites/"+sourceRow.ID, sourceSite, 200)
	input.BindingID = ""
	call("POST", "/api/v1/bindings/preview", input, 409)
	schedulable := false
	priority, factor = 1, 0
	prefix := "/api/v1/sites/" + row.ID + "/admin/"
	scheduler := call("POST", prefix+"preview", adminInput{
		Kind: "scheduler", ResourceID: "81", Priority: &priority, LoadFactor: &factor, Schedulable: &schedulable,
	}, 200)
	result = call("POST", prefix+"apply", applyInput{PreviewID: scheduler["id"].(string)}, 200)
	if result["priority"] != float64(1) || result["load_factor"] != nil || result["schedulable"] != false {
		t.Fatalf("scheduler readback mismatch: %#v", result)
	}
	call("DELETE", "/api/v1/bindings/"+bindingID, nil, 204)
	mu.Lock()
	defer mu.Unlock()
	if creates != 1 || upstream["id"] != 81 {
		t.Fatal("reconcile repeated the create or detach removed the remote account")
	}
}
