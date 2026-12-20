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
	"strings"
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
	k.ProbeCooling = true
	if idleDueAt(k, old) != nil || !probeDue(k, now) {
		t.Fatal("冷却期间仅需检查是否恢复业务，不应显示下次补测时间")
	}
	k.ProbeCooling = false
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
	const (
		normal = iota
		forbidden
		recent
		paused
		sharedGroup
		overBudget
		missingUsage
		delayed
		wrongAccount
		failed
		billedError
		delayedBilledError
		duplicateBill
		inFlight
	)
	const model = "gpt-6.3-astra"
	const localToken = "local-fixture-token"
	var calls, mode atomic.Int32
	type usage struct {
		id     int32
		at     time.Time
		marker string
	}
	var latest atomic.Pointer[usage]
	var delayedBillID, delayedBillReads atomic.Int32
	entered, release := make(chan struct{}, 1), make(chan struct{})
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("定时任务不得向外站直接发送推理或查询账单")
		w.WriteHeader(403)
	}))
	defer gate.Close()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := mode.Load()
		if r.Method == "POST" && r.URL.Path == "/v1/chat/completions" {
			if r.Header.Get("Authorization") != "Bearer "+localToken || r.Header.Get("X-Api-Key") != "" {
				t.Error("推理只能使用补测专用下游密钥")
			}
			var payload struct {
				Limit int    `json:"max_completion_tokens"`
				Model string `json:"model"`
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Limit != 16 || payload.Model != model {
				t.Error("请求超出指定范围")
			}
			if prev := latest.Load(); !strings.HasPrefix(r.UserAgent(), "sub2api-manager-probe/") || prev != nil && r.UserAgent() == prev.marker {
				t.Error("每次补测都应使用独立的核账标识")
			}
			id := 100 + calls.Add(1)
			if state == billedError || state == delayedBilledError {
				latest.Store(&usage{id: id, at: time.Now().UTC(), marker: r.UserAgent()})
				w.WriteHeader(502)
				return
			}
			if state == failed {
				w.WriteHeader(503)
				return
			}
			if state == inFlight {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-time.After(8 * time.Second):
					t.Error("关闭计划不应等待模型响应")
				}
			}
			latest.Store(&usage{id: id, at: time.Now().UTC(), marker: r.UserAgent()})
			reply(w, 200, map[string]any{"choices": []any{map[string]any{}}})
			return
		}
		if r.Method != "GET" || r.Header.Get("X-Api-Key") != "test-admin" || r.Header.Get("Authorization") != "" {
			t.Error("读取原站配置和账单只能使用管理凭证")
			w.WriteHeader(403)
			return
		}
		data := func(v any) { reply(w, 200, map[string]any{"code": 0, "data": v}) }
		switch r.URL.Path {
		case "/api/v1/admin/accounts/7":
			if state == forbidden {
				w.WriteHeader(403)
				return
			}
			used := time.Now().Add(-3 * time.Hour)
			if state == recent {
				used = time.Now().Add(-30 * time.Minute)
			}
			data(map[string]any{
				"id": 7, "status": "active", "schedulable": state != paused, "last_used_at": used,
				"type": "apikey", "platform": "openai", "group_ids": []int{3, 41},
			})
		case "/api/v1/admin/groups/41":
			count := 1
			if state == sharedGroup {
				count++
			}
			data(map[string]any{
				"id": 41, "platform": "openai", "status": "active", "is_exclusive": true, "account_count": count,
				"rate_multiplier": 1, "subscription_type": "standard", "fallback_group_id": nil, "fallback_group_id_on_invalid_request": nil,
			})
		case "/api/v1/admin/groups/41/api-keys":
			limit := 0.05
			if state == overBudget {
				limit = 0.06
			}
			data(map[string]any{"total": 1, "items": []any{map[string]any{
				"id": 90, "group_id": 41, "status": "active", "key": localToken, "rate_limit_1d": limit,
			}}})
		case "/api/v1/admin/usage":
			if state == missingUsage {
				w.WriteHeader(403)
				return
			}
			if id := r.URL.Query().Get("api_key_id"); id != "" && id != "90" {
				t.Error("核账应按本机下游密钥筛选")
			}
			items := []any{}
			if row := latest.Load(); row != nil {
				if state == delayedBilledError && row.id == delayedBillID.Load() && delayedBillReads.Add(1) == 1 {
					data(map[string]any{"items": items, "total": 0})
					return
				}
				ua := row.marker
				account := 7
				if state == wrongAccount {
					account = 8
				}
				if state == delayed {
					// 已有同模型、同账号、同密钥的另一条账单，不能错认成这次补测。
					ua = "sub2api-manager-probe/" + strings.Repeat("a", 32)
				}
				items = append(items, map[string]any{
					"id": row.id, "model": model, "account_id": account, "group_id": 41,
					"api_key_id": 90, "user_agent": ua, "created_at": row.at, "billing_type": 0,
					"actual_cost": 0.00012, "total_cost": 0.0012, "account_rate_multiplier": 0.1, "stream": false, "input_tokens": 6, "output_tokens": 2, "duration_ms": 400,
				})
			}
			if state == duplicateBill && len(items) == 1 {
				copyRow := map[string]any{}
				for k, v := range items[0].(map[string]any) {
					copyRow[k] = v
				}
				copyRow["id"] = 9999
				items = append(items, copyRow)
			}
			data(map[string]any{"items": items, "total": len(items)})
		default:
			t.Errorf("未知管理请求 %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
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
	k := insert(Record{Kind: gatewayKeyKind, Data: jsonData(GatewayKey{GroupID: "25", DirectoryStatus: "ok", DirectorySyncedAt: &now, Models: []string{model}, Protocol: "openai_chat", Endpoint: gate.URL, Enabled: true, Status: "imported", Name: "key"}), Secret: []byte("fixture")})
	insert(Record{Kind: bindingKind, Scope: site.ID, Data: jsonData(bindingDTO{KeyID: k.ID, AccountID: "7", Protocol: "openai_chat", Status: "bound"})})
	if _, err = db.Exec("UPDATE manager_records SET created_at=now()-interval '4 hours' WHERE id=$1", k.ID); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.registerKeys(mux)
	path := "/api/v1/keys/" + k.ID
	put := func(endpoint string, body any, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("PUT", path+endpoint, bytes.NewReader(jsonData(body))))
		if w.Code != want || bytes.Contains(w.Body.Bytes(), []byte(localToken)) {
			t.Fatalf("%s 返回 %d 预期 %d，响应不得包含本机密钥", endpoint, w.Code, want)
		}
	}
	set := func(interval int, idle bool, want int) {
		t.Helper()
		put("/probe-schedule", map[string]any{
			"enabled": interval > 0, "idle_only": idle, "model": model, "protocol": "openai_chat", "interval_minutes": interval,
		}, want)
	}
	batch := func(name string, want int) {
		t.Helper()
		put("/probe-schedule", map[string]any{
			"enabled": true, "idle_only": true, "model": name, "protocol": "openai_chat",
			"interval_minutes": 120, "only_if_unset": true, "expected_group": "25",
		}, want)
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
	// 推进到下一次到期时间，避免依赖实际时钟或在测试中等待两个小时。
	due := func() {
		t.Helper()
		_, err := db.Exec("UPDATE manager_records SET data=data-'probe_started_at'-'probed_at'-'idle_next_at' WHERE id=$1", k.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	review := func() {
		t.Helper()
		attempt := read().ProbeAttemptID
		set(60, false, 409)
		put("/probe-schedule", map[string]any{"enabled": false, "reviewed_attempt": "stale"}, 409)
		if _, err = db.Exec("UPDATE manager_records SET data=jsonb_set(data,'{probe_started_at}',to_jsonb(now()-interval '10 minutes')) WHERE id=$1", k.ID); err != nil {
			t.Fatal(err)
		}
		put("/probe-schedule", map[string]any{"enabled": false, "reviewed_attempt": attempt}, 200)
	}
	set(60, true, 400)
	set(120, true, 409)
	route := map[string]any{"account_id": 7, "api_key_id": 90, "group_id": 41, "token": "another-key"}
	put("/probe-route", route, 409)
	route["token"] = localToken
	put("/probe-route", route, 200)
	batch("unknown", 409)
	batch(model, 200)
	batch(model, 409)
	put("/probe-route", route, 409)
	set(0, true, 200)
	for _, tc := range []struct {
		state int32
		want  string
	}{
		{forbidden, "route_unavailable"}, {recent, "active"}, {paused, "paused"},
		{sharedGroup, "route_unavailable"}, {overBudget, "route_unavailable"}, {missingUsage, "billing_unavailable"},
	} {
		set(120, true, 200)
		mode.Store(tc.state)
		s.runScheduledProbes(ctx)
		got := read()
		if calls.Load() != 0 || got.IdleStatus != tc.want || got.IdleNextAt == nil {
			t.Fatalf("应跳过 %s，得到 %s，发出 %d 次请求", tc.want, got.IdleStatus, calls.Load())
		}
		mode.Store(normal)
		set(0, true, 200)
	}
	set(120, true, 200)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { s.runScheduledProbes(ctx) })
	}
	wg.Wait()
	s.runScheduledProbes(ctx)
	got := read()
	if calls.Load() != 1 || got.ProbeSource != "idle" || got.ProbeStatus != "ok" || got.ProbeBillID != "101" ||
		got.ProbeBillCost != "0.00012" || got.ProbeAccountID != "7" || got.ProbeBillAt == nil {
		t.Fatalf("同一窗口应只测一次并核对账单，调用 %d 次，状态 %s，账单 %s", calls.Load(), got.ProbeStatus, got.ProbeBillID)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/idle-probes", nil))
	var items []idleProbeResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &items) != nil || len(items) != 1 || items[0].Latency == nil ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"probe_bill_id":"101"`)) || bytes.Contains(w.Body.Bytes(), []byte("fixture")) {
		t.Fatal("补测结果应展示账单并隐藏密钥")
	}
	page, err := s.readLocalBill(httptest.NewRequest("GET", "/api/v1/local/billing", nil))
	if err != nil || len(page.Items) != 1 || page.Items[0].ProbeSource != "idle" || page.Items[0].ProbeGroup != "25" {
		t.Fatalf("本地账单未标出补测分组：%v", err)
	}
	scores, err := s.recentScores(ctx)
	if err != nil || len(scores.Items) != 1 || scores.Items[0].AccountID != "7" || scores.Items[0].ID != "101" || !scores.Items[0].DurationFallback {
		t.Fatal("核账成功的补测应恰好计入一次")
	}
	policy := scorePolicy{Model: model, Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 50, AdjustLoad: true}
	factor := 100
	account := managedAccount{ID: 7, Priority: 50, LoadFactor: &factor, CanReadLoad: true, Status: "active", Schedulable: true}
	decision := policy.decide(schedulerTarget(account), account, policy.samples(scores)["7"], scores.ReadAt)
	if decision.Samples != 1 || decision.Reason != "" || decision.Score == nil || *decision.Score != 67 || decision.Priority != 4000 || loadValue(decision.NextLoad) != 117 {
		t.Fatalf("单笔已核对的补测账单应参与双项调度 %+v", decision)
	}

	// 并发调度时关闭固定计划，已发送的请求必须留有审计，返回结果不能覆盖后续配置。
	set(0, true, 200)
	due()
	set(60, false, 200)
	mode.Store(inFlight)
	for range 2 {
		wg.Go(func() { s.runScheduledProbes(ctx) })
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("定时测速未到达模拟网关")
	}
	set(0, false, 200)
	close(release)
	wg.Wait()
	if calls.Load() != 2 || read().ProbeSchedule != nil || (read().ProbeSource == "scheduled" && read().ProbeBillID != "102") {
		t.Fatal("固定任务重复调用或已关闭的任务覆盖了原结果")
	}
	audits, err := st.List(ctx, "audit", "")
	if err != nil {
		t.Fatal(err)
	}
	scheduledAudit := 0
	for _, audit := range audits {
		var entry auditEntry
		if json.Unmarshal(audit.Data, &entry) == nil && entry.Action == "key.probe_scheduled" && entry.Resource == k.ID {
			scheduledAudit++
		}
	}
	if scheduledAudit != 1 {
		t.Fatalf("已发出的请求应恰好记录一次审计，实际 %d 条", scheduledAudit)
	}

	s.runScheduledProbes(ctx)
	if got := read(); got.ProbeSchedule != nil || got.ProbeBillID != "102" || calls.Load() != 2 {
		t.Fatal("关闭后仍需只读核对已经发出的请求")
	}
	due()
	mode.Store(normal)
	set(60, false, 200)
	mode.Store(delayed)
	s.runScheduledProbes(ctx)
	if got := read(); calls.Load() != 3 || got.ProbeStatus != "billing_pending" || got.ProbeBillID != "" {
		t.Fatalf("不同调用的账单不能作为本次补测凭据，当前状态 %s", got.ProbeStatus)
	}
	// 模拟已发请求后进程重启，数据仍是上次手动验证的来源。
	if _, err = db.Exec(`UPDATE manager_records SET data=(data-'probed_at'-'probed_model'-'probed_protocol')||'{"probe_source":"manual"}'::jsonb WHERE id=$1`, k.ID); err != nil {
		t.Fatal(err)
	}
	mode.Store(normal)
	s.runScheduledProbes(ctx)
	if got := read(); got.ProbedAt == nil || got.ProbedModel != model || got.ProbedProtocol != "openai_chat" || calls.Load() != 3 || got.ProbeStatus != "ok" || got.ProbeSource != "scheduled" || got.ProbeBillID != "103" {
		t.Fatalf("延迟出账只能重新查账，当前状态 %s，调用 %d 次", got.ProbeStatus, calls.Load())
	}

	due()
	mode.Store(wrongAccount)
	s.runScheduledProbes(ctx)
	if got := read(); calls.Load() != 4 || got.ProbeStatus != "billing_mismatch" || got.ProbeBillID != "" {
		t.Fatalf("命中其他上游的账单不能记为成功，当前状态 %s", got.ProbeStatus)
	}
	if scores, e := s.recentScores(ctx); e != nil {
		t.Fatal("不能读取账单评分样本")
	} else {
		for _, sample := range scores.Items {
			if sample.AccountID == "8" {
				t.Fatal("错配补测不得进入业务调度")
			}
		}
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", path+"/probe", bytes.NewReader(jsonData(map[string]string{"protocol": "openai_chat", "model": model}))))
	if w.Code != 409 {
		t.Fatal("账单不符时必须在发起手动直连前阻止重复付费")
	}
	mode.Store(normal)
	set(0, false, 200)
	review()
	due()
	set(120, true, 200)
	mode.Store(failed)
	s.runScheduledProbes(ctx)
	s.runScheduledProbes(ctx)
	if calls.Load() != 5 || read().ProbeStatus == "ok" || read().ProbeBillID != "" {
		t.Fatal("失败后应等待下个窗口，不能展示历史账单")
	}
	set(0, true, 200)
	if read().ProbeSchedule != nil || read().IdleNextAt != nil {
		t.Fatal("关闭后未清除任务")
	}
	review()
	due()
	set(60, false, 200)
	mode.Store(billedError)
	s.runScheduledProbes(ctx)
	got = read()
	if got.ProbeStatus == "ok" || got.ProbeBillID == "" || got.ProbeSchedule != nil {
		t.Fatal("失败响应的真实账单应保留，但不能显示为成功")
	}
	bills, e := s.readLocalBill(httptest.NewRequest("GET", "/api/v1/local/billing", nil))
	if e != nil || len(bills.Items) != 1 || bills.Items[0].ProbeSource != "scheduled" ||
		!bills.Items[0].ProbeAttempt || bills.Items[0].ProbeMatched {
		t.Fatal("失败响应的真实账单仍应标记为补测以供核查")
	}
	scores, e = s.recentScores(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, sample := range scores.Items {
		if sample.AccountID == "7" {
			t.Fatal("失败响应不应进入评分")
		}
	}

	due()
	set(60, false, 200)
	beforeDelayed := calls.Load()
	delayedBillID.Store(100 + beforeDelayed + 1)
	delayedBillReads.Store(0)
	mode.Store(delayedBilledError)
	s.runScheduledProbes(ctx)
	if got := read(); got.ProbeStatus != "billing_pending" || got.ProbeAttemptID == "" || calls.Load() != beforeDelayed+1 {
		t.Fatalf("502 与首次缺账后必须保持待核且不得重发，状态=%s，次数=%d，标记=%t，读取=%d", got.ProbeStatus, calls.Load(), got.ProbeAttemptID != "", delayedBillReads.Load())
	}
	set(0, false, 200)
	set(60, false, 409)
	mode.Store(normal)
	s.runScheduledProbes(ctx)
	if got := read(); got.ProbeSchedule != nil || got.ProbeStatus != "inference_unconfirmed" || got.ProbeBillID == "" || calls.Load() != beforeDelayed+1 {
		t.Fatal("延迟账单到账后只核账并保留错误状态，不得当作成功或重发")
	}
	page, e = s.readLocalBill(httptest.NewRequest("GET", "/api/v1/local/billing", nil))
	if e != nil || len(page.Items) != 1 || !page.Items[0].ProbeAttempt || page.Items[0].ProbeMatched {
		t.Fatal("错误响应的延迟账单必须可查，但不能匹配成功样本")
	}
	scores, e = s.recentScores(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, sample := range scores.Items {
		if sample.AccountID == "7" {
			t.Fatal("错误响应的延迟账单不应评分")
		}
	}

	due()
	set(60, false, 200)
	mode.Store(duplicateBill)
	s.runScheduledProbes(ctx)
	if read().ProbeStatus != "billing_mismatch" {
		t.Fatal("同一标记对应两笔账单时必须暂停")
	}
	page, e = s.readLocalBill(httptest.NewRequest("GET", "/api/v1/local/billing", nil))
	if e != nil || len(page.Items) != 2 || !page.Items[0].ProbeUnverified || !page.Items[1].ProbeUnverified {
		t.Fatal("重复账单必须标为未核验")
	}
	if scored, err := s.recentScores(ctx); err != nil || len(scored.Items) != 0 {
		t.Fatal("重复账单不得评分")
	}
	set(0, false, 200)
}
