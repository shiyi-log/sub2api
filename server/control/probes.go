package control

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
)

func activeGatewayKey(key GatewayKey, now time.Time) bool {
	return key.Enabled && key.Status != "not_found" && (key.ExpiresAt == nil || key.ExpiresAt.After(now))
}

func (key GatewayKey) awaitingProbeReview() bool {
	return key.ProbeAttemptID != "" && (key.ProbeStatus == "billing_pending" || key.ProbeStatus == "billing_mismatch")
}

func (s *Server) setProbeSchedule(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ReviewedAttempt string `json:"reviewed_attempt"`
		Enabled         *bool  `json:"enabled"`
		OnlyIfUnset     bool   `json:"only_if_unset"`
		ExpectedSite    string `json:"expected_site"`
		ExpectedGroup   string `json:"expected_group"`
		ProbeSchedule
	}
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	if input.Enabled == nil {
		problem(w, issue(400, "invalid_request", "请明确启用或关闭定时测速"))
		return
	}
	ctx := r.Context()
	row, err := s.store.Get(ctx, gatewayKeyKind, r.PathValue("key_id"))
	if err != nil {
		problem(w, err)
		return
	}
	key, err := keyRecord(row)
	if err != nil {
		problem(w, err)
		return
	}
	// 批量设置以用户看到的目录和分组为准，不能覆盖并发创建的定时任务。
	if input.OnlyIfUnset && (!*input.Enabled || !input.IdleOnly || key.ProbeSchedule != nil ||
		key.SiteID != input.ExpectedSite || key.GroupID != input.ExpectedGroup || key.Protocol != input.Protocol ||
		key.DirectoryStatus != "ok" || key.DirectorySyncedAt == nil || time.Since(*key.DirectorySyncedAt) > 24*time.Hour ||
		!slices.Contains(key.Models, input.Model)) {
		problem(w, issue(409, "probe_config_changed", "密钥配置或目录已变化，请刷新后重试"))
		return
	}
	// 关闭计划不能隐式放弃核账。手动确认须明确指定旧尝试，且不能同时启动新请求。
	if input.ReviewedAttempt != "" {
		if *input.Enabled || key.ProbeSchedule != nil || !key.awaitingProbeReview() || input.ReviewedAttempt != key.ProbeAttemptID || key.ProbeStartedAt == nil || time.Since(*key.ProbeStartedAt) < 5*time.Minute {
			problem(w, issue(409, "probe_pending", "请关闭任务，确认请求发出已满 5 分钟，刷新并核对原站后再处理"))
			return
		}
		key.ProbeAttemptID, key.ProbeStatus = "", "reviewed"
		row.Data, row.Secret = jsonData(key), nil
		if _, err = s.store.Update(ctx, row); err != nil {
			problem(w, err)
			return
		}
		s.audit(ctx, "key.probe_review", key.SiteID, key.ID, "reviewed")
		reply(w, 200, key)
		return
	}
	state := "disabled"
	key.ProbeSchedule = nil
	if *input.Enabled && key.awaitingProbeReview() {
		problem(w, issue(409, "probe_pending", "本次补测尚待核对，请先查看本地账单"))
		return
	}
	key.IdleCheckedAt, key.IdleNextAt, key.IdleStatus = nil, nil, ""
	key.ProbeCooling, key.ProbeCoolingAt, key.ProbeIdleSince = false, nil, nil
	if *input.Enabled {
		input.Model = strings.TrimSpace(input.Model)
		if !protocolAllowed(input.Protocol) {
			keyIssue(w, 400, "invalid_gateway_protocol")
			return
		}
		if input.Model == "" || len(input.Model) > 256 || strings.ContainsAny(input.Model, "\x00\r\n") {
			keyIssue(w, 400, "model_required")
			return
		}
		switch input.IntervalMinutes {
		case 15, 30, 60, 120, 360, 1440:
		default:
			problem(w, issue(400, "invalid_probe_interval", "请使用 15 分钟、30 分钟、1 小时、2 小时、6 小时或 24 小时的间隔"))
			return
		}
		if input.IdleOnly && input.IntervalMinutes < 120 {
			problem(w, issue(400, "invalid_probe_interval", "空闲补测间隔至少为 2 小时"))
			return
		}
		if !activeGatewayKey(key, time.Now()) || len(row.Secret) == 0 {
			problem(w, issue(409, "key_not_ready", "请先启用有效密钥并点击「检查」，保存本地加密凭证"))
			return
		}
		if key.SiteID != "" {
			_, site, err := s.siteRecord(ctx, key.SiteID, anySite)
			if err != nil {
				problem(w, err)
				return
			}
			if !site.Poll {
				problem(w, issue(409, "poll_disabled", "请先开启所属站点的定期巡检"))
				return
			}
		}
		if err := s.validateProbeModel(ctx, key, input.Model); err != nil {
			problem(w, err)
			return
		}
		if _, _, _, _, err = s.loadProbeRoute(ctx, key, input.Protocol); err != nil {
			problem(w, err)
			return
		}
		key.ProbeSchedule = &input.ProbeSchedule
		if input.IdleOnly {
			key.IdleNextAt = idleDueAt(key, row.CreatedAt)
			key.IdleStatus = "waiting"
		}
		state = "enabled"
	}
	row.Data, row.Secret = jsonData(key), nil
	if _, err = s.store.Update(ctx, row); err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "key.probe_schedule", key.SiteID, key.ID, state)
	if panel, e := s.localPanel(ctx); e == nil {
		rec, routeErr := s.store.GetByKey(ctx, probeRouteKind, panel.site.ID, key.ID)
		var route probeRoute
		key.ProbeRouteConfigured = routeErr == nil
		key.ProbeRouteReady = routeErr == nil && json.Unmarshal(rec.Data, &route) == nil && route.matches(key)
	}
	reply(w, 200, key)
}

func (s *Server) runScheduledProbes(ctx context.Context) {
	// 每分钟只取已配置的密钥编号，执行前再查最新配置，避免把全部模型目录和凭证载入内存。
	rows, err := s.store.db.QueryContext(ctx, `
		SELECT id FROM manager_records
		WHERE kind=$1 AND ((secret IS NOT NULL AND data ? 'probe_schedule') OR (data->>'probe_status'='billing_pending' AND data ? 'probe_attempt_id'))
		ORDER BY created_at, id`, gatewayKeyKind)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("无法加载定时测速配置")
		}
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			slog.Warn("无法读取定时测速编号")
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	if rows.Err() != nil && ctx.Err() == nil {
		slog.Warn("定时测速列表读取不完整")
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if err := s.store.WithLock(ctx, "probe:"+id, func() error { return s.scheduleProbe(ctx, id) }); err != nil && ctx.Err() == nil && !errors.Is(err, ErrConflict) {
			slog.Warn("定时测速未完成", "key_id", id, "code", asIssue(err).Code)
		}
	}
}

func (s *Server) syncProbeCooling(ctx context.Context, row *Record, key *GatewayKey, account probeAccount, now time.Time) (bool, error) {
	nextCooling, resumed := probeCoolingDecision(key.ProbeCooling, key.ProbeCoolingAt, account.LastUsedAt, key.idleBaseline(), now)
	if nextCooling == key.ProbeCooling && !resumed {
		return nextCooling, nil
	}
	if nextCooling {
		key.ProbeCooling, key.ProbeCoolingAt, key.IdleStatus, key.IdleNextAt = true, &now, "cooldown", nil
	} else {
		key.ProbeIdleSince = account.LastUsedAt
		key.ProbeCooling, key.ProbeCoolingAt, key.IdleStatus = false, nil, "waiting"
		key.IdleNextAt = idleDueAt(*key, row.CreatedAt)
	}
	row.Data, row.Secret = jsonData(*key), nil
	updated, err := s.store.Update(ctx, *row)
	if err == nil {
		*row = updated
	}
	return nextCooling, err
}

func probeDue(key GatewayKey, now time.Time) bool {
	if key.ProbeSchedule == nil || !activeGatewayKey(key, now) {
		return false
	}
	if key.ProbeSchedule.IdleOnly {
		if key.ProbeCooling {
			return true
		}
		due := idleDueAt(key, time.Time{})
		return due == nil || !now.Before(*due)
	}
	return key.ProbeStartedAt == nil || now.Sub(*key.ProbeStartedAt) >= time.Duration(key.ProbeSchedule.IntervalMinutes)*time.Minute
}

func (s *Server) scheduleProbe(ctx context.Context, id string) error {
	_, err := s.runProbe(ctx, id, nil)
	return err
}

func (s *Server) runProbe(ctx context.Context, id string, urgent *unscoredProbe) (bool, error) {
	row, err := s.store.Get(ctx, gatewayKeyKind, id)
	if err != nil {
		return false, err
	}
	key, err := keyRecord(row)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	if urgent != nil && !urgent.eligible(key, now) {
		return false, nil
	}
	if key.ProbeAttemptID != "" && key.ProbeStatus == "billing_pending" {
		return false, s.reconcileProbe(ctx, row, key)
	}
	if key.ProbeSchedule == nil || key.ProbeStatus == "billing_mismatch" && key.ProbeAttemptID != "" {
		return false, nil
	}
	if urgent == nil && (len(row.Secret) == 0 || !probeDue(key, now) || key.IdleNextAt != nil && now.Before(*key.IdleNextAt)) {
		return false, nil
	}
	siteName := "独立网关"
	if key.SiteID != "" {
		_, site, err := s.siteRecord(ctx, key.SiteID, anySite)
		if err != nil || !site.Poll {
			return false, err
		}
		siteName = site.Name
	}
	source := "scheduled"
	if key.ProbeSchedule.IdleOnly {
		source = "idle"
		if due := idleDueAt(key, row.CreatedAt); urgent == nil && due != nil && now.Before(*due) {
			return false, nil
		}
	}
	catalog, err := s.probeCatalog(ctx)
	if err != nil {
		return false, err
	}
	model := catalog.resolve(key)
	if model == "" || urgent != nil && model != urgent.model || !slices.Contains(key.Models, model) || !freshModels(key, time.Now()) {
		return false, nil
	}
	key.ProbeSchedule.Model = model
	now = time.Now().UTC()
	config := *key.ProbeSchedule
	postpone := func(reason string, until time.Time) (bool, error) {
		if urgent != nil {
			// 提前检查未通过时，不改变原计划的空闲检查时间、状态或下一次执行时间。
			return false, nil
		}
		key.IdleCheckedAt, key.IdleNextAt, key.IdleStatus = &now, &until, reason
		if !config.IdleOnly {
			key.ProbeStatus, key.ProbeSource, key.ProbedModel, key.ProbedProtocol = reason, source, model, config.Protocol
			key.ProbeLatencyMS, key.ProbedAt, key.probeReceipt = nil, &now, probeReceipt{}
		}
		row.Data, row.Secret = jsonData(key), nil
		_, err := s.store.Update(ctx, row)
		return false, err
	}
	panel, route, account, secret, err := s.loadProbeRoute(ctx, key, config.Protocol)
	retry := now.Add(15 * time.Minute)
	if err != nil {
		return postpone("route_unavailable", retry)
	}
	if urgent != nil && route.AccountID != urgent.accountID {
		return false, nil
	}
	if account.paused(now) {
		return postpone("paused", retry)
	}
	if config.IdleOnly {
		account.LastUsedAt, err = key.businessUse(ctx, panel, account, now)
		if err != nil {
			return postpone("billing_unavailable", retry)
		}
		cooled, err := s.syncProbeCooling(ctx, &row, &key, account, now)
		if err != nil {
			return false, err
		}
		if cooled {
			return false, nil
		}
	}
	if urgent == nil && config.IdleOnly && account.LastUsedAt != nil {
		due := account.LastUsedAt.Add(time.Duration(config.IntervalMinutes) * time.Minute)
		if now.Before(due) {
			return postpone("active", due)
		}
	}
	// 不能读取账单时不要产生新的、无法核验的调用。
	if _, err = panel.client.ProbeBills(ctx, panel.auth, probeBillingQuery(now), route.APIKeyID); err != nil {
		return postpone("billing_unavailable", retry)
	}
	now = time.Now().UTC()
	dispatchCtx := ctx
	releaseDispatch := func() {}
	if urgent != nil && urgent.revision != "" {
		var allowed bool
		dispatchCtx, releaseDispatch, allowed, err = s.beginScoreProbeDispatch(ctx, urgent.siteID, urgent.revision, urgent.accountID)
		if err != nil || !allowed {
			return false, err
		}
		defer releaseDispatch()
	}
	attempt, err := s.startProbe(ctx, panel, route, key, siteName, source, now)
	if err != nil {
		return false, err
	}
	// 先按版本占用本轮并保存核账标识，重启后只查询正在等待的账单。
	if config.IdleOnly {
		key.recordIdleProbe(account.LastUsedAt, now)
	}
	key.ProbeStartedAt, key.ProbeAttemptID, key.ProbeStatus = &now, attempt.ID, "billing_pending"
	key.probeReceipt, key.ProbeLatencyMS = probeReceipt{}, nil
	key.IdleNextAt = nil
	if config.IdleOnly {
		key.IdleStatus, key.IdleCheckedAt = "running", &now
		key.IdleNextAt = idleDueAt(key, row.CreatedAt)
	}
	row.Data, row.Secret = jsonData(key), nil
	if _, err = s.store.Update(ctx, row); err != nil {
		_ = s.store.Delete(ctx, attempt.Kind, attempt.ID, attempt.Version)
		return false, err
	}
	action := "key.probe_scheduled"
	if urgent != nil {
		action = "key.probe_unscored"
	} else if config.IdleOnly {
		action = "key.probe_idle"
	}
	status := "billing_pending"
	defer func() { s.audit(ctx, action, key.SiteID, key.ID, status) }()
	probeCtx, cancel := context.WithTimeout(dispatchCtx, 20*time.Second)
	start := time.Now()
	callErr := panel.client.ProbeLocal(probeCtx, secret, config.Protocol, model, attempt.Key)
	elapsed := time.Since(start).Milliseconds()
	cancel()
	releaseDispatch()
	finished := time.Now().UTC()
	// 先保存响应完整性，再核对账单。写入失败时仍保留实际账单，但排除动态评分。
	if callErr == nil {
		var successful probeAttempt
		if err = json.Unmarshal(attempt.Data, &successful); err != nil {
			return true, err
		}
		successful.InferenceSucceeded = true
		attempt.Data = jsonData(successful)
		updated, saveErr := s.store.Update(ctx, attempt)
		if saveErr != nil {
			return true, saveErr
		}
		attempt = updated
	}
	// 网关报错后也可能延迟扣费。未拿到账单前保留待核状态，后续只读查询。
	receipt, status := s.probeReceiptFor(ctx, panel, attempt)
	currentRow, err := s.store.Get(ctx, gatewayKeyKind, key.ID)
	if err != nil {
		return true, err
	}
	_, err = s.mergeGatewayKey(ctx, currentRow, func(current *GatewayKey) error {
		if current.ProbeAttemptID != attempt.ID || current.ProbeSchedule == nil || *current.ProbeSchedule != config || current.Endpoint != key.Endpoint || current.GroupID != key.GroupID {
			return ErrConflict
		}
		current.ProbeStatus, current.ProbedModel, current.ProbedAt = status, model, &finished
		current.ProbeLatencyMS, current.ProbedProtocol, current.ProbeSource = &elapsed, config.Protocol, source
		current.probeReceipt = receipt
		// 请求失败时跳过该补测计划，保留尝试和账单核验结果，避免失败路由在后续周期重复扣费。
		if callErr != nil || status != "ok" && status != "billing_pending" {
			current.ProbeSchedule = nil
			current.IdleNextAt, current.IdleStatus = nil, "paused"
		}
		if config.IdleOnly {
			if current.ProbeSchedule != nil {
				current.IdleStatus = status
				current.IdleNextAt = idleDueAt(*current, currentRow.CreatedAt)
			} else {
				current.IdleStatus, current.IdleNextAt = "paused", nil
			}
		}
		return nil
	})
	return true, err
}

func (s *Server) measureManualProbe(ctx context.Context, key GatewayKey, secret string, config ProbeSchedule) (GatewayKey, error) {
	var latency *int64
	client, err := s.keyGateway(key)
	if err == nil {
		probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		start := time.Now()
		err = client.Probe(probeCtx, secret, config.Protocol, config.Model)
		elapsed := time.Since(start).Milliseconds()
		latency = &elapsed
		cancel()
	}
	status := "ok"
	if err != nil {
		status = keyErrorKind(err)
	}
	defer s.audit(ctx, "key.probe", key.SiteID, key.ID, status)
	now := time.Now().UTC()
	row, err := s.store.Get(ctx, gatewayKeyKind, key.ID)
	if err != nil {
		return GatewayKey{}, err
	}
	return s.mergeGatewayKey(ctx, row, func(current *GatewayKey) error {
		if current.Endpoint != key.Endpoint || current.GroupID != key.GroupID || current.awaitingProbeReview() {
			return issue(409, "key_changed_during_probe", keyIssueMessage("key_changed_during_probe"))
		}
		if current.ProbedAt != nil && current.ProbedAt.After(now) {
			return ErrConflict
		}
		if current.ProbeSchedule != nil && current.ProbeSchedule.IdleOnly {
			current.IdleStatus = "waiting"
		}
		current.ProbeStatus, current.ProbedModel, current.ProbedAt = status, config.Model, &now
		current.ProbeLatencyMS, current.ProbedProtocol, current.ProbeSource = latency, config.Protocol, "manual"
		current.probeReceipt, current.ProbeAttemptID = probeReceipt{}, ""
		if current.ProbeSchedule != nil && current.ProbeSchedule.IdleOnly {
			current.IdleNextAt = idleDueAt(*current, row.CreatedAt)
		}
		return nil
	})
}
