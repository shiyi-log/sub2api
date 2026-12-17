package control

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const scoreHalfLife = 1

type scorePolicy struct {
	Model      string  `json:"model"`
	Metric     string  `json:"metric"`
	Target     float64 `json:"target"`
	Price      float64 `json:"price"`
	Speed      int     `json:"speed"`
	AdjustLoad bool    `json:"adjust_load"`
}

func (p scorePolicy) valid() bool {
	return p.AdjustLoad && p.Model != "" && len(p.Model) <= 256 && strings.TrimSpace(p.Model) == p.Model &&
		(p.Metric == "duration_ms" || p.Metric == "first_token_ms") &&
		p.Target >= 0.5 && p.Target <= 60 && p.Price >= 0.01 && p.Price <= 5 && p.Speed >= 10 && p.Speed <= 90
}

type scheduleTarget struct {
	NeedsReview   bool       `json:"needs_review,omitempty"`
	ID            string     `json:"id"`
	GroupIDs      []string   `json:"group_ids,omitempty"`
	Priority      int        `json:"priority"`
	MinPriority   int        `json:"min_priority,omitempty"`
	PriorityStep  int        `json:"priority_step,omitempty"`
	FixedPriority *int       `json:"fixed_priority,omitempty"`
	Load          *int       `json:"load"`
	Identity      string     `json:"identity"`
	BaseLoad      *int       `json:"base_load"`
	LastChange    *time.Time `json:"last_change,omitempty"`
	LastScore     *int       `json:"last_score,omitempty"`
}

type scheduleDecision struct {
	ID              string     `json:"id"`
	Samples         int        `json:"samples"`
	Score           *int       `json:"score,omitempty"`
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

func schedulerTarget(a managedAccount) scheduleTarget {
	t := scheduleTarget{ID: strconv.FormatInt(a.ID, 10), GroupIDs: slices.Clone(a.GroupIDs), Identity: schedulerIdentity(a), Priority: a.Priority, MinPriority: 1000, PriorityStep: 500, Load: a.LoadFactor, BaseLoad: schedulerLoad(a)}
	switch schedulerPriorityProfile(a) {
	case "overnight":
		t.MinPriority, t.PriorityStep = 0, 25
	case "long_term":
		t.MinPriority, t.PriorityStep = 500, 25
	case "self":
		t.MinPriority, t.PriorityStep = 10000, 25
	}
	return t
}

// 0.7.0 没有保存步长，且把「自用」归入普通渠道。只迁移一次，保留原有写入快照和负载基准。
func (t *scheduleTarget) upgradePriority(a managedAccount) {
	if t.PriorityStep != 0 || a.ID <= 0 || t.ID != strconv.FormatInt(a.ID, 10) {
		return
	}
	updated := schedulerTarget(a)
	if t.Identity != updated.Identity &&
		!(schedulerPriorityProfile(a) == "self" && t.Identity == schedulerIdentityForProfile(a, "ordinary")) {
		return
	}
	t.Identity, t.GroupIDs = updated.Identity, updated.GroupIDs
	t.MinPriority, t.PriorityStep, t.FixedPriority = updated.MinPriority, updated.PriorityStep, nil
}

func targetPriority(t scheduleTarget, score int) int {
	priority := scorePriority(score)
	if t.PriorityStep == 25 {
		return t.MinPriority + priority/500*t.PriorityStep
	}
	return max(t.MinPriority, priority)
}

func (p scorePolicy) decide(target scheduleTarget, a managedAccount, rows []scoreSample, now time.Time) scheduleDecision {
	d := scheduleDecision{ID: target.ID, Before: a.Priority, Priority: a.Priority, Load: a.LoadFactor, NextLoad: a.LoadFactor}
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
	case target.PriorityStep == 0 || target.FixedPriority != nil:
		d.Reason = "优先级规则已变化，请重新预览"
	case a.Status != "active" || !a.Schedulable:
		d.Reason = "已暂停或不可调度"
	case a.PriorityMissing:
		d.Reason = "无法核对优先级"
	case currentLoad == nil:
		d.Reason = "无法核对负载因子或默认并发数"
	case !p.AdjustLoad || loadValue(target.BaseLoad) <= 0:
		d.Reason = "缺少负载因子基准，请关闭后重新预览"
	case a.Priority != target.Priority || loadValue(a.LoadFactor) != loadValue(target.Load) ||
		(loadValue(target.Load) <= 0 && *currentLoad != *target.BaseLoad):
		d.Reason = "已手动调整，请重新预览"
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
	return d
}

func (p scorePolicy) samples(page recentScorePage) map[string][]scoreSample {
	groups := map[string][]scoreSample{}
	for _, r := range page.Items {
		if r.AccountID != "" && r.Model == p.Model && !r.CreatedAt.After(page.ReadAt) && !r.CreatedAt.Before(page.ReadAt.Add(-time.Hour)) {
			groups[r.AccountID] = append(groups[r.AccountID], r)
		}
	}
	return groups
}
