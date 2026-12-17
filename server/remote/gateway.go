package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type gatewayProtocol struct {
	name    string
	version string
	headers http.Header
}

func protocolHeaders(name, key string) (gatewayProtocol, error) {
	if key == "" || len(key) > 4096 || strings.ContainsAny(key, " \t\r\n\x00") {
		return gatewayProtocol{}, &Error{Kind: "invalid_input"}
	}
	headers := make(http.Header)
	version := "/v1"
	switch name {
	case "openai", "openai_chat", "":
		name = "openai_chat"
		headers.Set("Authorization", "Bearer "+key)
	case "codex", "openai_responses":
		name = "openai_responses"
		headers.Set("Authorization", "Bearer "+key)
	case "claude", "anthropic":
		name = "anthropic"
		headers.Set("X-API-Key", key)
		headers.Set("Anthropic-Version", "2023-06-01")
	case "gemini", "gemini_native":
		name = "gemini_native"
		version = "/v1beta"
		headers.Set("X-Goog-Api-Key", key)
	default:
		return gatewayProtocol{}, &Error{Kind: "unsupported"}
	}
	return gatewayProtocol{name, version, headers}, nil
}

func (c *Client) gatewayBase(spec gatewayProtocol) (*url.URL, string) {
	base := *c.gateway
	// Some CC Switch and self-hosted configs specify the client-level version
	// in their base URL. Preserve the mount while avoiding a doubled version.
	for _, suffix := range []string{"/v1alpha", "/v1beta", "/v1"} {
		if strings.HasSuffix(base.Path, suffix) {
			base.Path = strings.TrimSuffix(base.Path, suffix)
			base.RawPath = "" // Path is already decoded and validated.
			// A native Gemini URL may explicitly use the stable API version.
			if spec.name == "gemini_native" {
				return &base, suffix
			}
			break
		}
	}
	return &base, spec.version
}

// GatewayModels checks the inference key against the configured gateway's
// model listing endpoint. It never performs inference.
func (c *Client) GatewayModels(ctx context.Context, key, protocol string) ([]string, error) {
	spec, err := protocolHeaders(protocol, key)
	if err != nil {
		return nil, err
	}
	base, version := c.gatewayBase(spec)
	target := version + "/models"
	cursor := ""
	pageParam := "pageToken"
	if spec.name == "anthropic" {
		pageParam = "after_id"
	}
	var ids []string
	for i := 0; i < 10; i++ {
		endpoint := target
		if cursor != "" {
			endpoint += "?" + url.Values{pageParam: {cursor}}.Encode()
		}
		raw, status, err := c.exchange(ctx, base, http.MethodGet, endpoint, nil, spec.headers.Clone())
		if err != nil {
			return nil, err
		}
		var models struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Models []struct {
				Name string `json:"name"`
				ID   string `json:"id"`
			} `json:"models"`
			NextPageToken string          `json:"nextPageToken"`
			HasMore       bool            `json:"has_more"`
			LastID        string          `json:"last_id"`
			Error         json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(raw, &models); err != nil {
			return nil, &Error{Status: status, Kind: "malformed"}
		}
		if len(models.Error) > 0 && string(models.Error) != "null" {
			return nil, responseError(status, raw)
		}
		if models.Data == nil && models.Models == nil {
			return nil, &Error{Status: status, Kind: "malformed"}
		}
		for _, entry := range models.Data {
			ids = append(ids, entry.ID)
		}
		for _, entry := range models.Models {
			id := entry.ID
			if id == "" {
				id = strings.TrimPrefix(entry.Name, "models/")
			}
			ids = append(ids, id)
		}
		next := models.NextPageToken
		if models.HasMore {
			// Anthropic paginates using after_id rather than pageToken.
			if spec.name != "anthropic" || models.LastID == "" {
				return nil, &Error{Kind: "page_limit"}
			}
			next = models.LastID
		}
		if next == "" {
			return modelIDs(ids), nil
		}
		if next == cursor || spec.name != "gemini_native" && spec.name != "anthropic" {
			return nil, &Error{Kind: "page_limit"}
		}
		cursor = next
	}
	return nil, &Error{Kind: "page_limit"}
}

var probeMarker = regexp.MustCompile(`^sub2api-manager-probe/[0-9a-f]{32}$`)

// 手动验证使用原网关，不能作为本机补测账单。
func (c *Client) Probe(ctx context.Context, key, protocol, model string) error {
	return c.probe(ctx, key, protocol, model, "")
}

// 定时补测只能使用本机面板同址的推理入口，唯一请求标记供异步核账。
func (c *Client) ProbeLocal(ctx context.Context, token, protocol, model, marker string) error {
	if c.kind != KindSub2API || !c.network.localOnly || c.gateway.String() != c.base.String() {
		return &Error{Kind: "unsupported"}
	}
	if !probeMarker.MatchString(marker) {
		return &Error{Kind: "invalid_input"}
	}
	return c.probe(ctx, token, protocol, model, marker)
}

// 每次只发起一条短文本请求，响应与错误均不回传推理内容。
func (c *Client) probe(ctx context.Context, key, protocol, model, marker string) error {
	spec, err := protocolHeaders(protocol, key)
	if err != nil {
		return err
	}
	if marker != "" {
		spec.headers.Set("User-Agent", marker)
	}
	model = strings.TrimSpace(model)
	if model == "" || len(model) > 256 || strings.ContainsAny(model, "\x00\r\n") {
		return &Error{Kind: "invalid_input"}
	}
	const probeText = "Reply OK."
	base, version := c.gatewayBase(spec)
	payload := map[string]any{"model": model}
	messages := []map[string]string{{"role": "user", "content": probeText}}
	var endpoint, expectedField string
	switch spec.name {
	case "openai_chat":
		endpoint, expectedField = "/chat/completions", "choices"
		payload["messages"] = messages
		payload["max_completion_tokens"] = 16
	case "openai_responses":
		endpoint, expectedField = "/responses", "output"
		payload["input"] = probeText
		payload["max_output_tokens"] = 16
		payload["store"] = false
	case "anthropic":
		endpoint, expectedField = "/messages", "content"
		payload["messages"] = messages
		payload["max_tokens"] = 16
	case "gemini_native":
		model = strings.TrimPrefix(model, "models/")
		if model == "" || model == "." || model == ".." || strings.ContainsAny(model, "/\\?#:%") {
			return &Error{Kind: "invalid_input"}
		}
		endpoint, expectedField = "/models/"+url.PathEscape(model)+":generateContent", "candidates"
		payload = map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]string{"text": probeText}}}},
			"generationConfig": map[string]int{"maxOutputTokens": 16},
		}
	}
	raw, status, err := c.exchange(ctx, base, http.MethodPost, version+endpoint, payload, spec.headers)
	if err != nil {
		return err
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return &Error{Status: status, Kind: "malformed"}
	}
	if field := body["error"]; len(field) > 0 && string(field) != "null" {
		return responseError(status, raw)
	}
	var output []json.RawMessage
	if err := json.Unmarshal(body[expectedField], &output); err != nil || len(output) == 0 {
		return &Error{Status: status, Kind: "malformed"}
	}
	return nil
}
