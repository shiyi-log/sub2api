package remote

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 查询使用北京时间，结束边界不包含在内。两种上游的结束参数都包含边界。
var BillingZone = time.FixedZone("Asia/Shanghai", 8*60*60)

type BillingQuery struct {
	Start, End     time.Time
	Page, PageSize int
}

type BillingPage struct {
	Items    []BillingItem `json:"items"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
}

// 只返回对账和统计所需的字段。金额保留十进制原值，不将额度换算成现金。
type BillingItem struct {
	ID               string    `json:"id"`
	CreatedAt        time.Time `json:"created_at"`
	GroupID          string    `json:"group_id"`
	Model            string    `json:"model"`
	ResponseModel    string    `json:"response_model,omitempty"`
	InputTokens      int64     `json:"input_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	CacheReadTokens  *int64    `json:"cache_read_tokens"`
	CacheWriteTokens *int64    `json:"cache_write_tokens"`
	DurationMS       *int64    `json:"duration_ms"`
	FirstTokenMS     *int64    `json:"first_token_ms"`
	RateMultiplier   *float64  `json:"rate_multiplier"`
	Unit             string    `json:"unit"`
	Cost             string    `json:"cost"`
}

func (c *Client) Billing(ctx context.Context, auth Auth, q BillingQuery) (BillingPage, error) {
	if auth.AdminKey || auth.Token == "" || c.kind == KindGateway {
		return BillingPage{}, &Error{Kind: "unsupported"}
	}
	if q.Page < 1 || q.Page > 10000 || q.PageSize < 1 || q.PageSize > 500 ||
		!q.Start.Before(q.End) || q.End.Sub(q.Start) > 31*24*time.Hour {
		return BillingPage{}, &Error{Kind: "invalid_input"}
	}
	var path string
	var query url.Values
	var decode func(json.RawMessage) (BillingItem, error)
	switch c.kind {
	case KindSub2API:
		path, decode = "/api/v1/usage", subBill
		query = url.Values{
			"page": {strconv.Itoa(q.Page)}, "timezone": {BillingZone.String()},
			"start_date": {q.Start.In(BillingZone).Format(time.DateOnly)},
			"end_date":   {q.End.Add(-time.Second).In(BillingZone).Format(time.DateOnly)},
			"sort_by":    {"created_at"}, "sort_order": {"desc"},
		}
	case KindNewAPI:
		path, decode = "/api/log/self", newAPIBill
		q.PageSize = min(100, q.PageSize)
		query = url.Values{
			"p": {strconv.Itoa(q.Page)}, "type": {"2"},
			"start_timestamp": {strconv.FormatInt(q.Start.Unix(), 10)},
			"end_timestamp":   {strconv.FormatInt(q.End.Unix()-1, 10)},
		}
	default:
		return BillingPage{}, &Error{Kind: "unsupported"}
	}
	query.Set("page_size", strconv.Itoa(q.PageSize))
	raw, err := c.Call(ctx, auth, http.MethodGet, path+"?"+query.Encode(), nil)
	if err != nil {
		return BillingPage{}, err
	}
	var data struct {
		Items    []json.RawMessage `json:"items"`
		Total    *int              `json:"total"`
		Page     int               `json:"page"`
		PageSize int               `json:"page_size"`
	}
	if json.Unmarshal(raw, &data) != nil || data.Total == nil || *data.Total < 0 ||
		data.Items == nil && *data.Total != 0 || data.Page != 0 && data.Page != q.Page ||
		data.PageSize < 0 || data.PageSize > q.PageSize {
		return BillingPage{}, &Error{Kind: "malformed"}
	}
	if data.PageSize > 0 {
		q.PageSize = data.PageSize
	}
	if len(data.Items) > q.PageSize || len(data.Items) > *data.Total {
		return BillingPage{}, &Error{Kind: "malformed"}
	}
	out := BillingPage{Page: q.Page, PageSize: q.PageSize, Total: *data.Total, Items: make([]BillingItem, 0, len(data.Items))}
	for _, rawItem := range data.Items {
		item, err := decode(rawItem)
		if err != nil || item.CreatedAt.Before(q.Start) || !item.CreatedAt.Before(q.End) ||
			item.InputTokens < 0 || item.OutputTokens < 0 || len(item.Model) > 256 ||
			len(item.ResponseModel) > 256 || len(item.GroupID) > 256 {
			return BillingPage{}, &Error{Kind: "malformed"}
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

var billAmount = regexp.MustCompile(`^[0-9]{1,18}(\.[0-9]{1,18})?([Ee][+-]?[0-9]{1,2})?$`)

// 上游可能用科学计数法返回小额扣费。限制精度和指数后再转成可精确求和的十进制文本。
func decimalCost(n json.Number) (string, bool) {
	if !billAmount.MatchString(n.String()) {
		return "", false
	}
	v, ok := new(big.Rat).SetString(n.String())
	if !ok {
		return "", false
	}
	s := strings.TrimRight(strings.TrimRight(v.FloatString(18), "0"), ".")
	exact, ok := new(big.Rat).SetString(s)
	return s, ok && exact.Cmp(v) == 0
}

func subBill(raw json.RawMessage) (BillingItem, error) {
	var row struct {
		ID               int64       `json:"id"`
		CreatedAt        time.Time   `json:"created_at"`
		GroupID          *int64      `json:"group_id"`
		Model            string      `json:"model"`
		ResponseModel    string      `json:"response_model"`
		InputTokens      int64       `json:"input_tokens"`
		OutputTokens     int64       `json:"output_tokens"`
		CacheReadTokens  *int64      `json:"cache_read_tokens"`
		CacheWriteTokens *int64      `json:"cache_creation_tokens"`
		DurationMS       *int64      `json:"duration_ms"`
		FirstTokenMS     *int64      `json:"first_token_ms"`
		RateMultiplier   *float64    `json:"rate_multiplier"`
		BillingType      *int        `json:"billing_type"`
		ActualCost       json.Number `json:"actual_cost"`
	}
	if json.Unmarshal(raw, &row) != nil || row.ID <= 0 || row.CreatedAt.IsZero() ||
		row.CacheReadTokens != nil && *row.CacheReadTokens < 0 ||
		row.CacheWriteTokens != nil && *row.CacheWriteTokens < 0 {
		return BillingItem{}, &Error{Kind: "malformed"}
	}
	cost, ok := decimalCost(row.ActualCost)
	if !ok {
		return BillingItem{}, &Error{Kind: "malformed"}
	}
	unit := "unknown"
	if row.BillingType != nil {
		switch *row.BillingType {
		case 0:
			unit = "balance"
		case 1:
			unit = "subscription"
		}
	}
	item := BillingItem{
		ID: strconv.FormatInt(row.ID, 10), CreatedAt: row.CreatedAt, Model: row.Model, ResponseModel: row.ResponseModel,
		InputTokens: row.InputTokens, OutputTokens: row.OutputTokens, CacheReadTokens: row.CacheReadTokens,
		CacheWriteTokens: row.CacheWriteTokens, DurationMS: row.DurationMS, FirstTokenMS: row.FirstTokenMS,
		RateMultiplier: row.RateMultiplier, Unit: unit, Cost: cost,
	}
	if row.GroupID != nil {
		item.GroupID = strconv.FormatInt(*row.GroupID, 10)
	}
	return item, nil
}

func newAPIBill(raw json.RawMessage) (BillingItem, error) {
	var row struct {
		ID               int64  `json:"id"`
		CreatedAt        int64  `json:"created_at"`
		Type             int    `json:"type"`
		Group            string `json:"group"`
		Model            string `json:"model_name"`
		Quota            *int64 `json:"quota"`
		PromptTokens     int64  `json:"prompt_tokens"`
		CompletionTokens int64  `json:"completion_tokens"`
		UseTime          int64  `json:"use_time"`
	}
	if json.Unmarshal(raw, &row) != nil || row.ID <= 0 || row.Type != 2 || row.CreatedAt <= 0 ||
		row.Quota == nil || *row.Quota < 0 || row.UseTime > (1<<63-1)/1000 {
		return BillingItem{}, &Error{Kind: "malformed"}
	}
	item := BillingItem{
		ID: strconv.FormatInt(row.ID, 10), CreatedAt: time.Unix(row.CreatedAt, 0).UTC(), GroupID: row.Group, Model: row.Model,
		InputTokens: row.PromptTokens, OutputTokens: row.CompletionTokens, Unit: "quota", Cost: strconv.FormatInt(*row.Quota, 10),
	}
	if row.UseTime > 0 {
		ms := row.UseTime * 1000
		item.DurationMS = &ms
	}
	return item, nil
}
