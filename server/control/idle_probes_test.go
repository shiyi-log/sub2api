package control

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-manager/server/remote"
)

func TestIdleProbeWindow(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-3 * time.Hour)
	k := GatewayKey{Enabled: true, Status: "active", ProbeSchedule: &ProbeSchedule{IdleOnly: true, IntervalMinutes: 120}, CheckedAt: &now, MetadataAt: &now, DirectorySyncedAt: &now}
	if !probeDue(k, now) || !idleDueAt(k, old).Before(now) {
		t.Fatal("目录查询不应推迟补测")
	}
	if idleDueAt(k, now).Before(now.Add(2 * time.Hour)) {
		t.Fatal("新密钥不应立即调用")
	}
	k.ProbedAt = &now
	if probeDue(k, now.Add(2*time.Hour-time.Nanosecond)) || !probeDue(k, now.Add(2*time.Hour)) {
		t.Fatal("两小时间隔错误")
	}
	k.ProbedAt = nil
	count, after := 1.0, 2.0
	k.UsedQuota = &count
	putRemoteKey(&k, remote.Key{Status: "active", Enabled: true, UsedQuota: &after})
	if k.UsageChangedAt == nil || probeDue(k, now) {
		t.Fatal("未识别消费变化")
	}
	changed := k.UsageChangedAt
	putRemoteKey(&k, remote.Key{Status: "active", Enabled: true, UsedQuota: &after})
	if k.UsageChangedAt != changed {
		t.Fatal("普通同步重置空闲时间")
	}
	k.resetGatewayChecks()
	if k.ProbeSchedule != nil || k.UsageChangedAt != nil || k.IdleNextAt != nil {
		t.Fatal("变更分组后仍保留补测")
	}
}

func TestIdleProbeWorkflow(t *testing.T) {
	dsn := os.Getenv("MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("需要隔离的 PostgreSQL 测试库")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	st, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var calls, mode atomic.Int32
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture" || r.Method != "POST" {
			t.Error("补测请求不匹配")
		}
		var payload struct {
			Limit int    `json:"max_completion_tokens"`
			Model string `json:"model"`
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Limit != 16 || payload.Model != "gpt-6.3-astra" {
			t.Error("请求超出指定范围")
		}
		calls.Add(1)
		if mode.Load() == 4 {
			w.WriteHeader(503)
			return
		}
		w.Write([]byte(`{"choices":[{}]}`))
	}))
	defer gate.Close()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/admin/accounts/7" || r.Method != "GET" || r.Header.Get("X-Api-Key") != "test-admin" {
			t.Error("本机账户检查错误")
		}
		if mode.Load() == 1 {
			w.WriteHeader(403)
			return
		}
		used := time.Now().Add(-3 * time.Hour)
		if mode.Load() == 2 {
			used = time.Now().Add(-30 * time.Minute)
		}
		reply(w, 200, map[string]any{"code": 0, "data": map[string]any{"id": 7, "status": "active", "schedulable": mode.Load() != 3, "last_used_at": used}})
	}))
	defer panel.Close()
	s := New(st, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	s.SetLocalBillingURL(panel.URL)
	insert := func(rec Record) Record {
		saved, err := st.Insert(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	site := insert(Record{Kind: "site", Key: "sub2api:" + panel.URL, Data: jsonData(Site{Name: "local", BaseURL: panel.URL, Owned: true, Kind: "sub2api", Poll: true}), Secret: jsonData(remote.Auth{Token: "test-admin", AdminKey: true})})
	now := time.Now().UTC()
	k := insert(Record{Kind: gatewayKeyKind, Data: jsonData(GatewayKey{DirectoryStatus: "ok", DirectorySyncedAt: &now, Models: []string{"gpt-6.3-astra"}, Protocol: "openai_chat", Endpoint: gate.URL, Enabled: true, Status: "imported", Name: "key"}), Secret: []byte("fixture")})
	insert(Record{Kind: bindingKind, Scope: site.ID, Data: jsonData(bindingDTO{KeyID: k.ID, AccountID: "7", Status: "bound"})})
	if _, err = db.Exec("UPDATE manager_records SET created_at=now()-interval '4 hours' WHERE id=$1", k.ID); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.registerKeys(mux)
	set := func(interval int, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/keys/"+k.ID+"/probe-schedule", bytes.NewReader(jsonData(map[string]any{"enabled": interval > 0, "idle_only": true, "model": "gpt-6.3-astra", "protocol": "openai_chat", "interval_minutes": interval}))))
		if w.Code != want {
			t.Fatalf("配置返回 %d 预期 %d", w.Code, want)
		}
	}
	read := func() GatewayKey {
		rec, err := st.Get(ctx, gatewayKeyKind, k.ID)
		if err != nil {
			t.Fatal(err)
		}
		result, err := keyRecord(rec)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	set(60, 400)
	batch := func(model string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("PUT", "/api/v1/keys/"+k.ID+"/probe-schedule", bytes.NewReader(jsonData(map[string]any{"enabled": true, "idle_only": true, "model": model, "protocol": "openai_chat", "interval_minutes": 120, "only_if_unset": true}))))
		if w.Code != want {
			t.Fatalf("批量设置返回 %d 预期 %d", w.Code, want)
		}
	}
	batch("unknown", 409)
	batch("gpt-6.3-astra", 200)
	batch("gpt-6.3-astra", 409)
	set(0, 200)
	for n, expected := range []string{"unavailable", "active", "paused"} {
		mode.Store(int32(n + 1))
		set(120, 200)
		s.runScheduledProbes(ctx)
		if calls.Load() != 0 || read().IdleStatus != expected || read().IdleNextAt == nil {
			t.Fatalf("应跳过 %s", expected)
		}
	}
	mode.Store(0)
	set(120, 200)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { s.runScheduledProbes(ctx) })
	}
	wg.Wait()
	s.runScheduledProbes(ctx)
	if calls.Load() != 1 || read().ProbeSource != "idle" || read().ProbeStatus != "ok" {
		t.Fatal("同一窗口应仅测一次")
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/idle-probes", nil))
	var items []idleProbeResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &items) != nil || len(items) != 1 || items[0].Latency == nil || bytes.Contains(w.Body.Bytes(), []byte("fixture")) {
		t.Fatal("补测结果错误")
	}
	mode.Store(4)
	_, err = st.db.Exec("UPDATE manager_records SET data=data-'probe_started_at'-'probed_at'-'idle_next_at' WHERE id=$1", k.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.runScheduledProbes(ctx)
	s.runScheduledProbes(ctx)
	if calls.Load() != 2 || read().ProbeStatus == "ok" {
		t.Fatal("失败后应等待下个窗口")
	}
	set(0, 200)
	if read().ProbeSchedule != nil || read().IdleNextAt != nil {
		t.Fatal("关闭后未清除任务")
	}
}
