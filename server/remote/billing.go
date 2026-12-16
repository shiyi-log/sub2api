package remote

import (
	"context"
	"encoding/json"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 查询使用北京时间，结束边界不包含在内。原站的结束日期包含当天。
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
	Stream           *bool     `json:"-"`
	UpstreamRatio    *float64  `json:"-"`
	AccountID        string    `json:"account_id,omitempty"`
	AccountName      string    `json:"account_name,omitempty"`
	APIKeyID         string    `json:"api_key_id,omitempty"`
	UserID           string    `json:"user_id,omitempty"`
	GroupName        string    `json:"group_name,omitempty"`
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
	if !auth.AdminKey || auth.Token == "" || c.kind != KindSub2API || !c.network.localOnly {
		return BillingPage{}, &Error{Kind: "unsupported"}
	}
	if q.Page < 1 || q.Page > 10000 || q.PageSize < 1 || q.PageSize > 500 ||
		!q.Start.Before(q.End) || q.End.Sub(q.Start) > 31*24*time.Hour {
		return BillingPage{}, &Error{Kind: "invalid_input"}
	}
	const path = "/api/v1/admin/usage"
	query := url.Values{
		"page": {strconv.Itoa(q.Page)}, "timezone": {BillingZone.String()},
		"start_date": {q.Start.In(BillingZone).Format(time.DateOnly)},
		"end_date":   {q.End.Add(-time.Second).In(BillingZone).Format(time.DateOnly)},
		"sort_by":    {"created_at"}, "sort_order": {"desc"}, "exact_total": {"true"},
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
		item, err := subBill(rawItem)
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

// 上游统计费用与同一次请求的标准费用之比，避免长输出与缓存用量直接影响价格分。
func upstreamRatio(total, stats, multiplier *float64) *float64 {
	if total == nil || *total <= 0 || multiplier == nil || *multiplier < 0 || stats != nil && *stats < 0 {
		return nil
	}
	ratio := *multiplier
	if stats != nil {
		ratio *= *stats / *total
	}
	if ratio < 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return nil
	}
	return &ratio
}

func subBill(raw json.RawMessage) (BillingItem, error) {
	var row struct {
		Stream    *bool `json:"stream"`
		AccountID int64 `json:"account_id"`
		UserID    int64 `json:"user_id"`
		APIKeyID  int64 `json:"api_key_id"`
		Account   struct {
			Name string `json:"name"`
		} `json:"account"`
		Group struct {
			Name string `json:"name"`
		} `json:"group"`
		ID                int64       `json:"id"`
		CreatedAt         time.Time   `json:"created_at"`
		GroupID           *int64      `json:"group_id"`
		Model             string      `json:"model"`
		ResponseModel     string      `json:"response_model"`
		InputTokens       int64       `json:"input_tokens"`
		OutputTokens      int64       `json:"output_tokens"`
		CacheReadTokens   *int64      `json:"cache_read_tokens"`
		CacheWriteTokens  *int64      `json:"cache_creation_tokens"`
		DurationMS        *int64      `json:"duration_ms"`
		FirstTokenMS      *int64      `json:"first_token_ms"`
		RateMultiplier    *float64    `json:"rate_multiplier"`
		BillingType       *int        `json:"billing_type"`
		TotalCost         *float64    `json:"total_cost"`
		AccountStatsCost  *float64    `json:"account_stats_cost"`
		AccountMultiplier *float64    `json:"account_rate_multiplier"`
		ActualCost        json.Number `json:"actual_cost"`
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
		Stream:        row.Stream,
		UpstreamRatio: upstreamRatio(row.TotalCost, row.AccountStatsCost, row.AccountMultiplier),
		ID:            strconv.FormatInt(row.ID, 10), CreatedAt: row.CreatedAt, Model: row.Model, ResponseModel: row.ResponseModel,
		InputTokens: row.InputTokens, OutputTokens: row.OutputTokens, CacheReadTokens: row.CacheReadTokens,
		CacheWriteTokens: row.CacheWriteTokens, DurationMS: row.DurationMS, FirstTokenMS: row.FirstTokenMS,
		RateMultiplier: row.RateMultiplier, Unit: unit, Cost: cost,
	}
	if row.AccountID > 0 {
		item.AccountID = strconv.FormatInt(row.AccountID, 10)
		item.AccountName = row.Account.Name
	}
	if row.UserID > 0 {
		item.UserID = strconv.FormatInt(row.UserID, 10)
	}
	if row.APIKeyID > 0 {
		item.APIKeyID = strconv.FormatInt(row.APIKeyID, 10)
	}
	if row.GroupID != nil {
		item.GroupName = row.Group.Name
		item.GroupID = strconv.FormatInt(*row.GroupID, 10)
	}
	return item, nil
}
