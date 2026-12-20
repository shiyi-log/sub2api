package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptrace"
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
	AllAccounts bool               `json:"all_accounts,omitempty"`
	DetailNext  string             `json:"detail_next,omitempty"`
	Next        int                `json:"next"`
	Enabled     bool               `json:"enabled"`
	SiteID      string             `json:"site_id,omitempty"`
	SiteStamp   string             `json:"site_stamp,omitempty"`
	Policy      scorePolicy        `json:"policy"`
	Targets     []scheduleTarget   `json:"targets"`
	Decisions   []scheduleDecision `json:"decisions"`
	Checked     *time.Time         `json:"checked,omitempty"`
	Status      string             `json:"status,omitempty"`
	Revision    string             `json:"revision"`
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
	probeModels := map[string]string{}
	if p.Model == scoreAllModels {
		var modelErr error
		modelCtx, modelCancel := context.WithTimeout(ctx, 5*time.Second)
		probeModels, modelErr = s.scoreProbeModels(modelCtx, panel.site.ID)
		modelCancel()
		if modelErr != nil {
			slog.Warn("无法读取评分补测模型", "code", asIssue(modelErr).Code)
			probeModels = map[string]string{}
		}
	}
	directoryCtx, directoryCancel := context.WithTimeout(ctx, 10*time.Second)
	accounts, err := adminPage[nativeAccount](directoryCtx, panel.client, panel.auth, subAccountsPath, nil, "page")
	directoryCancel()
	if err != nil {
		problem(w, err)
		return
	}
	excluded, err := s.scoreExclusions(ctx, panel.site.ID)
	if err != nil {
		problem(w, err)
		return
	}
	state := scheduleState{AllAccounts: true, SiteID: panel.site.ID, SiteStamp: siteSignature(panel.site), Policy: p, Revision: current.Revision}
	details, cancelDetails := context.WithTimeout(ctx, scoreDetailBudget)
	defer cancelDetails()
	managedByID := make(map[string]managedAccount, len(accounts))
	seen := map[int64]bool{}
	for _, account := range accounts {
		if account.ID <= 0 || seen[account.ID] {
			continue
		}
		seen[account.ID] = true
		id := strconv.FormatInt(account.ID, 10)
		a := account.public()
		a.ScoreExcluded = excluded[id]
		detailPending, detailChecked := false, false
		// 部分受限管理接口的列表将显式负载返回为 null，先用详情核实再确定基准。
		if p.needsAccountDetail(a) && a.Status == "active" && a.Schedulable {
			detail, err := readScoreDetail(details, panel, id)
			if err != nil || detail.ID != account.ID {
				a.CanReadLoad = false
				detailPending = true
			} else {
				a = detail.public()
				detailChecked = true
			}
		}
		a.ScoreExcluded = excluded[id]
		target := p.newTarget(a)
		target.DetailPending = detailPending || target.PriorityMissing || target.BaseLoad == nil
		if p.UseConcurrencyBase && (a.Concurrency == nil || *a.Concurrency <= 0) {
			target.DetailPending = true
		}
		target.DetailChecked = detailChecked && !target.DetailPending
		state.Targets = append(state.Targets, target)
		managedByID[id] = a
	}
	assignScoreTargetModels(p, page, state.Targets, probeModels)
	sampleGroups := p.samplesForTargets(page, state.Targets)
	for _, target := range state.Targets {
		state.Decisions = append(state.Decisions, p.decide(target, managedByID[target.ID], sampleGroups[target.ID], page.ReadAt))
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
	closingIntent := !*input.Enabled
	if closingIntent {
		releaseClosing := s.beginScoreProbeClosing()
		defer releaseClosing()
	}
	var saved scheduleState
	err := s.store.WithLock(ctx, schedulerKind, func() error {
		if !s.lockScoreProbeDispatch(ctx) {
			return ctx.Err()
		}
		defer s.scoreProbeDispatchMu.Unlock()
		rec, state, err := s.scoreState(ctx)
		if err != nil {
			return err
		}
		if state.Revision != input.Revision {
			return stalePreview()
		}
		if *input.Enabled {
			if state.Enabled || len(input.IDs) == 0 {
				return invalidAdminInput()
			}
			row, preview, err := s.getPreview(ctx, input.PreviewID)
			if err != nil {
				return err
			}
			var plan scheduleState
			if preview.Kind != schedulerKind || json.Unmarshal(preview.After, &plan) != nil || !plan.AllAccounts || !plan.Policy.valid() || plan.Revision != state.Revision || len(plan.Targets) != len(plan.Decisions) {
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
				wanted[id] = true
			}
			// 全量轮转要求确认时包含本周期内所有身份可核验的目标。
			state = scheduleState{AllAccounts: true, Enabled: true, SiteID: plan.SiteID, SiteStamp: plan.SiteStamp, Policy: plan.Policy, Status: "等待下一轮检查"}
			cycleTargets := 0
			for i, t := range plan.Targets {
				d := plan.Decisions[i]
				if t.ScoreExcluded != excluded[t.ID] {
					return stalePreview()
				}
				cycleEligible := d.ID == t.ID && d.CycleEligible
				scored := d.ID == t.ID && d.Score != nil && (d.Reason == "" || d.Reason == "无需调整")
				if cycleEligible {
					cycleTargets++
					if !wanted[t.ID] {
						return invalidAdminInput()
					}
					if scored && (loadValue(t.BaseLoad) <= 0 || t.PriorityStep == 0 || t.FixedPriority != nil || d.Priority != targetPriority(t, *d.Score) || loadValue(d.NextLoad) <= 0) {
						return stalePreview()
					}
					state.Targets = append(state.Targets, t)
					state.Decisions = append(state.Decisions, d)
				}
			}
			if len(state.Targets) != len(input.IDs) || cycleTargets != len(wanted) {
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

func (s *Server) beginScoreProbeClosing() func() {
	s.scoreProbeDispatchClosing.Add(1)
	var once sync.Once
	return func() { once.Do(func() { s.scoreProbeDispatchClosing.Add(-1) }) }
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

func (s *Server) closeChangedScoreSite(ctx context.Context, initial scheduleState) error {
	releaseClosing := s.beginScoreProbeClosing()
	defer releaseClosing()
	closeCtx, closeCancel := context.WithTimeout(ctx, 5*time.Second)
	defer closeCancel()
	err := s.store.WithLock(closeCtx, schedulerKind, func() error {
		if !s.lockScoreProbeDispatch(closeCtx) {
			return closeCtx.Err()
		}
		defer s.scoreProbeDispatchMu.Unlock()
		rec, state, err := s.scoreState(closeCtx)
		if err != nil {
			return err
		}
		if !state.Enabled || state.Revision != initial.Revision {
			return nil
		}
		state.Enabled = false
		state.Revision = randomID(12)
		state.Status = "站点已变化，联动已关闭"
		rec.Data = jsonData(state)
		if _, err = s.store.Update(closeCtx, rec); err != nil {
			return err
		}
		return nil
	})
	return err
}

func (s *Server) lockScoreProbeDispatch(ctx context.Context) bool {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return false
		}
		if s.scoreProbeDispatchMu.TryLock() {
			if ctx.Err() != nil {
				s.scoreProbeDispatchMu.Unlock()
				return false
			}
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// 关闭联动时等待已经开始发送的补测请求写出请求体，避免关闭成功后仍启动新请求。
func (s *Server) beginScoreProbeDispatch(ctx context.Context, siteID, revision string, accountIDs ...int64) (context.Context, func(), bool, error) {
	if !s.lockScoreProbeDispatch(ctx) {
		return ctx, nil, false, ctx.Err()
	}
	if s.scoreProbeDispatchClosing.Load() > 0 {
		s.scoreProbeDispatchMu.Unlock()
		return ctx, nil, false, nil
	}
	checkCtx, checkCancel := context.WithTimeout(ctx, 3*time.Second)
	defer checkCancel()
	_, state, err := s.scoreState(checkCtx)
	if err != nil {
		s.scoreProbeDispatchMu.Unlock()
		return ctx, nil, false, err
	}
	if !state.Enabled || state.SiteID != siteID || state.Revision != revision {
		s.scoreProbeDispatchMu.Unlock()
		return ctx, nil, false, nil
	}
	if state.SiteStamp == "" {
		s.scoreProbeDispatchMu.Unlock()
		return ctx, nil, false, nil
	}
	panel, err := s.localPanel(checkCtx)
	if err != nil {
		s.scoreProbeDispatchMu.Unlock()
		return ctx, nil, false, err
	}
	if panel.site.ID != siteID || siteSignature(panel.site) != state.SiteStamp {
		s.scoreProbeDispatchMu.Unlock()
		return ctx, nil, false, nil
	}
	if len(accountIDs) > 0 && accountIDs[0] > 0 {
		_, err := s.store.GetByKey(checkCtx, exclusionKind, siteID, strconv.FormatInt(accountIDs[0], 10))
		if err == nil {
			s.scoreProbeDispatchMu.Unlock()
			return ctx, nil, false, nil
		}
		if !errors.Is(err, ErrNotFound) {
			s.scoreProbeDispatchMu.Unlock()
			return ctx, nil, false, err
		}
	}
	var once sync.Once
	release := func() {
		once.Do(s.scoreProbeDispatchMu.Unlock)
	}
	trace := &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { release() }}
	return httptrace.WithClientTrace(ctx, trace), release, true, nil
}

func (s *Server) pauseScoreCycle(ctx context.Context, revision string, started time.Time, interval time.Duration, reason string) error {
	return s.store.WithLock(ctx, schedulerKind, func() error {
		rec, state, err := s.scoreState(ctx)
		if err != nil || !state.Enabled || state.Revision != revision {
			return err
		}
		if state.Checked != nil && started.Before(state.Checked.Add(interval)) {
			return nil
		}
		state.Checked = &started
		state.Status = reason
		state.Decisions = nil
		rec.Data = jsonData(state)
		_, err = s.store.Update(ctx, rec)
		return err
	})
}

func (s *Server) runScoreScheduler(parent context.Context) time.Time {
	readCtx, readCancel := context.WithTimeout(parent, 10*time.Second)
	_, initial, err := s.scoreState(readCtx)
	readCancel()
	if err != nil || !initial.Enabled {
		return time.Time{}
	}
	ctx, cancel := context.WithTimeout(parent, scoreCycleBudget)
	deadline, _ := ctx.Deadline()
	defer cancel()
	// 以读取账单前的时刻为周期起点，远端读取耗时计入本轮。
	started := time.Now().UTC()
	interval := time.Duration(initial.Policy.resolvedIntervalSeconds()) * time.Second
	if initial.Checked != nil && started.Before(initial.Checked.Add(interval)) {
		return initial.Checked.Add(interval)
	}
	// 拉取用量期间不持锁。关闭开关或切换规则会使这一轮采样失效。
	sampleCtx, sampleCancel := context.WithTimeout(ctx, 50*time.Second)
	page, readErr := s.recentScores(sampleCtx)
	sampleCancel()
	if readErr == nil && page.Truncated {
		readErr = issue(409, "incomplete_scores", "样本未读全，暂停本轮调度")
	}
	selectedModels := make(map[string]string, len(initial.Targets))
	probeModelsCurrent := map[string]string{}
	for _, target := range initial.Targets {
		selectedModels[target.ID] = target.Model
	}
	if initial.Policy.Model == scoreAllModels {
		refreshScoreTargetModelsAfterRead(readErr, initial.Policy, page, initial.Targets, selectedModels)
		clear(selectedModels)
		for _, target := range initial.Targets {
			selectedModels[target.ID] = target.Model
		}
	}
	samples := initial.Policy.samplesForTargets(page, initial.Targets)
	var directoryErr error
	directoryFailure := ""
	directoryCanUseSavedTargets := true
	if readErr == nil {
		panelCtx, panelCancel := context.WithTimeout(ctx, 5*time.Second)
		panel, panelErr := s.localPanel(panelCtx)
		panelCancel()
		if panelErr != nil {
			directoryErr, directoryFailure = panelErr, "读取账户目录所需的站点配置失败，本轮未完成"
		} else if initial.SiteID != panel.site.ID || initial.SiteStamp != siteSignature(panel.site) {
			closeErr := s.closeChangedScoreSite(ctx, initial)
			if closeErr != nil && parent.Err() == nil {
				slog.Warn("评分调度无法关闭已变化站点", "code", asIssue(closeErr).Code)
			}
			return started.Add(interval)
		} else {
			var modelErr error
			if initial.Policy.Model == scoreAllModels {
				modelCtx, modelCancel := context.WithTimeout(ctx, 5*time.Second)
				probeModelsCurrent, modelErr = s.scoreProbeModels(modelCtx, panel.site.ID)
				modelCancel()
				if modelErr != nil {
					slog.Warn("无法读取评分补测模型", "code", asIssue(modelErr).Code)
				}
				modelFallback := probeModelsCurrent
				if modelErr != nil {
					modelFallback = selectedModels
				}
				assignScoreTargetModels(initial.Policy, page, initial.Targets, modelFallback)
				for _, target := range initial.Targets {
					selectedModels[target.ID] = target.Model
				}
				samples = initial.Policy.samplesForTargets(page, initial.Targets)
			}
			directoryCtx, directoryCancel := context.WithTimeout(ctx, 10*time.Second)
			accounts, accountsErr := adminPage[nativeAccount](directoryCtx, panel.client, panel.auth, subAccountsPath, nil, "page")
			directoryCancel()
			if accountsErr != nil {
				directoryErr, directoryFailure = accountsErr, "读取完整账户目录失败，本轮未完成"
			} else if len(accounts) == 0 {
				// 已开启的规则至少有一个已确认目标。空目录不应触发新补测或被报告为完整周期。
				directoryFailure = "账户目录为空，本轮未完成"
				directoryErr = issue(409, "empty_directory", directoryFailure)
			} else {
				details, cancelDetails := context.WithTimeout(ctx, scoreDetailBudget)
				initial.refreshTargets(details, accounts, func(id string) (nativeAccount, error) {
					return readScoreDetail(details, panel, id)
				})
				cancelDetails()
				if initial.DetailNext != "" {
					directoryFailure = "账户详情核验超时，本轮未完成"
				}
				if initial.Policy.Model == scoreAllModels {
					modelFallback := probeModelsCurrent
					if modelErr != nil {
						modelFallback = selectedModels
					}
					assignScoreTargetModels(initial.Policy, page, initial.Targets, modelFallback)
					clear(selectedModels)
					for _, target := range initial.Targets {
						selectedModels[target.ID] = target.Model
					}
				}
				samples = initial.Policy.samplesForTargets(page, initial.Targets)
				targetsSaved := false
				updateErr := s.store.WithLock(ctx, schedulerKind, func() error {
					rec, state, err := s.scoreState(ctx)
					if err != nil || !state.Enabled || state.Revision != initial.Revision {
						return err
					}
					state.Targets, state.DetailNext = initial.Targets, initial.DetailNext
					rec.Data = jsonData(state)
					if _, err = s.store.Update(ctx, rec); err != nil {
						return err
					}
					targetsSaved = true
					return nil
				})
				if updateErr != nil {
					directoryErr, directoryFailure = updateErr, "保存完整账户目录失败，本轮未完成"
					directoryCanUseSavedTargets = false
				} else if !targetsSaved {
					return started.Add(interval)
				} else {
					// 为逐账户检查及进度落库预留时间，补测超时不阻塞后续轮转。
					probeCtx, cancelProbes := context.WithDeadline(ctx, deadline.Add(-30*time.Second))
					probeErr := s.triggerUnscoredProbes(probeCtx, panel, initial.Policy, initial.Targets, samples, initial.Revision)
					cancelProbes()
					if probeErr != nil {
						slog.Warn("未评分渠道主动补测失败", "code", asIssue(probeErr).Code)
					}
				}
			}
		}
	}
	if directoryErr != nil {
		slog.Warn("评分调度账户目录不可用", "code", asIssue(directoryErr).Code)
	}
	if !directoryCanUseSavedTargets || len(initial.Targets) == 0 {
		if directoryFailure == "" {
			directoryFailure = "无可用调度目标，本轮未完成"
			if readErr != nil {
				directoryFailure = asIssue(readErr).Message
			}
		}
		if err := s.pauseScoreCycle(ctx, initial.Revision, started, interval, directoryFailure); err != nil && parent.Err() == nil {
			slog.Warn("评分调度无法记录账户目录失败状态", "code", asIssue(err).Code)
		}
		return started.Add(interval)
	}
	// 每次只锁一个账户，逐项保存结果。关停成功后，正在排队的旧任务不能再写入。
	for offset := range initial.Targets {
		i := (initial.Next + offset) % len(initial.Targets)
		stop := false
		siteChanged := false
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
			if directoryFailure != "" {
				state.Status = directoryFailure
			}
			switch {
			case readErr != nil:
				state.Status, stop = asIssue(readErr).Message, true
			case time.Until(deadline) <= scoreWriteReserve:
				state.Status, stop = "本轮时间不足，未完成，下轮从未检查账户继续", true
			case !state.Policy.valid() || i < 0 || i >= len(state.Targets):
				state.Status, stop = "调度策略无效，请关闭后重新预览", true
			default:
				panelCtx, panelCancel := context.WithTimeout(ctx, 5*time.Second)
				panel, err := s.localPanel(panelCtx)
				panelCancel()
				if err != nil {
					state.Status, stop = asIssue(err).Message, true
				} else if state.SiteStamp != siteSignature(panel.site) || state.SiteID != panel.site.ID {
					state.Status, stop = "站点已变化，联动已关闭", true
					siteChanged = true
				} else {
					target := &state.Targets[i]
					if state.Policy.Model == scoreAllModels {
						target.Model = selectedModels[target.ID]
					}
					attempt, cancel := context.WithTimeout(ctx, 8*time.Second)
					result := s.applyScoreTarget(attempt, panel, state.Policy, target, samples[target.ID], time.Now().UTC())
					cancel()
					state.Decisions = append(state.Decisions, result)
					state.Next = (i + 1) % len(state.Targets)
					if offset+1 == len(state.Targets) {
						switch {
						case directoryErr != nil:
							state.Status = directoryFailure + "，仅检查了已保存目标"
						case directoryFailure != "":
							state.Status = directoryFailure
						default:
							state.Status = schedulerSummary(state.Decisions)
						}
					}
				}
			}
			rec.Data = jsonData(state)
			_, err = s.store.Update(ctx, rec)
			return err
		})
		if siteChanged {
			if closeErr := s.closeChangedScoreSite(ctx, initial); closeErr != nil && parent.Err() == nil {
				slog.Warn("评分调度无法关闭已变化站点", "code", asIssue(closeErr).Code)
			}
			break
		}
		if err != nil || stop {
			break
		}
	}
	if err != nil && parent.Err() == nil {
		slog.Warn("评分调度检查未完成", "code", asIssue(err).Code)
	}
	return started.Add(interval)
}

const (
	scoreCycleBudget  = 2 * time.Minute
	scoreDetailBudget = 10 * time.Second
	// 站点读取最多 5 秒，单账户远端操作最多 8 秒，留出 2 秒保存状态。
	scoreWriteReserve = 15 * time.Second
)

func readScoreDetail(ctx context.Context, panel localPanel, id string) (nativeAccount, error) {
	if err := ctx.Err(); err != nil {
		return nativeAccount{}, err
	}
	attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return adminRead[nativeAccount](attempt, panel.client, panel.auth, subAccountsPath+"/"+id)
}

func (state *scheduleState) refreshTargets(ctx context.Context, accounts []nativeAccount, detail func(string) (nativeAccount, error)) {
	// 旧规则只允许操作已确认的目标，用户重新预览并开启后才允许自动扩展目录。
	if !state.AllAccounts {
		return
	}
	// 详情与写入分别轮转。慢接口不能让下一轮仍从同一个超时账户开始。
	if start := slices.IndexFunc(state.Targets, func(t scheduleTarget) bool { return t.ID == state.DetailNext }); start > 0 {
		state.Targets = slices.Concat(state.Targets[start:], state.Targets[:start])
	}
	state.DetailNext = ""
	state.Targets = expandSchedulerTargets(state.Targets, accounts, state.Policy, func(id string) (nativeAccount, error) {
		if err := ctx.Err(); err != nil {
			if state.DetailNext == "" {
				state.DetailNext = id
			}
			return nativeAccount{}, err
		}
		return detail(id)
	})
}

func expandSchedulerTargets(targets []scheduleTarget, accounts []nativeAccount, policy scorePolicy, detail func(string) (nativeAccount, error)) []scheduleTarget {
	tiers := policy.resolvedPriorityTiers()
	seen := map[string]bool{}
	byID := make(map[string]nativeAccount, len(accounts))
	for _, account := range accounts {
		byID[strconv.FormatInt(account.ID, 10)] = account
	}
	for i := range targets {
		account, ok := byID[targets[i].ID]
		if !ok {
			continue
		}
		listed := account.public()
		targets[i].upgradePriority(listed, tiers)
		if targets[i].NeedsReview || schedulerIdentity(listed) != targets[i].Identity ||
			(!targets[i].DetailPending && (targets[i].DetailChecked || !policy.needsAccountDetail(listed))) ||
			listed.Status != "active" || !listed.Schedulable || detail == nil {
			continue
		}
		full, err := detail(targets[i].ID)
		if err != nil {
			targets[i].DetailPending = true
			continue
		}
		if full.ID != account.ID {
			targets[i].DetailPending = true
			continue
		}
		targets[i].applyVerifiedAccountDetail(full.public(), policy)
	}
	for _, target := range targets {
		seen[target.ID] = true
	}
	for _, account := range accounts {
		id := strconv.FormatInt(account.ID, 10)
		if seen[id] || account.ID <= 0 {
			continue
		}
		// 调度联动按账户维度生效，目录中的全部账户都进入评分与轮转检查。
		a := account.public()
		detailPending, detailChecked := false, false
		if policy.needsAccountDetail(a) && a.Status == "active" && a.Schedulable {
			if detail == nil {
				a.CanReadLoad = false
				detailPending = true
			} else {
				full, err := detail(id)
				if err != nil || full.ID != account.ID {
					a.CanReadLoad = false
					detailPending = true
				} else {
					a = full.public()
					detailChecked = true
				}
			}
		}
		target := policy.newTarget(a)
		target.DetailPending = detailPending || target.PriorityMissing || target.BaseLoad == nil
		if policy.UseConcurrencyBase && (a.Concurrency == nil || *a.Concurrency <= 0) {
			target.DetailPending = true
		}
		target.DetailChecked = detailChecked && !target.DetailPending
		targets = append(targets, target)
		seen[id] = true
	}
	slices.SortFunc(targets, func(a, b scheduleTarget) int { return strings.Compare(a.ID, b.ID) })
	return targets
}

func schedulerProbeModel(policy scorePolicy, keyID, targetModel string, catalog probeCatalog) string {
	if policy.Model != scoreAllModels {
		return policy.Model
	}
	model := catalog.Resolved[keyID]
	if model != targetModel {
		return ""
	}
	return model
}

func (s *Server) scoreProbeModels(ctx context.Context, siteID string) (map[string]string, error) {
	keys, err := s.keysFor(ctx, "")
	if err != nil {
		return nil, err
	}
	bindingRows, err := s.store.List(ctx, bindingKind, siteID)
	if err != nil {
		return nil, err
	}
	routes, err := s.store.List(ctx, probeRouteKind, siteID)
	if err != nil {
		return nil, err
	}
	bindings := make([]bindingDTO, 0, len(bindingRows))
	for _, row := range bindingRows {
		binding, decodeErr := decodeBinding(row)
		if decodeErr == nil {
			bindings = append(bindings, binding)
		}
	}
	return schedulerProbeModels(bindings, keys, routes, buildProbeCatalog(keys, time.Now())), nil
}

func schedulerProbeModels(bindings []bindingDTO, keys []GatewayKey, routes []Record, catalog probeCatalog) map[string]string {
	models := map[string]string{}
	keyByID := make(map[string]GatewayKey, len(keys))
	for _, key := range keys {
		keyByID[key.ID] = key
	}
	boundAccountByKey := make(map[string]string, len(bindings))
	for _, binding := range bindings {
		if binding.Status != "bound" || binding.KeyID == "" || binding.AccountID == "" {
			continue
		}
		boundAccountByKey[binding.KeyID] = binding.AccountID
		key, ok := keyByID[binding.KeyID]
		if !ok || len(catalog.Choices[key.ID]) == 0 || models[binding.AccountID] != "" {
			continue
		}
		models[binding.AccountID] = catalog.Choices[key.ID][0]
	}
	for _, row := range routes {
		var route probeRoute
		if row.Key == "" || json.Unmarshal(row.Data, &route) != nil || route.AccountID <= 0 {
			continue
		}
		accountID := strconv.FormatInt(route.AccountID, 10)
		if model := catalog.Resolved[row.Key]; model != "" && boundAccountByKey[row.Key] == accountID {
			models[accountID] = model
		}
	}
	return models
}

// 对无匹配账单的目标持续检查专用补测路由，同时保留低分渠道的主动补测行为。
func (s *Server) triggerUnscoredProbes(ctx context.Context, panel localPanel, p scorePolicy, targets []scheduleTarget, samples map[string][]scoreSample, revision string) error {
	exclusionCtx, exclusionCancel := context.WithTimeout(ctx, 5*time.Second)
	excluded, err := s.scoreExclusions(exclusionCtx, panel.site.ID)
	exclusionCancel()
	if err != nil {
		return err
	}
	unscored := map[string]bool{}
	targetModels := map[string]string{}
	noBill := map[string]bool{}
	highScore := false
	for _, target := range targets {
		if excluded[target.ID] {
			continue
		}
		targetModels[target.ID] = target.Model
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
	stateCtx, stateCancel := context.WithTimeout(ctx, 5*time.Second)
	_, state, err := s.scoreState(stateCtx)
	stateCancel()
	if err != nil {
		return err
	}
	if !state.Enabled || state.Revision != revision || state.SiteID != panel.site.ID {
		return nil
	}
	routeCtx, routeCancel := context.WithTimeout(ctx, 5*time.Second)
	routes, err := s.store.List(routeCtx, probeRouteKind, panel.site.ID)
	routeCancel()
	if err != nil {
		return err
	}
	var catalog probeCatalog
	if p.Model == scoreAllModels {
		catalogCtx, catalogCancel := context.WithTimeout(ctx, 5*time.Second)
		catalog, err = s.probeCatalog(catalogCtx)
		catalogCancel()
		if err != nil {
			return err
		}
	}
	type candidate struct{ keyID, accountID, model string }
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
		model := schedulerProbeModel(p, row.Key, targetModels[accountID], catalog)
		if p.Model == scoreAllModels {
			// 全账户模型模式只用于汇总评分，补测必须使用经目录核验的具体型号。
			if model == "" {
				continue
			}
		}
		seen[row.Key] = true
		candidates = append(candidates, candidate{keyID: row.Key, accountID: accountID, model: model})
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
			if _, err := s.probeUnscoredForScheduler(ctx, item.keyID, item.model, mustInt64(item.accountID), panel.site.ID, revision); err != nil && ctx.Err() == nil {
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
	model := t.Model
	if p.Model != scoreAllModels {
		model = p.Model
	}
	d := scheduleDecision{ID: t.ID, Model: model, Before: t.Priority, Priority: t.Priority, Load: t.Load, NextLoad: t.Load}
	_, exclusionErr := s.store.GetByKey(ctx, exclusionKind, panel.site.ID, t.ID)
	if exclusionErr == nil {
		t.ScoreExcluded = true
		d.CycleEligible = !t.NeedsReview
		d.Reason = scoreExcluded
		return d
	}
	if !errors.Is(exclusionErr, ErrNotFound) {
		d.Reason = "无法核对排除规则，跳过调度"
		return d
	}
	t.ScoreExcluded = false
	if t.NeedsReview {
		d.Reason = "写入待核对，请关闭后重新预览"
		return d
	}
	if len(rows) == 0 {
		// 没有样本时仍然完成本周期检查。保留周期资格标记，覆盖页才能区分“已检查但暂无样本”和“未纳入周期”。
		d.CycleEligible = true
		if p.Model == scoreAllModels && t.Model == "" {
			d.Reason = "未配置可用评分模型"
			return d
		}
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
		t.applyVerifiedAccountDetail(current, p)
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
