package control

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAccountTOTPReauthorizationAndLastGoodCatalog(t *testing.T) {
	dsn := os.Getenv("MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MANAGER_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})

	oldToken := "first-access-token"
	refreshToken := "old-refresh-token"
	deadJWT := "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1}`)) + ".signature"
	const newToken = "rotated-access-token"
	const tempToken = "private-totp-flow-token"
	var refreshes, catalogs atomic.Int32
	var flipProfile atomic.Bool
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any
		switch r.URL.Path {
		case "/api/v1/settings/public":
			data = map[string]any{"turnstile_enabled": false, "backend_mode_enabled": true, "other": "not-public"}
		case "/api/v1/auth/login":
			data = map[string]any{"requires_2fa": true, "temp_token": tempToken}
		case "/api/v1/auth/login/2fa":
			var input map[string]string
			_ = json.NewDecoder(r.Body).Decode(&input)
			if input["temp_token"] != tempToken || input["totp_code"] != "061234" {
				w.WriteHeader(401)
				return
			}
			data = map[string]any{"access_token": deadJWT, "refresh_token": refreshToken}
		case "/api/v1/auth/refresh":
			var input map[string]string
			_ = json.NewDecoder(r.Body).Decode(&input)
			if input["refresh_token"] != refreshToken {
				w.WriteHeader(401)
				return
			}
			refreshes.Add(1)
			data = map[string]any{"access_token": newToken, "refresh_token": "new-refresh-token"}
		case "/api/v1/user/profile":
			head := r.Header.Get("Authorization")
			if head != "Bearer "+oldToken && head != "Bearer "+deadJWT && head != "Bearer "+newToken {
				w.WriteHeader(401)
				return
			}
			id := 25
			if flipProfile.Load() {
				id = 26
			}
			data = map[string]any{"id": id, "username": "upstream-account", "balance": 123, "token": "not-public"}
		case "/api/v1/groups/available":
			data = json.RawMessage(`[{"id":5,"name":"catalog","status":"active","platform":"openai","rate_multiplier":2}]`)
		case "/api/v1/groups/rates":
			data = json.RawMessage(`{"5":0.5}`)
		case "/api/v1/keys":
			data = map[string]any{"items": []any{}, "total": 0}
		case "/api/v1/model-plaza":
			catalogs.Add(1)
			data = json.RawMessage(`{"groups":[{"id":5,"name":"catalog","platform":"openai","rate_multiplier":2,"models":[{"name":"test-model-25","pricing":{"billing_mode":"token","input_price":0.001,"output_price":0.002}}]}]}`)
		default:
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer fixture.Close()

	// Mount only the workflow handlers. Session and CSRF enforcement are
	// exercised by the separate full handler integration test.
	mux := http.NewServeMux()
	s.registerSites(mux)
	s.registerAccounts(mux)
	invoke := func(method, path, input string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(input))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		for _, value := range []string{tempToken, newToken, refreshToken, "not-public"} {
			if strings.Contains(w.Body.String(), value) {
				t.Fatalf("%s exposed private upstream data", path)
			}
		}
		return w.Body.Bytes()
	}

	var site Site
	if err := json.Unmarshal(invoke("POST", "/api/v1/sites", string(jsonData(Site{
		Name: "TOTP fixture", Kind: "sub2api", BaseURL: fixture.URL,
	})), 201), &site); err != nil {
		t.Fatal(err)
	}
	var requirements map[string]bool
	raw := invoke("GET", "/api/v1/external-sites/"+site.ID+"/login-requirements", "", 200)
	if json.Unmarshal(raw, &requirements) != nil || len(requirements) != 2 || requirements["turnstile_enabled"] || !requirements["backend_mode_enabled"] {
		t.Fatal("登录要求仅应返回外站的验证开关和后台模式")
	}
	_, client, err := s.loadSite(context.Background(), site.ID)
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.attachAccount(context.Background(), site, client, "TOTP as original", accountSecret{Access: oldToken})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/accounts/" + account.ID
	data := invoke("PUT", path, `{"name":"TOTP renewed","email":"user@example.test","password":"unit-test"}`, 202)
	var challenge struct {
		ID string `json:"challenge_id"`
	}
	if err := json.Unmarshal(data, &challenge); err != nil || challenge.ID == "" {
		t.Fatalf("missing challenge: %s", data)
	}
	invoke("POST", "/api/v1/sites/"+site.ID+"/accounts/totp", string(jsonData(map[string]string{
		"challenge_id": challenge.ID, "totp_code": "061234",
	})), 200)
	sync := invoke("POST", path+"/sync", "", 200)
	if err := json.Unmarshal(sync, &account); err != nil {
		t.Fatal(err)
	}
	if account.Name != "TOTP renewed" || account.CheckStatus != "ok" || account.PriceStatus != "ok" ||
		len(account.Groups) != 1 || account.Groups[0].Ratio == nil || *account.Groups[0].Ratio != 0.5 ||
		len(account.Groups[0].Models) != 1 || account.Groups[0].Models[0] != "test-model-25" {
		t.Fatalf("unexpected account: %s", sync)
	}
	if refreshes.Load() != 1 || catalogs.Load() != 1 {
		t.Fatalf("rotations=%d catalog fetches=%d", refreshes.Load(), catalogs.Load())
	}
	flipProfile.Store(true)
	sync = invoke("POST", path+"/sync", "", 200)
	if err := json.Unmarshal(sync, &account); err != nil {
		t.Fatal(err)
	}
	if account.CheckStatus != "identity_mismatch" || len(account.Groups) != 1 || catalogs.Load() != 1 {
		t.Fatalf("should preserve prior catalog without reading other account's resources: %s", sync)
	}
	invoke("DELETE", path, "", 204)
	invoke("DELETE", "/api/v1/sites/"+site.ID, "", 204)
}
