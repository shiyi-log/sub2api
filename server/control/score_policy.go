package control

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const scoreHalfLife = 1
const scoreAllModels = "*"

type scorePolicy struct {
	Model              string        `json:"model"`
	Metric             string        `json:"metric"`
	Target             float64       `json:"target"`
	Price              float64       `json:"price"`
	Speed              int           `json:"speed"`
	AdjustLoad         bool          `json:"adjust_load"`
	UseConcurrencyBase bool          `json:"use_concurrency_base,omitempty"`
	IntervalSeconds    int           `json:"interval_seconds,omitempty"`
	PriorityTiers      priorityTiers `json:"priority_tiers,omitempty"`
}

type priorityTier struct {
	Min  int `json:"min"`
	Step int `json:"step"`
}

type priorityTiers struct {
	Overnight priorityTier `json:"overnight"`
	LongTerm  priorityTier `json:"long_term"`
	Ordinary  priorityTier `json:"ordinary"`
	Self      priorityTier `json:"self"`
}

func defaultPriorityTiers() priorityTiers {
	return priorityTiers{Overnight: priorityTier{Min: 0, Step: 25}, LongTerm: priorityTier{Min: 500, Step: 25}, Ordinary: priorityTier{Min: 1000, Step: 500}, Self: priorityTier{Min: 11000, Step: 25}}
}

func (p scorePolicy) resolvedIntervalSeconds() int {
	if p.IntervalSeconds <= 0 {
		return 60
	}
	return p.IntervalSeconds
}

func (p scorePolicy) resolvedPriorityTiers() priorityTiers {
	if p.PriorityTiers == (priorityTiers{}) {
		return defaultPriorityTiers()
	}
	return p.PriorityTiers
}

func (t priorityTiers) valid() bool {
	for _, item := range []priorityTier{t.Overnight, t.LongTerm, t.Ordinary, t.Self} {
		if item.Min < 0 || item.Min > 1000000 || item.Step < 1 || item.Step > 1000000 || item.Min+19*item.Step > 1000000 {
			return false
		}
	}
	return t.Overnight.Min+19*t.Overnight.Step < t.LongTerm.Min && t.LongTerm.Min+19*t.LongTerm.Step < t.Ordinary.Min && t.Ordinary.Min+19*t.Ordinary.Step < t.Self.Min
}

func (p scorePolicy) valid() bool {
	return p.AdjustLoad && p.Model != "" && len(p.Model) <= 256 && strings.TrimSpace(p.Model) == p.Model &&
		(p.Metric == "duration_ms" || p.Metric == "first_token_ms") &&
		p.Target >= 0.5 && p.Target <= 60 && p.Price >= 0.01 && p.Price <= 5 && p.Speed >= 10 && p.Speed <= 90 && p.resolvedIntervalSeconds() >= 5 && p.resolvedIntervalSeconds() <= 300 && p.resolvedPriorityTiers().valid()
}

type scheduleTarget struct {
	NeedsReview     bool       `json:"needs_review,omitempty"`
	ScoreExcluded   bool       `json:"score_excluded,omitempty"`
	PriorityMissing bool       `json:"priority_missing,omitempty"`
	DetailPending   bool       `json:"detail_pending,omitempty"`
	DetailChecked   bool       `json:"detail_checked,omitempty"`
	ID              string     `json:"id"`
	Model           string     `json:"model,omitempty"`
	GroupIDs        []string   `json:"group_ids,omitempty"`
	Priority        int        `json:"priority"`
	MinPriority     int        `json:"min_priority,omitempty"`
	PriorityStep    int        `json:"priority_step,omitempty"`
	FixedPriority   *int       `json:"fixed_priority,omitempty"`
	Load            *int       `json:"load"`
	Identity        string     `json:"identity"`
	BaseLoad        *int       `json:"base_load"`
	LastChange      *time.Time `json:"last_change,omitempty"`
	LastScore       *int       `json:"last_score,omitempty"`
}

type scheduleDecision struct {
	ID              string     `json:"id"`
	Model           string     `json:"model,omitempty"`
	Samples         int        `json:"samples"`
	Score           *int       `json:"score,omitempty"`
	CycleEligible   bool       `json:"cycle_eligible,omitempty"`
	Before          int        `json:"before"`
	Priority        int        `json:"priority"`
	Load            *int       `json:"load,omitempty"`
	NextLoad        *int       `json:"next_load,omitempty"`
	ProbeValidUntil *time.Time `json:"probe_valid_until,omitempty"`
	Reason          string     `json:"reason"`
}

// 与评分页的“按账户”保持一致，先选定最近 20 条，再分别计算耗时分和相对价格分。
func (p scorePolicy) evaluate(rows []scoreSample) (int, *int) {
	slices.SortFunc(rows, func(a, b scoreSample) int {
		if a.CreatedAt.UnixMilli() != b.CreatedAt.UnixMilli() {
			return b.CreatedAt.Compare(a.CreatedAt)
		}
		if len(a.ID) != len(b.ID) {
			return len(b.ID) - len(a.ID)
		}
		return strings.Compare(b.ID, a.ID)
	})
	var speed, price, sw, pw float64
	paired := 0
	for i, row := range rows[:min(20, len(rows))] {
		ms := row.FirstTokenMS
		if p.Metric == "duration_ms" || row.DurationFallback {
			ms = row.DurationMS
		}
		weight := math.Exp2(-float64(i) / scoreHalfLife)
		timed, priced := ms != nil && *ms > 0, row.UpstreamRatio != nil && *row.UpstreamRatio >= 0
		if timed {
			speed += weight * 100 / (1 + float64(*ms)/(p.Target*1000))
			sw += weight
		}
		if priced {
			price += weight * 100 / (1 + *row.UpstreamRatio/p.Price)
			pw += weight
		}
		if timed && priced {
			paired++
		}
	}
	if paired == 0 {
		return paired, nil
	}
	value := int(math.Round((math.Round(speed/sw)*float64(p.Speed) + math.Round(price/pw)*float64(100-p.Speed)) / 100))
	return paired, &value
}

// 每 5 分一档，95～100 分共用最高档。数值越小越优先。
func scorePriority(score int) int {
	return (19 - min(19, max(0, score)/5)) * 500
}

func schedulerPriorityProfile(a managedAccount) string {
	switch strings.TrimSpace(a.Name) {
	case "过夜车":
		return "overnight"
	case "长效车":
		return "long_term"
	case "自用":
		return "self"
	default:
		return "ordinary"
	}
}

func schedulerIdentity(a managedAccount) string {
	return schedulerIdentityForProfile(a, schedulerPriorityProfile(a))
}

func schedulerIdentityForProfile(a managedAccount, profile string) string {
	ids := slices.Clone(a.GroupIDs)
	slices.Sort(ids)
	return adminSignature([]any{a.ID, a.Type, a.Platform, profile, ids})
}

// 与网关 EffectiveLoadFactor 一致。缺少并发字段时无法核实默认值，不能猜测为 1。
func schedulerLoad(a managedAccount) *int {
	if !a.CanReadLoad {
		return nil
	}
	if loadValue(a.LoadFactor) > 0 {
		return a.LoadFactor
	}
	if a.Concurrency == nil {
		return nil
	}
	base := max(1, *a.Concurrency)
	return &base
}

// 基准与当前负载分开保存，避免重新开启时把上轮动态结果当作新的容量。
func (p scorePolicy) newTarget(a managedAccount) scheduleTarget {
	t := schedulerTarget(a, p.resolvedPriorityTiers())
	if p.UseConcurrencyBase {
		t.BaseLoad = nil
		if a.CanReadLoad && a.Concurrency != nil && *a.Concurrency > 0 {
			t.BaseLoad = a.Concurrency
		}
	}
	return t
}

func schedulerTarget(a managedAccount, tiersArg ...priorityTiers) scheduleTarget {
	t := scheduleTarget{ID: strconv.FormatInt(a.ID, 10), GroupIDs: slices.Clone(a.GroupIDs), Identity: schedulerIdentity(a), Priority: a.Priority, PriorityMissing: a.PriorityMissing, MinPriority: 1000, PriorityStep: 500, Load: a.LoadFactor, BaseLoad: schedulerLoad(a), ScoreExcluded: a.ScoreExcluded}
	tiers := defaultPriorityTiers()
	if len(tiersArg) > 0 {
		tiers = tiersArg[0]
	}
	switch schedulerPriorityProfile(a) {
	case "overnight":
		t.MinPriority, t.PriorityStep = tiers.Overnight.Min, tiers.Overnight.Step
	case "long_term":
		t.MinPriority, t.PriorityStep = tiers.LongTerm.Min, tiers.LongTerm.Step
	case "self":
		t.MinPriority, t.PriorityStep = tiers.Self.Min, tiers.Self.Step
	default:
		t.MinPriority, t.PriorityStep = tiers.Ordinary.Min, tiers.Ordinary.Step
	}
	return t
}

func (t *scheduleTarget) applyVerifiedAccountDetail(a managedAccount, p scorePolicy) {
	if t.ID != strconv.FormatInt(a.ID, 10) || schedulerIdentity(a) != t.Identity {
		t.DetailPending, t.DetailChecked = true, false
		return
	}
	if t.PriorityMissing && !a.PriorityMissing {
		t.Priority, t.PriorityMissing = a.Priority, false
	}
	// 已核验的空负载代表使用默认并发数。写入前看到的显式值属于人工变更。
	if t.DetailPending && !t.DetailChecked && t.BaseLoad == nil && t.Load == nil && a.LoadFactor != nil {
		t.Load = a.LoadFactor
	}
	if t.BaseLoad == nil {
		if p.UseConcurrencyBase {
			if a.CanReadLoad && a.Concurrency != nil && *a.Concurrency > 0 {
				t.BaseLoad = a.Concurrency
			}
		} else {
			t.BaseLoad = schedulerLoad(a)
		}
	}
	missingBaseline := t.BaseLoad == nil
	if p.UseConcurrencyBase && (a.Concurrency == nil || *a.Concurrency <= 0) {
		missingBaseline = true
	}
	t.DetailPending = t.PriorityMissing || a.PriorityMissing || missingBaseline
	t.DetailChecked = !t.DetailPending
}

// 只迁移旧版档位，保留原有写入快照和负载基准，供后续核对人工调整。
func (t *scheduleTarget) upgradePriority(a managedAccount, tiersArg ...priorityTiers) {
	if a.ID <= 0 || t.ID != strconv.FormatInt(a.ID, 10) {
		return
	}
	if t.PriorityStep != 0 {
		// 0.7.1 的自用起点可能落入新版普通区间。已有步长的目标必须严格匹配原身份。
		if t.MinPriority != 10000 || t.PriorityStep != 25 || t.FixedPriority != nil ||
			schedulerPriorityProfile(a) != "self" || t.Identity != schedulerIdentity(a) {
			return
		}
		tiers := defaultPriorityTiers()
		if len(tiersArg) > 0 {
			tiers = tiersArg[0]
		}
		if tiers.valid() {
			t.MinPriority, t.PriorityStep = tiers.Self.Min, tiers.Self.Step
		}
		return
	}
	// 0.7.0 没有保存步长，且把「自用」归入普通渠道。
	updated := schedulerTarget(a, tiersArg...)
	if t.Identity != updated.Identity &&
		!(schedulerPriorityProfile(a) == "self" && t.Identity == schedulerIdentityForProfile(a, "ordinary")) {
		return
	}
	t.Identity, t.GroupIDs = updated.Identity, updated.GroupIDs
	t.MinPriority, t.PriorityStep, t.FixedPriority = updated.MinPriority, updated.PriorityStep, nil
}

func targetPriority(t scheduleTarget, score int) int {
	band := 19 - min(19, max(0, score)/5)
	if t.PriorityStep > 0 {
		return t.MinPriority + band*t.PriorityStep
	}
	return max(t.MinPriority, scorePriority(score))
}

func (p scorePolicy) decide(target scheduleTarget, a managedAccount, rows []scoreSample, now time.Time) scheduleDecision {
	model := target.Model
	if p.Model != scoreAllModels {
		model = p.Model
	}
	d := scheduleDecision{ID: target.ID, Model: model, Before: a.Priority, Priority: a.Priority, Load: a.LoadFactor, NextLoad: a.LoadFactor}
	for _, row := range rows {
		if row.ProbeValidUntil != nil {
			d.ProbeValidUntil = row.ProbeValidUntil
			break
		}
	}
	d.Samples, d.Score = p.evaluate(rows)
	currentLoad := schedulerLoad(a)
	switch {
	case target.NeedsReview:
		d.Reason = "写入待核对，请关闭后重新预览"
	case a.ID <= 0 || schedulerIdentity(a) != target.Identity:
		d.Reason = "账户或分组已变化"
	case target.ScoreExcluded || a.ScoreExcluded:
		d.Reason = scoreExcluded
	case target.PriorityStep == 0 || target.FixedPriority != nil:
		d.Reason = "优先级规则已变化，请重新预览"
	case a.Status != "active" || !a.Schedulable:
		d.Reason = "已暂停或不可调度"
	case a.PriorityMissing:
		d.Reason = "无法核对优先级"
	case target.PriorityMissing:
		d.Reason = "无法核对优先级"
	case target.DetailPending:
		d.Reason = "账户详情待核验"
	case currentLoad == nil:
		d.Reason = "无法核对负载因子或默认并发数"
	case p.Model == scoreAllModels && target.Model == "":
		d.Reason = "未配置可用评分模型"
	case !p.AdjustLoad || loadValue(target.BaseLoad) <= 0:
		d.Reason = "缺少负载因子基准，请关闭后重新预览"
	case a.Priority != target.Priority || loadValue(a.LoadFactor) != loadValue(target.Load) ||
		(p.UseConcurrencyBase && loadValue(a.Concurrency) != *target.BaseLoad) ||
		(loadValue(target.Load) <= 0 && *currentLoad != *target.BaseLoad):
		d.Reason = "已手动调整，请重新预览"
	case len(rows) == 0:
		d.Reason = "最近一小时没有匹配账单"
	case d.Score == nil:
		d.Reason = "没有同时具备有效耗时和价格的账单"
	default:
		d.Priority = targetPriority(target, *d.Score)
		// 每次都按开启时的基准缩放，避免把上轮结果再次放大或缩小。
		next := int(min(10000, max(1, math.Round(float64(*target.BaseLoad)*float64(50+*d.Score)/100))))
		d.NextLoad = &next
		if d.Priority == d.Before && next == loadValue(d.Load) {
			d.Reason = "无需调整"
		}
	}
	d.CycleEligible = a.ID > 0 && schedulerIdentity(a) == target.Identity && !target.NeedsReview
	return d
}

func (p scorePolicy) samples(page recentScorePage, targets ...scheduleTarget) map[string][]scoreSample {
	if p.Model == scoreAllModels {
		return p.samplesForTargets(page, targets)
	}
	return p.samplesForModel(page, p.Model)
}

func (p scorePolicy) samplesForTarget(page recentScorePage, target scheduleTarget) []scoreSample {
	model := p.Model
	if model == scoreAllModels {
		model = target.Model
	}
	var rows []scoreSample
	for _, r := range page.Items {
		if r.AccountID == target.ID && model != "" && r.Model == model && scoreSampleInWindow(r, page.ReadAt) {
			rows = append(rows, r)
		}
	}
	return rows
}

func scoreSampleInWindow(row scoreSample, readAt time.Time) bool {
	if row.CreatedAt.After(readAt) {
		return false
	}
	if !row.CreatedAt.Before(readAt.Add(-time.Hour)) {
		return true
	}
	return row.ProbeValidUntil != nil && readAt.Before(*row.ProbeValidUntil)
}

func (p scorePolicy) samplesForTargets(page recentScorePage, targets []scheduleTarget) map[string][]scoreSample {
	groups := make(map[string][]scoreSample, len(targets))
	models := make(map[string]string, len(targets))
	for _, target := range targets {
		groups[target.ID] = nil
		models[target.ID] = target.Model
		if p.Model != scoreAllModels {
			models[target.ID] = p.Model
		}
	}
	for _, row := range page.Items {
		if model := models[row.AccountID]; model != "" && row.Model == model && scoreSampleInWindow(row, page.ReadAt) {
			groups[row.AccountID] = append(groups[row.AccountID], row)
		}
	}
	return groups
}

func latestScoreModels(page recentScorePage, p scorePolicy) map[string]string {
	latest := map[string]scoreSample{}
	for _, row := range page.Items {
		if row.AccountID == "" || row.Model == "" || !scoreSampleInWindow(row, page.ReadAt) {
			continue
		}
		ms := row.FirstTokenMS
		if p.Metric == "duration_ms" || row.DurationFallback {
			ms = row.DurationMS
		}
		if ms == nil || *ms <= 0 || row.UpstreamRatio == nil || *row.UpstreamRatio < 0 {
			continue
		}
		previous, ok := latest[row.AccountID]
		if !ok || row.CreatedAt.UnixMilli() > previous.CreatedAt.UnixMilli() ||
			(row.CreatedAt.UnixMilli() == previous.CreatedAt.UnixMilli() && (len(row.ID) > len(previous.ID) || (len(row.ID) == len(previous.ID) && strings.Compare(row.ID, previous.ID) > 0))) {
			latest[row.AccountID] = row
		}
	}
	models := make(map[string]string, len(latest))
	for accountID, row := range latest {
		models[accountID] = row.Model
	}
	return models
}

func assignScoreTargetModels(policy scorePolicy, page recentScorePage, targets []scheduleTarget, fallback map[string]string) {
	if policy.Model != scoreAllModels {
		return
	}
	latest := latestScoreModels(page, policy)
	for i := range targets {
		model := latest[targets[i].ID]
		if model == "" {
			model = fallback[targets[i].ID]
		}
		targets[i].Model = model
	}
}

func refreshScoreTargetModelsAfterRead(readErr error, policy scorePolicy, page recentScorePage, targets []scheduleTarget, fallback map[string]string) {
	if readErr == nil {
		assignScoreTargetModels(policy, page, targets, fallback)
	}
}

func (p scorePolicy) samplesForModel(page recentScorePage, model string) map[string][]scoreSample {
	groups := map[string][]scoreSample{}
	for _, r := range page.Items {
		if r.AccountID != "" && model != "" && r.Model == model && scoreSampleInWindow(r, page.ReadAt) {
			groups[r.AccountID] = append(groups[r.AccountID], r)
		}
	}
	return groups
}
