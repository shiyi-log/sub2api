package control

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-manager/server/remote"
)

func TestScoreWakeDelay(t *testing.T) {
	start := time.Now()
	for _, tc := range []struct {
		elapsed, interval, want time.Duration
	}{
		{350 * time.Millisecond, 5 * time.Second, 4650 * time.Millisecond},
		{5 * time.Second, 7 * time.Second, 2 * time.Second},
		{time.Second, time.Minute, scorePollInterval},
		{6 * time.Second, 5 * time.Second, time.Second},
	} {
		if got := scoreWakeDelay(start.Add(tc.elapsed), start.Add(tc.interval)); got != tc.want {
			t.Fatalf("已耗时 %v，间隔 %v，实际等待 %v，期望 %v", tc.elapsed, tc.interval, got, tc.want)
		}
	}
	if scoreWakeDelay(start, time.Time{}) != scorePollInterval {
		t.Fatal("未启用时应只轮询配置")
	}
}

func TestScoreProbeClosingIntentsAreIndependent(t *testing.T) {
	s := New(nil, nil, nil)
	releaseFirst := s.beginScoreProbeClosing()
	releaseSecond := s.beginScoreProbeClosing()
	if got := s.scoreProbeDispatchClosing.Load(); got != 2 {
		t.Fatalf("应分别记录两个待关闭操作，计数为 %d", got)
	}
	releaseFirst()
	if got := s.scoreProbeDispatchClosing.Load(); got != 1 {
		t.Fatalf("一个旧请求结束时不得清除另一个关闭闸门，计数为 %d", got)
	}
	releaseFirst()
	if got := s.scoreProbeDispatchClosing.Load(); got != 1 {
		t.Fatalf("重复结束同一关闭操作不得修改其他闸门，计数为 %d", got)
	}
	releaseSecond()
	if got := s.scoreProbeDispatchClosing.Load(); got != 0 {
		t.Fatalf("所有关闭操作结束后应开放闸门，计数为 %d", got)
	}
}

func TestScoreProbeDispatchLockRespectsCancellation(t *testing.T) {
	s := New(nil, nil, nil)
	s.scoreProbeDispatchMu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	locked := make(chan bool, 1)
	go func() { locked <- s.lockScoreProbeDispatch(ctx) }()
	cancel()
	select {
	case acquired := <-locked:
		if acquired {
			s.scoreProbeDispatchMu.Unlock()
			t.Fatal("取消后仍获取了派发锁")
		}
	case <-time.After(time.Second):
		t.Fatal("取消的派发锁等待未及时返回")
	}
	s.scoreProbeDispatchMu.Unlock()
}

func TestNonStreamingScoreTiming(t *testing.T) {
	ms, price, stream := int64(500), 0.4, false
	bill := remote.BillingItem{DurationMS: &ms, UpstreamRatio: &price, Stream: &stream}
	p := scorePolicy{Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 80}
	d := scoreRow(bill)
	if n, score := p.evaluate([]scoreSample{d}); n != 1 || *score != 68 || d.FirstTokenMS != nil || !d.DurationFallback {
		t.Fatal("非流式调用应标记总耗时回退并保留原始首 Token")
	}
	stream = true
	for _, flag := range []*bool{&stream, nil} {
		bill.Stream = flag
		if _, score := p.evaluate([]scoreSample{scoreRow(bill)}); score != nil {
			t.Fatal("流式或未知类型不应将总耗时视为首 Token")
		}
	}
	token := int64(100)
	stream = false
	bill.Stream, bill.FirstTokenMS = &stream, &token
	if scoreRow(bill).DurationFallback {
		t.Fatal("首 Token 有效时不得回退")
	}
}

func TestScoreLatestSampleWeight(t *testing.T) {
	now := time.Now().UTC()
	fastMS, fastPrice := int64(500), 0.05
	slowMS, slowPrice := int64(20000), 1.0
	p := scorePolicy{Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 50}
	rows := []scoreSample{
		{ID: "new", CreatedAt: now, FirstTokenMS: &fastMS, UpstreamRatio: &fastPrice},
		{ID: "old", CreatedAt: now.Add(-time.Second), FirstTokenMS: &slowMS, UpstreamRatio: &slowPrice},
	}
	_, score := p.evaluate(rows)
	if score == nil || *score <= 50 {
		t.Fatalf("最新账单权重未明显提高，得分 %v", score)
	}
}

func TestScoreAllModelsKeepsOneModelPerTarget(t *testing.T) {
	now := time.Now().UTC()
	speed, price := int64(500), 0.05
	page := recentScorePage{ReadAt: now}
	for i := range 21 {
		page.Items = append(page.Items, scoreSample{ID: strconv.Itoa(i + 1), AccountID: "7", Model: "gpt-model", CreatedAt: now.Add(-time.Duration(i) * time.Second), FirstTokenMS: &speed, UpstreamRatio: &price})
	}
	page.Items = append(page.Items,
		scoreSample{ID: "newer-other-model", AccountID: "7", Model: "claude-model", CreatedAt: now.Add(time.Second), FirstTokenMS: &speed, UpstreamRatio: &price},
		scoreSample{ID: "other-account", AccountID: "8", Model: "gpt-model", CreatedAt: now, FirstTokenMS: &speed, UpstreamRatio: &price})
	p := scorePolicy{Model: scoreAllModels, Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 50, AdjustLoad: true}
	if !p.valid() {
		t.Fatal("全模型策略应通过现有评分规则校验")
	}
	targets := []scheduleTarget{{ID: "7", Model: "gpt-model"}, {ID: "8", Model: "claude-model"}}
	rows := p.samples(page, targets...)
	if len(rows["7"]) != 21 || len(rows["8"]) != 0 {
		t.Fatalf("每个目标只能读取自身指定模型的样本 %+v", rows)
	}
	if n, score := p.evaluate(rows["7"]); n != 20 || score == nil {
		t.Fatalf("单模型账单应保留最新 20 条用于评分 n=%d score=%v", n, score)
	}
	decision := p.decide(targets[0], managedAccount{ID: 7, Priority: 1000}, rows["7"], now)
	if decision.Model != "gpt-model" {
		t.Fatalf("账户决策应返回实际评分模型 %q", decision.Model)
	}
	if named := (scorePolicy{Model: "gpt-model"}).samples(page); len(named["7"]) != 21 || len(named["8"]) != 1 {
		t.Fatalf("原有指定模型筛选行为发生变化 %+v", named)
	}
}

func TestLatestScoreModelSkipsNewerIncompleteRow(t *testing.T) {
	now := time.Now().UTC()
	speed, price := int64(500), 0.05
	page := recentScorePage{ReadAt: now, Items: []scoreSample{
		{ID: "new", AccountID: "7", Model: "incomplete-model", CreatedAt: now, FirstTokenMS: &speed},
		{ID: "valid", AccountID: "7", Model: "scored-model", CreatedAt: now.Add(-time.Second), FirstTokenMS: &speed, UpstreamRatio: &price},
	}}
	models := latestScoreModels(page, scorePolicy{Metric: "first_token_ms"})
	if models["7"] != "scored-model" {
		t.Fatalf("无完整价格的较新账单不能覆盖可评分模型 %+v", models)
	}
}

func TestScoreAllModelsIncludesValidRetainedProbe(t *testing.T) {
	now := time.Now().UTC()
	latency, price := int64(450), 0.05
	until := now.Add(time.Minute)
	retained := scoreSample{ID: "101", AccountID: "7", Model: "retained-model", CreatedAt: now.Add(-90 * time.Minute), FirstTokenMS: &latency, UpstreamRatio: &price, ProbeValidUntil: &until}
	page := recentScorePage{ReadAt: now, Items: []scoreSample{retained}}
	policy := scorePolicy{Model: scoreAllModels, Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 50}
	if got := latestScoreModels(page, policy)["7"]; got != retained.Model {
		t.Fatalf("仍在有效期内的补测应决定账户评分模型，得到 %q", got)
	}
	if rows := policy.samplesForTargets(page, []scheduleTarget{{ID: "7", Model: retained.Model}})["7"]; len(rows) != 1 {
		t.Fatalf("有效补测样本未进入评分集合 %+v", rows)
	}
	until = now
	if got := latestScoreModels(page, policy)["7"]; got != "" {
		t.Fatalf("到期补测不应再决定模型，得到 %q", got)
	}
}

func TestScoreAllModelsRefreshesSavedModelFromBillsWhenDirectoryFails(t *testing.T) {
	now := time.Now().UTC()
	latency, price := int64(450), 0.05
	page := recentScorePage{ReadAt: now, Items: []scoreSample{{
		ID: "200", AccountID: "7", Model: "new-model", CreatedAt: now.Add(-time.Minute), FirstTokenMS: &latency, UpstreamRatio: &price,
	}}}
	targets := []scheduleTarget{{ID: "7", Model: "saved-old-model"}}
	assignScoreTargetModels(scorePolicy{Model: scoreAllModels, Metric: "first_token_ms"}, page, targets, nil)
	rows := (scorePolicy{Model: scoreAllModels}).samplesForTargets(page, targets)
	if targets[0].Model != "new-model" || len(rows["7"]) != 1 || rows["7"][0].Model != targets[0].Model {
		t.Fatalf("即使账户目录不可读，也必须用本轮最新账单模型更新目标和样本 %+v %+v", targets, rows)
	}
}

func TestScoreAllModelsPreservesSavedModelWhenBillReadFails(t *testing.T) {
	targets := []scheduleTarget{{ID: "7", Model: "saved-plan-model"}}
	page := recentScorePage{}
	fallback := map[string]string{"7": targets[0].Model}
	readErr := errors.New("暂时无法读取账单")
	refreshScoreTargetModelsAfterRead(readErr, scorePolicy{Model: scoreAllModels}, page, targets, fallback)
	if targets[0].Model != "saved-plan-model" {
		t.Fatalf("账单读取失败不得清空已保存的评分模型，得到 %+v", targets)
	}
}

func TestScoreDecisionWaitsForPendingAccountDetail(t *testing.T) {
	now := time.Now().UTC()
	latency, price, load := int64(500), 0.05, 100
	account := managedAccount{ID: 7, Priority: 1000, LoadFactor: &load, CanReadLoad: true, Status: "active", Schedulable: true}
	target := schedulerTarget(account)
	target.DetailPending, target.PriorityMissing = true, true
	decision := (scorePolicy{Model: "model", Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 50, AdjustLoad: true}).decide(target, account, []scoreSample{{FirstTokenMS: &latency, UpstreamRatio: &price}}, now)
	if decision.Reason != "无法核对优先级" || decision.Score == nil {
		t.Fatalf("快照未核验时应禁止调整但仍报告可算得分，结果 %+v", decision)
	}
}

func TestSchedulerProbeModelRequiresTargetModelMatch(t *testing.T) {
	catalog := probeCatalog{Resolved: map[string]string{"key-a": "claude-model", "key-b": "gpt-model"}}
	wildcard := scorePolicy{Model: scoreAllModels}
	if got := schedulerProbeModel(wildcard, "key-a", "claude-model", catalog); got != "claude-model" {
		t.Fatalf("应使用目录核验的密钥计划型号 %q", got)
	}
	if got := schedulerProbeModel(wildcard, "key-a", "gpt-model", catalog); got != "" {
		t.Fatalf("不得用不匹配目标评分型号的路由补测 %q", got)
	}
	if got := schedulerProbeModel(scorePolicy{Model: "explicit-model"}, "key-a", "other", catalog); got != "explicit-model" {
		t.Fatalf("原有指定模型补测规则发生变化 %q", got)
	}
}

func TestSchedulerProbeModelsMapsBoundNativeAccountWithoutRoute(t *testing.T) {
	bindings := []bindingDTO{
		{KeyID: "manager-key-a", AccountID: "701", Status: "bound"},
		{KeyID: "manager-key-b", AccountID: "702", Status: "bound"},
		{KeyID: "unbound-key", AccountID: "703", Status: "pending"},
	}
	keys := []GatewayKey{
		{ID: "manager-key-a", AccountID: "manager-account-a", Models: []string{"claude-current"}},
		{ID: "manager-key-b", AccountID: "manager-account-b", Models: []string{"gemini-current"}},
		{ID: "unbound-key", AccountID: "manager-account-c", Models: []string{"gpt-current"}},
	}
	catalog := probeCatalog{
		Choices:  map[string][]string{"manager-key-a": {"claude-current"}, "manager-key-b": {"gemini-current"}, "unbound-key": {"gpt-current"}},
		Resolved: map[string]string{"manager-key-a": "claude-scheduled"},
	}
	withoutRoutes := schedulerProbeModels(bindings, keys, nil, catalog)
	if withoutRoutes["701"] != "claude-current" || withoutRoutes["702"] != "gemini-current" || withoutRoutes["703"] != "" {
		t.Fatalf("模型必须按原生账户绑定映射，且无路由时仍保留目录候选 %+v", withoutRoutes)
	}
	routes := []Record{{Key: "manager-key-a", Data: jsonData(probeRoute{AccountID: 701})}}
	withRoute := schedulerProbeModels(bindings, keys, routes, catalog)
	if withRoute["701"] != "claude-scheduled" || withRoute["702"] != "gemini-current" {
		t.Fatalf("配置计划应覆盖绑定密钥的目录默认模型 %+v", withRoute)
	}
}

func TestScorePriorityBands(t *testing.T) {
	for band := 0; band < 20; band++ {
		low, high := 95-5*band, 99-5*band
		if band == 0 {
			high = 100
		}
		for score := low; score <= high; score++ {
			if got := scorePriority(score); got != 500*band {
				t.Fatalf("%d 分优先级为 %d，期望 %d", score, got, 500*band)
			}
		}
	}
}

func TestNamedPriorityTiersRemainDynamic(t *testing.T) {
	now := time.Now().UTC()
	ms, price := int64(1), 0.0
	rows := []scoreSample{{FirstTokenMS: &ms, UpstreamRatio: &price}}
	p := scorePolicy{Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 50, AdjustLoad: true}
	load := 100
	for _, tc := range []struct {
		name string
		min  int
		max  int
	}{
		{"过夜车", 0, 475},
		{"长效车", 500, 975},
		{"普通渠道", 1000, 9500},
		{"自用", 11000, 11475},
	} {
		a := managedAccount{ID: 7, Name: tc.name, Status: "active", Schedulable: true, Priority: tc.min, LoadFactor: &load, CanReadLoad: true}
		target := schedulerTarget(a)
		d := p.decide(target, a, rows, now)
		if d.Priority < tc.min || d.Priority > tc.max || loadValue(d.NextLoad) != 150 || d.Reason != "" {
			t.Fatalf("%s 优先级分层或双项动态调整错误 %+v", tc.name, d)
		}
		if targetPriority(target, 80) >= targetPriority(target, 20) {
			t.Fatalf("%s 评分提高后优先级没有随之提高", tc.name)
		}
	}
	ordinary := managedAccount{ID: 7, Name: "普通渠道", GroupIDs: []string{"2"}}
	self := managedAccount{ID: 7, Name: "自用", GroupIDs: []string{"2"}}
	if schedulerIdentity(ordinary) == schedulerIdentity(self) {
		t.Fatal("自用与普通渠道不应复用调度身份")
	}
}

func TestExpandSchedulerTargetsUpgradesNamedPriorityTiers(t *testing.T) {
	load := 100
	overnightPriority := 0
	selfPriority := 50
	accounts := []nativeAccount{
		{ID: 7, Name: "过夜车", Status: "active", GroupIDs: []int64{2}, Priority: &overnightPriority, LoadFactor: json.RawMessage("100"), Schedulable: true},
		{ID: 8, Name: "自用", Status: "active", GroupIDs: []int64{2}, Priority: &selfPriority, LoadFactor: json.RawMessage("100"), Schedulable: true},
	}
	targets := []scheduleTarget{
		{ID: "7", GroupIDs: []string{"2"}, Priority: 0, MinPriority: 1000, FixedPriority: &overnightPriority, Load: &load, BaseLoad: &load, Identity: schedulerIdentity(accounts[0].public())},
		{ID: "8", GroupIDs: []string{"2"}, Priority: 50, MinPriority: 1000, Load: &load, BaseLoad: &load, Identity: schedulerIdentityForProfile(accounts[1].public(), "ordinary")},
	}
	got := expandSchedulerTargets(targets, accounts, scorePolicy{}, nil)
	if len(got) != 2 || got[0].MinPriority != 0 || got[0].PriorityStep != 25 || got[0].FixedPriority != nil ||
		got[1].MinPriority != 11000 || got[1].PriorityStep != 25 || got[1].Priority != selfPriority ||
		got[1].Identity != schedulerIdentity(accounts[1].public()) {
		t.Fatalf("旧目标未升级到评分优先级区间 %+v", got)
	}
}

func TestExpandSchedulerTargetsIncludesAccountFromAnotherGroup(t *testing.T) {
	priority := 50
	account := nativeAccount{ID: 8, Name: "无账单渠道", Status: "active", GroupIDs: []int64{9}, Priority: &priority, LoadFactor: json.RawMessage("100"), Schedulable: true}
	targets := []scheduleTarget{{ID: "7", GroupIDs: []string{"2"}}}
	got := expandSchedulerTargets(targets, []nativeAccount{account}, scorePolicy{}, nil)
	if len(got) != 2 || got[1].ID != "8" || got[1].GroupIDs[0] != "9" {
		t.Fatalf("已有补测路由的无账单账户未加入调度目标 %+v", got)
	}
}

func TestPriorityUpgradePreservesManualChangesAndIdentity(t *testing.T) {
	load, base, fixed := 118, 100, 0
	a := managedAccount{ID: 7, Name: "过夜车", Priority: fixed, LoadFactor: &load, CanReadLoad: true, Schedulable: true, Status: "active"}
	target := scheduleTarget{ID: "7", Priority: 50, Load: &load, BaseLoad: &base, Identity: schedulerIdentity(a), FixedPriority: &fixed}
	target.upgradePriority(a)
	p := scorePolicy{AdjustLoad: true}
	if d := p.decide(target, a, nil, time.Now()); d.Reason != "已手动调整，请重新预览" || target.Priority != 50 || *target.BaseLoad != 100 {
		t.Fatalf("升级过程中覆盖了人工调整或负载基准 %+v", target)
	}
	for _, ids := range [][]int64{nil, {2}} {
		account := nativeAccount{ID: 7, GroupIDs: ids, Name: "普通渠道"}
		original := schedulerTarget(account.public())
		for _, legacy := range []bool{false, true} {
			current := original
			if legacy {
				current.PriorityStep = 0
				current.upgradePriority(account.public())
			}
			renamed := account
			renamed.Name = "自用"
			got := expandSchedulerTargets([]scheduleTarget{current}, []nativeAccount{renamed}, scorePolicy{}, nil)[0]
			got.upgradePriority(renamed.public())
			if d := p.decide(got, renamed.public(), nil, time.Now()); d.Reason != "账户或分组已变化" || got.Identity != original.Identity {
				t.Fatalf("身份迁移不应接受后续跨区间改名 %+v", got)
			}
		}
	}
}

func TestScorePriorityTransition(t *testing.T) {
	now := time.Now().UTC()
	p := scorePolicy{Model: "m", Metric: "first_token_ms", Target: 2, Price: 1, Speed: 50, AdjustLoad: true}
	ms, price := int64(100), 0.05
	rows := make([]scoreSample, 5)
	for i := range rows {
		rows[i] = scoreSample{FirstTokenMS: &ms, UpstreamRatio: &price}
	}
	load, base, last := 144, 100, 94
	a := managedAccount{ID: 7, Status: "active", Schedulable: true, Priority: 500, LoadFactor: &load, CanReadLoad: true}
	target := schedulerTarget(a)
	target.BaseLoad, target.LastChange, target.LastScore = &base, &now, &last
	if got := p.decide(target, a, rows, now.Add(4*time.Minute)); got.Reason != "" || got.Priority != 1000 {
		t.Fatalf("移除冷却后应立即按普通渠道最低档调整 %+v", got)
	}
	later := now.Add(5 * time.Minute)
	d := p.decide(target, a, rows, later)
	if d.Reason != "" || *d.Score != 95 || d.Priority != 1000 || loadValue(d.NextLoad) != 145 {
		t.Fatalf("94 到 95 分应跨档并同步调整负载 %+v", d)
	}
	// 旧规则上次得分相同也要切换到新档位，基准不变。
	a.Priority, target.Priority, last = 6, 6, 95
	if got := p.decide(target, a, rows, later); got.Reason != "" || got.Priority != 1000 || loadValue(got.NextLoad) != 145 {
		t.Fatalf("旧优先级未切换到新档位 %+v", got)
	}
	a.Priority, target.Priority = 0, 0
	a.LoadFactor, target.Load = d.NextLoad, d.NextLoad
	ms, price = 128, 0.064
	if got := p.decide(target, a, rows, later); got.Reason != "" || *got.Score != 94 || got.Priority != 1500 || loadValue(got.NextLoad) != 144 {
		t.Fatalf("95 到 94 分未降档 %+v", got)
	}
}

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
	if decision := p.decide(target, a, nil, now); !decision.CycleEligible || decision.Score != nil {
		t.Fatalf("无账单账户应进入周期检查并保留待评分状态 %+v", decision)
	}
	d := p.decide(target, a, rows, now)
	if d.Samples != 20 || *d.Score != 68 || d.Priority != 4000 || *d.NextLoad != 118 || d.Reason != "" {
		t.Fatal(d)
	}
	p.Speed = 20
	if next := p.decide(target, a, rows, now); *next.Score != 32 || next.Priority != 7500 || *next.NextLoad != 82 {
		t.Fatal(next)
	}
	target.LastChange = &now
	if p.decide(target, a, rows, now).Reason != "" {
		t.Fatal("移除冷却后不应阻止调度")
	}
	last := 34
	a.Priority, target.Priority = 6500, 6500
	target.LastScore = &last
	if d := p.decide(target, a, rows, now.Add(6*time.Minute)); d.Reason != "" || loadValue(d.NextLoad) != 82 {
		t.Fatal("同档优先级未保留，或负载因子未继续动态调整", d)
	}
	a.Priority = 1000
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
	if d := p.decide(target, a, rows[:1], now); d.Score == nil || d.Samples != 1 || d.Reason != "" {
		t.Fatal("单条有效账单应参与调度", d)
	}
	for _, incomplete := range [][]scoreSample{nil, {{FirstTokenMS: &speed}}, {{UpstreamRatio: &price}}, {{FirstTokenMS: &speed}, {UpstreamRatio: &price}}} {
		if d := p.decide(target, a, incomplete, now); d.Score != nil || d.Reason == "" {
			t.Fatal("没有成对样本不应参与调度", d)
		}
	}
	a.GroupIDs = []string{"2"}
	if p.decide(target, a, rows, now).Reason == "" {
		t.Fatal("分组变化后仍参与")
	}
}

func TestScoreDecisionCycleIncludesPausedExcludedAndInvalidAccounts(t *testing.T) {
	load := 100
	policy := scorePolicy{Model: "m", Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 50, AdjustLoad: true}
	for _, account := range []managedAccount{
		{ID: 8, Status: "active", Schedulable: true, Priority: 50, LoadFactor: &load, CanReadLoad: true},
		{ID: 9, Status: "active", Schedulable: false, Priority: 50, LoadFactor: &load, CanReadLoad: true},
		{ID: 10, Status: "error", Schedulable: false, Priority: 50, LoadFactor: &load, CanReadLoad: true},
		{ID: 11, Status: "active", Schedulable: true, Priority: 50, LoadFactor: &load, CanReadLoad: true, ScoreExcluded: true},
	} {
		target := schedulerTarget(account)
		decision := policy.decide(target, account, nil, time.Now())
		if !decision.CycleEligible {
			t.Fatalf("账户 %d 未进入周期检查 %+v", account.ID, decision)
		}
		if account.ScoreExcluded && decision.Reason != scoreExcluded {
			t.Fatalf("排除状态未反映在预览 %+v", decision)
		}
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
		{`{"concurrency":50}`, 50, 59},
		{`{"load_factor":"bad","concurrency":50}`, 0, 0},
	} {
		priority := 50
		native := nativeAccount{Priority: &priority}
		if err := json.Unmarshal([]byte(tc.account), &native); err != nil {
			t.Fatal(err)
		}
		a := native.public()
		a.ID, a.Priority, a.Schedulable, a.Status = 7, 50, true, "active"
		target := schedulerTarget(a)
		d := p.decide(target, a, rows, now)
		if loadValue(target.BaseLoad) != tc.base || loadValue(d.NextLoad) != tc.next ||
			(tc.base == 0 && (d.Reason == "" || d.Priority != 50)) ||
			(tc.base > 0 && (d.Reason != "" || d.Priority != 4000)) {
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
	if d := p.decide(target, a, rows, later); d.Priority != 7500 || loadValue(d.NextLoad) != 82 || d.Reason != "" {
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

func TestExpandSchedulerConcurrencyBase(t *testing.T) {
	p := scorePolicy{AdjustLoad: true, UseConcurrencyBase: true}
	anchor := scheduleTarget{ID: "1", GroupIDs: []string{"7"}}
	priority, capacity := 900, 1000
	item := nativeAccount{ID: 2, Name: "长效车", GroupIDs: []int64{7}, Status: "active", Schedulable: true, Priority: &priority, Concurrency: &capacity}
	detail := item
	detail.LoadFactor = json.RawMessage("670")
	var calls int
	fetch := func(id string) (nativeAccount, error) {
		calls++
		return detail, nil
	}
	expand := func(targets []scheduleTarget) []scheduleTarget {
		return expandSchedulerTargets(targets, []nativeAccount{item}, p, fetch)
	}
	got := expand(expand([]scheduleTarget{anchor}))
	if calls != 1 || len(got) != 2 || loadValue(got[1].Load) != 670 || loadValue(got[1].BaseLoad) != 1000 {
		t.Fatalf("首次加入时应核实详情，后续保留负载快照 %+v", got)
	}
	if d := p.decide(got[1], detail.public(), nil, time.Now()); d.Reason != "最近一小时没有匹配账单" {
		t.Fatalf("详情负载不应被误判为手动调整 %+v", d)
	}
	detail.LoadFactor = json.RawMessage("800")
	if d := p.decide(got[1], detail.public(), nil, time.Now()); d.Reason != "已手动调整，请重新预览" {
		t.Fatal("人工调整负载后仍继续写入")
	}
	detail.LoadFactor = json.RawMessage("670")
	changed := 999
	detail.Concurrency = &changed
	if d := p.decide(got[1], detail.public(), nil, time.Now()); d.Reason != "已手动调整，请重新预览" {
		t.Fatal("并发基准发生变化后仍继续写入")
	}
	detail.Concurrency = nil
	if !p.needsAccountDetail(detail.public()) {
		t.Fatal("列表返回显式负载却缺少并发上限时，需先核对详情")
	}
	unverifiable := expand([]scheduleTarget{anchor})
	if len(unverifiable) != 2 || loadValue(unverifiable[1].BaseLoad) != 0 {
		t.Fatalf("并发基准不可核实时仍应纳入周期检查且不能猜测基准 %+v", unverifiable)
	}
	if decision := p.decide(unverifiable[1], detail.public(), nil, time.Now()); !decision.CycleEligible || decision.Reason != "账户详情待核验" {
		t.Fatalf("缺少基准的账户应进入检查但不写入 %+v", decision)
	}
	detail.Concurrency = &capacity
	detail.GroupIDs = []int64{8}
	changedGroup := expand([]scheduleTarget{anchor})
	if len(changedGroup) != 2 || changedGroup[1].GroupIDs[0] != "8" {
		t.Fatalf("其他分组账户也应进入周期检查 %+v", changedGroup)
	}
}

func TestExpandSchedulerRetriesAccountDetailAfterTransientFailure(t *testing.T) {
	priority, capacity, load := 50, 100, 80
	listed := nativeAccount{ID: 2, Name: "待核账户", Status: "active", GroupIDs: []int64{7}, Priority: &priority, Schedulable: true}
	full := listed
	full.Concurrency = &capacity
	full.LoadFactor = json.RawMessage(strconv.Itoa(load))
	policy := scorePolicy{Model: "m", Metric: "first_token_ms", Target: 2, Price: 0.1, Speed: 50, AdjustLoad: true, UseConcurrencyBase: true}
	anchor := scheduleTarget{ID: "1", GroupIDs: []string{"1"}}
	calls := 0
	detail := func(string) (nativeAccount, error) {
		calls++
		if calls == 1 {
			return nativeAccount{}, errors.New("temporary detail failure")
		}
		if calls == 2 {
			mismatched := full
			mismatched.GroupIDs = []int64{8}
			return mismatched, nil
		}
		if calls == 3 {
			partial := full
			partial.Priority = nil
			return partial, nil
		}
		if calls == 4 {
			partial := full
			partial.Concurrency = nil
			return partial, nil
		}
		return full, nil
	}
	first := expandSchedulerTargets([]scheduleTarget{anchor}, []nativeAccount{listed}, policy, detail)
	if len(first) != 2 || !first[1].DetailPending || first[1].BaseLoad != nil {
		t.Fatalf("详情暂时失败时应保留待核账户并标记重试 %+v", first)
	}
	second := expandSchedulerTargets(first, []nativeAccount{listed}, policy, detail)
	if calls != 2 || len(second) != 2 || !second[1].DetailPending || second[1].DetailChecked || second[1].BaseLoad != nil {
		t.Fatalf("详情身份暂时不一致时应保留待核状态 calls=%d targets=%+v", calls, second)
	}
	third := expandSchedulerTargets(second, []nativeAccount{listed}, policy, detail)
	if calls != 3 || len(third) != 2 || !third[1].DetailPending || third[1].DetailChecked ||
		third[1].Priority != priority || loadValue(third[1].Load) != load || loadValue(third[1].BaseLoad) != capacity {
		t.Fatalf("详情未返回优先级时应继续待核 calls=%d targets=%+v", calls, third)
	}
	fourth := expandSchedulerTargets(third, []nativeAccount{listed}, policy, detail)
	if calls != 4 || len(fourth) != 2 || !fourth[1].DetailPending || fourth[1].DetailChecked ||
		fourth[1].Priority != priority || loadValue(fourth[1].Load) != load || loadValue(fourth[1].BaseLoad) != capacity {
		t.Fatalf("详情未返回并发基准时应继续待核 calls=%d targets=%+v", calls, fourth)
	}
	fifth := expandSchedulerTargets(fourth, []nativeAccount{listed}, policy, detail)
	if calls != 5 || len(fifth) != 2 || fifth[1].DetailPending || !fifth[1].DetailChecked ||
		fifth[1].Priority != priority || loadValue(fifth[1].Load) != load || loadValue(fifth[1].BaseLoad) != capacity {
		t.Fatalf("详情恢复后应补齐所有字段并保留核验值 calls=%d targets=%+v", calls, fifth)
	}
	ms, price := int64(500), 0.05
	decision := policy.decide(fifth[1], full.public(), []scoreSample{{FirstTokenMS: &ms, UpstreamRatio: &price}}, time.Now())
	if !decision.CycleEligible || decision.Score == nil || decision.Reason != "" {
		t.Fatalf("详情恢复后账户应能生成调度建议 %+v", decision)
	}
}

func TestSchedulerDisableWaitsUntilProbeRequestIsWritten(t *testing.T) {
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
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}})
	}))
	defer fixture.Close()
	site := Site{Name: "local", Kind: "sub2api", BaseURL: fixture.URL, Owned: true, Poll: true}
	siteRecord, err := store.Insert(ctx, Record{Kind: "site", Key: "sub2api:" + fixture.URL, Data: jsonData(site), Secret: jsonData(remote.Auth{Token: "test-local", AdminKey: true})})
	if err != nil {
		t.Fatal(err)
	}
	site.ID = siteRecord.ID
	state := scheduleState{Enabled: true, SiteID: site.ID, SiteStamp: siteSignature(site), Revision: "revision", Policy: scorePolicy{Model: "m"}}
	if _, err = store.Insert(ctx, Record{Kind: schedulerKind, ID: schedulerID, Data: jsonData(state)}); err != nil {
		t.Fatal(err)
	}
	s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	s.SetLocalBillingURL(fixture.URL)
	if _, err = store.Insert(ctx, Record{Kind: exclusionKind, Scope: state.SiteID, Key: "7"}); err != nil {
		t.Fatal(err)
	}
	if _, _, allowed, err := s.beginScoreProbeDispatch(ctx, state.SiteID, state.Revision, 7); err != nil || allowed {
		t.Fatalf("当前已排除的账户不得开始补测，allowed=%v err=%v", allowed, err)
	}
	exclusion, err := store.GetByKey(ctx, exclusionKind, state.SiteID, "7")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Delete(ctx, exclusion.Kind, exclusion.ID, exclusion.Version); err != nil {
		t.Fatal(err)
	}
	dispatchCtx, release, allowed, err := s.beginScoreProbeDispatch(ctx, state.SiteID, state.Revision)
	if err != nil || !allowed {
		t.Fatalf("有效联动应准许补测派发，allowed=%v err=%v", allowed, err)
	}
	defer release()
	trace := httptrace.ContextClientTrace(dispatchCtx)
	if trace == nil || trace.WroteRequest == nil {
		t.Fatal("补测请求缺少派发同步点")
	}
	mux := http.NewServeMux()
	s.registerScores(mux)
	// 已持有派发锁时，取消关闭联动应立即释放配置锁和关闭意图。
	cancelCtx, cancelClose := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancelClose()
	cancelled := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPut, "/api/v1/local/score-scheduler", bytes.NewReader(jsonData(map[string]any{"enabled": false, "revision": state.Revision})))
		mux.ServeHTTP(w, r.WithContext(cancelCtx))
		cancelled <- w.Code
	}()
	select {
	case status := <-cancelled:
		if status == http.StatusOK || s.scoreProbeDispatchClosing.Load() != 0 {
			t.Fatal("关闭请求取消后仍有未释放的关闭意图或已修改规则")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消关闭后仍在等补测派发锁")
	}
	started, done := make(chan struct{}), make(chan int, 1)
	go func() {
		close(started)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/local/score-scheduler", bytes.NewReader(jsonData(map[string]any{"enabled": false, "revision": state.Revision}))))
		done <- w.Code
	}()
	<-started
	deadline := time.After(time.Second)
	for s.scoreProbeDispatchClosing.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("关闭请求未进入补测派发保护")
		case <-time.After(time.Millisecond):
		}
	}
	select {
	case code := <-done:
		t.Fatalf("请求写出前关闭不应返回，状态 %d", code)
	case <-time.After(20 * time.Millisecond):
	}
	trace.WroteRequest(httptrace.WroteRequestInfo{})
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("关闭联动状态 %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("请求写出后关闭未完成")
	}
	if _, _, allowed, err = s.beginScoreProbeDispatch(ctx, state.SiteID, state.Revision); err != nil || allowed {
		t.Fatalf("关闭成功后旧规则不得再派发补测，allowed=%v err=%v", allowed, err)
	}
	rec, state, err := s.scoreState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.Enabled, state.Revision = true, randomID(12)
	rec.Data = jsonData(state)
	if _, err = store.Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if s.scoreProbeDispatchClosing.Load() != 0 {
		t.Fatal("第一次关闭操作结束后闸门未释放")
	}
	locked, unlock := make(chan struct{}), make(chan struct{})
	lockDone := make(chan error, 1)
	go func() {
		lockDone <- store.WithLock(ctx, schedulerKind, func() error {
			close(locked)
			<-unlock
			return nil
		})
	}()
	<-locked
	requestCtx, cancelRequest := context.WithCancel(ctx)
	cancelDone := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPut, "/api/v1/local/score-scheduler", bytes.NewReader(jsonData(map[string]any{"enabled": false, "revision": state.Revision}))).WithContext(requestCtx)
		mux.ServeHTTP(w, r)
		cancelDone <- w.Code
	}()
	cancelDeadline := time.After(time.Second)
	for s.scoreProbeDispatchClosing.Load() == 0 {
		select {
		case <-cancelDeadline:
			cancelRequest()
			close(unlock)
			t.Fatal("取消测试的关闭请求未开始等待")
		case <-time.After(time.Millisecond):
		}
	}
	cancelRequest()
	select {
	case <-cancelDone:
	case <-time.After(time.Second):
		close(unlock)
		t.Fatal("取消后的关闭请求未返回")
	}
	close(unlock)
	if err = <-lockDone; err != nil {
		t.Fatal(err)
	}
	if s.scoreProbeDispatchClosing.Load() != 0 {
		t.Fatal("关闭请求取消后不应永久封锁派发")
	}
	_, probeRelease, allowed, err := s.beginScoreProbeDispatch(ctx, state.SiteID, state.Revision)
	if probeRelease != nil {
		probeRelease()
	}
	if err != nil || !allowed {
		t.Fatalf("取消的关闭请求未修改数据库中的联动规则，仍应允许补测，allowed=%v err=%v", allowed, err)
	}
	initial := state
	locked, unlock = make(chan struct{}), make(chan struct{})
	lockDone = make(chan error, 1)
	go func() {
		lockDone <- store.WithLock(ctx, schedulerKind, func() error {
			close(locked)
			<-unlock
			return nil
		})
	}()
	<-locked
	closeDone := make(chan error, 1)
	go func() { closeDone <- s.closeChangedScoreSite(ctx, initial) }()
	deadline = time.After(time.Second)
	for s.scoreProbeDispatchClosing.Load() == 0 {
		select {
		case <-deadline:
			close(unlock)
			t.Fatal("站点关闭任务未登记派发闸门")
		case <-time.After(time.Millisecond):
		}
	}
	staleCtx, cancelStale := context.WithCancel(ctx)
	staleDone := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPut, "/api/v1/local/score-scheduler", bytes.NewReader(jsonData(map[string]any{"enabled": false, "revision": "stale"}))).WithContext(staleCtx)
		mux.ServeHTTP(w, request)
		staleDone <- w.Code
	}()
	deadline = time.After(time.Second)
	for s.scoreProbeDispatchClosing.Load() < 2 {
		select {
		case <-deadline:
			cancelStale()
			close(unlock)
			t.Fatal("并发旧关闭请求未登记独立闸门")
		case <-time.After(time.Millisecond):
		}
	}
	cancelStale()
	select {
	case <-staleDone:
	case <-time.After(time.Second):
		close(unlock)
		t.Fatal("失效开关请求未因取消而返回")
	}
	if s.scoreProbeDispatchClosing.Load() != 1 {
		close(unlock)
		t.Fatal("失效开关请求错误清除了站点关闭任务的闸门")
	}
	if _, _, allowed, err = s.beginScoreProbeDispatch(ctx, initial.SiteID, initial.Revision); err != nil || allowed {
		close(unlock)
		t.Fatalf("等待关闭期间仍不得派发旧站点请求，allowed=%v err=%v", allowed, err)
	}
	close(unlock)
	if err = <-lockDone; err != nil {
		t.Fatal(err)
	}
	if err = <-closeDone; err != nil {
		t.Fatal(err)
	}
	if s.scoreProbeDispatchClosing.Load() != 0 {
		t.Fatal("并发关闭任务结束后闸门仍然封锁")
	}
	rec, state, err = s.scoreState(ctx)
	if err != nil || state.Enabled || state.Status != "站点已变化，联动已关闭" {
		t.Fatalf("站点变化未持久化关闭状态 %+v err=%v", state, err)
	}
	siteRow, err := store.Get(ctx, "site", siteRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	changedSite, err := siteDTO(siteRow)
	if err != nil {
		t.Fatal(err)
	}
	changedSite.GatewayURL = fixture.URL + "/proxy/v1"
	siteRow.Data = jsonData(changedSite)
	siteRow.Secret = nil
	if _, err = store.Update(ctx, siteRow); err != nil {
		t.Fatal(err)
	}
	state.Enabled, state.Revision = true, randomID(12)
	rec.Data = jsonData(state)
	if _, err = store.Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if _, _, allowed, err = s.beginScoreProbeDispatch(ctx, initial.SiteID, state.Revision); err != nil || allowed {
		t.Fatalf("站点指纹过期后不得派发补测，allowed=%v err=%v", allowed, err)
	}
	rec, _, err = s.scoreState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Delete(ctx, schedulerKind, rec.ID, rec.Version); err != nil {
		t.Fatal(err)
	}
	siteRow, err = store.Get(ctx, "site", siteRecord.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Delete(ctx, "site", siteRow.ID, siteRow.Version); err != nil {
		t.Fatal(err)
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
	var writes, reads, accountListReads, priority, load, legacyTier atomic.Int32
	priority.Store(50)
	load.Store(100)
	var paused, uncertain, multi, hold, ignoreLoad, zeroPriority, omitPriority, directoryUnavailable atomic.Bool
	entered, resume := make(chan struct{}), make(chan struct{})
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "test-local" {
			t.Error("缺少本机管理授权")
			w.WriteHeader(403)
			return
		}
		a := map[string]any{"id": 7, "priority": priority.Load(), "load_factor": load.Load(), "status": "active", "schedulable": !paused.Load(), "platform": "openai", "type": "apikey", "group_ids": []int{1}}
		switch legacyTier.Load() {
		case 1:
			a["name"] = "过夜车"
		case 2:
			a["name"] = "长效车"
		}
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
			// 单笔已出账的非流式调用，只有完整响应耗时，预览和实际执行均应生效。
			items := []any{map[string]any{"id": 1, "model": "m", "account_id": 7, "created_at": time.Now().Add(-time.Second), "total_cost": 1, "account_rate_multiplier": 0.4, "actual_cost": 1, "stream": false, "duration_ms": 500}}
			if multi.Load() {
				items = append(items, map[string]any{"id": 2, "model": "m", "account_id": 8, "created_at": time.Now().Add(-time.Second), "total_cost": 1, "account_rate_multiplier": 0.4, "actual_cost": 1, "first_token_ms": 500})
			}
			data = map[string]any{"total": len(items), "items": items}
		case "GET /api/v1/admin/accounts":
			accountListReads.Add(1)
			if directoryUnavailable.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if legacyTier.Load() == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if legacyTier.Load() == 2 {
				data = map[string]any{"items": []any{}, "total": 0}
				break
			}
			// 模拟受限管理接口：列表遗漏显式负载，账户详情才有准确值。
			a["load_factor"], a["concurrency"] = nil, 42
			accounts := []any{a}
			if multi.Load() {
				accounts = append(accounts, b)
			}
			data = map[string]any{"items": accounts, "total": len(accounts)}
		case "GET /api/v1/admin/accounts/7":
			a["concurrency"] = 1000
			if omitPriority.Load() && priority.Load() == 0 {
				delete(a, "priority")
			}
			data = a
		case "GET /api/v1/admin/accounts/8":
			data = b
		case "PUT /api/v1/admin/accounts/7":
			writes.Add(1)
			var fields map[string]int32
			wantPriority, wantLoad := int32(4000), int32(118)
			switch legacyTier.Load() {
			case 1:
				wantPriority = 150
			case 2:
				wantPriority = 650
			}
			if zeroPriority.Load() {
				wantPriority, wantLoad = 0, 150
			}
			if json.NewDecoder(r.Body).Decode(&fields) != nil || len(fields) != 2 || fields["priority"] != wantPriority || fields["load_factor"] != wantLoad {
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
	badKey, err := store.Insert(ctx, Record{Kind: gatewayKeyKind, ID: "malformed-key", Data: []byte(`{"enabled":"invalid"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var wildcardPreview adminPreviewData
	wildcard := p
	wildcard.Model = scoreAllModels
	call("POST", "/preview", wildcard, 200, &wildcardPreview)
	var wildcardState scheduleState
	if json.Unmarshal(wildcardPreview.After, &wildcardState) != nil || len(wildcardState.Targets) != 1 ||
		wildcardState.Targets[0].Model != "m" || wildcardState.Decisions[0].Model != "m" || wildcardState.Decisions[0].Samples != 1 || wildcardState.Decisions[0].Score == nil {
		t.Fatalf("网关密钥目录读取失败不应阻断已有样本的全模型评分预览 %+v", wildcardState.Decisions)
	}
	if err = store.Delete(ctx, badKey.Kind, badKey.ID, badKey.Version); err != nil {
		t.Fatal(err)
	}
	var preview adminPreviewData
	legacy := p
	legacy.AdjustLoad = false
	call("POST", "/preview", legacy, 200, &preview)
	var plan scheduleState
	if json.Unmarshal(preview.After, &plan) != nil || !plan.Policy.AdjustLoad || len(plan.Targets) != 1 ||
		plan.Decisions[0].Samples != 1 || plan.Decisions[0].Priority != 4000 || loadValue(plan.Targets[0].BaseLoad) != 100 || loadValue(plan.Decisions[0].NextLoad) != 118 {
		t.Fatalf("旧客户端的预览未按账户详情同时调整两项 %+v %+v", plan.Decisions, plan.Targets)
	}
	if writes.Load() != 0 {
		t.Fatal("预览执行了写入")
	}
	input := map[string]any{"enabled": true, "preview_id": preview.ID, "account_ids": []string{"8"}, "revision": state.Revision}
	call("PUT", "", input, 400, nil)
	input["account_ids"] = []string{"7"}
	// 确认按并发数重建基准时，仍需保存详情返回的当前负载。
	byCapacity := p
	byCapacity.UseConcurrencyBase = true
	byCapacity.IntervalSeconds = 5
	var capacityPreview adminPreviewData
	call("POST", "/preview", byCapacity, 200, &capacityPreview)
	var capacityPlan scheduleState
	if json.Unmarshal(capacityPreview.After, &capacityPlan) != nil || len(capacityPlan.Targets) != 1 ||
		loadValue(capacityPlan.Targets[0].BaseLoad) != 1000 || loadValue(capacityPlan.Targets[0].Load) != 100 ||
		loadValue(capacityPlan.Decisions[0].NextLoad) != 1180 || capacityPlan.Policy.IntervalSeconds != 5 {
		t.Fatal("并发基准预览未使用详情中的并发上限")
	}
	// 旧预览没有全量确认标记，即使字段和当前规则完全一致也要重新生成。
	legacyPreview := plan
	legacyPreview.AllAccounts = false
	legacyRow, err := s.storePreview(ctx, site, adminPreviewRecord{adminPreviewData: adminPreviewData{Kind: schedulerKind, Before: jsonData(nil), After: jsonData(legacyPreview)}})
	if err != nil {
		t.Fatal(err)
	}
	input["preview_id"] = legacyRow.ID
	call("PUT", "", input, 409, nil)
	// 升级前预览的优先级由旧公式计算，不能确认成新版档位。
	plan.Decisions[0].Priority = 33
	old, err := s.storePreview(ctx, site, adminPreviewRecord{adminPreviewData: adminPreviewData{Kind: schedulerKind, Before: jsonData(nil), After: jsonData(plan)}})
	if err != nil {
		t.Fatal(err)
	}
	input["preview_id"] = old.ID
	call("PUT", "", input, 409, nil)
	// 即使某个分数的优先级碰巧相同，旧预览也必须重新生成。
	plan.Decisions[0].Priority, plan.Targets[0].PriorityStep = 4000, 0
	old, err = s.storePreview(ctx, site, adminPreviewRecord{adminPreviewData: adminPreviewData{Kind: schedulerKind, Before: jsonData(nil), After: jsonData(plan)}})
	if err != nil {
		t.Fatal(err)
	}
	input["preview_id"] = old.ID
	call("PUT", "", input, 409, nil)
	input["preview_id"] = preview.ID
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
	if json.Unmarshal(blocked.After, &blockedState) != nil || len(blockedState.Targets) != 1 ||
		!blockedState.Targets[0].ScoreExcluded || !blockedState.Decisions[0].CycleEligible || blockedState.Decisions[0].Reason != scoreExcluded {
		t.Fatalf("排除账户应继续显示并进入周期检查 %+v", blockedState)
	}
	denied := s.applyScoreTarget(ctx, panelForExclusion, p, &scheduleTarget{ID: "7"}, nil, time.Now())
	if denied.Reason != "已排除自动调度" || !denied.CycleEligible || writes.Load() != 0 {
		t.Fatal("排除账户仍可执行调度")
	}
	exclude(false)
	call("PUT", "", input, 200, &state)
	if !state.Enabled || !state.AllAccounts || writes.Load() != 0 {
		t.Fatal("开关或执行时机错误")
	}
	schedulerRecord, savedState, err := s.scoreState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 在真实持久化路径上加载旧规则，新增账户有样本也不能进入该规则。
	savedState.AllAccounts = false
	schedulerRecord.Data = jsonData(savedState)
	if _, err = store.Update(ctx, schedulerRecord); err != nil {
		t.Fatal(err)
	}
	multi.Store(true)
	paused.Store(true)
	s.runScoreScheduler(ctx)
	schedulerRecord, savedState, err = s.scoreState(ctx)
	if err != nil || len(savedState.Targets) != 1 || savedState.Targets[0].ID != "7" ||
		len(savedState.Decisions) != 1 || savedState.Decisions[0].ID != "7" || writes.Load() != 0 {
		t.Fatalf("升级后旧规则不得扩展到未确认的账户 %+v, err=%v", savedState, err)
	}
	multi.Store(false)
	paused.Store(false)
	savedState.Checked = nil
	// 限时不足时必须落库，保留下一账户且不写上游。
	schedulerRecord.Data = jsonData(savedState)
	if _, err = store.Update(ctx, schedulerRecord); err != nil {
		t.Fatal(err)
	}
	shortCtx, stopShort := context.WithTimeout(ctx, 10*time.Second)
	s.runScoreScheduler(shortCtx)
	stopShort()
	schedulerRecord, savedState, err = s.scoreState(ctx)
	if err != nil || savedState.Checked == nil || savedState.Status != "本轮时间不足，未完成，下轮从未检查账户继续" ||
		savedState.Next != 0 || writes.Load() != 0 {
		t.Fatalf("超时后调度状态没有正确保存 %+v, err=%v", savedState, err)
	}
	savedState.Checked = nil
	savedState.SiteStamp = "stale-site-signature"
	schedulerRecord.Data = jsonData(savedState)
	if _, err = store.Update(ctx, schedulerRecord); err != nil {
		t.Fatal(err)
	}
	accountReadsBeforeSiteChange := accountListReads.Load()
	s.runScoreScheduler(ctx)
	call("GET", "", nil, 200, &state)
	if state.Enabled || state.Status != "站点已变化，联动已关闭" || accountListReads.Load() != accountReadsBeforeSiteChange {
		t.Fatalf("站点指纹变化后应先关闭联动，不读取账户目录或派发补测 %+v", state)
	}
	schedulerRecord, savedState, err = s.scoreState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	savedState.SiteStamp = siteSignature(panelForExclusion.site)
	schedulerRecord.Data = jsonData(savedState)
	if _, err = store.Update(ctx, schedulerRecord); err != nil {
		t.Fatal(err)
	}
	call("POST", "/preview", p, 200, &preview)
	input["preview_id"], input["revision"], input["account_ids"] = preview.ID, state.Revision, []string{"7"}
	call("PUT", "", input, 200, &state)
	call("PUT", "", input, 409, nil)
	s = New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	s.SetLocalBillingURL(fixture.URL)
	multi.Store(true)
	directoryUnavailable.Store(true)
	paused.Store(true)
	writesBeforeDirectoryFailure := writes.Load()
	failedNext := s.runScoreScheduler(ctx)
	call("GET", "", nil, 200, &state)
	if state.Checked == nil || state.Status != "读取完整账户目录失败，本轮未完成，仅检查了已保存目标" || len(state.Decisions) != 1 ||
		state.Decisions[0].ID != "7" || !state.Checked.Add(time.Minute).Equal(failedNext) || writes.Load() != writesBeforeDirectoryFailure {
		t.Fatalf("账户目录不完整时不应宣称周期完成 %+v", state)
	}
	directoryUnavailable.Store(false)
	multi.Store(false)
	paused.Store(false)
	rec, state, err := s.scoreState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.Checked = nil
	rec.Data = jsonData(state)
	if _, err = store.Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	next := s.runScoreScheduler(ctx)
	readsAfterFirst := reads.Load()
	if retry := s.runScoreScheduler(ctx); !retry.Equal(next) || reads.Load() != readsAfterFirst {
		t.Fatal("未到检查时间不能重新读取远端账单或推迟下轮")
	}
	call("GET", "", nil, 200, &state)
	if state.Checked == nil || !state.Checked.Add(time.Minute).Equal(next) {
		t.Fatal("应从检查开始时间计算默认周期")
	}
	var status struct {
		HasProbeRoutes *bool `json:"has_probe_routes"`
	}
	call("GET", "", nil, 200, &status)
	if status.HasProbeRoutes == nil || *status.HasProbeRoutes {
		t.Fatal("没有配置专用路由时应提示无法主动补测")
	}
	if writes.Load() != 1 || len(state.Decisions) != 1 || state.Decisions[0].Reason != "已应用" || state.Targets[0].LastChange == nil ||
		state.Targets[0].Priority != 4000 || loadValue(state.Targets[0].Load) != 118 || loadValue(state.Targets[0].BaseLoad) != 100 {
		t.Fatalf("检查结果不符 %+v", state)
	}
	var audit string
	if err := db.QueryRowContext(ctx, "SELECT data->>'resource' FROM manager_records WHERE kind='audit' AND scope=$1 AND data->>'action'='score.scheduler.apply'", state.SiteID).Scan(&audit); err != nil ||
		!strings.Contains(audit, "优先级 50 → 4000 · 负载因子 100 → 118") {
		t.Fatal("操作记录缺少双字段变化", err, audit)
	}
	call("PUT", "", map[string]any{"enabled": false, "revision": state.Revision}, 200, &state)
	before := reads.Load()
	s.runScoreScheduler(ctx)
	if state.Enabled || before != reads.Load() || writes.Load() != 1 || priority.Load() != 4000 {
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
	exclude(true)
	target.ScoreExcluded = true
	if result := s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now()); result.Reason != scoreExcluded || !result.CycleEligible || writes.Load() != 1 {
		t.Fatalf("排除联动后未阻止自动写入 %+v", result)
	}
	exclude(false)
	if result := s.applyScoreTarget(ctx, panel, p, &target, nil, time.Now()); result.Reason != "最近一小时没有匹配账单" || !result.CycleEligible || target.ScoreExcluded {
		t.Fatalf("解除排除后旧状态不应继续阻止联动 %+v target=%+v", result, target)
	}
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
	fixtureAccount.Priority = 1000
	priority.Store(1000)
	target = schedulerTarget(fixtureAccount)
	unchanged := 118
	load.Store(118)
	target.Load = &unchanged
	if result := s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now()); result.Reason != "已应用" || writes.Load() != 3 {
		t.Fatal("负载不变时未成对更新", result)
	}
	load.Store(100)
	fixtureAccount.Priority = 3000
	priority.Store(3000)
	target = schedulerTarget(fixtureAccount)
	if result := s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now()); result.Reason != "已应用" || writes.Load() != 4 {
		t.Fatal("优先级不变时未成对更新", result)
	}
	load.Store(100)
	priority.Store(3000)
	ignoreLoad.Store(true)
	target = schedulerTarget(fixtureAccount)
	s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now())
	s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now())
	if !target.NeedsReview || target.LastChange != nil || writes.Load() != 5 {
		t.Fatal("仅优先级写入成功时未暂停重试")
	}
	// 最高档要求明确回读到 0，缺失字段不能当作写入成功。
	ignoreLoad.Store(false)
	zeroPriority.Store(true)
	fixtureAccount.Priority = 50
	fast, free := int64(1), 0.0
	for i := range rows {
		rows[i].FirstTokenMS, rows[i].UpstreamRatio, rows[i].DurationFallback = &fast, &free, false
	}
	for _, missing := range []bool{false, true} {
		omitPriority.Store(missing)
		priority.Store(50)
		load.Store(100)
		target = schedulerTarget(fixtureAccount)
		target.MinPriority = 0
		d := s.applyScoreTarget(ctx, panel, p, &target, rows, time.Now())
		if target.NeedsReview != missing || (d.Reason == "已应用") == missing || priority.Load() != 0 || load.Load() != 150 {
			t.Fatalf("最高档回读异常，缺少优先级 %v，结果 %+v", missing, d)
		}
	}
	// 旧目标在列表读取失败或漏项时，按详情核验身份，不能落入普通渠道区间。
	zeroPriority.Store(false)
	omitPriority.Store(false)
	multi.Store(false)
	for i, name := range []string{"过夜车", "长效车"} {
		legacyTier.Store(int32(i + 1))
		fixed := i * 500
		priority.Store(int32(fixed))
		load.Store(100)
		fixtureAccount.Name, fixtureAccount.Priority = name, fixed
		target = schedulerTarget(fixtureAccount)
		target.PriorityStep, target.MinPriority, target.FixedPriority = 0, 1000, &fixed
		record, saved, err := s.scoreState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		saved.Enabled, saved.Checked, saved.Next = true, nil, 0
		saved.Targets = []scheduleTarget{target}
		record.Data = jsonData(saved)
		if _, err = store.Update(ctx, record); err != nil {
			t.Fatal(err)
		}
		beforeWrites := writes.Load()
		s.runScoreScheduler(ctx)
		_, saved, err = s.scoreState(ctx)
		if i == 1 && (err != nil || saved.Status != "账户目录为空，本轮未完成，仅检查了已保存目标") {
			t.Fatalf("空目录不能被报告为完整周期 status=%s err=%v", saved.Status, err)
		}
		if err != nil || len(saved.Targets) != 1 || saved.Targets[0].PriorityStep != 25 || saved.Targets[0].FixedPriority != nil ||
			writes.Load() != beforeWrites+1 || priority.Load() != int32(fixed+150) || load.Load() != 118 {
			t.Fatalf("%s 未按详情升级并成对写入，错误 %v，调度状态 %+v", name, err, saved)
		}
	}
	rec, _, err = s.scoreState(ctx)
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

func TestVerifiedDefaultLoadSurvivesManualEdit(t *testing.T) {
	capacity, explicit := 100, 80
	a := managedAccount{ID: 8, Status: "active", Schedulable: true, CanReadLoad: true, Concurrency: &capacity, Priority: 50}
	for _, byCapacity := range []bool{false, true} {
		p := scorePolicy{Model: "m", Metric: "first_token_ms", Speed: 50, Target: 2, Price: 0.1, AdjustLoad: true, UseConcurrencyBase: byCapacity}
		target := p.newTarget(a)
		target.DetailChecked = true
		changed := a
		changed.LoadFactor = &explicit
		target.applyVerifiedAccountDetail(changed, p)
		ms, price := int64(500), 0.05
		d := p.decide(target, changed, []scoreSample{{FirstTokenMS: &ms, UpstreamRatio: &price}}, time.Now())
		if target.Load != nil || loadValue(target.BaseLoad) != capacity || d.Reason != "已手动调整，请重新预览" {
			t.Fatalf("核验详情覆盖了原来为空的负载快照 %+v %+v", target, d)
		}
	}
}

func TestSchedulerDetailBudgetRotatesAcrossCycles(t *testing.T) {
	priority := 50
	var accounts []nativeAccount
	for i := int64(1); i <= 4; i++ {
		accounts = append(accounts, nativeAccount{ID: i, Status: "active", Schedulable: true, Priority: &priority, GroupIDs: []int64{i}})
	}
	state := scheduleState{AllAccounts: true}
	for i := 1; i <= len(accounts); i++ {
		ctx, cancel := context.WithCancel(context.Background())
		var calls []string
		state.refreshTargets(ctx, accounts, func(id string) (nativeAccount, error) {
			calls = append(calls, id)
			cancel()
			return nativeAccount{}, context.DeadlineExceeded
		})
		cancel()
		if len(calls) != 1 || calls[0] != strconv.Itoa(i) || len(state.Targets) != len(accounts) ||
			state.DetailNext != strconv.Itoa(i%len(accounts)+1) {
			t.Fatalf("详情超时后应保留全部账户并从下个目标继续 calls=%v state=%+v", calls, state)
		}
		for _, target := range state.Targets {
			if !target.DetailPending || target.BaseLoad != nil {
				t.Fatalf("超时不能猜测写入基准 %+v", target)
			}
		}
		var reloaded scheduleState
		if err := json.Unmarshal(jsonData(state), &reloaded); err != nil {
			t.Fatal(err)
		}
		state = reloaded
	}
}

func TestLatestScoreModelStableAcrossInputOrder(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	ms, price := int64(55), 0.01
	a := scoreSample{ID: "99", AccountID: "7", Model: "a", CreatedAt: now, FirstTokenMS: &ms, UpstreamRatio: &price}
	b := a
	b.ID, b.Model = "100", "b"
	c := a
	c.ID, c.AccountID, c.Model = "10", "8", "c"
	for i := range 2 {
		items := []scoreSample{a, b, c}
		if i%2 == 1 {
			items[0], items[1] = items[1], items[0]
		}
		result := latestScoreModels(recentScorePage{ReadAt: now, Items: items}, scorePolicy{Metric: "first_token_ms"})
		if result["7"] != "b" || result["8"] != "c" {
			t.Fatal("相同时间的账单结果不稳定")
		}
	}
}
