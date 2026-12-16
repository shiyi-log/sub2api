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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-manager/server/remote"
)

func TestScoreDecision(t *testing.T) {
	now := time.Now().UTC()
	p := scorePolicy{Model: "m", Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 80, AdjustLoad: true}
	speed, price, load := int64(500), 0.4, 100
	rows := make([]scoreSample, 25)
	for i := range rows {
		rows[i] = scoreSample{ID: strconv.Itoa(i + 1), Model: "m", AccountID: "7", CreatedAt: now.Add(-time.Duration(i) * time.Second), FirstTokenMS: &speed, UpstreamRatio: &price}
		if i >= 20 {
			rows[i].UpstreamRatio = nil
		}
	}
	a := managedAccount{ID: 7, Status: "active", Schedulable: true, Priority: 1000, LoadFactor: &load, CanReadLoad: true}
	target := schedulerTarget(a)
	d := p.decide(target, a, rows, now)
	if d.Samples != 20 || *d.Score != 68 || d.Priority != 33 || *d.NextLoad != 118 || d.Reason != "" {
		t.Fatal(d)
	}
	p.Speed = 20
	if next := p.decide(target, a, rows, now); *next.Score != 32 || next.Priority != 69 || *next.NextLoad != 82 {
		t.Fatal(next)
	}
	target.LastChange = &now
	if p.decide(target, a, rows, now).Reason != "冷却中" {
		t.Fatal("未冷却")
	}
	last := 36
	target.LastScore = &last
	if p.decide(target, a, rows, now.Add(6*time.Minute)).Reason != "分差小于 5" {
		t.Fatal("未过滤小幅波动")
	}
	target = schedulerTarget(a)
	a.Priority = 77
	if p.decide(target, a, rows, now).Reason == "" {
		t.Fatal("覆盖人工修改")
	}
	a.Priority = 1000
	a.Schedulable = false
	if p.decide(target, a, rows, now).Reason == "" {
		t.Fatal("未跳过暂停账户")
	}
	a.Schedulable = true
	if p.decide(target, a, rows[:4], now).Score != nil {
		t.Fatal("使用不足五条的样本")
	}
	a.GroupIDs = []string{"2"}
	if p.decide(target, a, rows, now).Reason == "" {
		t.Fatal("分组变化后仍参与")
	}
}

func TestScoreLoadBaseline(t *testing.T) {
	now := time.Now().UTC()
	p := scorePolicy{Model: "m", Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 80, AdjustLoad: true}
	ms, price := int64(500), 0.4
	rows := make([]scoreSample, 5)
	for i := range rows {
		rows[i] = scoreSample{FirstTokenMS: &ms, UpstreamRatio: &price}
	}
	for _, tc := range []struct {
		account    string
		base, next int
	}{
		{`{"load_factor":null,"concurrency":50}`, 50, 59},
		{`{"updated_at":"2026-12-16T00:00:00Z","concurrency":50}`, 50, 59},
		{`{"load_factor":null,"concurrency":0}`, 1, 1},
		{`{"load_factor":10000,"concurrency":50}`, 10000, 10000},
		{`{"load_factor":100,"concurrency":50}`, 100, 118},
		{`{"load_factor":null}`, 0, 0},
		{`{"concurrency":50}`, 0, 0},
		{`{"load_factor":"bad","concurrency":50}`, 0, 0},
	} {
		var native nativeAccount
		if err := json.Unmarshal([]byte(tc.account), &native); err != nil {
			t.Fatal(err)
		}
		a := native.public()
		a.ID, a.Priority, a.Schedulable, a.Status = 7, 50, true, "active"
		target := schedulerTarget(a)
		d := p.decide(target, a, rows, now)
		if loadValue(target.BaseLoad) != tc.base || loadValue(d.NextLoad) != tc.next ||
			(tc.base == 0 && (d.Reason == "" || d.Priority != 50)) ||
			(tc.base > 0 && (d.Reason != "" || d.Priority != 33)) {
			t.Fatalf("负载基准错误 %s: %+v", tc.account, d)
		}
	}
	concurrency := 100
	a := managedAccount{ID: 7, Status: "active", Schedulable: true, Priority: 50, CanReadLoad: true, Concurrency: &concurrency}
	target := schedulerTarget(a)
	concurrency = 90
	if p.decide(target, a, rows, now).Reason != "已手动调整，请重新预览" {
		t.Fatal("并发基准已变，仍按旧默认值调整")
	}
	concurrency = 100
	first := p.decide(target, a, rows, now)
	a.Priority, a.LoadFactor = first.Priority, first.NextLoad
	target.Priority, target.Load, target.LastChange, target.LastScore = a.Priority, a.LoadFactor, &now, first.Score
	p.Speed = 20
	later := now.Add(6 * time.Minute)
	if d := p.decide(target, a, rows, later); d.Priority != 69 || loadValue(d.NextLoad) != 82 || d.Reason != "" {
		t.Fatalf("第二轮未按初始并发数缩放 %+v", d)
	}
	manual := 123
	a.LoadFactor = &manual
	if p.decide(target, a, rows, later).Reason != "已手动调整，请重新预览" {
		t.Fatal("覆盖人工设置的负载因子")
	}
	a.LoadFactor = first.NextLoad
	p.AdjustLoad = false
	if p.valid() || p.decide(target, a, rows, later).Reason == "" {
		t.Fatal("仅调优先级的旧规则仍允许写入")
	}
	p.AdjustLoad, target.BaseLoad = true, nil
	if p.decide(target, a, rows, later).Reason == "" {
		t.Fatal("旧规则无基准仍允许写入")
	}
}

func TestScoreSchedulerSwitch(t *testing.T) {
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
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var writes, reads, priority, load atomic.Int32
	priority.Store(50)
	load.Store(100)
	var paused, uncertain, multi, hold, ignoreLoad atomic.Bool
	entered, resume := make(chan struct{}), make(chan struct{})
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "test-local" {
			t.Error("缺少本机管理授权")
			w.WriteHeader(403)
			return
		}
		a := map[string]any{"id": 7, "priority": priority.Load(), "load_factor": load.Load(), "status": "active", "schedulable": !paused.Load(), "platform": "openai", "type": "apikey", "group_ids": []int{1}}
		b := map[string]any{"id": 8, "priority": 50, "load_factor": nil, "concurrency": 50, "status": "active", "schedulable": true, "platform": "openai", "type": "apikey", "group_ids": []int{1}}
		var data any
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/usage":
			reads.Add(1)
			if hold.CompareAndSwap(true, false) {
				close(entered)
				select {
				case <-resume:
				case <-r.Context().Done():
					return
				}
			}
			items := []any{}
			for i := 1; i <= 10; i++ {
				items = append(items, map[string]any{"id": i, "model": "m", "account_id": 7, "created_at": time.Now().Add(-time.Second), "total_cost": 1, "account_rate_multiplier": 0.4, "actual_cost": 1, "first_token_ms": 500})
			}
			if multi.Load() {
				for i := 11; i <= 20; i++ {
					items = append(items, map[string]any{"id": i, "model": "m", "account_id": 8, "created_at": time.Now().Add(-time.Second), "total_cost": 1, "account_rate_multiplier": 0.4, "actual_cost": 1, "first_token_ms": 500})
				}
			}
			data = map[string]any{"total": len(items), "items": items}
		case "GET /api/v1/admin/accounts":
			// 模拟受限管理接口：列表遗漏显式负载，账户详情才有准确值。
			a["load_factor"], a["concurrency"] = nil, 42
			accounts := []any{a}
			if multi.Load() {
				accounts = append(accounts, b)
			}
			data = map[string]any{"items": accounts, "total": len(accounts)}
		case "GET /api/v1/admin/accounts/7":
			data = a
		case "GET /api/v1/admin/accounts/8":
			data = b
		case "PUT /api/v1/admin/accounts/7":
			writes.Add(1)
			var fields map[string]int32
			if json.NewDecoder(r.Body).Decode(&fields) != nil || len(fields) != 2 || fields["priority"] != 33 || fields["load_factor"] != 118 {
				t.Error("调度修改超出范围")
			}
			if uncertain.Load() {
				w.WriteHeader(503)
				return
			}
			priority.Store(fields["priority"])
			if !ignoreLoad.Load() {
				load.Store(fields["load_factor"])
			}
			data = a
		default:
			t.Error("不应访问其他接口")
			w.WriteHeader(404)
			return
		}
		reply(w, 200, map[string]any{"code": 0, "data": data})
	}))
	defer fixture.Close()
	site := Site{Name: "local", Kind: "sub2api", BaseURL: fixture.URL, Owned: true, Poll: true}
	_, err = store.Insert(ctx, Record{Kind: "site", Key: "sub2api:" + fixture.URL, Data: jsonData(site), Secret: jsonData(remote.Auth{Token: "test-local", AdminKey: true})})
	if err != nil {
		t.Fatal(err)
	}
	s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	s.SetLocalBillingURL(fixture.URL)
	mux := http.NewServeMux()
	s.registerScores(mux)
	s.registerAdmin(mux)
	call := func(method, path string, body any, want int, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/local/score-scheduler"+path, bytes.NewReader(jsonData(body))))
		if w.Code != want || bytes.Contains(w.Body.Bytes(), []byte("test-local")) {
			t.Fatalf("联动接口状态 %d，预期 %d", w.Code, want)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	var state scheduleState
	call("GET", "", nil, 200, &state)
	s.runScoreScheduler(ctx)
	if state.Enabled || reads.Load() != 0 {
		t.Fatal("默认开启")
	}
	p := scorePolicy{Model: "m", Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 80, AdjustLoad: true}
	var preview adminPreviewData
	legacy := p
	legacy.AdjustLoad = false
	call("POST", "/preview", legacy, 200, &preview)
	var plan scheduleState
	if json.Unmarshal(preview.After, &plan) != nil || !plan.Policy.AdjustLoad || len(plan.Targets) != 1 ||
		loadValue(plan.Targets[0].BaseLoad) != 100 || loadValue(plan.Decisions[0].NextLoad) != 118 {
		t.Fatal("旧客户端的预览未按账户详情同时调整两项")
	}
	if writes.Load() != 0 {
		t.Fatal("预览执行了写入")
	}
	input := map[string]any{"enabled": true, "preview_id": preview.ID, "account_ids": []string{"8"}, "revision": state.Revision}
	call("PUT", "", input, 400, nil)
	input["account_ids"] = []string{"7"}
	panelForExclusion, err := s.localPanel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exclude := func(value bool) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/owned-sites/"+panelForExclusion.site.ID+"/accounts/7/score-exclusion", bytes.NewReader(jsonData(map[string]bool{"excluded": value}))))
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	exclude(true)
	call("PUT", "", input, 409, nil)
	var blocked adminPreviewData
	call("POST", "/preview", p, 200, &blocked)
	var blockedState scheduleState
	if json.Unmarshal(blocked.After, &blockedState) != nil || len(blockedState.Targets) != 0 {
		t.Fatal("预览包含排除账户")
	}
	denied := s.applyScoreTarget(ctx, panelForExclusion, p, &scheduleTarget{ID: "7"}, nil, time.Now())
	if denied.Reason != "已排除自动调度" || writes.Load() != 0 {
		t.Fatal("排除账户仍可执行调度")
	}
	exclude(false)
	call("PUT", "", input, 200, &state)
	if !state.Enabled || writes.Load() != 0 {
		t.Fatal("开关或执行时机错误")
	}
	call("PUT", "", input, 409, nil)
	s = New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	s.SetLocalBillingURL(fixture.URL)
	s.runScoreScheduler(ctx)
	s.runScoreScheduler(ctx)
	call("GET", "", nil, 200, &state)
	if writes.Load() != 1 || len(state.Decisions) != 1 || state.Decisions[0].Reason != "已应用" || state.Targets[0].LastChange == nil ||
		state.Targets[0].Priority != 33 || loadValue(state.Targets[0].Load) != 118 || loadValue(state.Targets[0].BaseLoad) != 100 {
		t.Fatalf("检查结果不符 %+v", state)
	}
	var audit string
	if err := db.QueryRowContext(ctx, "SELECT data->>'resource' FROM manager_records WHERE kind='audit' AND scope=$1 AND data->>'action'='score.scheduler.apply'", state.SiteID).Scan(&audit); err != nil ||
		!strings.Contains(audit, "优先级 50 → 33 · 负载因子 100 → 118") {
		t.Fatal("操作记录缺少双字段变化", err, audit)
	}
	call("PUT", "", map[string]any{"enabled": false, "revision": state.Revision}, 200, &state)
	before := reads.Load()
	s.runScoreScheduler(ctx)
	if state.Enabled || before != reads.Load() || writes.Load() != 1 || priority.Load() != 33 {
		t.Fatal("关闭后仍自动调整或覆盖现状")
	}

	// 关闭后旧预览不能再次启用。
	call("PUT", "", input, 409, nil)
	panel, err := s.localPanel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	samples, err := s.recentScores(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := p.samples(samples)["7"]
	priority.Store(50)
	load.Store(100)
	fixtureAccount := managedAccount{ID: 7, Priority: 50, LoadFactor: new(int), CanReadLoad: true, GroupIDs: []string{"1"}, Type: "apikey", Platform: "openai"}
	*fixtureAccount.LoadFactor = 100
	target := schedulerTarget(fixtureAccount)
	paused.Store(true)
	if result := s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now()); result.Reason != "已暂停或不可调度" || writes.Load() != 1 {
		t.Fatal(result)
	}
	paused.Store(false)
	uncertain.Store(true)
	s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now())
	s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now())
	if writes.Load() != 2 || !target.NeedsReview {
		t.Fatal("写入未确认时应停止重试")
	}
	// 模拟两个账户正在取样时关停。旧轮次恢复后不得再访问账户写入接口。
	multi.Store(true)
	uncertain.Store(false)
	call("POST", "/preview", p, 200, &preview)
	input["revision"], input["account_ids"], input["preview_id"] = state.Revision, []string{"7", "8"}, preview.ID
	call("PUT", "", input, 200, &state)
	if !state.Enabled || len(state.Targets) != 2 || loadValue(state.Targets[1].BaseLoad) != 50 || loadValue(state.Decisions[1].NextLoad) != 59 {
		t.Fatal("多账户预览未生效")
	}
	hold.Store(true)
	done := make(chan struct{})
	go func() { defer close(done); s.runScoreScheduler(ctx) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(resume)
		t.Fatal("未开始取样")
	}
	func() {
		defer close(resume)
		call("PUT", "", map[string]any{"enabled": false, "revision": state.Revision}, 200, &state)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("关闭后旧轮次未退出")
	}
	if writes.Load() != 2 || state.Enabled {
		t.Fatal("关停后仍写入")
	}
	// 仅优先级变化也必须携带相同的负载因子，反向亦然。
	target = schedulerTarget(fixtureAccount)
	unchanged := 118
	load.Store(118)
	target.Load = &unchanged
	if result := s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now()); result.Reason != "已应用" || writes.Load() != 3 {
		t.Fatal("负载不变时未成对更新", result)
	}
	load.Store(100)
	target = schedulerTarget(fixtureAccount)
	target.Priority = 33
	if result := s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now()); result.Reason != "已应用" || writes.Load() != 4 {
		t.Fatal("优先级不变时未成对更新", result)
	}
	load.Store(100)
	priority.Store(50)
	ignoreLoad.Store(true)
	target = schedulerTarget(fixtureAccount)
	s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now())
	s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now())
	if !target.NeedsReview || target.LastChange != nil || writes.Load() != 5 {
		t.Fatal("仅优先级写入成功时未暂停重试")
	}
	rec, _, err := s.scoreState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Delete(ctx, schedulerKind, rec.ID, rec.Version); err != nil {
		t.Fatal(err)
	}
}

func TestScorePageCompleteness(t *testing.T) {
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
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		total      int
		last       []int
		incomplete bool
		count      int
	}{
		{"首页重复", 4, nil, true, 1},
		{"末页重复", 4, []int{4, 3}, true, 2},
		{"末页短缺", 4, []int{2}, true, 2},
		{"末页部分重复", 4, []int{3, 2}, true, 3},
		{"正常末页", 3, []int{2}, false, 3},
		{"正常截止", 4, []int{2, 1}, false, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ids := []int{4, 3}
				if tc.name == "首页重复" {
					ids = []int{4, 4}
				}
				if r.URL.Query().Get("page") == "2" {
					ids = tc.last
				}
				items := []any{}
				for _, id := range ids {
					ts := now.Add(-time.Second)
					if id == 1 {
						ts = now.Add(-time.Hour - time.Second)
					}
					items = append(items, map[string]any{"id": id, "actual_cost": 1, "created_at": ts})
				}
				reply(w, 200, map[string]any{"code": 0, "data": map[string]any{"items": items, "total": tc.total, "page_size": 2}})
			}))
			defer fixture.Close()
			s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
			s.SetLocalBillingURL(fixture.URL)
			rec, err := store.Insert(ctx, Record{Kind: "site", Key: "sub2api:" + fixture.URL, Data: jsonData(Site{Kind: "sub2api", Owned: true, BaseURL: fixture.URL}), Secret: jsonData(remote.Auth{Token: "test", AdminKey: true})})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Delete(ctx, rec.Kind, rec.ID, rec.Version)
			got, err := s.recentScores(ctx)
			if err != nil || got.Truncated != tc.incomplete || len(got.Items) != tc.count {
				t.Fatalf("记录数 %d，截断 %t，错误 %v", len(got.Items), got.Truncated, err)
			}
		})
	}
}
