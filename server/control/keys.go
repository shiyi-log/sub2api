package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"sub2api-manager/server/remote"
)

const gatewayKeyKind = "gateway_key"
const keyOperationKind = "key_operation"

type ProbeSchedule struct {
	FollowLatest    bool   `json:"follow_latest,omitempty"`
	IdleOnly        bool   `json:"idle_only,omitempty"`
	IntervalMinutes int    `json:"interval_minutes"`
	Protocol        string `json:"protocol"`
	Model           string `json:"model"`
}

type probeReceipt struct {
	ProbeBillID    string     `json:"probe_bill_id,omitempty"`
	ProbeBillAt    *time.Time `json:"probe_bill_at,omitempty"`
	ProbeBillCost  string     `json:"probe_bill_cost,omitempty"`
	ProbeAccountID string     `json:"probe_account_id,omitempty"`
}

type GatewayKey struct {
	probeReceipt
	ProbeAttemptID       string         `json:"probe_attempt_id,omitempty"`
	ProbeRouteConfigured bool           `json:"probe_route_configured,omitempty"`
	ProbeRouteReady      bool           `json:"probe_route_ready,omitempty"`
	UsageChangedAt       *time.Time     `json:"usage_changed_at,omitempty"`
	IdleCheckedAt        *time.Time     `json:"idle_checked_at,omitempty"`
	IdleStatus           string         `json:"idle_status,omitempty"`
	IdleNextAt           *time.Time     `json:"idle_next_at,omitempty"`
	ID                   string         `json:"id"`
	AccountID            string         `json:"account_id,omitempty"`
	SiteID               string         `json:"site_id,omitempty"`
	RemoteID             string         `json:"remote_id,omitempty"`
	Name                 string         `json:"name"`
	GroupID              string         `json:"group_id,omitempty"`
	Status               string         `json:"status"`
	Enabled              bool           `json:"enabled"`
	ExpiresAt            *time.Time     `json:"expires_at,omitempty"`
	Quota                *float64       `json:"quota,omitempty"`
	UsedQuota            *float64       `json:"used_quota,omitempty"`
	QuotaUnit            string         `json:"quota_unit,omitempty"`
	Unlimited            bool           `json:"unlimited"`
	KeyHint              string         `json:"key_hint,omitempty"`
	Endpoint             string         `json:"endpoint"`
	Protocol             string         `json:"protocol,omitempty"`
	Model                string         `json:"model,omitempty"`
	App                  string         `json:"app,omitempty"`
	Models               []string       `json:"models,omitempty"`
	CheckedAt            *time.Time     `json:"checked_at,omitempty"`
	DirectorySyncedAt    *time.Time     `json:"directory_synced_at,omitempty"`
	DirectoryLatencyMS   *int64         `json:"directory_latency_ms,omitempty"`
	ProbeSchedule        *ProbeSchedule `json:"probe_schedule,omitempty"`
	ProbeStartedAt       *time.Time     `json:"probe_started_at,omitempty"`
	ProbeLatencyMS       *int64         `json:"probe_latency_ms,omitempty"`
	ProbedProtocol       string         `json:"probed_protocol,omitempty"`
	ProbeSource          string         `json:"probe_source,omitempty"`
	ProbeStatus          string         `json:"probe_status,omitempty"`
	ProbeIdleSince       *time.Time     `json:"probe_idle_since,omitempty"`
	ProbeCooling         bool           `json:"probe_cooling,omitempty"`
	ProbeCoolingAt       *time.Time     `json:"probe_cooling_at,omitempty"`
	ProbedModel          string         `json:"probed_model,omitempty"`
	ProbedAt             *time.Time     `json:"probed_at,omitempty"`
	DirectoryStatus      string         `json:"directory_status,omitempty"`
	MetadataStatus       string         `json:"metadata_status,omitempty"`
	MetadataAt           *time.Time     `json:"metadata_at,omitempty"`
	StoredSecret         bool           `json:"stored_secret"`
	AvailableSecret      bool           `json:"available_secret"`
}

type keyOperation struct {
	ID            string    `json:"id"`
	AccountID     string    `json:"account_id"`
	SiteID        string    `json:"site_id"`
	Name          string    `json:"name"`
	RemoteName    string    `json:"remote_name"`
	State         string    `json:"state"`
	Reason        string    `json:"reason,omitempty"`
	KeyID         string    `json:"key_id,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
	RequestDigest string    `json:"request_digest,omitempty"`
}

type persistedKeyOperation struct {
	keyOperation
	Intent gatewayKeyMutation `json:"intent"`
}

type gatewayKeyMutation struct {
	Name        *string    `json:"name"`
	GroupID     *string    `json:"group_id"`
	Enabled     *bool      `json:"enabled"`
	ExpiresAt   *time.Time `json:"expires_at"`
	ClearExpiry bool       `json:"clear_expiry"`
	Quota       *float64   `json:"quota"`
	Unlimited   *bool      `json:"unlimited"`
	Protocol    string     `json:"protocol,omitempty"`
}

func (in gatewayKeyMutation) keyInput() remote.KeyInput {
	return remote.KeyInput{Name: in.Name, GroupID: in.GroupID, Enabled: in.Enabled, ExpiresAt: in.ExpiresAt,
		ClearExpiry: in.ClearExpiry, Quota: in.Quota, Unlimited: in.Unlimited}
}

func (s *Server) registerKeys(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/keys", s.listGatewayKeys)
	mux.HandleFunc("GET /api/v1/model-updates", s.modelUpdates)
	mux.HandleFunc("POST /api/v1/model-updates/{key_id}/refresh", s.refreshModelUpdates)
	mux.HandleFunc("GET /api/v1/idle-probes", s.listIdleProbes)
	mux.HandleFunc("GET /api/v1/external-sites/keys", externalSite.handler(s.listGatewayKeys))
	mux.HandleFunc("GET /api/v1/accounts/{account_id}/keys", s.listAccountKeys)
	mux.HandleFunc("POST /api/v1/accounts/{account_id}/keys", s.createGatewayKey)
	mux.HandleFunc("PUT /api/v1/keys/{key_id}", s.updateGatewayKey)
	mux.HandleFunc("DELETE /api/v1/keys/{key_id}", s.detachGatewayKey)
	mux.HandleFunc("POST /api/v1/keys/{key_id}/check", s.checkGatewayKey)
	mux.HandleFunc("POST /api/v1/keys/{key_id}/probe", s.probeGatewayKey)
	mux.HandleFunc("PUT /api/v1/keys/{key_id}/probe-schedule", s.setProbeSchedule)
	mux.HandleFunc("PUT /api/v1/keys/{key_id}/probe-route", s.configureProbeRoute)
	mux.HandleFunc("DELETE /api/v1/keys/{key_id}/probe-route", s.configureProbeRoute)
	mux.HandleFunc("POST /api/v1/keys/{key_id}/cc-switch", s.publishGatewayKey)
	mux.HandleFunc("POST /api/v1/keys/{key_id}/ccswitch", s.publishGatewayKey)
	mux.HandleFunc("POST /api/v1/cc-switch/preview", s.previewCCProvider)
	mux.HandleFunc("POST /api/v1/cc-switch/import", s.importCCProvider)
	mux.HandleFunc("POST /api/v1/external-sites/cc-switch/preview", externalSite.handler(s.previewCCProvider))
	mux.HandleFunc("POST /api/v1/external-sites/cc-switch/import", externalSite.handler(s.importCCProvider))
	mux.HandleFunc("GET /api/v1/key-operations", s.listKeyOperations)
	mux.HandleFunc("POST /api/v1/key-operations/{id}/reconcile", s.reconcileKeyOperation)
}

func keyRecord(record Record) (GatewayKey, error) {
	var key GatewayKey
	err := json.Unmarshal(record.Data, &key)
	key.ID = record.ID
	key.StoredSecret = len(record.Secret) > 0
	key.AvailableSecret = key.StoredSecret || (key.AccountID != "" && key.Status != "not_found")
	return key, err
}

// 巡检、测速与用户操作可能同时更新一把密钥。冲突时只重放本地字段合并，不重复请求上游。
func (s *Server) mergeGatewayKey(ctx context.Context, row Record, change func(*GatewayKey) error) (GatewayKey, error) {
	for range 3 {
		current, err := keyRecord(row)
		if err != nil {
			return GatewayKey{}, err
		}
		if err := change(&current); err != nil {
			return GatewayKey{}, err
		}
		row.Data, row.Secret = jsonData(current), nil
		if _, err = s.store.Update(ctx, row); !errors.Is(err, ErrConflict) {
			return current, err
		}
		row, err = s.store.Get(ctx, gatewayKeyKind, current.ID)
		if err != nil {
			return GatewayKey{}, err
		}
	}
	return GatewayKey{}, ErrConflict
}

func keyOperationRecord(record Record) (keyOperation, error) {
	var op keyOperation
	err := json.Unmarshal(record.Data, &op)
	op.ID = record.ID
	op.UpdatedAt = record.UpdatedAt
	return op, err
}

func keyIssue(w http.ResponseWriter, status int, code string) {
	problem(w, issue(status, code, keyIssueMessage(code)))
}

func keyIssueMessage(code string) string {
	switch code {
	case "invalid_key_name":
		return "请填写有效的密钥名称"
	case "invalid_key_limits", "invalid_key_settings":
		return "密钥额度、有效期或设置有误"
	case "key_operation_cannot_be_reconciled":
		return "此操作无需核对或缺少远端名称"
	case "key_operation_in_progress":
		return "创建仍在进行中，请稍后刷新"
	case "external_key_has_no_remote_account":
		return "导入的密钥可修改本地名称，请通过所属站点管理远端设置"
	case "key_update_confirmation_pending":
		return "已发送更新，远端状态待刷新"
	case "invalid_gateway_protocol":
		return "请选择支持的模型调用协议"
	case "model_required":
		return "请选择要验证的模型"
	case "key_changed_during_probe":
		return "探测期间密钥已变化，请刷新后重试"
	case "invalid_provider_link":
		return "请填写有效的 CC Switch 供应商链接"
	case "ccswitch_app_required":
		return "请选择 CC Switch 客户端"
	case "unsupported_websocket_client":
		return "WebSocket 只适用于 Codex"
	case "invalid_gateway_endpoint":
		return "调用地址无效"
	case "ccswitch_provider_settings_invalid":
		return "客户端、调用协议或模型配置有误"
	}
	return "密钥操作无法完成"
}

func (s *Server) keysFor(ctx context.Context, accountID string) ([]GatewayKey, error) {
	rows, err := s.store.List(ctx, gatewayKeyKind, accountID)
	if err != nil {
		return nil, err
	}
	keys := make([]GatewayKey, 0, len(rows))
	for _, row := range rows {
		key, err := keyRecord(row)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func (s *Server) listGatewayKeys(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	keys, err := s.keysFor(ctx, r.URL.Query().Get("account_id"))
	if err != nil {
		problem(w, err)
		return
	}
	if requestSiteRole(ctx) == externalSite {
		sites, err := s.sites(ctx)
		if err != nil {
			problem(w, err)
			return
		}
		sources := newExternalSources(sites)
		accounts, err := s.store.List(ctx, "account", "")
		if err != nil {
			problem(w, err)
			return
		}
		accountSites := make(map[string]string, len(accounts))
		for _, account := range accounts {
			accountSites[account.ID] = account.Scope
		}
		rows := make([]GatewayKey, 0, len(keys))
		for _, key := range keys {
			if key.AccountID != "" && accountSites[key.AccountID] != key.SiteID {
				continue
			}
			if sources.check(key, false) == nil {
				rows = append(rows, key)
			}
		}
		keys = rows
	}
	if err := s.markProbeRoutes(ctx, keys); err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, keys)
}

func (s *Server) listAccountKeys(w http.ResponseWriter, r *http.Request) {
	ctx, accountID := r.Context(), r.PathValue("account_id")
	if err := s.store.WithLock(ctx, "account.sync:"+accountID, func() error {
		account, client, auth, err := s.loadAccountLocked(ctx, accountID)
		if err != nil {
			return err
		}
		return s.syncAccountKeys(ctx, account, client, auth)
	}); err != nil {
		problem(w, err)
		return
	}
	keys, err := s.keysFor(ctx, accountID)
	if err != nil {
		problem(w, err)
		return
	}
	if err := s.markProbeRoutes(ctx, keys); err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, keys)
}

func gatewayEndpoint(site Site, account Account, groupID string) string {
	base := site.GatewayURL
	if base == "" {
		base = site.BaseURL
	}
	if site.Kind == remote.KindSub2API {
		for _, group := range account.Groups {
			if group.ID != groupID || group.Platform != "antigravity" {
				continue
			}
			clean, err := ccGatewayEndpoint(base, "gemini", site.Kind)
			if err == nil && !strings.HasSuffix(clean, "/antigravity") {
				return clean + "/antigravity"
			}
			break
		}
	}
	return base
}

// 分组或调用地址变化时，原有模型、结果和定时调用授权均不再适用。
func (key *GatewayKey) resetGatewayChecks() {
	key.probeReceipt, key.ProbeAttemptID = probeReceipt{}, ""
	key.UsageChangedAt, key.IdleCheckedAt, key.IdleNextAt, key.IdleStatus = nil, nil, nil, ""
	key.Models, key.CheckedAt, key.DirectorySyncedAt, key.DirectoryLatencyMS = nil, nil, nil, nil
	key.DirectoryStatus, key.Model, key.Protocol = "", "", ""
	key.ProbedAt, key.ProbeLatencyMS, key.ProbeSchedule, key.ProbeStartedAt = nil, nil, nil, nil
	key.ProbeStatus, key.ProbedModel, key.ProbedProtocol, key.ProbeSource = "", "", "", ""
	key.ProbeCooling, key.ProbeCoolingAt, key.ProbeIdleSince = false, nil, nil
}

func putRemoteKey(key *GatewayKey, item remote.Key) {
	key.RemoteID = item.ID
	key.Name = item.Name
	key.GroupID = item.GroupID
	key.Status = item.Status
	key.Enabled = item.Enabled
	key.ExpiresAt = item.ExpiresAt
	key.Quota = item.Quota
	// 目录巡检也会触发部分站点的最近使用时间，只有累计用量增加才作为新消费。
	if key.UsedQuota != nil && item.UsedQuota != nil && *item.UsedQuota > *key.UsedQuota {
		changed := time.Now().UTC()
		key.UsageChangedAt = &changed
		if key.ProbeSchedule != nil && key.ProbeSchedule.IdleOnly {
			key.IdleNextAt = idleDueAt(*key, time.Time{})
			key.IdleStatus = "active"
		}
	}
	key.UsedQuota = item.UsedQuota
	key.QuotaUnit = item.QuotaUnit
	key.Unlimited = item.Unlimited
	now := time.Now().UTC()
	key.MetadataAt = &now
	key.MetadataStatus = "ok"
}

func knownKeyProtocol(account Account, group string) string {
	for _, candidate := range account.Groups {
		if candidate.ID != group {
			continue
		}
		switch candidate.Platform {
		case "openai", "openai_compatible", "grok", "deepseek":
			return "openai_chat"
		case "claude", "anthropic", "antigravity":
			return "anthropic"
		case "gemini":
			return "gemini_native"
		}
	}
	return ""
}

func (s *Server) saveRemoteKey(ctx context.Context, account Account, site Site, item remote.Key, secret, protocol string) (GatewayKey, error) {
	if item.ID == "" {
		return GatewayKey{}, errors.New("remote key did not return an ID")
	}
	record, err := s.store.GetByKey(ctx, gatewayKeyKind, account.ID, item.ID)
	creating := errors.Is(err, ErrNotFound)
	if err != nil && !creating {
		return GatewayKey{}, err
	}
	endpoint := gatewayEndpoint(site, account, item.GroupID)
	applyMetadata := func(key *GatewayKey) error {
		if key.Endpoint != endpoint || key.GroupID != item.GroupID {
			key.resetGatewayChecks()
		}
		key.Endpoint = endpoint
		putRemoteKey(key, item)
		if protocol != "" {
			key.Protocol = protocol
		} else if key.Protocol == "" {
			key.Protocol = knownKeyProtocol(account, item.GroupID)
		}
		return nil
	}
	if !creating && secret == "" {
		return s.mergeGatewayKey(ctx, record, applyMetadata)
	}
	key := GatewayKey{AccountID: account.ID, SiteID: site.ID}
	if !creating {
		key, err = keyRecord(record)
		if err != nil {
			return GatewayKey{}, err
		}
	}
	applyMetadata(&key)
	if secret != "" {
		record.Secret = []byte(secret)
		key.KeyHint = maskGatewayKey(secret)
	}
	record.Data = jsonData(key)
	if creating {
		record.Kind = gatewayKeyKind
		record.Scope = account.ID
		record.Key = item.ID
		record, err = s.store.Insert(ctx, record)
	} else {
		record, err = s.store.Update(ctx, record)
	}
	if err != nil {
		return GatewayKey{}, err
	}
	return keyRecord(record)
}

func maskGatewayKey(secret string) string {
	if len(secret) < 12 {
		return "••••"
	}
	return secret[:3] + "••••" + secret[len(secret)-4:]
}

func (s *Server) syncAccountKeys(ctx context.Context, account Account, client *remote.Client, auth remote.Auth) error {
	site, _, err := s.loadSite(ctx, account.SiteID)
	if err != nil {
		return err
	}
	items, err := client.ListKeys(ctx, auth)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if _, err = s.saveRemoteKey(ctx, account, site, item, "", ""); err != nil {
			return err
		}
		seen[item.ID] = true
	}
	rows, err := s.store.List(ctx, gatewayKeyKind, account.ID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if seen[row.Key] {
			continue
		}
		_, err := s.mergeGatewayKey(ctx, row, func(key *GatewayKey) error {
			now := time.Now().UTC()
			key.MetadataAt = &now
			key.MetadataStatus = "not_found"
			key.Status = "not_found"
			key.ProbeSchedule = nil
			key.IdleCheckedAt, key.IdleNextAt, key.IdleStatus = nil, nil, ""
			key.Enabled = false
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) createGatewayKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input gatewayKeyMutation
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	if input.Name == nil || strings.TrimSpace(*input.Name) == "" || len(*input.Name) > 50 {
		keyIssue(w, http.StatusBadRequest, "invalid_key_name")
		return
	}
	if !validKeyMutation(input) {
		keyIssue(w, http.StatusBadRequest, "invalid_key_limits")
		return
	}
	trimmed := strings.TrimSpace(*input.Name)
	input.Name = &trimmed
	idempotency := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idempotency) > 128 {
		problem(w, issue(400, "invalid_idempotency_key", "操作编号过长"))
		return
	}
	accountID := r.PathValue("account_id")
	var status int
	var output any
	err := s.store.WithLock(ctx, "account.sync:"+accountID, func() error {
		account, client, auth, err := s.loadAccountLocked(ctx, accountID)
		if err != nil {
			return err
		}
		site, _, err := s.loadSite(ctx, account.SiteID)
		if err != nil {
			return err
		}
		status, output, err = s.executeKeyCreate(ctx, account, site, client, auth, input, idempotency)
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, status, output)
}

func (s *Server) executeKeyCreate(ctx context.Context, account Account, site Site, client *remote.Client, auth remote.Auth, input gatewayKeyMutation, idempotency string) (int, any, error) {
	digest := sha256.Sum256(jsonData(input))
	digestText := hex.EncodeToString(digest[:])
	if idempotency != "" {
		existing, err := s.store.GetByKey(ctx, keyOperationKind, account.ID, idempotency)
		if err == nil {
			op, err := keyOperationRecord(existing)
			if err != nil {
				return 0, nil, err
			}
			if op.RequestDigest != digestText {
				return 0, nil, issue(409, "idempotency_conflict", "此操作编号已用于其他设置")
			}
			if op.State == "complete" {
				r, err := s.store.Get(ctx, gatewayKeyKind, op.KeyID)
				if err != nil {
					return 0, nil, err
				}
				key, err := keyRecord(r)
				return http.StatusOK, key, err
			}
			if op.State == "failed" {
				return http.StatusConflict, op, nil
			}
			return http.StatusAccepted, op, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return 0, nil, err
		}
	}
	rows, err := s.store.List(ctx, keyOperationKind, account.ID)
	if err != nil {
		return 0, nil, err
	}
	for _, rec := range rows {
		previous, err := keyOperationRecord(rec)
		if err != nil {
			return 0, nil, err
		}
		if previous.State == "pending" || previous.State == "needs_reconciliation" {
			return http.StatusAccepted, previous, nil
		}
	}
	op := keyOperation{AccountID: account.ID, SiteID: site.ID, Name: *input.Name, State: "pending", RequestDigest: digestText}
	// Allocate the operation ID before inserting so a crash cannot leave an
	// operation with no remote identifier to reconcile.
	op.ID = randomID(18)
	op.RemoteName = remote.NewAPIKeyName(op.Name, op.ID)
	row, err := s.store.Insert(ctx, Record{ID: op.ID, Kind: keyOperationKind, Scope: account.ID, Key: idempotency, Data: jsonData(persistedKeyOperation{keyOperation: op, Intent: input})})
	if err != nil {
		return 0, nil, err
	}

	item, err := client.CreateKey(ctx, auth, input.keyInput(), row.ID)
	if err != nil {
		op.Reason = keyErrorKind(err)
		op.State = "failed"
		if op.Reason == "uncertain" || op.Reason == "network" || op.Reason == "timeout" || ctx.Err() != nil {
			op.State = "needs_reconciliation"
		}
		if saveErr := s.setKeyOperation(ctx, row, op); saveErr != nil {
			return 0, nil, saveErr
		}
		s.audit(ctx, "key.create", site.ID, row.ID, op.State)
		if op.State == "needs_reconciliation" {
			return http.StatusAccepted, op, nil
		}
		return 0, nil, err
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	key, err := s.saveRemoteKey(saveCtx, account, site, item, item.Secret, input.Protocol)
	if err != nil {
		op.State = "needs_reconciliation"
		op.Reason = "local_save_failed"
		_ = s.setKeyOperation(ctx, row, op)
		return http.StatusAccepted, op, nil
	}
	op.State = "complete"
	op.KeyID = key.ID
	if err = s.setKeyOperation(ctx, row, op); err != nil {
		return 0, nil, err
	}
	s.audit(ctx, "key.create", site.ID, key.ID, op.State)
	return http.StatusCreated, key, nil
}

func validKeyMutation(in gatewayKeyMutation) bool {
	return (in.Quota == nil || *in.Quota >= 0) && !(in.ClearExpiry && in.ExpiresAt != nil) &&
		(in.Protocol == "" || protocolAllowed(in.Protocol))
}

func (s *Server) setKeyOperation(ctx context.Context, row Record, op keyOperation) error {
	// Persist the reconciliation state even when the browser closes the request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var persisted persistedKeyOperation
	if err := json.Unmarshal(row.Data, &persisted); err != nil {
		return err
	}
	persisted.keyOperation = op
	row.Data = jsonData(persisted)
	_, err := s.store.Update(ctx, row)
	return err
}

func keyErrorKind(err error) string {
	var issue *remote.Error
	if errors.As(err, &issue) && issue.Kind != "" {
		return issue.Kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "failed"
}

func (s *Server) listKeyOperations(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.List(r.Context(), keyOperationKind, r.URL.Query().Get("account_id"))
	if err != nil {
		problem(w, err)
		return
	}
	ops := make([]keyOperation, 0, len(rows))
	for _, row := range rows {
		op, err := keyOperationRecord(row)
		if err != nil {
			problem(w, err)
			return
		}
		ops = append(ops, op)
	}
	reply(w, http.StatusOK, ops)
}

func (s *Server) reconcileKeyOperation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	row, err := s.store.Get(ctx, keyOperationKind, r.PathValue("id"))
	if err != nil {
		problem(w, err)
		return
	}
	var op keyOperation
	err = s.store.WithLock(ctx, "account.sync:"+row.Scope, func() error {
		row, err := s.store.Get(ctx, keyOperationKind, row.ID)
		if err != nil {
			return err
		}
		op, err = keyOperationRecord(row)
		if err != nil {
			return err
		}
		if op.State == "complete" || op.State == "failed" {
			return nil
		}
		if op.RemoteName == "" {
			return issue(409, "key_operation_cannot_be_reconciled", keyIssueMessage("key_operation_cannot_be_reconciled"))
		}
		account, client, auth, err := s.loadAccountLocked(ctx, op.AccountID)
		if err != nil {
			return err
		}
		site, _, err := s.loadSite(ctx, op.SiteID)
		if err != nil {
			return err
		}
		item, err := client.FindKeyByName(ctx, auth, op.RemoteName)
		if err != nil {
			op.State = "needs_reconciliation"
			op.Reason = keyErrorKind(err)
			// A successful exhaustive search returning no match can end a
			// create only after a grace period for upstream processing.
			if op.Reason == "not_found" && time.Since(row.CreatedAt) > time.Minute {
				op.State = "failed"
				s.audit(ctx, "key.reconcile", site.ID, row.ID, op.State)
			}
			return s.setKeyOperation(ctx, row, op)
		}
		var persisted persistedKeyOperation
		if err := json.Unmarshal(row.Data, &persisted); err != nil {
			return err
		}
		wanted := persisted.Intent
		followup := remote.KeyInput{}
		if wanted.Enabled != nil && *wanted.Enabled != item.Enabled {
			followup.Enabled = wanted.Enabled
		}
		if wanted.ExpiresAt != nil && (item.ExpiresAt == nil || wanted.ExpiresAt.Unix() != item.ExpiresAt.Unix()) {
			followup.ExpiresAt = wanted.ExpiresAt
		}
		if followup.Enabled != nil || followup.ExpiresAt != nil {
			item, err = client.UpdateKey(ctx, auth, item.ID, followup)
			if err != nil {
				op.State = "needs_reconciliation"
				op.Reason = keyErrorKind(err)
				return s.setKeyOperation(ctx, row, op)
			}
		}
		key, err := s.saveRemoteKey(ctx, account, site, item, item.Secret, wanted.Protocol)
		if err != nil {
			return err
		}
		op.KeyID = key.ID
		op.State = "complete"
		op.Reason = ""
		if err = s.setKeyOperation(ctx, row, op); err != nil {
			return err
		}
		s.audit(ctx, "key.reconcile", site.ID, key.ID, op.State)
		return nil
	})
	if err != nil {
		problem(w, err)
		return
	}
	if op.State == "needs_reconciliation" {
		reply(w, http.StatusAccepted, op)
		return
	}
	reply(w, http.StatusOK, op)
}

func (s *Server) updateGatewayKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in gatewayKeyMutation
	if err := decode(r, &in); err != nil {
		problem(w, err)
		return
	}
	if !validKeyMutation(in) || in.Name != nil && (strings.TrimSpace(*in.Name) == "" || len(*in.Name) > 50) {
		keyIssue(w, http.StatusBadRequest, "invalid_key_settings")
		return
	}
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
	if key.AccountID == "" {
		if in.Name != nil {
			key.Name = strings.TrimSpace(*in.Name)
		}
		if in.Protocol != "" && in.Protocol != key.Protocol {
			keyIssue(w, http.StatusBadRequest, "invalid_gateway_protocol")
			return
		}
		if in.GroupID != nil || in.Enabled != nil || in.ExpiresAt != nil || in.ClearExpiry || in.Quota != nil || in.Unlimited != nil {
			keyIssue(w, http.StatusBadRequest, "external_key_has_no_remote_account")
			return
		}
		row.Data = jsonData(key)
		row.Secret = nil
		if _, err = s.store.Update(ctx, row); err != nil {
			problem(w, err)
			return
		}
		s.audit(ctx, "key.update", key.SiteID, key.ID, "complete")
		reply(w, http.StatusOK, key)
		return
	}
	err = s.store.WithLock(ctx, "account.sync:"+key.AccountID, func() error {
		account, client, auth, err := s.loadAccountLocked(ctx, key.AccountID)
		if err != nil {
			return err
		}
		site, _, err := s.loadSite(ctx, account.SiteID)
		if err != nil {
			return err
		}
		if _, err = client.UpdateKey(ctx, auth, key.RemoteID, in.keyInput()); err != nil {
			s.audit(ctx, "key.update", site.ID, key.ID, keyErrorKind(err))
			return err
		}
		item, err := client.GetKey(ctx, auth, key.RemoteID)
		if err != nil {
			s.audit(ctx, "key.update", site.ID, key.ID, "confirmation_pending")
			return issue(http.StatusBadGateway, "key_update_confirmation_pending", keyIssueMessage("key_update_confirmation_pending"))
		}
		key, err = s.saveRemoteKey(ctx, account, site, item, "", in.Protocol)
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "key.update", key.SiteID, key.ID, "complete")
	reply(w, http.StatusOK, key)
}

func (s *Server) detachGatewayKey(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("key_id")
	var siteID string
	err := s.store.WithLock(ctx, "remote-bindings", func() error {
		row, err := s.store.Get(ctx, gatewayKeyKind, id)
		if err != nil {
			return err
		}
		key, err := keyRecord(row)
		if err != nil {
			return err
		}
		if key.AccountID != "" {
			return issue(409, "managed_key_cannot_be_detached", "账号下的远端密钥会随账号同步，请在远端停用或解绑账号")
		}
		var bound bool
		err = s.store.db.QueryRowContext(ctx, `
			SELECT EXISTS(SELECT 1 FROM manager_records
			 WHERE kind='binding' AND data->>'key_id'=$1)`, id).Scan(&bound)
		if err != nil {
			return err
		}
		if bound {
			return issue(409, "key_in_use", "请先解除自有站对该密钥的关联")
		}
		siteID = key.SiteID
		return s.store.Delete(ctx, gatewayKeyKind, id, row.Version)
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "key.detach", siteID, id, "complete")
	reply(w, http.StatusNoContent, nil)
}

// loadGatewayKey is restricted to handlers performing an explicit gateway
// operation. It never returns the full key in JSON.
func (s *Server) loadGatewayKey(ctx context.Context, id string) (GatewayKey, string, error) {
	return s.resolveGatewayKey(ctx, id, nil)
}

func (s *Server) resolveGatewayKey(ctx context.Context, id string, authorize func(GatewayKey) error) (GatewayKey, string, error) {
	row, err := s.store.Get(ctx, gatewayKeyKind, id)
	if err != nil {
		return GatewayKey{}, "", err
	}
	key, err := keyRecord(row)
	if err != nil {
		return GatewayKey{}, "", err
	}
	if authorize != nil {
		if key.AccountID != "" {
			account, err := s.store.Get(ctx, "account", key.AccountID)
			if err != nil {
				return key, "", err
			}
			if key.SiteID != account.Scope {
				return key, "", ErrNotFound
			}
		}
		if err := authorize(key); err != nil {
			return key, "", err
		}
	}
	if key.AccountID != "" {
		account, client, auth, err := s.loadAccount(ctx, key.AccountID)
		if err != nil {
			return key, "", err
		}
		site, _, err := s.loadSite(ctx, account.SiteID)
		if err != nil {
			return key, "", err
		}
		key.SiteID = account.SiteID
		key.Endpoint = gatewayEndpoint(site, account, key.GroupID)
		if authorize != nil {
			if err := authorize(key); err != nil {
				return key, "", err
			}
		}
		secret, err := client.RevealKey(ctx, auth, key.RemoteID)
		if err != nil {
			return key, "", err
		}
		if secret == "" {
			return key, "", errors.New("remote key secret unavailable")
		}
		return key, secret, nil
	}
	secret, err := s.store.OpenSecret(row)
	if err != nil {
		return key, "", err
	}
	if len(secret) == 0 {
		return key, "", errors.New("gateway key secret unavailable")
	}
	return key, string(secret), nil
}
