package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const schedulerKind = "score_scheduler"
const schedulerID = "local-score-scheduler"
const scoreExcluded = "已排除自动调度"
const scoreApplied = "已应用"

type scheduleState struct {
	Next      int                `json:"next"`
	Enabled   bool               `json:"enabled"`
	SiteID    string             `json:"site_id,omitempty"`
	SiteStamp string             `json:"site_stamp,omitempty"`
	Policy    scorePolicy        `json:"policy"`
	Targets   []scheduleTarget   `json:"targets"`
	Decisions []scheduleDecision `json:"decisions"`
	Checked   *time.Time         `json:"checked,omitempty"`
	Status    string             `json:"status,omitempty"`
	Revision  string             `json:"revision"`
}

func (s *Server) scoreState(ctx context.Context) (Record, scheduleState, error) {
	var state scheduleState
	rec, err := s.store.Get(ctx, schedulerKind, schedulerID)
	if errors.Is(err, ErrNotFound) {
		return Record{}, state, nil
	}
	if err != nil {
		return rec, state, err
	}
	err = json.Unmarshal(rec.Data, &state)
	return rec, state, err
}

func (s *Server) schedulerStatus(w http.ResponseWriter, r *http.Request) {
	_, state, err := s.scoreState(r.Context())
	if err != nil {
		problem(w, err)
		return
	}
	// 只在回读时提示缺少补测配置，避免把路由信息持久化进调度规则。
	var hasRoutes *bool
	if state.Enabled && state.SiteID != "" {
		var configured bool
		err = s.store.db.QueryRowContext(r.Context(), `SELECT EXISTS (
			SELECT 1 FROM manager_records WHERE kind=$1 AND scope=$2 AND secret IS NOT NULL
		)`, probeRouteKind, state.SiteID).Scan(&configured)
		if err == nil {
			hasRoutes = &configured
		}
	}
	reply(w, 200, struct {
		scheduleState
		HasProbeRoutes *bool `json:"has_probe_routes,omitempty"`
	}{state, hasRoutes})
}

func (p scorePolicy) needsAccountDetail(a managedAccount) bool {
	return a.LoadFactor == nil || a.PriorityMissing || (p.UseConcurrencyBase && a.Concurrency == nil)
}

// 返回已经配置本机专用补测路由的账户。路由仍会在真正请求前再次核对绑定、计划和账单权限。
func (s *Server) scoreProbeAccounts(ctx context.Context, siteID, model string) (map[string]bool, error) {
	records, err := s.store.List(ctx, probeRouteKind, siteID)
	if err != nil {
		return nil, err
	}
	accounts := make(map[string]bool, len(records))
	now := time.Now().UTC()
	for _, record := range records {
		if record.Key == "" || len(record.Secret) == 0 {
			continue
		}
		var route probeRoute
		if json.Unmarshal(record.Data, &route) != nil || route.AccountID <= 0 {
			continue
		}
		gatewayRecord, keyErr := s.store.Get(ctx, gatewayKeyKind, record.Key)
		if keyErr != nil {
			if errors.Is(keyErr, ErrNotFound) {
				continue
			}
			return nil, keyErr
		}
		key, keyErr := keyRecord(gatewayRecord)
		if keyErr != nil || !route.matches(key) || !(unscoredProbe{accountID: route.AccountID, model: model}).eligible(key, now) {
			continue
		}
		accounts[strconv.FormatInt(route.AccountID, 10)] = true
	}
	return accounts, nil
}

func (s *Server) schedulerPreview(w http.ResponseWriter, r *http.Request) {
	var p scorePolicy
	if err := decode(r, &p); err != nil {
		problem(w, err)
		return
	}
	// 旧客户端可能省略或关闭负载选项。新预览必须明确展示两项，旧预览仍需重新确认。
	p.AdjustLoad = true
	p.IntervalSeconds = p.resolvedIntervalSeconds()
	p.PriorityTiers = p.resolvedPriorityTiers()
	if !p.valid() {
		problem(w, invalidAdminInput())
		return
	}
	ctx := r.Context()
	_, current, err := s.scoreState(ctx)
	if err != nil {
		problem(w, err)
		return
	}
	if current.Enabled {
		problem(w, issue(409, "scheduler_enabled", "请先关闭现有联动再修改规则"))
		return
	}
	panel, err := s.localPanel(ctx)
	if err != nil {
		problem(w, err)
		return
	}
	page, err := s.recentScores(ctx)
	if err != nil {
		problem(w, err)
		return
	}
	if page.Truncated {
		problem(w, issue(409, "incomplete_scores", "样本未读全，本轮不生成调度建议"))
		return
	}
	accounts, err := adminPage[nativeAccount](ctx, panel.client, panel.auth, subAccountsPath, nil, "page")
	if err != nil {
		problem(w, err)
		return
	}
	state := scheduleState{SiteID: panel.site.ID, SiteStamp: siteSignature(panel.site), Policy: p, Revision: current.Revision}
	excluded, err := s.scoreExclusions(ctx, panel.site.ID)
	if err != nil {
		problem(w, err)
		return
	}
	probeAccounts, err := s.scoreProbeAccounts(ctx, panel.site.ID, p.Model)
	if err != nil {
		problem(w, err)
		return
	}
	samples := p.samples(page)
	seen := map[int64]bool{}
	for _, account := range accounts {
		if account.ID <= 0 || seen[account.ID] {
			continue
		}
		seen[account.ID] = true
		id := strconv.FormatInt(account.ID, 10)
		rows := samples[id]
		if excluded[id] || len(rows) == 0 && !probeAccounts[id] {
			continue
		}
		a := account.public()
		// 部分受限管理接口的列表将显式负载返回为 null，先用详情核实再确定基准。
		if p.needsAccountDetail(a) && a.Status == "active" && a.Schedulable {
			detail, err := adminRead[nativeAccount](ctx, panel.client, panel.auth, subAccountsPath+"/"+id)
			if err != nil || detail.ID != account.ID {
				a.CanReadLoad = false
			} else {
				a = detail.public()
			}
		}
		target := p.newTarget(a)
		state.Targets = append(state.Targets, target)
		decision := p.decide(target, a, rows, page.ReadAt)
		decision.ProbeRoute = probeAccounts[id]
		state.Decisions = append(state.Decisions, decision)
	}
	// 预览只保留调度字段与账户编号，确认时再从服务端取回规则和候选范围。
	preview, err := s.storePreview(ctx, panel.site, adminPreviewRecord{adminPreviewData: adminPreviewData{Kind: schedulerKind, Before: jsonData(nil), After: jsonData(state)}})
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, preview)
}

func (s *Server) schedulerSwitch(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Enabled   *bool    `json:"enabled"`
		PreviewID string   `json:"preview_id"`
		IDs       []string `json:"account_ids"`
		Revision  string   `json:"revision"`
	}
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	if input.Enabled == nil {
		problem(w, invalidAdminInput())
		return
	}
	ctx := r.Context()
	var saved scheduleState
	err := s.store.WithLock(ctx, schedulerKind, func() error {
		rec, state, err := s.scoreState(ctx)
		if err != nil {
			return err
		}
		if state.Revision != input.Revision {
			return stalePreview()
		}
		if *input.Enabled {
			if state.Enabled || len(input.IDs) == 0 || len(input.IDs) > 50 {
				return invalidAdminInput()
			}
			row, preview, err := s.getPreview(ctx, input.PreviewID)
			if err != nil {
				return err
			}
			var plan scheduleState
			if preview.Kind != schedulerKind || json.Unmarshal(preview.After, &plan) != nil || !plan.Policy.valid() || plan.Revision != state.Revision || len(plan.Targets) != len(plan.Decisions) {
				return stalePreview()
			}
			panel, err := s.localPanel(ctx)
			if err != nil {
				return err
			}
			if siteSignature(panel.site) != plan.SiteStamp || panel.site.ID != plan.SiteID {
				return stalePreview()
			}
			excluded, err := s.scoreExclusions(ctx, panel.site.ID)
			if err != nil {
				return err
			}
			wanted := map[string]bool{}
			for _, id := range input.IDs {
				if excluded[id] {
					return stalePreview()
				}
				wanted[id] = true
			}
			state = scheduleState{Enabled: true, SiteID: plan.SiteID, SiteStamp: plan.SiteStamp, Policy: plan.Policy, Status: "等待下一轮检查"}
			for i, t := range plan.Targets {
				d := plan.Decisions[i]
				probeOnly := d.ID == t.ID && d.Score == nil && d.Samples == 0 && d.ProbeRoute && d.Reason == "最近一小时没有匹配账单"
				scored := d.ID == t.ID && d.Score != nil && (d.Reason == "" || d.Reason == "无需调整")
				if wanted[t.ID] && (probeOnly || scored) {
					if loadValue(t.BaseLoad) <= 0 || (scored && (t.PriorityStep == 0 || t.FixedPriority != nil || d.Priority != targetPriority(t, *d.Score) || loadValue(d.NextLoad) <= 0)) {
						return stalePreview()
					}
					state.Targets = append(state.Targets, t)
					state.Decisions = append(state.Decisions, d)
				}
			}
			if len(state.Targets) != len(input.IDs) {
				return invalidAdminInput()
			}
			if err := s.markPreview(ctx, row, preview, "submitted"); err != nil {
				return err
			}
		} else {
			state.Enabled = false
			state.Status = "已关闭，保留当前调度值"
		}
		state.Revision = randomID(12)
		rec.Data = jsonData(state)
		if rec.ID == "" {
			rec.ID, rec.Kind = schedulerID, schedulerKind
			_, err = s.store.Insert(ctx, rec)
		} else {
			_, err = s.store.Update(ctx, rec)
		}
		if err == nil {
			saved = state
		}
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "score.scheduler.switch", saved.SiteID, saved.Policy.Model, strconv.FormatBool(saved.Enabled))
	reply(w, 200, saved)
}

const scorePollInterval = 5 * time.Second

// 最多每五秒检查一次配置变更。临近下轮时按剩余时间唤醒，慢轮次结束后也不并发补跑。
func (s *Server) runScoreWorker(ctx context.Context) {
	timer := time.NewTimer(scorePollInterval)
	defer timer.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			next := s.runScoreScheduler(ctx)
			timer.Reset(scoreWakeDelay(time.Now(), next))
		}
	}
}

func scoreWakeDelay(now, next time.Time) time.Duration {
	if next.IsZero() {
		return scorePollInterval
	}
	if !next.After(now) {
		return time.Second
	}
	return min(scorePollInterval, next.Sub(now))
}

func (s *Server) runScoreScheduler(parent context.Context) time.Time {
	ctx, cancel := context.WithTimeout(parent, 50*time.Second)
	defer cancel()
	_, initial, err := s.scoreState(ctx)
	if err != nil || !initial.Enabled {
		return time.Time{}
	}
	// 以读取账单前的时刻为周期起点，远端读取耗时计入本轮。
	started := time.Now().UTC()
	interval := time.Duration(initial.Policy.resolvedIntervalSeconds()) * time.Second
	if initial.Checked != nil && started.Before(initial.Checked.Add(interval)) {
		return initial.Checked.Add(interval)
	}
	// 拉取用量期间不持锁。关闭开关或切换规则会使这一轮采样失效。
	page, readErr := s.recentScores(ctx)
	if readErr == nil && page.Truncated {
		readErr = issue(409, "incomplete_scores", "样本未读全，暂停本轮调度")
	}
	samples := initial.Policy.samples(page)
	if readErr == nil {
		if panel, panelErr := s.localPanel(ctx); panelErr == nil {
			if accounts, accountsErr := adminPage[nativeAccount](ctx, panel.client, panel.auth, subAccountsPath, nil, "page"); accountsErr == nil {
				if excluded, excludedErr := s.scoreExclusions(ctx, panel.site.ID); excludedErr == nil {
					probeAccounts, probeErr := s.scoreProbeAccounts(ctx, panel.site.ID, initial.Policy.Model)
					if probeErr != nil {
						probeAccounts = nil
					}
					// 只为新加入且列表信息不足的目标读取详情，已有目标继续使用原写入快照。
					detailCtx, done := context.WithTimeout(ctx, 3*time.Second)
					initial.Targets = expandSchedulerTargets(initial.Targets, accounts, excluded, initial.Policy, func(id string) (nativeAccount, error) {
						return adminRead[nativeAccount](detailCtx, panel.client, panel.auth, subAccountsPath+"/"+id)
					}, probeAccounts)
					done()
					_ = s.store.WithLock(ctx, schedulerKind, func() error {
						rec, state, err := s.scoreState(ctx)
						if err != nil || !state.Enabled || state.Revision != initial.Revision {
							return err
						}
						state.Targets = initial.Targets
						rec.Data = jsonData(state)
						if _, err = s.store.Update(ctx, rec); err != nil {
							return err
						}
						return s.triggerUnscoredProbes(ctx, panel, initial.Policy, initial.Targets, samples)
					})
				}
			}
		}
	}
	// 每次只锁一个账户，逐项保存结果。关停成功后，正在排队的旧任务不能再写入。
	for offset := range initial.Targets {
		i := (initial.Next + offset) % len(initial.Targets)
		stop := false
		err = s.store.WithLock(ctx, schedulerKind, func() error {
			rec, state, err := s.scoreState(ctx)
			if err != nil || !state.Enabled || state.Revision != initial.Revision {
				stop = true
				return err
			}
			if offset == 0 {
				if state.Checked != nil && started.Before(state.Checked.Add(interval)) {
					stop = true
					return nil
				}
				state.Checked = &started
				state.Decisions = nil
			} else if state.Checked == nil || !state.Checked.Equal(started) {
				stop = true
				return nil
			}
			state.Status = "检查中"
			switch {
			case readErr != nil:
				state.Status, stop = asIssue(readErr).Message, true
			case !state.Policy.valid() || i < 0 || i >= len(state.Targets):
				state.Status, stop = "调度策略无效，请关闭后重新预览", true
			default:
				panel, err := s.localPanel(ctx)
				if err != nil {
					state.Status, stop = asIssue(err).Message, true
				} else if state.SiteStamp != siteSignature(panel.site) || state.SiteID != panel.site.ID {
					state.Status, stop = "站点已变化，联动已关闭", true
					state.Enabled = false
					state.Revision = randomID(12)
				} else {
					if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 10*time.Second {
						state.Status, stop = "本轮时间不足，下轮从未检查账户继续", true
						break
					}
					target := &state.Targets[i]
					attempt, cancel := context.WithTimeout(ctx, 8*time.Second)
					result := s.applyScoreTarget(attempt, panel, state.Policy, target, samples[target.ID], time.Now().UTC())
					cancel()
					state.Decisions = append(state.Decisions, result)
					state.Next = (i + 1) % len(state.Targets)
					if offset+1 == len(state.Targets) {
						state.Status = schedulerSummary(state.Decisions)
					}
				}
			}
			rec.Data = jsonData(state)
			_, err = s.store.Update(ctx, rec)
			return err
		})
		if err != nil || stop {
			break
		}
	}
	if err != nil && parent.Err() == nil {
		slog.Warn("评分调度检查未完成", "code", asIssue(err).Code)
	}
	return started.Add(interval)
}

func expandSchedulerTargets(targets []scheduleTarget, accounts []nativeAccount, excluded map[string]bool, policy scorePolicy, detail func(string) (nativeAccount, error), probeAccounts ...map[string]bool) []scheduleTarget {
	tiers := policy.resolvedPriorityTiers()
	groups := map[string]bool{}
	seen := map[string]bool{}
	routed := map[string]bool{}
	if len(probeAccounts) > 0 && probeAccounts[0] != nil {
		routed = probeAccounts[0]
	}
	byID := make(map[string]nativeAccount, len(accounts))
	for _, account := range accounts {
		byID[strconv.FormatInt(account.ID, 10)] = account
	}
	for i := range targets {
		if account, ok := byID[targets[i].ID]; ok {
			targets[i].upgradePriority(account.public(), tiers)
		}
	}
	for _, target := range targets {
		seen[target.ID] = true
		for _, groupID := range target.GroupIDs {
			groups[groupID] = true
		}
	}
	for _, account := range accounts {
		id := strconv.FormatInt(account.ID, 10)
		if seen[id] || account.ID <= 0 || excluded[id] || account.Status != "active" || !account.Schedulable {
			continue
		}
		belongs := false
		for _, groupID := range account.GroupIDs {
			if groups[strconv.FormatInt(groupID, 10)] {
				belongs = true
				break
			}
		}
		if !belongs && !routed[id] {
			continue
		}
		a := account.public()
		if policy.needsAccountDetail(a) {
			full, err := detail(id)
			if err != nil || full.ID != account.ID || full.Status != "active" || !full.Schedulable {
				continue
			}
			current := full.public()
			if schedulerIdentity(current) != schedulerIdentity(a) {
				continue
			}
			a = current
		}
		target := policy.newTarget(a)
		if a.PriorityMissing || target.BaseLoad == nil {
			continue
		}
		targets = append(targets, target)
		seen[id] = true
	}
	slices.SortFunc(targets, func(a, b scheduleTarget) int { return strings.Compare(a.ID, b.ID) })
	return targets
}

// 对无匹配账单的目标持续检查专用补测路由，同时保留低分渠道的主动补测行为。
func (s *Server) triggerUnscoredProbes(ctx context.Context, panel localPanel, p scorePolicy, targets []scheduleTarget, samples map[string][]scoreSample) error {
	unscored := map[string]bool{}
	noBill := map[string]bool{}
	highScore := false
	for _, target := range targets {
		paired, score := p.evaluate(samples[target.ID])
		if paired > 0 && score != nil && *score > 50 {
			highScore = true
		}
		if score == nil {
			unscored[target.ID] = true
			if len(samples[target.ID]) == 0 {
				noBill[target.ID] = true
			}
		}
	}
	if highScore {
		unscored = noBill
	}
	if len(unscored) == 0 {
		return nil
	}
	routes, err := s.store.List(ctx, probeRouteKind, panel.site.ID)
	if err != nil {
		return err
	}
	type candidate struct{ keyID, accountID string }
	candidates := make([]candidate, 0, len(routes))
	seen := map[string]bool{}
	for _, row := range routes {
		var route probeRoute
		if json.Unmarshal(row.Data, &route) != nil {
			continue
		}
		accountID := strconv.FormatInt(route.AccountID, 10)
		if row.Key == "" || !unscored[accountID] || seen[row.Key] {
			continue
		}
		seen[row.Key] = true
		candidates = append(candidates, candidate{keyID: row.Key, accountID: accountID})
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, item := range candidates {
		if ctx.Err() != nil {
			break
		}
		item := item
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if _, err := s.probeUnscored(ctx, item.keyID, p.Model, mustInt64(item.accountID)); err != nil && ctx.Err() == nil {
				slog.Warn("未评分渠道主动补测失败", "account_id", item.accountID, "code", asIssue(err).Code)
			}
		}()
	}
	wg.Wait()
	return nil
}

func mustInt64(raw string) int64 {
	id, _ := strconv.ParseInt(raw, 10, 64)
	return id
}

func schedulerSummary(decisions []scheduleDecision) string {
	applied, excluded := 0, 0
	for _, d := range decisions {
		switch d.Reason {
		case scoreApplied:
			applied++
		case scoreExcluded:
			excluded++
		}
	}
	if excluded == len(decisions) {
		return "所选账户均已排除，本轮未调整"
	}
	return fmt.Sprintf("检查完成，共 %d 个账户，已调整 %d 个", len(decisions), applied)
}

func (s *Server) applyScoreTarget(ctx context.Context, panel localPanel, p scorePolicy, t *scheduleTarget, rows []scoreSample, now time.Time) scheduleDecision {
	d := scheduleDecision{ID: t.ID, Before: t.Priority, Priority: t.Priority, Load: t.Load, NextLoad: t.Load}
	if _, err := s.store.GetByKey(ctx, exclusionKind, panel.site.ID, t.ID); !errors.Is(err, ErrNotFound) {
		d.Reason = scoreExcluded
		if err != nil {
			d.Reason = "无法核对排除规则，跳过调度"
		}
		return d
	}
	if t.NeedsReview {
		d.Reason = "写入待核对，请关闭后重新预览"
		return d
	}
	if len(rows) == 0 {
		d.Reason = "最近一小时没有匹配账单"
		return d
	}
	err := s.store.WithLock(ctx, "remote-bindings", func() error {
		if _, err := numericID(t.ID); err != nil {
			return err
		}
		// 与人工调度共用锁、写入接口和回读检查，绝不变更可调度开关。
		path := subAccountsPath + "/" + t.ID
		native, err := adminRead[nativeAccount](ctx, panel.client, panel.auth, path)
		if err != nil {
			return err
		}
		current := native.public()
		// 列表读取失败或未包含目标时，仍可用写入前的账户详情核对旧规则。
		t.upgradePriority(current, p.resolvedPriorityTiers())
		validRows := rows
		if len(rows) > 0 {
			validRows = make([]scoreSample, 0, len(rows))
			for _, row := range rows {
				if row.ProbeValidUntil != nil && !s.retainedScoreValid(ctx, panel, row, now) {
					continue
				}
				validRows = append(validRows, row)
			}
		}
		d = p.decide(*t, current, validRows, now)
		if d.Reason != "" {
			return nil
		}
		// 即使其中一项因取整或限幅保持不变，也要同一次写入并回读两项。
		input := adminInput{Kind: "scheduler", ResourceID: t.ID, Priority: &d.Priority, LoadFactor: d.NextLoad}
		stage, err := stageAdmin(ctx, panel.site, panel.client, panel.auth, input)
		if err != nil {
			return err
		}
		if stage.stamp != adminSignature(current) {
			return stalePreview()
		}
		status := "needs_review"
		defer func() {
			beforeLoad := strconv.Itoa(loadValue(d.Load))
			if loadValue(d.Load) <= 0 {
				beforeLoad = fmt.Sprintf("默认（%d）", loadValue(t.BaseLoad))
			}
			s.audit(ctx, "score.scheduler.apply", panel.site.ID, fmt.Sprintf("#%s · %d 分 · 优先级 %d → %d · 负载因子 %s → %d", t.ID, *d.Score, d.Before, d.Priority, beforeLoad, loadValue(d.NextLoad)), status)
		}()
		if err := stage.apply(); err != nil {
			t.NeedsReview = remoteWriteIsUncertain(err)
			return err
		}
		if _, err := stage.check(); err != nil {
			t.NeedsReview = true
			return err
		}
		status = "succeeded"
		t.Priority, t.Load, t.LastChange, t.LastScore = d.Priority, d.NextLoad, &now, d.Score
		d.Reason = scoreApplied
		return nil
	})
	if t.NeedsReview {
		d.Reason = "写入待核对，请关闭后重新预览"
	} else if err != nil {
		d.Reason = asIssue(err).Message
	}
	return d
}
