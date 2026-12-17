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
	"sync/atomic"
	"testing"
	"time"

	"sub2api-manager/server/remote"
)

func retainedFixture(at time.Time) (GatewayKey, probeAttempt) {
	finished := at.Add(time.Second)
	a := probeAttempt{
		Source: "idle", Started: at, InferenceSucceeded: true, VerifiedBillID: "101",
		Group: "25", GroupID: "41", AccountID: "7", APIKeyID: 90, Model: "gpt-99.3-astra", Protocol: "openai_chat",
	}
	k := GatewayKey{
		probeReceipt: probeReceipt{ProbeAccountID: a.AccountID, ProbeBillID: a.VerifiedBillID, ProbeBillAt: &at},
		Enabled:      true, Status: "active", DirectoryStatus: "ok", DirectorySyncedAt: &finished, Models: []string{a.Model},
		GroupID: a.Group, Protocol: a.Protocol, Endpoint: "https://example.invalid", ProbeAttemptID: "attempt",
		ProbeSchedule: &ProbeSchedule{IdleOnly: true, IntervalMinutes: 120, Model: a.Model, Protocol: a.Protocol},
		ProbeSource:   a.Source, ProbeStatus: "ok", ProbedModel: a.Model, ProbedProtocol: a.Protocol,
		ProbeStartedAt: &at, IdleCheckedAt: &at, ProbedAt: &finished,
	}
	return k, a
}

func TestRetainedUntil(t *testing.T) {
	at := time.Date(2026, 1, 1, 23, 10, 0, 0, remote.BillingZone)
	for _, minutes := range []int{120, 360, 1440} {
		k, a := retainedFixture(at)
		k.ProbeSchedule.IntervalMinutes = minutes
		until := k.ProbedAt.Add(time.Duration(minutes) * time.Minute)
		postponed := until.Add(15 * time.Minute)
		k.IdleNextAt = &postponed
		if got, ok := retainedUntil(k, a, until.Add(-time.Nanosecond)); !ok || !got.Equal(until) {
			t.Fatalf("%d 分钟到期前应沿用", minutes)
		}
		for _, now := range []time.Time{at.Add(time.Hour), until, postponed} {
			if _, ok := retainedUntil(k, a, now); ok {
				t.Fatalf("%d 分钟不应在一小时内重复或过期后沿用", minutes)
			}
		}
	}
	for name, change := range map[string]func(*GatewayKey, *probeAttempt){
		"固定计划": func(k *GatewayKey, a *probeAttempt) { k.ProbeSchedule.IdleOnly = false },
		"关停":   func(k *GatewayKey, a *probeAttempt) { k.ProbeSchedule = nil },
		"重开":   func(k *GatewayKey, a *probeAttempt) { k.IdleCheckedAt = nil },
		"手动测速": func(k *GatewayKey, a *probeAttempt) { k.ProbeSource = "manual" },
		"换模型":  func(k *GatewayKey, a *probeAttempt) { k.ProbeSchedule.Model = "gpt-99.4" },
		"失败":   func(k *GatewayKey, a *probeAttempt) { a.InferenceSucceeded = false },
		"未核账":  func(k *GatewayKey, a *probeAttempt) { a.VerifiedBillID = "" },
		"账号不符": func(k *GatewayKey, a *probeAttempt) { a.AccountID = "8" },
		"新尝试":  func(k *GatewayKey, a *probeAttempt) { k.ProbeStatus = "billing_pending" },
		"目录过期": func(k *GatewayKey, a *probeAttempt) { k.DirectorySyncedAt = nil },
	} {
		k, a := retainedFixture(at)
		change(&k, &a)
		if _, ok := retainedUntil(k, a, at.Add(90*time.Minute)); ok {
			t.Errorf("%s 不可沿用", name)
		}
	}
}

func TestRetainedScoreWorkflow(t *testing.T) {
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
	at := time.Now().UTC().Add(-90 * time.Minute)
	k, a := retainedFixture(at)
	marker := "sub2api-manager-probe/" + strings.Repeat("b", 32)
	var mode, reads atomic.Int32
	const (
		normal = iota
		offPage
		newerOld
		newerFresh
		wrongKey
		wrongMarker
		unavailable
		changedPrice
	)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/admin/usage" || r.Header.Get("X-Api-Key") != "test-admin" {
			t.Error("延续评分只能只读查询本机管理用量")
			w.WriteHeader(403)
			return
		}
		q := r.URL.Query()
		state := mode.Load()
		filtered := q.Has("account_id")
		if filtered {
			reads.Add(1)
			if q.Get("account_id") != "7" || q.Get("model") != a.Model || q.Get("page_size") != "1" ||
				q.Get("sort_by") != "created_at" || q.Get("sort_order") != "desc" || q.Has("group_id") || q.Has("api_key_id") ||
				q.Get("start_date") != at.In(remote.BillingZone).Format(time.DateOnly) {
				t.Error("必须跨分组查询最新一条同账户同模型的调用")
			}
			if state == unavailable {
				w.WriteHeader(403)
				return
			}
		}
		row := map[string]any{
			"id": 101, "created_at": at, "account_id": 7, "model": a.Model, "actual_cost": 0.00012, "total_cost": 0.0012,
			"group_id": 41, "api_key_id": 90, "user_agent": marker, "stream": false, "duration_ms": 400, "input_tokens": 6, "account_rate_multiplier": 0.1,
		}
		billAt := at
		switch state {
		case newerFresh, newerOld:
			billAt = at.Add(5 * time.Minute)
			if state == newerFresh {
				billAt = time.Now().UTC().Add(-time.Minute)
			}
			row["id"], row["group_id"], row["api_key_id"], row["created_at"], row["user_agent"] = 102, 3, 55, billAt, "business"
			delete(row, "account_rate_multiplier")
		case wrongKey:
			row["api_key_id"] = 91
		case wrongMarker:
			row["user_agent"] = "sub2api-manager-probe/" + strings.Repeat("c", 32)
		case changedPrice:
			row["account_rate_multiplier"] = 0.2
		}
		items := []any{row}
		if !filtered && (state == offPage || state == unavailable || q.Get("start_date") > billAt.In(remote.BillingZone).Format(time.DateOnly)) {
			items = []any{}
		}
		reply(w, 200, map[string]any{"code": 0, "data": map[string]any{"items": items, "total": len(items)}})
	}))
	defer fixture.Close()
	var ids []string
	defer func() {
		if _, err := db.ExecContext(ctx, "DELETE FROM manager_records WHERE id=ANY($1::text[])", ids); err != nil {
			t.Error(err)
		}
	}()
	insert := func(r Record) Record {
		row, err := st.Insert(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, row.ID)
		return row
	}
	site := insert(Record{Kind: "site", Key: "sub2api:" + fixture.URL, Data: jsonData(Site{Kind: "sub2api", Owned: true, BaseURL: fixture.URL}), Secret: jsonData(remote.Auth{Token: "test-admin", AdminKey: true})})
	attempt := insert(Record{Kind: probeAttemptKind, Scope: site.ID, Key: marker, Data: jsonData(a)})
	k.ProbeAttemptID = attempt.ID
	key := insert(Record{Kind: gatewayKeyKind, Data: jsonData(k), Secret: []byte("fixture")})
	binding := insert(Record{Kind: bindingKind, Scope: site.ID, Data: jsonData(bindingDTO{KeyID: key.ID, AccountID: a.AccountID, Status: "bound", Protocol: a.Protocol})})
	route := insert(Record{Kind: probeRouteKind, Scope: site.ID, Key: key.ID, Secret: []byte("fixture"), Data: jsonData(probeRoute{AccountID: 7, GroupID: 41, APIKeyID: 90, SourceGroup: k.GroupID, Endpoint: k.Endpoint})})
	newServer := func() *Server {
		s := New(st, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
		s.SetLocalBillingURL(fixture.URL)
		return s
	}
	load := func(state int32, want string) scoreSample {
		t.Helper()
		mode.Store(state)
		page, err := newServer().recentScores(ctx)
		if err != nil || page.Truncated {
			t.Fatalf("读取错误 %v", err)
		}
		if want == "" && len(page.Items) == 0 {
			return scoreSample{}
		}
		if len(page.Items) != 1 || page.Items[0].ID != want {
			t.Fatalf("模式 %d 期望账单 %q，实际 %+v", state, want, page.Items)
		}
		return page.Items[0]
	}
	row := load(normal, "101")
	if !row.CreatedAt.Equal(at) || row.ProbeValidUntil == nil || !row.ProbeValidUntil.Equal(k.ProbedAt.Add(2*time.Hour)) ||
		!row.DurationFallback || row.UpstreamRatio == nil || *row.UpstreamRatio != 0.1 {
		t.Fatalf("应保留原始账单时间、有效期、完整耗时和价格 %+v", row)
	}
	body, _ := json.Marshal(row)
	if strings.Contains(string(body), marker) || strings.Contains(string(body), "api_key_id") {
		t.Fatal("评分样本泄露核账标记或密钥编号")
	}
	before := reads.Load()
	load(offPage, "101")
	if reads.Load() != before+1 {
		t.Error("不在已读页时应只额外取一笔")
	}
	s := newServer()
	panel, err := s.localPanel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	valid := func() bool { return s.retainedScoreValid(ctx, panel, row, time.Now().UTC()) }
	if !valid() || s.retainedScoreValid(ctx, panel, row, *row.ProbeValidUntil) {
		t.Fatal("写入前应检查当前计划和过期边界")
	}
	for _, state := range []int32{wrongKey, wrongMarker, newerOld, unavailable} {
		load(state, "")
		if valid() {
			t.Errorf("模式 %d 写入前复核不应通过", state)
		}
	}
	if fresh := load(newerFresh, "102"); fresh.ProbeValidUntil != nil || fresh.UpstreamRatio != nil || valid() {
		t.Fatal("其他分组的新账单即使缺价也应取代旧补测")
	}
	mode.Store(changedPrice)
	if valid() {
		t.Error("采样后价格变化应放弃本轮写入")
	}
	for _, rec := range []Record{route, binding, key} {
		original := rec.Data
		rec.Data, rec.Secret = jsonData(map[string]any{}), nil
		saved, err := st.Update(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		load(normal, "")
		if valid() {
			t.Errorf("%s 失效后仍可写入", rec.Kind)
		}
		saved.Data, saved.Secret = original, nil
		if _, err = st.Update(ctx, saved); err != nil {
			t.Fatal(err)
		}
	}
}
