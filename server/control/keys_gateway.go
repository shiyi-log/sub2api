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
		key.MetadataAt = &now
	}
	_, secret, err := s.loadGatewayKey(ctx, key.ID)
	row.Secret = nil
	if err != nil {
		key.DirectoryStatus = keyErrorKind(err)
		key.CheckedAt = &now
	} else {
		s.refreshGatewayDirectory(ctx, &key, secret, protocol)
		row.Secret = []byte(secret)
		key.KeyHint = maskGatewayKey(secret)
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
	client, err := s.keyGateway(*key)
	if err != nil {
		key.DirectoryStatus = keyErrorKind(err)
		return
	}
	models, err := client.GatewayModels(ctx, secret, protocol)
	if err != nil {
		key.DirectoryStatus = keyErrorKind(err)
		return
	}
	key.DirectoryStatus = "ok"
	key.Models = models
	key.Protocol = protocol
}

// syncGatewayDirectory uses previously vaulted gateway credentials only.
// It refreshes model discovery without making a billed inference request.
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
		if len(row.Secret) == 0 {
			continue
		}
		key, err := keyRecord(row)
		if err != nil || !key.Enabled || !protocolAllowed(key.Protocol) {
			continue
		}
		if key.SiteID != "" {
			site, _, err := s.loadSite(ctx, key.SiteID)
			if err != nil || !site.Poll {
				continue
			}
		}
		secret, err := s.store.OpenSecret(row)
		if err != nil {
			continue
		}
		checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		s.refreshGatewayDirectory(checkCtx, &key, string(secret), key.Protocol)
		cancel()
		row.Secret = nil
		row.Data = jsonData(key)
		if _, err = s.store.Update(ctx, row); err != nil && !errors.Is(err, ErrConflict) {
			slog.Warn("could not save model directory check", "key_id", key.ID)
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
	key, secret, err := s.loadGatewayKey(ctx, r.PathValue("key_id"))
	if err != nil {
		problem(w, err)
		return
	}
	protocol := checkProtocol(key, in.Protocol)
	if !protocolAllowed(protocol) {
		keyIssue(w, http.StatusBadRequest, "invalid_gateway_protocol")
		return
	}
	client, err := s.keyGateway(key)
	if err != nil {
		problem(w, err)
		return
	}
	status := "ok"
	if err := client.Probe(ctx, secret, protocol, in.Model); err != nil {
		status = keyErrorKind(err)
	}
	row, err := s.store.Get(ctx, gatewayKeyKind, key.ID)
	if err != nil {
		problem(w, err)
		return
	}
	current, err := keyRecord(row)
	if err != nil {
		problem(w, err)
		return
	}
	if current.Endpoint != key.Endpoint || current.GroupID != key.GroupID {
		keyIssue(w, http.StatusConflict, "key_changed_during_probe")
		return
	}
	now := time.Now().UTC()
	current.ProbeStatus = status
	current.ProbedModel = in.Model
	current.ProbedAt = &now
	row.Data = jsonData(current)
	row.Secret = nil
	if _, err = s.store.Update(ctx, row); err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "key.probe", key.SiteID, key.ID, status)
	reply(w, http.StatusOK, current)
}
