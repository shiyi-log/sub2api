package control

import (
	"context"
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

func (s *Server) setProbeSchedule(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Enabled       *bool  `json:"enabled"`
		OnlyIfUnset   bool   `json:"only_if_unset"`
		ExpectedSite  string `json:"expected_site"`
		ExpectedGroup string `json:"expected_group"`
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
	state := "disabled"
	key.ProbeSchedule = nil
	key.IdleCheckedAt, key.IdleNextAt, key.IdleStatus = nil, nil, ""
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
	reply(w, 200, key)
}

func (s *Server) runScheduledProbes(ctx context.Context) {
	// 每分钟只取已配置的密钥编号，执行前再查最新配置，避免把全部模型目录和凭证载入内存。
	rows, err := s.store.db.QueryContext(ctx, `
		SELECT id FROM manager_records
		WHERE kind=$1 AND secret IS NOT NULL AND data ? 'probe_schedule'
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
		if err := s.scheduleProbe(ctx, id); err != nil && ctx.Err() == nil && !errors.Is(err, ErrConflict) {
			slog.Warn("定时测速未完成", "key_id", id, "code", asIssue(err).Code)
		}
	}
}

func probeDue(key GatewayKey, now time.Time) bool {
	if key.ProbeSchedule == nil || !activeGatewayKey(key, now) {
		return false
	}
	if key.ProbeSchedule.IdleOnly {
		due := idleDueAt(key, time.Time{})
		return due == nil || !now.Before(*due)
	}
	return key.ProbeStartedAt == nil || now.Sub(*key.ProbeStartedAt) >= time.Duration(key.ProbeSchedule.IntervalMinutes)*time.Minute
}

func (s *Server) scheduleProbe(ctx context.Context, id string) error {
	row, err := s.store.Get(ctx, gatewayKeyKind, id)
	if err != nil {
		return err
	}
	key, err := keyRecord(row)
	if err != nil || len(row.Secret) == 0 || !probeDue(key, time.Now()) {
		return err
	}
	if key.SiteID != "" {
		_, site, err := s.siteRecord(ctx, key.SiteID, anySite)
		if err != nil || !site.Poll {
			return err
		}
	}
	source := "scheduled"
	if key.ProbeSchedule.IdleOnly {
		source = "idle"
		now := time.Now().UTC()
		if due := idleDueAt(key, row.CreatedAt); due != nil && now.Before(*due) {
			return nil
		}
		next, reason, err := s.checkIdleActivity(ctx, key, now)
		if err != nil {
			retry := now.Add(15 * time.Minute)
			next, reason = &retry, "unavailable"
		}
		key.IdleCheckedAt, key.IdleStatus, key.IdleNextAt = &now, reason, next
		if next != nil {
			row.Data, row.Secret = jsonData(key), nil
			_, saveErr := s.store.Update(ctx, row)
			if saveErr != nil {
				return saveErr
			}
			return err
		}
	}
	catalog, err := s.probeCatalog(ctx)
	if err != nil {
		return err
	}
	model := catalog.resolve(key)
	if model == "" || !slices.Contains(key.Models, model) || !freshModels(key, time.Now()) {
		return nil
	}
	key.ProbeSchedule.Model = model
	secret, err := s.store.OpenSecret(row)
	if err != nil {
		return err
	}
	// 用版本号先占用本轮，避免多个进程或重启后重复发出可能计费的请求。
	now := time.Now().UTC()
	key.ProbeStartedAt = &now
	if source == "idle" {
		key.IdleNextAt = idleDueAt(key, row.CreatedAt)
		key.IdleStatus = "running"
	}
	row.Data, row.Secret = jsonData(key), nil
	if _, err = s.store.Update(ctx, row); err != nil {
		return err
	}
	_, err = s.measureProbe(ctx, key, string(secret), *key.ProbeSchedule, source)
	return err
}

func (s *Server) measureProbe(ctx context.Context, key GatewayKey, secret string, config ProbeSchedule, source string) (GatewayKey, error) {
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
	// 即使执行期间用户关闭了任务，已发出的调用也应留下记录。
	action := "key.probe"
	if source == "idle" {
		action = "key.probe_idle"
	} else if source == "scheduled" {
		action = "key.probe_scheduled"
	}
	defer s.audit(ctx, action, key.SiteID, key.ID, status)
	now := time.Now().UTC()
	row, err := s.store.Get(ctx, gatewayKeyKind, key.ID)
	if err != nil {
		return GatewayKey{}, err
	}
	return s.mergeGatewayKey(ctx, row, func(current *GatewayKey) error {
		if current.Endpoint != key.Endpoint || current.GroupID != key.GroupID ||
			(source != "manual" && (current.ProbeSchedule == nil || *current.ProbeSchedule != config)) {
			return issue(409, "key_changed_during_probe", keyIssueMessage("key_changed_during_probe"))
		}
		if current.ProbedAt != nil && current.ProbedAt.After(now) {
			return ErrConflict
		}
		if current.ProbeSchedule != nil && current.ProbeSchedule.IdleOnly {
			current.IdleStatus = "waiting"
			if source == "idle" {
				current.IdleStatus = status
			}
		}
		current.ProbeStatus, current.ProbedModel, current.ProbedAt = status, config.Model, &now
		current.ProbeLatencyMS, current.ProbedProtocol, current.ProbeSource = latency, config.Protocol, source
		if current.ProbeSchedule != nil && current.ProbeSchedule.IdleOnly {
			current.IdleNextAt = idleDueAt(*current, row.CreatedAt)
		}
		return nil
	})
}
