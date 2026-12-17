package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"

	"sub2api-manager/server/ccswitch"
)

func TestSiteWorkflowBoundaries(t *testing.T) {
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
	s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	mux := http.NewServeMux()
	s.registerSites(mux)
	s.registerAccounts(mux)
	s.registerBilling(mux)
	s.registerScores(mux)
	s.registerKeys(mux)
	const (
		external = "/api/v1/external-sites"
		owned    = "/api/v1/owned-sites"
		legacy   = "/api/v1/sites"
		secret   = "upstream-fixture-secret"
	)
	call := func(method, path string, body any, status int, result any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(string(jsonData(body))))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s got %d, want %d, body %s", method, path, w.Code, status, w.Body.String())
		}
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("%s returned a full remote secret", path)
		}
		if result != nil {
			if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
				t.Fatal(err)
			}
		}
	}
	var target, source Site
	ownedInput := Site{Name: "Owned workflow", BaseURL: "https://127.0.0.1:19101", GatewayURL: "https://127.0.0.1:19102"}
	externalInput := Site{Name: "External workflow", Kind: "sub2api", BaseURL: "https://127.0.0.1:19103", Owned: true}
	call("POST", owned, Site{Name: "Unsupported owned type", Kind: "newapi", BaseURL: ownedInput.BaseURL}, 400, nil)
	call("POST", owned, ownedInput, 201, &target)
	call("POST", external, externalInput, 201, &source)
	if !target.Owned || target.Kind != "sub2api" || source.Owned {
		t.Fatalf("unexpected roles: target=%+v source=%+v", target, source)
	}
	var sites []Site
	call("GET", external, nil, 200, &sites)
	for _, site := range sites {
		if site.Owned {
			t.Fatalf("external list contains owned site: %s", site.ID)
		}
	}
	call("GET", owned, nil, 200, &sites)
	for _, site := range sites {
		if !site.Owned {
			t.Fatalf("owned list contains external site: %s", site.ID)
		}
	}
	call("PUT", owned+"/"+target.ID, ownedInput, 200, &target)
	call("PUT", external+"/"+source.ID, externalInput, 200, &source)
	if !target.Owned || source.Owned {
		t.Fatal("site update allowed the role to change")
	}
	call("GET", external+"/"+target.ID, nil, 404, nil)
	call("PUT", external+"/"+target.ID, externalInput, 404, nil)
	call("DELETE", external+"/"+target.ID, nil, 404, nil)
	call("DELETE", owned+"/"+source.ID+"/admin-credential", nil, 404, nil)
	call("PUT", owned+"/"+source.ID+"/admin-credential", map[string]string{"token": secret}, 404, nil)
	call("POST", external+"/"+target.ID+"/accounts", accountInput{Name: "Forbidden"}, 404, nil)
	var accountRecords []Record
	for _, site := range []Site{source, target} {
		record, err := store.Insert(ctx, Record{Kind: "account", Scope: site.ID, Data: jsonData(Account{Name: "Fixture account"})})
		if err != nil {
			t.Fatal(err)
		}
		accountRecords = append(accountRecords, record)
	}
	var accounts []Account
	call("GET", external+"/accounts", nil, 200, &accounts)
	externalFound := false
	for _, account := range accounts {
		if account.ID == accountRecords[1].ID {
			t.Fatal("external accounts contain an owned legacy account")
		}
		externalFound = externalFound || account.ID == accountRecords[0].ID
	}
	if !externalFound {
		t.Fatal("external account missing")
	}
	ownedAccount := "/api/v1/external-accounts/" + accountRecords[1].ID
	call("PUT", ownedAccount, accountInput{Name: "Forbidden"}, 404, nil)
	call("DELETE", ownedAccount, nil, 404, nil)
	call("POST", ownedAccount+"/sync", nil, 404, nil)
	call("GET", ownedAccount+"/billing", nil, 404, nil)
	call("GET", ownedAccount+"/score-samples", nil, 404, nil)
	call("POST", ownedAccount+"/billing/refresh", nil, 404, nil)
	call("GET", legacy+"/"+target.ID+"/accounts", nil, 200, &accounts)
	if len(accounts) != 1 || accounts[0].ID != accountRecords[1].ID {
		t.Fatal("legacy owned-account access failed")
	}

	makeImport := func(endpoint string) string {
		t.Helper()
		link, err := ccswitch.Build(ccswitch.Provider{Name: "fixture", App: "codex", Endpoint: endpoint,
			Model: "fixture-model", APIFormat: "openai_responses", APIKey: secret})
		if err != nil {
			t.Fatal(err)
		}
		return link
	}
	externalLink := makeImport(source.BaseURL)
	call("POST", external+"/cc-switch/preview", ccImportInput{Link: externalLink, SiteID: target.ID}, 400, nil)
	call("POST", external+"/cc-switch/preview", ccImportInput{Link: externalLink, SiteID: "missing-site"}, 404, nil)
	call("POST", external+"/cc-switch/preview", ccImportInput{Link: makeImport(target.GatewayURL + "/v1")}, 400, nil)
	var imported, standalone, legacyOwned, alias GatewayKey
	call("POST", external+"/cc-switch/import", ccImportInput{Link: externalLink, SiteID: source.ID}, 201, &imported)
	call("POST", external+"/cc-switch/import", ccImportInput{Link: externalLink}, 201, &standalone)
	call("POST", "/api/v1/cc-switch/import", ccImportInput{Link: externalLink, SiteID: target.ID}, 201, &legacyOwned)
	call("POST", "/api/v1/cc-switch/import", ccImportInput{Link: makeImport(target.BaseURL + "/v1")}, 201, &alias)
	var keys []GatewayKey
	call("GET", external+"/keys", nil, 200, &keys)
	keyIDs := make(map[string]bool, len(keys))
	for _, key := range keys {
		keyIDs[key.ID] = true
	}
	if !keyIDs[imported.ID] || !keyIDs[standalone.ID] || keyIDs[legacyOwned.ID] || keyIDs[alias.ID] {
		t.Fatal("external key list misclassified imported, owned, or aliased keys")
	}

	var gateway Site
	call("POST", external, Site{Name: "Imported gateway", Kind: "gateway",
		BaseURL: "https://127.0.0.1:19104/relay"}, 201, &gateway)
	var linked GatewayKey
	call("POST", external+"/cc-switch/import", ccImportInput{Link: makeImport(gateway.BaseURL), SiteID: gateway.ID}, 201, &linked)
	before, err := store.Get(ctx, "gateway_key", linked.ID)
	if err != nil {
		t.Fatal(err)
	}
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/user/self" ||
			r.Header.Get("Authorization") != "Bearer "+secret || r.Header.Get("New-Api-User") != "17" {
			t.Error("登录凭证必须发往配置的 New API 面板和账号")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		reply(w, 200, map[string]any{"success": true, "data": map[string]any{"id": 17}})
	}))
	defer panel.Close()

	configured := Site{Name: gateway.Name, Kind: "newapi", BaseURL: panel.URL + "/", Legacy: true}
	gatewayPath := external + "/" + gateway.ID
	call("PUT", legacy+"/"+gateway.ID, configured, 409, nil)
	repoint := configured
	repoint.GatewayURL = "https://127.0.0.1:19105"
	call("PUT", gatewayPath, repoint, 409, nil)
	var promoted Site
	call("PUT", gatewayPath, configured, 200, &promoted)
	if promoted.ID != gateway.ID || promoted.Owned || promoted.Kind != "newapi" || !promoted.Legacy ||
		promoted.BaseURL != panel.URL || promoted.GatewayURL != gateway.BaseURL {
		t.Fatalf("网关面板配置未正确保存：%+v", promoted)
	}
	stored, err := store.GetByKey(ctx, "site", "", "newapi:"+panel.URL)
	if err != nil || stored.ID != gateway.ID {
		t.Fatalf("站点去重标识未更新：%v", err)
	}
	after, err := store.Get(ctx, "gateway_key", linked.ID)
	if err != nil || string(after.Data) != string(before.Data) || string(after.Secret) != string(before.Secret) {
		t.Fatalf("原调用密钥记录已变化：%v", err)
	}
	var authenticated Account
	call("POST", gatewayPath+"/accounts", accountInput{Name: "Legacy account", Token: secret, UserID: 17}, 201, &authenticated)
	if authenticated.SiteID != gateway.ID || authenticated.RemoteID != "17" {
		t.Fatal("账号未绑定到已有网关站点")
	}
	configured.BaseURL = "https://127.0.0.1:19106"
	configured.GatewayURL = promoted.GatewayURL
	call("PUT", gatewayPath, configured, 409, nil)
}
