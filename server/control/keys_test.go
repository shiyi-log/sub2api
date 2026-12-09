package control

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"sub2api-manager/server/ccswitch"
	"sub2api-manager/server/remote"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestManagerCodexTransportContract(t *testing.T) {
	base, err := ccGatewayEndpoint("https://relay.example/proxy/v1", "codex", remote.KindSub2API)
	if err != nil || base != "https://relay.example/proxy" {
		t.Fatalf("Sub2API base URL = %q, %v", base, err)
	}
	base, err = ccGatewayEndpoint("https://relay.example/proxy/v1", "codex", remote.KindNewAPI)
	if err != nil || base != "https://relay.example/proxy/v1" {
		t.Fatalf("New API base URL = %q, %v", base, err)
	}
	base, err = ccGatewayEndpoint("https://relay.example/antigravity/v1beta", "gemini", remote.KindSub2API)
	if err != nil || base != "https://relay.example/antigravity" {
		t.Fatalf("Gemini base URL = %q, %v", base, err)
	}

	secret := "fake-test-key-123"
	link, err := ccswitch.Build(ccswitch.Provider{
		Name: "目标站", Endpoint: base, App: "codex", Model: "example",
		APIFormat: "openai_responses", APIKey: secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err = ccCodexTransport(link, base, "example", secret, true)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := base64.StdEncoding.DecodeString(parsed.Query().Get("config"))
	if err != nil {
		t.Fatal(err)
	}
	var provider map[string]string
	if err := json.Unmarshal(embedded, &provider); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(provider["config"], "supports_websockets = true") ||
		strings.Contains(provider["config"], "usageScript") {
		t.Fatal("Codex provider did not preserve the selected transport")
	}
	check, err := ccswitch.Parse(link)
	if err != nil || check.APIKey != secret || check.Model != "example" {
		t.Fatal("generated Codex link failed the provider link contract")
	}
}

func TestManagerKeyReconcileLostCreateResponse(t *testing.T) {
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
	var mu sync.Mutex
	var remoteName string
	var createCount int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/api/v1/keys" || r.Header.Get("Authorization") != "Bearer fake-session-for-key-tests" {
			t.Errorf("unexpected key request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			createCount++
			var body struct{ Name string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			remoteName = body.Name
			// The test gateway accepted the create then lost its response.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		items := []map[string]any{}
		if remoteName != "" {
			items = append(items, map[string]any{"id": 8, "name": remoteName, "status": "active", "key": "fake-remote-secret-never-in-list"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items, "total": len(items), "page_size": 100}})
	}))
	defer upstream.Close()
	s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	site, err := store.Insert(ctx, Record{Kind: "site", Data: jsonData(Site{Name: "fixture", Kind: remote.KindSub2API, BaseURL: upstream.URL})})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.Insert(ctx, Record{Kind: "account", Scope: site.ID, Data: jsonData(Account{Name: "fixture"}), Secret: jsonData(accountSecret{Access: "fake-session-for-key-tests"})})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.registerKeys(mux)
	call := func(method, route, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, route, strings.NewReader(body))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "fixture-repeat")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "fake-remote-secret") || strings.Contains(w.Body.String(), "fake-session-") {
			t.Fatal("response exposed a credential")
		}
		return w
	}
	createPath := "/api/v1/accounts/" + account.ID + "/keys"
	initial := call(http.MethodPost, createPath, `{"name":"fixture key"}`)
	var operation keyOperation
	if initial.Code != 202 || json.Unmarshal(initial.Body.Bytes(), &operation) != nil || operation.State != "needs_reconciliation" || operation.ID == "" {
		t.Fatalf("expected a durable uncertain result, got %d %s", initial.Code, initial.Body.String())
	}
	repeat := call(http.MethodPost, createPath, `{"name":"fixture key"}`)
	if repeat.Code != 202 {
		t.Fatalf("repeat create returned %d", repeat.Code)
	}
	reconciled := call(http.MethodPost, "/api/v1/key-operations/"+operation.ID+"/reconcile", "")
	if reconciled.Code != 200 || json.Unmarshal(reconciled.Body.Bytes(), &operation) != nil || operation.State != "complete" || operation.KeyID == "" {
		t.Fatalf("reconcile failed: %d %s", reconciled.Code, reconciled.Body.String())
	}
	repeat = call(http.MethodPost, createPath, `{"name":"fixture key"}`)
	if repeat.Code != 200 {
		t.Fatalf("repeat create did not return resolved key: %d", repeat.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if createCount != 1 {
		t.Fatalf("created %d remote keys from one operation", createCount)
	}
	if stored, err := store.Get(ctx, gatewayKeyKind, operation.KeyID); err != nil || !stored.CreatedAt.Before(time.Now().Add(time.Second)) {
		t.Fatalf("reconciled key not stored: %v", err)
	}
}
