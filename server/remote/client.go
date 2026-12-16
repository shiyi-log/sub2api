// Package remote speaks the management and inference APIs of configured sites.
package remote

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	KindSub2API = "sub2api"
	KindNewAPI  = "newapi"
	KindGateway = "gateway"

	maxResponseBytes = 8 << 20
)

type Config struct {
	LocalOnly    bool
	Kind         string
	BaseURL      string
	GatewayURL   string
	Legacy       bool
	AllowPrivate []netip.Prefix
}

type Auth struct {
	Token    string
	UserID   int64
	AdminKey bool
}

type Client struct {
	kind    string
	legacy  bool
	base    *url.URL
	gateway *url.URL
	http    *http.Client
	network *networkPolicy
}

type Error struct {
	Status int
	Kind   string
	Code   string
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return e.Kind
	}
	return e.Kind + " (HTTP " + strconv.Itoa(e.Status) + ")"
}

func New(cfg Config) (*Client, error) {
	switch cfg.Kind {
	case KindSub2API, KindNewAPI, KindGateway:
	default:
		return nil, &Error{Kind: "unsupported"}
	}
	if cfg.BaseURL == "" && cfg.Kind == KindGateway {
		cfg.BaseURL = cfg.GatewayURL
	}
	base, err := endpoint(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	gateway := base
	if cfg.GatewayURL != "" {
		gateway, err = endpoint(cfg.GatewayURL)
		if err != nil {
			return nil, err
		}
	}
	allowed := append([]netip.Prefix(nil), cfg.AllowPrivate...)
	gate := &networkPolicy{
		localOnly: cfg.LocalOnly,
		prefixes:  allowed,
		hostPorts: map[string]bool{
			dialAddress(base):    base.Scheme == "https",
			dialAddress(gateway): gateway.Scheme == "https",
		},
	}
	// A mixed HTTP and HTTPS configuration cannot use the same host and port.
	if dialAddress(base) == dialAddress(gateway) && base.Scheme != gateway.Scheme {
		return nil, &Error{Kind: "invalid_address"}
	}
	for _, target := range []*url.URL{base, gateway} {
		if addr, err := netip.ParseAddr(target.Hostname()); err == nil &&
			!gate.usable(addr, target.Scheme == "https") {
			return nil, &Error{Kind: "blocked_address"}
		}
	}
	transport := &http.Transport{
		DialContext:           gate.dial,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 12 * time.Second,
		IdleConnTimeout:       15 * time.Second,
		DisableKeepAlives:     true,
	}
	return &Client{
		kind: cfg.Kind, legacy: cfg.Legacy, base: base, gateway: gateway, network: gate,
		http: &http.Client{
			Transport: transport,
			Timeout:   20 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func endpoint(raw string) (*url.URL, error) {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\\\t\r\n\x00") {
		return nil, &Error{Kind: "invalid_address"}
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		(u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.Contains(raw, "#") || strings.Contains(u.Hostname(), "%") ||
		!validPath(u.Path) {
		return nil, &Error{Kind: "invalid_address"}
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, &Error{Kind: "invalid_address"}
		}
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = strings.TrimRight(u.RawPath, "/")
	return u, nil
}

func validPath(value string) bool {
	if strings.ContainsAny(value, "\\\x00\r\n") || strings.Contains(value, "//") {
		return false
	}
	for part := range strings.SplitSeq(value, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func dialAddress(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

type networkPolicy struct {
	localOnly bool
	prefixes  []netip.Prefix
	hostPorts map[string]bool
}

var awsIPv6Metadata = netip.MustParseAddr("fd00:ec2::254")
var azurePlatformAddress = netip.MustParseAddr("168.63.129.16")

var specialRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func (p *networkPolicy) usable(addr netip.Addr, https bool) bool {
	addr = addr.Unmap()
	if addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() || addr.Zone() != "" ||
		addr == awsIPv6Metadata || addr == azurePlatformAddress {
		return false
	}
	if addr.IsLoopback() || addr.IsPrivate() {
		for _, prefix := range p.prefixes {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}
	if p.localOnly || !https || !addr.IsGlobalUnicast() {
		return false
	}
	for _, block := range specialRanges {
		if block.Contains(addr) {
			return false
		}
	}
	return true
}

// ValidateBase and ValidateGateway are permission checks at time of use. The
// dialer also performs its own check before every connection.
func (c *Client) ValidateBase(ctx context.Context) error {
	_, err := c.network.resolve(ctx, dialAddress(c.base))
	return err
}

func (c *Client) ValidateGateway(ctx context.Context) error {
	_, err := c.network.resolve(ctx, dialAddress(c.gateway))
	return err
}

func (p *networkPolicy) resolve(ctx context.Context, target string) ([]netip.Addr, error) {
	https, exists := p.hostPorts[strings.ToLower(target)]
	if !exists {
		return nil, &Error{Kind: "blocked_address"}
	}
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		return nil, &Error{Kind: "invalid_address"}
	}
	dnsCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupNetIP(dnsCtx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return nil, &Error{Kind: "network"}
	}
	for _, addr := range addresses {
		if !p.usable(addr, https) {
			return nil, &Error{Kind: "blocked_address"}
		}
	}
	return addresses, nil
}

func (p *networkPolicy) dial(ctx context.Context, network, target string) (net.Conn, error) {
	addresses, err := p.resolve(ctx, target)
	if err != nil {
		return nil, err
	}
	_, port, err := net.SplitHostPort(target)
	if err != nil {
		return nil, &Error{Kind: "invalid_address"}
	}
	dialer := net.Dialer{Timeout: 4 * time.Second}
	// Dial the address checked above. Resolving a second time would let DNS
	// change the destination between the policy decision and the connection.
	for _, addr := range addresses {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(addr.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, &Error{Kind: "network"}
}

func relative(base *url.URL, endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.IsAbs() || u.Host != "" || u.Opaque != "" || u.Fragment != "" ||
		!strings.HasPrefix(u.Path, "/") || !validPath(u.Path) {
		return "", &Error{Kind: "invalid_address"}
	}
	result := *base
	result.Path = base.Path + u.Path
	result.RawPath = base.EscapedPath() + u.EscapedPath()
	result.RawQuery = u.RawQuery
	return result.String(), nil
}

func (c *Client) Call(ctx context.Context, auth Auth, method, endpoint string, payload any) (json.RawMessage, error) {
	return c.CallWithIdempotency(ctx, auth, method, endpoint, payload, "")
}

func (c *Client) CallWithIdempotency(ctx context.Context, auth Auth, method, endpoint string, payload any, operationID string) (json.RawMessage, error) {
	raw, status, err := c.managerRequest(ctx, auth, method, endpoint, payload, operationID)
	if err != nil {
		return nil, err
	}
	var result envelope
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, &Error{Status: status, Kind: "malformed"}
	}
	var code *int
	recognized := c.kind == KindSub2API && json.Unmarshal(result.Code, &code) == nil && code != nil ||
		c.kind == KindNewAPI && result.Success != nil
	if !recognized {
		return nil, &Error{Status: status, Kind: "malformed"}
	}
	if result.failed() {
		return nil, responseError(status, raw)
	}
	return result.Data, nil
}

func (c *Client) managerRequest(ctx context.Context, auth Auth, method, endpoint string, payload any, operationID string) (json.RawMessage, int, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, 0, &Error{Kind: "invalid_address"}
	}
	if c.kind == KindGateway || !strings.HasPrefix(parsed.Path, "/api/") || path.Clean(parsed.Path) == "/api" {
		return nil, 0, &Error{Kind: "unsupported"}
	}
	headers := make(http.Header)
	if auth.Token != "" {
		if auth.AdminKey && c.kind == KindSub2API {
			headers.Set("X-API-Key", auth.Token)
		} else {
			headers.Set("Authorization", "Bearer "+auth.Token)
		}
	}
	if c.kind == KindNewAPI && (c.legacy && auth.Token != "" || auth.UserID > 0) {
		if auth.UserID <= 0 {
			return nil, 0, &Error{Kind: "missing_user_id"}
		}
		headers.Set("New-Api-User", strconv.FormatInt(auth.UserID, 10))
	}
	if operationID != "" {
		headers.Set("Idempotency-Key", operationID)
	}
	return c.exchange(ctx, c.base, method, endpoint, payload, headers)
}

func (c *Client) exchange(ctx context.Context, base *url.URL, method, endpoint string, payload any, headers http.Header) (json.RawMessage, int, error) {
	target, err := relative(base, endpoint)
	if err != nil {
		return nil, 0, err
	}
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, &Error{Kind: "invalid_input"}
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, 0, &Error{Kind: "invalid_input"}
	}
	request.Header = headers
	request.Header.Set("Accept", "application/json")
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	classifyTimeout := c.kind == KindGateway || endpoint == "/api/v1/auth/login" || probeMarker.MatchString(request.UserAgent())
	resp, err := c.http.Do(request)
	if err != nil {
		if classifyTimeout && isTimeout(err) {
			return nil, 0, &Error{Kind: "timeout"}
		}
		var controlled *Error
		if errors.As(err, &controlled) {
			return nil, 0, controlled
		}
		return nil, 0, &Error{Kind: "network"}
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if classifyTimeout && (isTimeout(err) || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusGatewayTimeout) {
		return nil, resp.StatusCode, &Error{Status: resp.StatusCode, Kind: "timeout"}
	}
	if err != nil || len(respBody) > maxResponseBytes {
		return nil, resp.StatusCode, &Error{Status: resp.StatusCode, Kind: "malformed"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if c.kind == KindSub2API && resp.StatusCode == http.StatusForbidden && backendModeDenied(respBody) {
			return nil, resp.StatusCode, &Error{Status: resp.StatusCode, Kind: "backend_mode"}
		}
		return nil, resp.StatusCode, responseError(resp.StatusCode, respBody)
	}
	if !json.Valid(respBody) {
		return nil, resp.StatusCode, &Error{Status: resp.StatusCode, Kind: "malformed"}
	}
	return respBody, resp.StatusCode, nil
}

// 用户资料接口可能只返回固定文案，不能把所有 403 都归为后台模式。
func backendModeDenied(body []byte) bool {
	var denied struct {
		Message string          `json:"message"`
		Reason  string          `json:"reason"`
		Code    json.RawMessage `json:"code"`
	}
	if json.Unmarshal(body, &denied) != nil {
		return false
	}
	return denied.Reason == "BACKEND_MODE_ADMIN_ONLY" || string(denied.Code) == `"BACKEND_MODE_ADMIN_ONLY"` ||
		denied.Message == "Backend mode is active. User self-service is disabled."
}

func isTimeout(err error) bool {
	var timed net.Error
	return errors.As(err, &timed) && timed.Timeout()
}

type envelope struct {
	Code    json.RawMessage `json:"code"`
	Success *bool           `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   json.RawMessage `json:"error"`
	Reason  string          `json:"reason"`
}

func (e envelope) failed() bool {
	return e.Success != nil && !*e.Success ||
		len(e.Code) > 0 && bytes.TrimSpace(e.Code)[0] != '"' && string(e.Code) != "0" && string(e.Code) != "true" ||
		len(e.Error) > 0 && string(e.Error) != "null"
}

func responseError(status int, body json.RawMessage) *Error {
	result := &Error{Status: status, Kind: "remote_rejected"}
	switch {
	case status >= 300 && status < 400:
		result.Kind = "redirect"
	case status == http.StatusUnauthorized:
		result.Kind = "authorization"
	case status == http.StatusForbidden:
		result.Kind = "permission"
	case status == http.StatusPaymentRequired:
		result.Kind = "quota"
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		result.Kind = "unsupported"
	case status == http.StatusConflict:
		result.Kind = "conflict"
	case status == http.StatusTooManyRequests:
		result.Kind = "rate_limited"
	case status >= 500:
		result.Kind = "upstream"
	}
	var env envelope
	_ = json.Unmarshal(body, &env)
	var external struct {
		Code string `json:"code"`
		Type string `json:"type"`
	}
	_ = json.Unmarshal(env.Error, &external)
	var topCode string
	_ = json.Unmarshal(env.Code, &topCode)
	// Legacy New API sometimes returns HTTP 200 with auth failures, and does
	// not attach error codes. Match only known official error messages and
	// never echo the untrusted text to the panel.
	if status == http.StatusOK {
		var legacy struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &legacy)
		switch legacy.Message {
		case "无权进行此操作，access token 无效", "用户已被封禁":
			result.Kind = "authorization"
		case "无权进行此操作，权限不足":
			result.Kind = "permission"
		}
	}
	// Only expose known stable codes. Untrusted errors can echo secrets.
	for _, code := range []string{env.Reason, topCode, external.Code, external.Type} {
		kind := ""
		switch strings.ToLower(code) {
		case "turnstile_verification_failed":
			kind = "turnstile_failed"
		case "turnstile_not_configured", "turnstile_invalid_secret_key":
			kind = "turnstile_unavailable"
		case "invalid_credentials":
			kind = "invalid_credential"
		case "api_key_invalid", "invalid_api_key", "invalid_admin_key", "invalid_token", "token_expired", "authentication_error",
			"access_token_expired", "access_token_legacy_retired", "auth_token_expired",
			"auth_session_revoked", "auth_unauthorized":
			kind = "authorization"
		case "permission_denied", "permission_error", "insufficient_permissions",
			"access_token_scope_denied", "access_token_route_undeclared", "auth_session_required":
			kind = "permission"
		case "admin_compliance_ack_required":
			kind = "admin_compliance_required"
		case "insufficient_quota", "quota_exhausted", "quota_exceeded", "billing_hard_limit_reached":
			kind = "quota"
		case "rate_limit_error", "rate_limit_exceeded":
			kind = "rate_limited"
		case "model_not_found", "model_not_supported":
			kind = "model_unavailable"
		}
		if kind != "" {
			result.Kind, result.Code = kind, code
			break
		}
	}
	return result
}
