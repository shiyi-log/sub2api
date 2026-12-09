package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Key struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	GroupID   string     `json:"group_id"`
	Status    string     `json:"status"`
	Enabled   bool       `json:"enabled"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Quota     *float64   `json:"quota,omitempty"`
	UsedQuota *float64   `json:"used_quota,omitempty"`
	QuotaUnit string     `json:"quota_unit"`
	Unlimited bool       `json:"unlimited"`
	Secret    string     `json:"-"`
}

type KeyInput struct {
	Name        *string    `json:"name,omitempty"`
	GroupID     *string    `json:"group_id,omitempty"`
	Enabled     *bool      `json:"enabled,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	ClearExpiry bool       `json:"clear_expiry,omitempty"`
	Quota       *float64   `json:"quota,omitempty"`
	Unlimited   *bool      `json:"unlimited,omitempty"`
}

func (c *Client) keyPath() string {
	if c.kind == KindSub2API {
		return "/api/v1/keys"
	}
	return "/api/token/"
}

func (c *Client) ListKeys(ctx context.Context, auth Auth) ([]Key, error) {
	if c.kind != KindSub2API && c.kind != KindNewAPI {
		return nil, &Error{Kind: "unsupported"}
	}
	const pageSize = 100
	const maxPages = 100
	keyPageParam := "page"
	if c.kind == KindNewAPI {
		keyPageParam = "p"
	}
	list := make([]Key, 0)
	seen := make(map[string]bool)
	for page := 1; page <= maxPages; page++ {
		target := fmt.Sprintf("%s?%s=%d&page_size=%d", c.keyPath(), keyPageParam, page, pageSize)
		raw, err := c.Call(ctx, auth, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		var data struct {
			Items    []json.RawMessage `json:"items"`
			Total    *int              `json:"total"`
			Pages    int               `json:"pages"`
			PageSize int               `json:"page_size"`
		}
		if err := json.Unmarshal(raw, &data); err != nil || data.Items == nil && data.Total == nil ||
			data.Total != nil && *data.Total < 0 {
			return nil, &Error{Kind: "malformed"}
		}
		for _, item := range data.Items {
			key, err := c.decodeKey(item)
			if err != nil {
				return nil, err
			}
			if seen[key.ID] {
				return nil, &Error{Kind: "conflict"}
			}
			seen[key.ID] = true
			key.Secret = ""
			list = append(list, key)
		}
		limit := min(pageSize, data.PageSize)
		if limit <= 0 {
			limit = pageSize
		}
		switch {
		case data.Total != nil:
			if len(list) == *data.Total {
				return list, nil
			}
			if len(list) > *data.Total || data.Pages > 0 && page >= data.Pages {
				return nil, &Error{Kind: "conflict"}
			}
		case data.Pages > 0 && page >= data.Pages:
			return list, nil
		case data.Pages == 0 && len(data.Items) < limit:
			return list, nil
		}
		if len(data.Items) == 0 {
			return nil, &Error{Kind: "conflict"}
		}
	}
	return nil, &Error{Kind: "page_limit"}
}

func (c *Client) GetKey(ctx context.Context, auth Auth, id string) (Key, error) {
	raw, err := c.readKey(ctx, auth, id)
	if err != nil {
		return Key{}, err
	}
	key, err := c.decodeKey(raw)
	key.Secret = ""
	return key, err
}

func (c *Client) readKey(ctx context.Context, auth Auth, id string) (json.RawMessage, error) {
	if !validID(id) {
		return nil, &Error{Kind: "invalid_input"}
	}
	raw, err := c.Call(ctx, auth, http.MethodGet, strings.TrimRight(c.keyPath(), "/")+"/"+id, nil)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil, &Error{Status: e.Status, Kind: "not_found"}
	}
	return raw, err
}

func (c *Client) FindKeyByName(ctx context.Context, auth Auth, name string) (Key, error) {
	keys, err := c.ListKeys(ctx, auth)
	if err != nil {
		return Key{}, err
	}
	var match Key
	for _, key := range keys {
		if key.Name == name {
			if match.ID != "" {
				return Key{}, &Error{Kind: "uncertain"}
			}
			match = key
		}
	}
	if match.ID == "" {
		return Key{}, &Error{Status: http.StatusNotFound, Kind: "not_found"}
	}
	return match, nil
}

// NewAPIKeyName gives a create operation a stable remote name that can be
// looked up after a lost reply. Both supported management APIs use this name.
func NewAPIKeyName(name, operationID string) string {
	sum := sha256.Sum256([]byte(operationID))
	suffix := "-" + hex.EncodeToString(sum[:6])
	base := strings.TrimSpace(name)
	for len(base) > 30-len(suffix) {
		_, size := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-size]
	}
	if base == "" {
		base = "key"
	}
	return base + suffix
}

func (c *Client) CreateKey(ctx context.Context, auth Auth, input KeyInput, operationID string) (Key, error) {
	if err := c.validateKeyInput(input); err != nil {
		return Key{}, err
	}
	if input.Name == nil || operationID == "" {
		return Key{}, &Error{Kind: "invalid_input"}
	}
	name := NewAPIKeyName(*input.Name, operationID)
	input.Name = &name
	if c.kind == KindNewAPI {
		return c.createNewAPIKey(ctx, auth, input)
	}
	payload := sub2KeyPayload(input)
	delete(payload, "status")
	delete(payload, "expires_at")
	if input.GroupID != nil && *input.GroupID == "" {
		delete(payload, "group_id")
	}
	if input.ExpiresAt != nil {
		until := time.Until(*input.ExpiresAt)
		if until <= 0 {
			return Key{}, &Error{Kind: "invalid_input"}
		}
		payload["expires_in_days"] = int(math.Ceil(until.Hours() / 24))
	}
	raw, err := c.CallWithIdempotency(ctx, auth, http.MethodPost, c.keyPath(), payload, operationID)
	if err != nil {
		return Key{}, unknownWrite(err)
	}
	key, err := c.decodeKey(raw)
	if err != nil {
		return Key{}, &Error{Kind: "uncertain"}
	}
	if input.ExpiresAt != nil || input.Enabled != nil && !*input.Enabled {
		result, err := c.UpdateKey(ctx, auth, key.ID, KeyInput{ExpiresAt: input.ExpiresAt, Enabled: input.Enabled})
		if err != nil {
			return Key{}, &Error{Kind: "uncertain"}
		}
		result.Secret = key.Secret
		return result, nil
	}
	return key, nil
}

func (c *Client) createNewAPIKey(ctx context.Context, auth Auth, input KeyInput) (Key, error) {
	_, err := c.FindKeyByName(ctx, auth, *input.Name)
	if err == nil {
		return Key{}, &Error{Kind: "uncertain"}
	}
	var remoteError *Error
	if !errors.As(err, &remoteError) || remoteError.Kind != "not_found" {
		return Key{}, err
	}
	payload := map[string]any{"unlimited_quota": input.Quota == nil, "expired_time": -1}
	newAPIKeyFields(payload, input)
	if _, err := c.Call(ctx, auth, http.MethodPost, c.keyPath(), payload); err != nil {
		return Key{}, unknownWrite(err)
	}
	key, err := c.FindKeyByName(ctx, auth, *input.Name)
	if err != nil {
		return Key{}, &Error{Kind: "uncertain"}
	}
	if input.Enabled != nil && !*input.Enabled {
		key, err = c.UpdateKey(ctx, auth, key.ID, KeyInput{Enabled: input.Enabled})
		if err != nil {
			return Key{}, &Error{Kind: "uncertain"}
		}
	}
	return key, nil
}

func (c *Client) UpdateKey(ctx context.Context, auth Auth, id string, input KeyInput) (Key, error) {
	if err := c.validateKeyInput(input); err != nil {
		return Key{}, err
	}
	if !validID(id) {
		return Key{}, &Error{Kind: "invalid_input"}
	}
	if c.kind == KindNewAPI {
		return c.updateNewAPIKey(ctx, auth, id, input)
	}
	if input.GroupID != nil && *input.GroupID == "" {
		return Key{}, &Error{Kind: "unsupported"}
	}
	payload := sub2KeyPayload(input)
	if len(payload) == 0 {
		return c.GetKey(ctx, auth, id)
	}
	raw, err := c.Call(ctx, auth, http.MethodPut, c.keyPath()+"/"+id, payload)
	if err != nil {
		return Key{}, unknownWrite(err)
	}
	key, err := c.decodeKey(raw)
	if err != nil {
		return Key{}, &Error{Kind: "uncertain"}
	}
	key.Secret = ""
	return key, nil
}

func (c *Client) updateNewAPIKey(ctx context.Context, auth Auth, id string, input KeyInput) (Key, error) {
	number, _ := strconv.ParseInt(id, 10, 64)
	payload := make(map[string]any)
	newAPIKeyFields(payload, input)
	wrote := false
	if len(payload) > 0 {
		raw, err := c.readKey(ctx, auth, id)
		if err != nil {
			return Key{}, err
		}
		var current map[string]json.RawMessage
		if err := json.Unmarshal(raw, &current); err != nil {
			return Key{}, &Error{Kind: "malformed"}
		}
		// PUT replaces several fields. Merge only the fields that the remote
		// version declares writable and preserve all unchanged restrictions.
		for _, field := range []string{
			"name", "expired_time", "remain_quota", "unlimited_quota",
			"model_limits_enabled", "model_limits", "allow_ips", "group",
			"cross_group_retry", "allow_user_quota_query",
		} {
			if value, exists := current[field]; exists && payload[field] == nil {
				payload[field] = value
			}
		}
		// Omitting auto_groups retains the current custom order if group is auto.
		payload["id"] = number
		if _, err := c.Call(ctx, auth, http.MethodPut, c.keyPath(), payload); err != nil {
			return Key{}, unknownWrite(err)
		}
		wrote = true
	}
	if input.Enabled != nil {
		status := 2
		if *input.Enabled {
			status = 1
		}
		payload := map[string]any{"id": number, "status": status}
		if _, err := c.Call(ctx, auth, http.MethodPut, c.keyPath()+"?status_only=true", payload); err != nil {
			if wrote {
				return Key{}, &Error{Kind: "uncertain"}
			}
			return Key{}, unknownWrite(err)
		}
		wrote = true
	}
	key, err := c.GetKey(ctx, auth, id)
	if err != nil && wrote {
		return Key{}, &Error{Kind: "uncertain"}
	}
	return key, err
}

func (c *Client) RevealKey(ctx context.Context, auth Auth, id string) (string, error) {
	if !validID(id) {
		return "", &Error{Kind: "invalid_input"}
	}
	if c.kind == KindGateway {
		return "", &Error{Kind: "unsupported"}
	}
	var key string
	if c.kind == KindSub2API {
		raw, err := c.readKey(ctx, auth, id)
		if err != nil {
			return "", err
		}
		result, err := c.decodeKey(raw)
		if err != nil {
			return "", err
		}
		key = result.Secret
	} else {
		raw, err := c.Call(ctx, auth, http.MethodPost, c.keyPath()+id+"/key", nil)
		if err != nil {
			return "", err
		}
		var result struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return "", &Error{Kind: "malformed"}
		}
		key = result.Key
		if key != "" && !strings.HasPrefix(key, "sk-") {
			key = "sk-" + key
		}
	}
	if key == "" || strings.ContainsAny(key, "* \t\r\n") {
		return "", &Error{Kind: "malformed"}
	}
	return key, nil
}

func validID(id string) bool {
	number, err := strconv.ParseInt(id, 10, 64)
	return err == nil && number > 0 && strconv.FormatInt(number, 10) == id
}

func (c *Client) validateKeyInput(input KeyInput) error {
	if c.kind != KindSub2API && c.kind != KindNewAPI {
		return &Error{Kind: "unsupported"}
	}
	if input.Name != nil && (strings.TrimSpace(*input.Name) == "" ||
		len(*input.Name) > 50 || !utf8.ValidString(*input.Name)) ||
		input.ExpiresAt != nil && (input.ClearExpiry || input.ExpiresAt.Unix() <= 0) ||
		input.Quota != nil && (math.IsNaN(*input.Quota) || math.IsInf(*input.Quota, 0) || *input.Quota < 0) ||
		input.Unlimited != nil && *input.Unlimited && input.Quota != nil && *input.Quota != 0 ||
		input.Unlimited != nil && !*input.Unlimited && c.kind == KindSub2API &&
			(input.Quota == nil || *input.Quota <= 0) {
		return &Error{Kind: "invalid_input"}
	}
	if input.Quota != nil && c.kind == KindNewAPI && (*input.Quota > 1<<53 || math.Trunc(*input.Quota) != *input.Quota) {
		return &Error{Kind: "invalid_input"}
	}
	if input.GroupID != nil && (len(*input.GroupID) > 128 || c.kind == KindSub2API &&
		(*input.GroupID != "" && !validID(*input.GroupID))) {
		return &Error{Kind: "invalid_input"}
	}
	return nil
}

func sub2KeyPayload(input KeyInput) map[string]any {
	payload := make(map[string]any)
	if input.Name != nil {
		payload["name"] = strings.TrimSpace(*input.Name)
	}
	if input.GroupID != nil {
		group, _ := strconv.ParseInt(*input.GroupID, 10, 64)
		payload["group_id"] = group
	}
	if input.Quota != nil {
		payload["quota"] = *input.Quota
	}
	if input.Unlimited != nil && *input.Unlimited {
		payload["quota"] = 0
	}
	if input.Enabled != nil {
		status := "inactive"
		if *input.Enabled {
			status = "active"
		}
		payload["status"] = status
	}
	if input.ExpiresAt != nil {
		payload["expires_at"] = input.ExpiresAt.Format(time.RFC3339Nano)
	}
	if input.ClearExpiry {
		payload["expires_at"] = ""
	}
	return payload
}

func newAPIKeyFields(payload map[string]any, input KeyInput) {
	if input.Name != nil {
		payload["name"] = strings.TrimSpace(*input.Name)
	}
	if input.GroupID != nil {
		payload["group"] = *input.GroupID
	}
	if input.Quota != nil {
		payload["remain_quota"] = int64(*input.Quota)
		payload["unlimited_quota"] = false
	}
	if input.Unlimited != nil {
		payload["unlimited_quota"] = *input.Unlimited
	}
	if input.ExpiresAt != nil {
		payload["expired_time"] = input.ExpiresAt.Unix()
	}
	if input.ClearExpiry {
		payload["expired_time"] = -1
	}
}

func (c *Client) decodeKey(raw json.RawMessage) (Key, error) {
	if c.kind == KindSub2API {
		var s2 struct {
			ID        int64      `json:"id"`
			Key       string     `json:"key"`
			Name      string     `json:"name"`
			Status    string     `json:"status"`
			GroupID   *int64     `json:"group_id"`
			Quota     *float64   `json:"quota"`
			QuotaUsed *float64   `json:"quota_used"`
			ExpiresAt *time.Time `json:"expires_at"`
		}
		if err := json.Unmarshal(raw, &s2); err != nil || s2.ID <= 0 || s2.Status == "" {
			return Key{}, &Error{Kind: "malformed"}
		}
		key := Key{ID: strconv.FormatInt(s2.ID, 10), Name: html.UnescapeString(s2.Name), Secret: s2.Key,
			Status: s2.Status, Enabled: s2.Status == "active", ExpiresAt: s2.ExpiresAt,
			Quota: s2.Quota, UsedQuota: s2.QuotaUsed, QuotaUnit: "usd",
			Unlimited: s2.Quota != nil && *s2.Quota == 0}
		if s2.GroupID != nil && *s2.GroupID > 0 {
			key.GroupID = strconv.FormatInt(*s2.GroupID, 10)
		}
		key.deriveState()
		return key, nil
	}
	var record struct {
		ID          int64    `json:"id"`
		Name        string   `json:"name"`
		Status      int      `json:"status"`
		Group       string   `json:"group"`
		RemainQuota *float64 `json:"remain_quota"`
		UsedQuota   *float64 `json:"used_quota"`
		Unlimited   bool     `json:"unlimited_quota"`
		ExpiredTime int64    `json:"expired_time"`
	}
	if err := json.Unmarshal(raw, &record); err != nil || record.ID <= 0 || record.Status == 0 {
		return Key{}, &Error{Kind: "malformed"}
	}
	code := record.Status
	status := map[int]string{1: "active", 2: "inactive", 3: "expired", 4: "quota_exhausted"}[code]
	if status == "" {
		status = "unknown"
	}
	key := Key{ID: strconv.FormatInt(record.ID, 10), Name: record.Name, GroupID: record.Group,
		Status: status, Enabled: code == 1, Quota: record.RemainQuota, UsedQuota: record.UsedQuota,
		QuotaUnit: "quota", Unlimited: record.Unlimited}
	if record.ExpiredTime > 0 {
		expiry := time.Unix(record.ExpiredTime, 0).UTC()
		key.ExpiresAt = &expiry
	}
	key.deriveState()
	return key, nil
}

func (key *Key) deriveState() {
	if !key.Enabled {
		return
	}
	if key.ExpiresAt != nil && !time.Now().Before(*key.ExpiresAt) {
		key.Status, key.Enabled = "expired", false
		return
	}
	if key.Unlimited || key.Quota == nil {
		return
	}
	if key.QuotaUnit == "quota" && *key.Quota <= 0 ||
		key.QuotaUnit == "usd" && key.UsedQuota != nil && *key.Quota <= *key.UsedQuota {
		key.Status, key.Enabled = "quota_exhausted", false
	}
}

func unknownWrite(err error) error {
	var remoteError *Error
	if errors.As(err, &remoteError) {
		switch remoteError.Kind {
		case "network", "upstream", "malformed":
			return &Error{Status: remoteError.Status, Kind: "uncertain"}
		}
	}
	return err
}
