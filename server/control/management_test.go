package control

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestManagementWorkflow(t *testing.T) {
	dsn := os.Getenv("MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MANAGER_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	auth := NewAuth(store, false)
	if err := auth.Bootstrap(ctx, "admin", "testing-password"); err != nil {
		t.Fatal(err)
	}
	fixture := newRelayFixture(t)
	control := httptest.NewServer(New(store, auth, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}).Handler())
	defer control.Close()
	jar, _ := cookiejar.New(nil)
	client := control.Client()
	client.Jar = jar
	csrf := ""
	call := func(method, path string, input any, status int) map[string]any {
		t.Helper()
		var body io.Reader
		if input != nil {
			data, _ := json.Marshal(input)
			body = bytes.NewReader(data)
		}
		r, err := http.NewRequest(method, control.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", "integration-create-1")
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("%s %s: got %d, want %d. %s", method, path, resp.StatusCode, status, raw)
		}
		if !strings.Contains(path, "/cc-switch") && (bytes.Contains(raw, []byte(fixture.key)) || bytes.Contains(raw, []byte(fixture.token))) {
			t.Fatalf("%s returned a full remote secret", path)
		}
		var result map[string]any
		_ = json.Unmarshal(raw, &result)
		return result
	}
	call("GET", "/api/v1/sites", nil, 401)
	call("GET", "/api/v1/external-accounts/unknown/billing", nil, 401)
	login := call("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "testing-password"}, 200)
	csrf, _ = login["csrf_token"].(string)
	if csrf == "" {
		t.Fatal("login did not return CSRF token")
	}
	for _, kind := range []string{"sub2api", "newapi"} {
		t.Run(kind, func(t *testing.T) {
			site := call("POST", "/api/v1/sites", map[string]any{"name": kind, "kind": kind, "base_url": fixture.server.URL}, 201)
			siteID := site["id"].(string)
			account := call("POST", "/api/v1/sites/"+siteID+"/accounts", map[string]any{
				"name": "fixture user", "email": "user@example.test", "password": "fixture-password", "token": fixture.token,
			}, 201)
			accountID := account["id"].(string)
			billPath := "/api/v1/external-accounts/" + accountID + "/billing"
			call("GET", billPath+"?page_size=0", nil, 400)
			bill := call("GET", billPath+"?start_date=2024-01-01&end_date=2024-01-01", nil, 200)
			if bill["total"] != float64(1) || len(bill["items"].([]any)) != 1 {
				t.Fatalf("账单记录数不符: %v", bill)
			}
			if got := call("POST", "/api/v1/accounts/"+accountID+"/sync", nil, 200); got["check_status"] != "ok" {
				t.Fatalf("sync did not succeed: %+v", got)
			}
			group := "default"
			if kind == "sub2api" {
				group = "1"
			}
			createPath := "/api/v1/accounts/" + accountID + "/keys"
			createInput := map[string]string{"name": "fixture", "group_id": group, "protocol": "openai_responses"}
			key := call("POST", createPath, createInput, 201)
			if again := call("POST", createPath, createInput, 200); key["id"] != again["id"] {
				t.Fatal("repeated create returned a different key")
			}
			keyPath := "/api/v1/keys/" + key["id"].(string)
			call("PUT", keyPath, map[string]any{"enabled": false}, 200)
			call("PUT", keyPath, map[string]any{"enabled": true}, 200)
			call("POST", keyPath+"/check", map[string]string{"protocol": "openai_responses"}, 200)
			link := call("POST", keyPath+"/cc-switch", map[string]string{"app": "codex", "model": "fixture-model", "protocol": "openai_responses"}, 200)
			if raw, ok := link["url"].(string); !ok || !strings.HasPrefix(raw, "ccswitch://") {
				t.Fatal("the export did not return a CC Switch URL")
			} else {
				call("POST", "/api/v1/cc-switch/preview", map[string]string{"link": raw}, 200)
				call("POST", "/api/v1/cc-switch/import", map[string]string{"link": raw}, 201)
			}
		})
	}
	request := map[string]any{"model": "fixture-model", "input_tokens": 1000, "output_tokens": 500}
	result := call("POST", "/api/v1/prices/estimate", request, 200)
	items, ok := result["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("expected two price estimates: %v", result)
	}
	for _, item := range items {
		if item.(map[string]any)["total"] == nil {
			t.Fatalf("missing total: %v", item)
		}
	}
}

type relayFixture struct {
	server     *httptest.Server
	key, token string
}

func newRelayFixture(t *testing.T) *relayFixture {
	t.Helper()
	f := &relayFixture{key: "sk-fixture-model-secret", token: "fixture-user-session-secret"}
	var mu sync.Mutex
	stored := map[string]map[string]any{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		api := strings.HasPrefix(r.URL.Path, "/api/v1")
		encode := func(data any) {
			envelope := map[string]any{"success": true, "data": data}
			if api {
				envelope = map[string]any{"code": 0, "data": data}
			}
			_ = json.NewEncoder(w).Encode(envelope)
		}
		profile := map[string]any{"id": 81, "username": "fixture", "email": "user@example.test", "status": "active", "group": "default", "balance": 10, "quota": 500000}
		model := "fixture-model"
		switch r.URL.Path {
		case "/api/v1/auth/login":
			encode(map[string]any{"access_token": f.token, "refresh_token": "test-remote-refresh", "user": profile, "expires_in": 1800})
		case "/api/v1/user/profile", "/api/user/self":
			if r.Header.Get("Authorization") != "Bearer "+f.token {
				w.WriteHeader(401)
				return
			}
			encode(profile)
		case "/api/v1/usage", "/api/log/self":
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+f.token {
				w.WriteHeader(401)
				return
			}
			row := map[string]any{"id": 7, "request_id": f.token, "ip": f.key}
			if api {
				row["created_at"], row["model"], row["actual_cost"] = "2024-01-01T13:00:00+08:00", model, 0.1
			} else {
				row["created_at"], row["model_name"], row["quota"], row["type"] = 1704067200, model, 44, 2
			}
			encode(map[string]any{"items": []any{row}, "total": 1})
		case "/api/v1/groups/available":
			encode([]any{map[string]any{"id": 1, "name": "default", "platform": "openai", "status": "active", "rate_multiplier": 1}})
		case "/api/v1/groups/rates":
			encode(map[string]int{"1": 1})
		case "/api/v1/model-plaza":
			encode(map[string]any{"groups": []any{map[string]any{"id": 1, "name": "default", "rate_multiplier": 1, "models": []any{
				map[string]any{"name": model, "pricing": map[string]any{"billing_mode": "token", "input_price": 0.000002, "output_price": 0.000004}},
			}}}})
		case "/api/user/self/groups":
			encode(map[string]any{"default": map[string]any{"ratio": 1, "desc": "Default"}})
		case "/api/user/models":
			encode([]string{model})
		case "/api/status":
			encode(map[string]int{"quota_per_unit": 500000})
		case "/api/pricing":
			encode([]any{map[string]any{"model_name": model, "quota_type": 0, "model_ratio": 2, "completion_ratio": 2, "enable_groups": []string{"default"}}})
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+f.key {
				w.WriteHeader(401)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]string{"id": model}}})
		case "/api/v1/keys", "/api/token/":
			prefix := r.URL.Path
			if r.Method == "GET" {
				list := []map[string]any{}
				if row := stored[prefix]; row != nil {
					list = append(list, row)
				}
				encode(map[string]any{"items": list, "total": len(list), "page_size": 100})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if api {
				body["id"], body["status"], body["key"], body["quota"] = 12, "active", f.key, 0
			} else if r.Method == "POST" {
				body["id"], body["status"] = 12, 1
				if body["remain_quota"] == nil {
					body["remain_quota"] = 100000
				}
			} else {
				if old := stored[prefix]; old != nil {
					for name, value := range body {
						old[name] = value
					}
					body = old
				}
			}
			stored[prefix] = body
			if api {
				encode(body)
			} else {
				encode(nil)
			}
		case "/api/v1/keys/12", "/api/token/12":
			prefix := strings.TrimSuffix(strings.TrimSuffix(r.URL.Path, "12"), "/")
			if !api {
				prefix += "/"
			}
			row := stored[prefix]
			if row == nil {
				w.WriteHeader(404)
				return
			}
			if r.Method == "PUT" {
				var changes map[string]any
				_ = json.NewDecoder(r.Body).Decode(&changes)
				for name, value := range changes {
					row[name] = value
				}
			}
			encode(row)
		case "/api/token/12/key":
			encode(map[string]string{"key": strings.TrimPrefix(f.key, "sk-")})
		default:
			w.WriteHeader(404)
		}
	})
	f.server = httptest.NewServer(handler)
	t.Cleanup(f.server.Close)
	return f
}
