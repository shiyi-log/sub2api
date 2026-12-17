package control

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"sub2api-manager/server/remote"
)

func protocolAllowed(protocol string) bool {
	switch protocol {
	case "openai_chat", "openai_responses", "anthropic", "gemini_native":
		return true
	}
	return false
}

type keyCheckInput struct {
	Protocol  string `json:"protocol"`
	Model     string `json:"model"`
	App       string `json:"app"`
	WebSocket bool   `json:"websocket"`
}

func checkProtocol(key GatewayKey, protocol string) string {
	if protocol != "" {
		return protocol
	}
	if key.Protocol != "" {
		return key.Protocol
	}
	return "openai_chat"
}

func (s *Server) keyGateway(key GatewayKey) (*remote.Client, error) {
	return remote.New(remote.Config{Kind: remote.KindGateway, BaseURL: key.Endpoint, GatewayURL: key.Endpoint, AllowPrivate: s.allowPrivate})
}

func (s *Server) checkGatewayKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in keyCheckInput
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			problem(w, err)
			return
		}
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
	protocol := checkProtocol(key, in.Protocol)
	if !protocolAllowed(protocol) {
		keyIssue(w, http.StatusBadRequest, "invalid_gateway_protocol")
		return
	}
	previousEndpoint, previousGroup := key.Endpoint, key.GroupID
	now := time.Now().UTC()
	if key.AccountID != "" {
		account, client, auth, loadErr := s.loadAccount(ctx, key.AccountID)
		if loadErr != nil {
			key.MetadataStatus = keyErrorKind(loadErr)
		} else {
			site, _, loadErr := s.loadSite(ctx, account.SiteID)
			if loadErr != nil {
				problem(w, loadErr)
				return
			}
			key.Endpoint = gatewayEndpoint(site, account, key.GroupID)
			item, loadErr := client.GetKey(ctx, auth, key.RemoteID)
			if loadErr != nil {
				key.MetadataStatus = keyErrorKind(loadErr)
			} else {
				putRemoteKey(&key, item)
				key.Endpoint = gatewayEndpoint(site, account, key.GroupID)
			}
		}
		if previousEndpoint != key.Endpoint || previousGroup != key.GroupID {
			key.resetGatewayChecks()
		}
		key.MetadataAt = &now
	}
	_, secret, err := s.loadGatewayKey(ctx, key.ID)
	row.Secret = nil
	if err != nil {
		key.DirectoryLatencyMS = nil
		key.DirectoryStatus = keyErrorKind(err)
		key.CheckedAt = &now
	} else {
		s.refreshGatewayDirectory(ctx, &key, secret, protocol)
		row.Secret = []byte(secret)
		key.KeyHint = maskGatewayKey(secret)
		key.StoredSecret = true
	}
	row.Data = jsonData(key)
	if _, err = s.store.Update(ctx, row); err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, key)
}

func (s *Server) refreshGatewayDirectory(ctx context.Context, key *GatewayKey, secret, protocol string) {
	now := time.Now().UTC()
	key.CheckedAt = &now
	key.DirectoryLatencyMS = nil
	// 首次检查即使遇到临时故障，也要保留用户选择的协议供下一轮重试。
	if key.Protocol == "" {
		key.Protocol = protocol
	}
	client, err := s.keyGateway(*key)
	if err != nil {
		key.DirectoryStatus = keyErrorKind(err)
		return
	}
	start := time.Now()
	models, err := client.GatewayModels(ctx, secret, protocol)
	latency := time.Since(start).Milliseconds()
	key.DirectoryLatencyMS = &latency
	if err != nil {
		key.DirectoryStatus = keyErrorKind(err)
		return
	}
	key.DirectoryStatus = "ok"
	syncedAt := time.Now().UTC()
	key.DirectorySyncedAt = &syncedAt
	key.Models = models
	key.Protocol = protocol
}

// 后台只使用已保存的调用凭证读取目录，不向站点申请获取密钥。
func (s *Server) syncGatewayDirectory(ctx context.Context) {
	rows, err := s.store.List(ctx, gatewayKeyKind, "")
	if err != nil {
		slog.Warn("could not load model directory entries")
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		_, err := s.syncOneDirectory(ctx, row)
		if err != nil && !errors.Is(err, ErrConflict) && ctx.Err() == nil {
			slog.Warn("could not save model directory check", "key_id", row.ID)
		}
	}
}

func (s *Server) probeGatewayKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in keyCheckInput
	if err := decode(r, &in); err != nil {
		problem(w, err)
		return
	}
	in.Model = strings.TrimSpace(in.Model)
	if in.Model == "" || len(in.Model) > 256 {
		keyIssue(w, http.StatusBadRequest, "model_required")
		return
	}
	key, secret, err := s.resolveGatewayKey(ctx, r.PathValue("key_id"), func(k GatewayKey) error {
		if k.awaitingProbeReview() {
			return issue(409, "probe_pending", "请先核对定时补测的账单，避免重复计费")
		}
		return s.validateProbeModel(ctx, k, in.Model)
	})
	if err != nil {
		problem(w, err)
		return
	}
	protocol := checkProtocol(key, in.Protocol)
	if !protocolAllowed(protocol) {
		keyIssue(w, http.StatusBadRequest, "invalid_gateway_protocol")
		return
	}
	current, err := s.measureManualProbe(ctx, key, secret, ProbeSchedule{Protocol: protocol, Model: in.Model})
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, current)
}

func (s *Server) syncOneDirectory(ctx context.Context, row Record) (bool, error) {
	if len(row.Secret) == 0 {
		return false, nil
	}
	key, err := keyRecord(row)
	protocol := checkProtocol(key, "")
	if err != nil || !activeGatewayKey(key, time.Now()) || !protocolAllowed(protocol) {
		return false, nil
	}
	if key.SiteID != "" {
		site, _, err := s.loadSite(ctx, key.SiteID)
		if err != nil || !site.Poll {
			return false, nil
		}
	}
	secret, err := s.store.OpenSecret(row)
	if err != nil {
		return false, nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	s.refreshGatewayDirectory(checkCtx, &key, string(secret), protocol)
	cancel()
	_, err = s.mergeGatewayKey(ctx, row, func(current *GatewayKey) error {
		if current.Endpoint != key.Endpoint || current.GroupID != key.GroupID ||
			checkProtocol(*current, "") != protocol || current.KeyHint != key.KeyHint ||
			(current.CheckedAt != nil && current.CheckedAt.After(*key.CheckedAt)) {
			return ErrConflict
		}
		current.DirectoryStatus, current.CheckedAt = key.DirectoryStatus, key.CheckedAt
		current.DirectoryLatencyMS, current.Protocol = key.DirectoryLatencyMS, key.Protocol
		if key.DirectoryStatus == "ok" {
			current.Models, current.DirectorySyncedAt = key.Models, key.DirectorySyncedAt
		}
		return nil
	})

	return key.DirectoryStatus == "ok", err
}
