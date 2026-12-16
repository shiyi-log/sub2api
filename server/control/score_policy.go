package control

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

type scorePolicy struct {
	Model      string  `json:"model"`
	Metric     string  `json:"metric"`
	Target     float64 `json:"target"`
	Price      float64 `json:"price"`
	Speed      int     `json:"speed"`
	AdjustLoad bool    `json:"adjust_load"`
}

func (p scorePolicy) valid() bool {
	return p.Model != "" && len(p.Model) <= 256 && strings.TrimSpace(p.Model) == p.Model &&
		(p.Metric == "duration_ms" || p.Metric == "first_token_ms") &&
		p.Target >= 0.5 && p.Target <= 60 && p.Price >= 0.01 && p.Price <= 5 && p.Speed >= 10 && p.Speed <= 90
}

type scheduleTarget struct {
	NeedsReview bool       `json:"needs_review,omitempty"`
	ID          string     `json:"id"`
	Priority    int        `json:"priority"`
	Load        *int       `json:"load"`
	Identity    string     `json:"identity"`
	BaseLoad    *int       `json:"base_load"`
	LastChange  *time.Time `json:"last_change,omitempty"`
	LastScore   *int       `json:"last_score,omitempty"`
}

type scheduleDecision struct {
	ID       string `json:"id"`
	Samples  int    `json:"samples"`
	Score    *int   `json:"score,omitempty"`
	Before   int    `json:"before"`
	Priority int    `json:"priority"`
	Load     *int   `json:"load,omitempty"`
	NextLoad *int   `json:"next_load,omitempty"`
	Reason   string `json:"reason"`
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
		if p.Metric == "duration_ms" {
			ms = row.DurationMS
		}
		weight := math.Exp2(-float64(i) / 5)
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
	if paired < 5 {
		return paired, nil
	}
	value := int(math.Round((math.Round(speed/sw)*float64(p.Speed) + math.Round(price/pw)*float64(100-p.Speed)) / 100))
	return paired, &value
}

func schedulerIdentity(a managedAccount) string {
	ids := slices.Clone(a.GroupIDs)
	slices.Sort(ids)
	return adminSignature([]any{a.ID, a.Type, a.Platform, ids})
}

func schedulerTarget(a managedAccount) scheduleTarget {
	return scheduleTarget{ID: strconv.FormatInt(a.ID, 10), Identity: schedulerIdentity(a), Priority: a.Priority, Load: a.LoadFactor, BaseLoad: a.LoadFactor}
}

func (p scorePolicy) decide(target scheduleTarget, a managedAccount, rows []scoreSample, now time.Time) scheduleDecision {
	d := scheduleDecision{ID: target.ID, Before: a.Priority, Priority: a.Priority, Load: a.LoadFactor, NextLoad: a.LoadFactor}
	d.Samples, d.Score = p.evaluate(rows)
	switch {
	case target.NeedsReview:
		d.Reason = "写入待核对，请关闭后重新预览"
	case a.ID <= 0 || schedulerIdentity(a) != target.Identity:
		d.Reason = "账户或分组已变化"
	case a.Status != "active" || !a.Schedulable:
		d.Reason = "已暂停或不可调度"
	case a.Priority != target.Priority || p.AdjustLoad && loadValue(a.LoadFactor) != loadValue(target.Load):
		d.Reason = "已手动调整，请重新预览"
	case d.Score == nil:
		d.Reason = "有效样本不足 5 次"
	case target.LastChange != nil && now.Sub(*target.LastChange) < 5*time.Minute:
		d.Reason = "冷却中"
	case target.LastScore != nil && math.Abs(float64(*d.Score-*target.LastScore)) < 5:
		d.Reason = "分差小于 5"
	default:
		d.Priority = 101 - *d.Score
		// 只缩放显式设置的负载，始终相对开启时的值计算，保留沿用并发数的账户。
		if base := target.BaseLoad; p.AdjustLoad && a.CanReadLoad && base != nil && *base > 0 && *base <= 10000 {
			next := min(10000, max(1, int(math.Round(float64(*base)*float64(50+*d.Score)/100))))
			d.NextLoad = &next
		}
		if d.Priority == d.Before && loadValue(d.NextLoad) == loadValue(d.Load) {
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
