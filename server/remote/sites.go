package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Session struct {
	AccessToken  string          `json:"access_token"`
	RefreshToken string          `json:"refresh_token"`
	TempToken    string          `json:"temp_token"`
	Requires2FA  bool            `json:"requires_2fa"`
	ExpiresIn    int             `json:"expires_in"`
	User         json.RawMessage `json:"user"`
}

func (c *Client) BaseURL() string { return c.base.String() }

func (c *Client) GatewayURL() string { return c.gateway.String() }

// 仅查询面板的公开设置，不携带用户或管理员凭证。旧版面板可能没有这个字段。
type LoginRequirements struct {
	Turnstile   bool `json:"turnstile_enabled"`
	BackendMode bool `json:"backend_mode_enabled"`
}

func (c *Client) LoginRequirements(ctx context.Context) (LoginRequirements, error) {
	if c.kind != KindSub2API {
		return LoginRequirements{}, &Error{Kind: "unsupported"}
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	raw, err := c.Call(ctx, Auth{}, http.MethodGet, "/api/v1/settings/public", nil)
	if err != nil {
		return LoginRequirements{}, err
	}
	var settings struct {
		Enabled     *bool `json:"turnstile_enabled"`
		BackendMode bool  `json:"backend_mode_enabled"`
	}
	if json.Unmarshal(raw, &settings) != nil || settings.Enabled == nil {
		return LoginRequirements{}, &Error{Kind: "unsupported"}
	}
	return LoginRequirements{Turnstile: *settings.Enabled, BackendMode: settings.BackendMode}, nil
}

func (c *Client) Login(ctx context.Context, email, password, turnstile string) (Session, error) {
	turnstile = strings.TrimSpace(turnstile)
	if turnstile == "" {
		// 只在确认需要验证时拦截。设置接口不可用时仍兼容原来的密码登录。
		if settings, err := c.LoginRequirements(ctx); err == nil && settings.Turnstile {
			return Session{}, &Error{Kind: "turnstile_required"}
		}
	}
	payload := map[string]string{"email": email, "password": password}
	if turnstile != "" {
		payload["turnstile_token"] = turnstile
	}
	return c.session(ctx, "login", payload)
}

func (c *Client) LoginTOTP(ctx context.Context, tempToken, code string) (Session, error) {
	return c.session(ctx, "login/2fa", map[string]string{"temp_token": tempToken, "totp_code": code})
}

func (c *Client) Refresh(ctx context.Context, token string) (Session, error) {
	return c.session(ctx, "refresh", map[string]string{"refresh_token": token})
}

func (c *Client) session(ctx context.Context, operation string, payload map[string]string) (Session, error) {
	var session Session
	if c.kind != KindSub2API {
		return session, &Error{Kind: "unsupported"}
	}
	raw, err := c.Call(ctx, Auth{}, http.MethodPost, "/api/v1/auth/"+operation, payload)
	if err != nil {
		return session, err
	}
	if err := json.Unmarshal(raw, &session); err != nil ||
		(session.Requires2FA && session.TempToken == "" || !session.Requires2FA && session.AccessToken == "") {
		return Session{}, &Error{Kind: "malformed"}
	}
	return session, nil
}

func (c *Client) Profile(ctx context.Context, auth Auth) (json.RawMessage, error) {
	if c.kind == KindSub2API {
		return c.Call(ctx, auth, http.MethodGet, "/api/v1/user/profile", nil)
	}
	return c.Call(ctx, auth, http.MethodGet, "/api/user/self", nil)
}

func (c *Client) Groups(ctx context.Context, auth Auth) (json.RawMessage, error) {
	if c.kind == KindSub2API {
		return c.Call(ctx, auth, http.MethodGet, "/api/v1/groups/available", nil)
	}
	return c.Call(ctx, auth, http.MethodGet, "/api/user/self/groups", nil)
}

// GroupModels reports management-side catalog availability. GatewayModels is the
// separate check for models actually advertised to a specific inference key.
func (c *Client) GroupModels(ctx context.Context, auth Auth, group string) ([]string, error) {
	switch c.kind {
	case KindSub2API:
		return c.sub2GroupModels(ctx, auth, group)
	case KindNewAPI:
		if c.legacy && group != "" {
			return c.legacyNewAPIGroupModels(ctx, auth, group)
		}
		target := "/api/user/models"
		if group != "" {
			target += "?" + url.Values{"group": {group}}.Encode()
		}
		raw, err := c.Call(ctx, auth, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		var ids []string
		if err := json.Unmarshal(raw, &ids); err != nil {
			return nil, &Error{Kind: "malformed"}
		}
		return modelIDs(ids), nil
	default:
		return nil, &Error{Kind: "unsupported"}
	}
}

// GroupCatalog fetches each backend's model catalog efficiently. Returned
// groups are the requested groups for which the backend provided evidence.
func (c *Client) GroupCatalog(ctx context.Context, auth Auth, groups []string) (map[string][]string, error) {
	if len(groups) > 100 {
		return nil, &Error{Kind: "page_limit"}
	}
	wanted := make(map[string]bool, len(groups))
	for _, group := range groups {
		wanted[group] = true
	}
	out := make(map[string][]string)
	if len(wanted) == 0 {
		return out, nil
	}
	switch {
	case c.kind == KindSub2API:
		plaza, err := c.sub2ModelCatalog(ctx, auth)
		if err != nil {
			return nil, err
		}
		for group, models := range plaza {
			if wanted[group] {
				out[group] = models
			}
			if wanted[""] {
				out[""] = append(out[""], models...)
			}
		}
	case c.kind == KindNewAPI && c.legacy:
		if wanted[""] {
			ids, err := c.GroupModels(ctx, auth, "")
			if err != nil {
				return nil, err
			}
			out[""] = ids
			delete(wanted, "")
		}
		if len(wanted) == 0 {
			return out, nil
		}
		catalog, err := c.legacyNewAPIModelCatalog(ctx, auth)
		if err != nil {
			return out, err
		}
		for group := range wanted {
			if group != "auto" {
				out[group] = append(append([]string{}, catalog[group]...), catalog["all"]...)
			}
		}
	case c.kind == KindNewAPI:
		var lastErr error
		for _, group := range modelIDs(groups) {
			ids, err := c.GroupModels(ctx, auth, group)
			if err != nil {
				lastErr = err
				continue
			}
			out[group] = ids
		}
		if wanted[""] {
			ids, err := c.GroupModels(ctx, auth, "")
			if err != nil {
				lastErr = err
			} else {
				out[""] = ids
			}
		}
		return out, lastErr
	default:
		return nil, &Error{Kind: "unsupported"}
	}
	for group, models := range out {
		out[group] = modelIDs(models)
	}
	return out, nil
}

func (c *Client) sub2GroupModels(ctx context.Context, auth Auth, group string) ([]string, error) {
	catalog, err := c.GroupCatalog(ctx, auth, []string{group})
	if err != nil {
		return nil, err
	}
	models, exists := catalog[group]
	if !exists && group != "" {
		return nil, &Error{Kind: "unsupported"}
	}
	if models == nil {
		models = []string{}
	}
	return models, nil
}

func (c *Client) sub2ModelCatalog(ctx context.Context, auth Auth) (map[string][]string, error) {
	raw, err := c.Call(ctx, auth, http.MethodGet, "/api/v1/model-plaza", nil)
	if err != nil {
		return nil, err
	}
	var plaza struct {
		Groups []struct {
			ID     int64 `json:"id"`
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(raw, &plaza); err != nil || plaza.Groups == nil {
		return nil, &Error{Kind: "malformed"}
	}
	out := make(map[string][]string, len(plaza.Groups))
	for _, row := range plaza.Groups {
		id := strconv.FormatInt(row.ID, 10)
		out[id] = []string{}
		for _, model := range row.Models {
			out[id] = append(out[id], model.Name)
		}
	}
	return out, nil
}

func (c *Client) legacyNewAPIGroupModels(ctx context.Context, auth Auth, group string) ([]string, error) {
	catalog, err := c.GroupCatalog(ctx, auth, []string{group})
	if err != nil {
		return nil, err
	}
	models, exists := catalog[group]
	if !exists {
		return nil, &Error{Kind: "unsupported"}
	}
	return models, nil
}

func (c *Client) legacyNewAPIModelCatalog(ctx context.Context, auth Auth) (map[string][]string, error) {
	// Legacy GET /api/user/models returns the union of all visible groups.
	// Use the pricing catalog's group data for its advertised associations.
	raw, err := c.newAPIPriceBody(ctx, auth)
	if err != nil {
		return nil, err
	}
	var prices struct {
		Data []struct {
			Name   string   `json:"model_name"`
			Groups []string `json:"enable_groups"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &prices); err != nil || prices.Data == nil {
		return nil, &Error{Kind: "malformed"}
	}
	out := make(map[string][]string)
	for _, price := range prices.Data {
		for _, group := range price.Groups {
			out[group] = append(out[group], price.Name)
		}
	}
	return out, nil
}

type PricingData struct {
	Raw      json.RawMessage
	Status   json.RawMessage
	Groups   json.RawMessage
	Channels json.RawMessage
}

func (c *Client) Pricing(ctx context.Context, auth Auth) (PricingData, error) {
	var out PricingData
	var err error
	switch c.kind {
	case KindSub2API:
		out.Raw, err = c.Call(ctx, auth, http.MethodGet, "/api/v1/model-plaza", nil)
		if err != nil && auth.Token != "" {
			var unsupported *Error
			if !errors.As(err, &unsupported) || unsupported.Kind != "unsupported" {
				return PricingData{}, err
			}
			out.Channels, err = c.Call(ctx, auth, http.MethodGet, "/api/v1/channels/available", nil)
		}
		if err == nil && auth.Token != "" {
			out.Groups, err = c.Call(ctx, auth, http.MethodGet, "/api/v1/groups/rates", nil)
			var unsupported *Error
			if (len(out.Raw) != 0 || len(out.Channels) != 0) && errors.As(err, &unsupported) && unsupported.Kind == "unsupported" {
				// 倍率表缺失时，广场只用明确的账号倍率，渠道报价始终仅供参考。
				err = nil
			}
		}
	case KindNewAPI:
		out.Raw, err = c.newAPIPriceBody(ctx, auth)
		if err == nil {
			out.Status, err = c.Call(ctx, auth, http.MethodGet, "/api/status", nil)
		}
		if err == nil {
			out.Groups, err = c.Groups(ctx, auth)
		}
	default:
		err = &Error{Kind: "unsupported"}
	}
	if err != nil {
		return PricingData{}, err
	}
	return out, nil
}

func (c *Client) newAPIPriceBody(ctx context.Context, auth Auth) (json.RawMessage, error) {
	raw, status, err := c.managerRequest(ctx, auth, http.MethodGet, "/api/pricing", nil, "")
	if err != nil {
		return nil, err
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Success == nil {
		return nil, &Error{Status: status, Kind: "malformed"}
	}
	if env.failed() {
		return nil, responseError(status, raw)
	}
	return raw, nil
}

func modelIDs(input []string) []string {
	out := make([]string, 0, len(input))
	seen := make(map[string]struct{}, len(input))
	for _, id := range input {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; !exists {
			out = append(out, id)
			seen[id] = struct{}{}
		}
	}
	slices.Sort(out)
	return out
}
