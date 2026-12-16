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
	"sync/atomic"
	"testing"
	"time"

	"sub2api-manager/server/remote"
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
	manager := New(store, auth, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	control := httptest.NewServer(manager.Handler())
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
	call("GET", "/api/v1/local/billing", nil, 401)
	const summary = "/api/v1/local/consumption-summary"
	call("GET", summary, nil, 401)
	call("GET", "/api/v1/local/score-samples", nil, 401)
	login := call("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "testing-password"}, 200)
	csrf, _ = login["csrf_token"].(string)
	if csrf == "" {
		t.Fatal("login did not return CSRF token")
	}
	// 固定账单来源，只允许本机自有站点。其他站点同样可用于正常账号管理。
	const bills = "/api/v1/local/billing"
	const samples = "/api/v1/local/score-samples"
	const dates = "?start_date=2024-01-01&end_date=2024-01-01&page_size=1"
	call("GET", bills, nil, 503)
	var reads atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/admin/usage" || r.Header.Get("X-API-Key") != "test-local-admin" {
			t.Error("本地账单请求路径或授权错误")
			w.WriteHeader(403)
			return
		}
		reads.Add(1)
		n := r.URL.Query().Get("page")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{map[string]any{
			"id": map[string]int{"1": 8, "2": 7}[n], "account_id": 30, "group_id": 1, "user_id": 90, "api_key_id": 42, "model": "local-model", "duration_ms": 310, "actual_cost": 0.1,
			"created_at": "2024-01-01T13:00:00+08:00", "request_id": fixture.key, "ip_address": fixture.token,
		}}, "total": 2, "page_size": 1}})
	}))
	defer local.Close()
	manager.SetLocalBillingURL(local.URL)
	call("GET", bills, nil, 409)
	localSite := Site{Kind: "sub2api", Name: "local", BaseURL: local.URL}
	source, err := store.Insert(ctx, Record{Kind: "site", Key: "sub2api:" + local.URL, Data: jsonData(localSite), Secret: jsonData(remote.Auth{AdminKey: true, Token: "test-local-admin"})})
	if err != nil {
		t.Fatal(err)
	}
	call("GET", bills, nil, 409)
	call("GET", summary, nil, 409)
	if reads.Load() != 0 {
		t.Fatal("不能向外部站点请求账单")
	}
	localSite.Owned = true
	source.Data, source.Secret = jsonData(localSite), nil
	if _, err := store.Update(ctx, source); err != nil {
		t.Fatal(err)
	}
	call("GET", bills+"?page_size=0", nil, 400)
	first := call("GET", bills+dates, nil, 200)
	firstRow := first["items"].([]any)[0].(map[string]any)
	if firstRow["cost"] != "0.1" || firstRow["account_id"] != "30" || firstRow["user_id"] != "90" || firstRow["api_key_id"] != "42" {
		t.Fatal("本机用量明细不完整")
	}
	call("GET", bills+dates+"&page=2", nil, 409)
	call("GET", bills+dates+"&page=2&snapshot=wrong", nil, 409)
	next := call("GET", bills+dates+"&page=2&snapshot="+first["snapshot"].(string), nil, 200)
	if next["items"].([]any)[0].(map[string]any)["id"] != "7" {
		t.Fatal("账单翻页失败")
	}
	sample := call("GET", samples+dates, nil, 200)["items"].([]any)[0].(map[string]any)
	if reads.Load() != 3 || sample["duration_ms"] != float64(310) || sample["account_id"] != "30" || sample["user_id"] != nil || sample["cost"] != nil || sample["api_key_id"] != nil {
		t.Fatal("本地评分样本内容不符")
	}
	report := call("GET", summary+dates, nil, 200)
	entry := report["items"].([]any)[0].(map[string]any)
	if entry["id"] != "8" || entry["account_id"] != "30" || entry["cost"] != firstRow["cost"] || entry["model"] != firstRow["model"] {
		t.Fatal("消费汇总与明细不一致")
	}
	for _, field := range []string{"user_id", "api_key_id", "created_at", "duration_ms", "input_tokens", "output_tokens", "first_token_ms"} {
		if _, found := entry[field]; found {
			t.Fatalf("消费汇总不应包含 %s", field)
		}
	}
	call("GET", summary+dates+"&page=2&snapshot=wrong", nil, 409)
	more := call("GET", summary+dates+"&page=2&snapshot="+report["snapshot"].(string), nil, 200)
	if more["items"].([]any)[0].(map[string]any)["id"] != "7" {
		t.Fatal("消费汇总翻页错误")
	}
	for _, kind := range []string{"sub2api", "newapi"} {
		t.Run(kind, func(t *testing.T) {
			site := call("POST", "/api/v1/sites", map[string]any{"name": kind, "kind": kind, "base_url": fixture.server.URL}, 201)
			siteID := site["id"].(string)
			account := call("POST", "/api/v1/sites/"+siteID+"/accounts", map[string]any{
				"name": "fixture user", "email": "user@example.test", "password": "fixture-password", "token": fixture.token,
			}, 201)
			accountID := account["id"].(string)
			old := "/api/v1/external-accounts/" + accountID
			call("GET", old+"/billing", nil, 404)
			call("GET", old+"/score-samples", nil, 404)
			call("POST", old+"/billing/refresh", nil, 404)
			if got := call("POST", "/api/v1/accounts/"+accountID+"/sync", nil, 200); got["check_status"] != "ok" {
				t.Fatalf("sync did not succeed: %+v", got)
			}
			if fixture.bills.Load() != 0 {
				t.Fatal("外部账号不得触发账单请求")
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
			checked := call("POST", keyPath+"/check", map[string]string{"protocol": "openai_responses"}, 200)
			if checked["directory_latency_ms"] == nil || checked["probe_latency_ms"] != nil {
				t.Fatal("目录与推理耗时应分开记录")
			}
			keyID := key["id"].(string)
			fixture.directoryFailure.Store(true)
			manager.syncGatewayDirectory(ctx)
			directoryRecord, err := store.Get(ctx, gatewayKeyKind, keyID)
			if err != nil {
				t.Fatal(err)
			}
			failedDirectory, err := keyRecord(directoryRecord)
			if err != nil || failedDirectory.DirectoryStatus != "timeout" || len(failedDirectory.Models) != 1 ||
				failedDirectory.DirectorySyncedAt == nil || failedDirectory.DirectoryLatencyMS == nil {
				t.Fatalf("目录超时后未保留缓存或耗时：%+v，%v", failedDirectory, err)
			}
			previousSync := *failedDirectory.DirectorySyncedAt
			fixture.directoryFailure.Store(false)
			manager.syncGatewayDirectory(ctx)
			directoryRecord, err = store.Get(ctx, gatewayKeyKind, keyID)
			if err != nil {
				t.Fatal(err)
			}
			recoveredDirectory, err := keyRecord(directoryRecord)
			if err != nil || recoveredDirectory.DirectoryStatus != "ok" || recoveredDirectory.DirectorySyncedAt == nil ||
				!recoveredDirectory.DirectorySyncedAt.After(previousSync) {
				t.Fatalf("模型目录未在恢复后重新同步：%+v，%v", recoveredDirectory, err)
			}
			schedule := keyPath + "/probe-schedule"
			config := map[string]any{"enabled": true, "interval_minutes": 60, "model": "gpt-6.3-astra", "protocol": "openai_responses"}
			call("PUT", schedule, map[string]any{"enabled": true}, 400)
			call("PUT", schedule, map[string]any{"enabled": true, "model": "m", "protocol": "openai_chat", "interval_minutes": 1}, 400)
			if checked["stored_secret"] != true {
				t.Fatal("检查成功后应标记本地凭证可用")
			}
			count := fixture.probes.Load()
			call("POST", keyPath+"/probe", map[string]string{"model": "gpt-6.2-astra", "protocol": "openai_responses"}, 409)
			call("PUT", schedule, map[string]any{"enabled": true, "interval_minutes": 120, "protocol": "openai_responses", "model": "gpt-6.2-astra"}, 409)
			call("GET", "/api/v1/model-updates", nil, 200)
			call("POST", "/api/v1/model-updates/"+keyID+"/refresh", map[string]any{}, 200)
			manager.runScheduledProbes(ctx)
			if fixture.probes.Load() != count {
				t.Fatal("默认不应发起推理")
			}
			call("PUT", schedule, config, 200)
			site["poll"] = false
			call("PUT", "/api/v1/sites/"+siteID, site, 200)
			call("PUT", schedule, config, 409)
			manager.runScheduledProbes(ctx)
			if fixture.probes.Load() != count {
				t.Fatal("关闭站点巡检后仍会测速")
			}
			site["poll"] = true
			call("PUT", "/api/v1/sites/"+siteID, site, 200)
			releaseProbe := make(chan struct{})
			if kind == "newapi" {
				fixture.probeRelease.Store(&releaseProbe)
			}
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() { manager.runScheduledProbes(ctx) })
			}
			if kind == "newapi" {
				select {
				case <-fixture.probeEntered:
				case <-time.After(5 * time.Second):
					t.Fatal("定时测速未到达模拟模型")
				}
			} else {
				wg.Wait()
				manager.runScheduledProbes(ctx)
			}
			disabled := call("PUT", schedule, map[string]bool{"enabled": false}, 200)
			if disabled["probe_schedule"] != nil {
				t.Fatal("停用定时任务失败")
			}
			close(releaseProbe)
			wg.Wait()
			if fixture.probes.Load() != count+1 {
				t.Fatal("同一轮定时测速必须且只能调用一次")
			}
			fixture.probeRelease.Store(nil)
			storedAfterDisable, err := store.Get(ctx, gatewayKeyKind, keyID)
			if err != nil {
				t.Fatal(err)
			}
			storedKey, err := keyRecord(storedAfterDisable)
			if err != nil || storedKey.ProbeSchedule != nil || (kind == "newapi" && storedKey.ProbedAt != nil) {
				t.Fatalf("已停用任务仍覆盖测速结果：%+v，%v", storedKey, err)
			}
			if kind == "sub2api" && (storedKey.ProbeStatus != "ok" || storedKey.ProbeLatencyMS == nil ||
				storedKey.ProbeSource != "scheduled" || storedKey.ProbedAt == nil || storedKey.ProbedModel != "gpt-6.3-astra") {
				t.Fatal("未正确保存定时测速结果")
			}
			audits, err := store.List(ctx, "audit", siteID)
			if err != nil {
				t.Fatal(err)
			}
			scheduledAudit := 0
			for _, audit := range audits {
				var entry auditEntry
				if json.Unmarshal(audit.Data, &entry) == nil && entry.Action == "key.probe_scheduled" && entry.Resource == keyID {
					scheduledAudit++
				}
			}
			if scheduledAudit != 1 {
				t.Fatalf("已发出的请求应恰好记录一次审计，实际 %d 条", scheduledAudit)
			}
			manager.runScheduledProbes(ctx)
			manual := call("POST", keyPath+"/probe", map[string]string{"model": "gpt-6.3-astra", "protocol": "openai_responses"}, 200)
			if manual["probe_source"] != "manual" || manual["probe_latency_ms"] == nil || fixture.probes.Load() != count+2 {
				t.Fatal("手动测速结果错误")
			}
			link := call("POST", keyPath+"/cc-switch", map[string]string{"app": "codex", "model": "gpt-6.3-astra", "protocol": "openai_responses"}, 200)
			if raw, ok := link["url"].(string); !ok || !strings.HasPrefix(raw, "ccswitch://") {
				t.Fatal("the export did not return a CC Switch URL")
			} else {
				call("POST", "/api/v1/cc-switch/preview", map[string]string{"link": raw}, 200)
				call("POST", "/api/v1/cc-switch/import", map[string]string{"link": raw}, 201)
			}
		})
	}
	request := map[string]any{"model": "gpt-6.3-astra", "input_tokens": 1000, "output_tokens": 500}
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
	server        *httptest.Server
	bills, probes atomic.Int32

	directoryFailure atomic.Bool
	probeRelease     atomic.Pointer[chan struct{}]
	probeEntered     chan struct{}
	key, token       string
}

func newRelayFixture(t *testing.T) *relayFixture {
	t.Helper()
	f := &relayFixture{key: "sk-fixture-model-secret", token: "fixture-user-session-secret", probeEntered: make(chan struct{}, 1)}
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
		model := "gpt-6.3-astra"
		switch r.URL.Path {
		case "/api/v1/auth/login":
			encode(map[string]any{"access_token": f.token, "refresh_token": "test-remote-refresh", "user": profile, "expires_in": 1800})
		case "/api/v1/user/profile", "/api/user/self":
			if r.Header.Get("Authorization") != "Bearer "+f.token {
				w.WriteHeader(401)
				return
			}
			encode(profile)
		case "/api/v1/usage", "/api/log/self", "/api/v1/admin/usage":
			f.bills.Add(1)
			t.Error("错误地访问了外站用量接口")
			w.WriteHeader(403)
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
		case "/v1/responses":
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+f.key {
				w.WriteHeader(401)
				return
			}
			f.probes.Add(1)
			if release := f.probeRelease.Load(); release != nil {
				select {
				case f.probeEntered <- struct{}{}:
				default:
				}
				select {
				case <-*release:
				case <-r.Context().Done():
					return
				case <-time.After(8 * time.Second):
					t.Error("等待关闭定时任务超时")
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"output": []any{"ok"}})
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+f.key {
				w.WriteHeader(401)
				return
			}
			if f.directoryFailure.Load() {
				w.WriteHeader(http.StatusGatewayTimeout)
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
