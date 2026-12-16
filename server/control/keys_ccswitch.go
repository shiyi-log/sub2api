package control

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"sub2api-manager/server/ccswitch"
	"sub2api-manager/server/remote"
)

type ccImportInput struct {
	Link   string `json:"link"`
	SiteID string `json:"site_id,omitempty"`
}

func (s *Server) readCCProvider(r *http.Request) (GatewayKey, string, error) {
	var in ccImportInput
	if err := decode(r, &in); err != nil {
		return GatewayKey{}, "", err
	}
	item, err := ccswitch.Parse(in.Link)
	if err != nil {
		return GatewayKey{}, "", err
	}
	key := GatewayKey{SiteID: in.SiteID, Name: item.Name, App: item.App, Protocol: item.APIFormat, Endpoint: item.Endpoint,
		Model: item.Model, KeyHint: maskGatewayKey(item.APIKey), Status: "imported", Enabled: true, AvailableSecret: true}
	ctx := r.Context()
	if requestSiteRole(ctx) == externalSite {
		if err := s.validateCCExternalSource(ctx, key); err != nil {
			return GatewayKey{}, "", err
		}
	} else if in.SiteID != "" {
		if _, _, err = s.loadSite(ctx, in.SiteID); err != nil {
			return GatewayKey{}, "", err
		}
	}
	client, err := s.keyGateway(key)
	if err != nil {
		return GatewayKey{}, "", err
	}
	if err := client.ValidateGateway(ctx); err != nil {
		return GatewayKey{}, "", err
	}
	return key, item.APIKey, nil
}

func (s *Server) validateCCExternalSource(ctx context.Context, key GatewayKey) error {
	sites, err := s.sites(ctx)
	if err != nil {
		return err
	}
	return newExternalSources(sites).check(key, false)
}

func providerIssue(w http.ResponseWriter, err error) {
	var upstream *remote.Error
	var invalid *apiIssue
	if errors.As(err, &upstream) || errors.As(err, &invalid) || errors.Is(err, ErrNotFound) {
		problem(w, err)
		return
	}
	keyIssue(w, http.StatusBadRequest, "invalid_provider_link")
}

func (s *Server) previewCCProvider(w http.ResponseWriter, r *http.Request) {
	key, _, err := s.readCCProvider(r)
	if err != nil {
		providerIssue(w, err)
		return
	}
	reply(w, http.StatusOK, key)
}

func (s *Server) importCCProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	key, secret, err := s.readCCProvider(r)
	if err != nil {
		providerIssue(w, err)
		return
	}
	err = s.store.WithLock(ctx, "remote-bindings", func() error {
		if requestSiteRole(ctx) == externalSite {
			if err := s.validateCCExternalSource(ctx, key); err != nil {
				return err
			}
		} else if key.SiteID != "" {
			if _, _, err := s.siteRecord(ctx, key.SiteID, anySite); err != nil {
				return err
			}
		}
		row, err := s.store.Insert(ctx, Record{Kind: gatewayKeyKind, Data: jsonData(key), Secret: []byte(secret)})
		key.ID = row.ID
		key.StoredSecret = true
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "ccswitch.import", key.SiteID, key.ID, "complete")
	reply(w, http.StatusCreated, key)
}

func ccGatewayEndpoint(raw, app, kind string) (string, error) {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Hostname() == "" {
		return "", errors.New("invalid gateway endpoint")
	}
	clean := strings.TrimRight(endpoint.Path, "/")
	for _, suffix := range []string{"/v1", "/v1beta", "/v1beta1"} {
		if strings.HasSuffix(clean, suffix) {
			clean = strings.TrimSuffix(clean, suffix)
			break
		}
	}
	if app == "codex" && kind != "sub2api" {
		// Sub2API's Codex client appends its own version path. Conventional
		// OpenAI compatible gateways specify the full /v1 provider base.
		clean += "/v1"
	}
	endpoint.Path = clean
	endpoint.RawPath = ""
	return endpoint.String(), nil
}

func (s *Server) publishGatewayKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in keyCheckInput
	if err := decode(r, &in); err != nil {
		problem(w, err)
		return
	}
	key, secret, err := s.loadGatewayKey(ctx, r.PathValue("key_id"))
	if err != nil {
		problem(w, err)
		return
	}
	if in.App == "" {
		in.App = key.App
	}
	if in.App == "" {
		keyIssue(w, http.StatusBadRequest, "ccswitch_app_required")
		return
	}
	if in.WebSocket && in.App != "codex" {
		keyIssue(w, http.StatusBadRequest, "unsupported_websocket_client")
		return
	}
	if in.Model == "" {
		in.Model = key.Model
	}
	if in.Protocol == "" {
		switch in.App {
		case "claude":
			in.Protocol = "anthropic"
		case "codex":
			in.Protocol = "openai_responses"
		case "gemini":
			in.Protocol = "gemini_native"
		}
		if key.App == in.App && key.Protocol != "" {
			in.Protocol = key.Protocol
		}
	}
	if !protocolAllowed(in.Protocol) {
		keyIssue(w, http.StatusBadRequest, "invalid_gateway_protocol")
		return
	}
	name, endpoint := key.Name, key.Endpoint
	if key.AccountID != "" {
		site, _, err := s.loadSite(ctx, key.SiteID)
		if err != nil {
			problem(w, err)
			return
		}
		name = site.Name + " · " + key.Name
		endpoint, err = ccGatewayEndpoint(endpoint, in.App, site.Kind)
		if err != nil {
			keyIssue(w, http.StatusBadRequest, "invalid_gateway_endpoint")
			return
		}
	}
	link, err := ccswitch.Build(ccswitch.Provider{Name: name, Endpoint: endpoint, App: in.App, APIFormat: in.Protocol, Model: in.Model, APIKey: secret})
	if err != nil {
		keyIssue(w, http.StatusBadRequest, "ccswitch_provider_settings_invalid")
		return
	}
	if in.App == "codex" {
		if in.Model == "" {
			keyIssue(w, http.StatusBadRequest, "model_required")
			return
		}
		link, err = ccCodexTransport(link, endpoint, in.Model, secret, in.WebSocket)
		if err != nil {
			problem(w, err)
			return
		}
	}
	s.audit(ctx, "ccswitch.export", key.SiteID, key.ID, "complete")
	w.Header().Set("Cache-Control", "no-store")
	reply(w, http.StatusOK, map[string]string{"url": link})
}

func ccCodexTransport(link, endpoint, model, secret string, websocket bool) (string, error) {
	parsed, err := url.Parse(link)
	if err != nil {
		return "", err
	}
	quote := func(s string) string {
		data, _ := json.Marshal(s)
		return strings.ReplaceAll(string(data), "\x7f", "\\u007F")
	}
	config := "model_provider = \"manager\"\n"
	if model != "" {
		config += "model = " + quote(model) + "\n"
	}
	config += "[model_providers.manager]\nname = \"Sub2API Manager\"\nbase_url = " + quote(endpoint) + "\nwire_api = \"responses\"\n"
	config += fmt.Sprintf("supports_websockets = %t\n", websocket)
	config += "requires_openai_auth = false\nexperimental_bearer_token = " + quote(secret) + "\n"
	query := parsed.Query()
	query.Set("configFormat", "json")
	query.Set("config", base64.StdEncoding.EncodeToString(jsonData(map[string]string{"config": config})))
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}
