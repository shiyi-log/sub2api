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
	ProbeSite        string    `json:"probe_site,omitempty"`
	ProbeGroup       string    `json:"probe_group,omitempty"`
	ProbeSource      string    `json:"probe_source,omitempty"`
	ProbeMarker      string    `json:"-"`
	ProbeAttempt     bool      `json:"-"`
	ProbeMatched     bool      `json:"-"`
	ProbeUnverified  bool      `json:"probe_unverified,omitempty"`
	UpstreamRatio    *float64  `json:"upstream_ratio"`
	BaseCost         *float64  `json:"base_cost"`
	BillingMode      string    `json:"billing_mode,omitempty"`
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

// 仅核账时读取完整请求标识，不能经管理台接口透传客户端信息。
type ProbeBill struct {
	BillingItem
	UserAgent string `json:"-"`
}

type usagePage struct {
	Items    []json.RawMessage `json:"items"`
	Total    *int              `json:"total"`
	Page     int               `json:"page"`
	PageSize int               `json:"page_size"`
}

func (c *Client) Billing(ctx context.Context, auth Auth, q BillingQuery) (BillingPage, error) {
	data, err := c.usagePage(ctx, auth, q, 0, 0)
	if err != nil {
		return BillingPage{}, err
	}
	out := BillingPage{Page: q.Page, PageSize: data.PageSize, Total: *data.Total, Items: make([]BillingItem, 0, len(data.Items))}
	for _, rawItem := range data.Items {
		item, err := subBill(rawItem)
		if err != nil || item.CreatedAt.Before(q.Start) || !item.CreatedAt.Before(q.End) {
			return BillingPage{}, &Error{Kind: "malformed"}
		}
		out.Items = append(out.Items, item.BillingItem)
	}
	return out, nil
}

const maxProbeBillPages = 20

func (c *Client) ProbeBills(ctx context.Context, auth Auth, q BillingQuery, keyID int64) ([]ProbeBill, error) {
	if keyID <= 0 || q.Page < 1 || q.Page > 10000 {
		return nil, &Error{Kind: "invalid_input"}
	}
	// 原站按整日筛选。即使首页已命中标记，也要读完其余页才能排除重复计费。
	rows := make([]ProbeBill, 0)
	seen := make(map[string]bool)
	wantKey := strconv.FormatInt(keyID, 10)
	total := 0
	for q.Page = 1; q.Page <= maxProbeBillPages; q.Page++ {
		data, err := c.usagePage(ctx, auth, q, keyID, 0)
		if err != nil {
			return nil, err
		}
		if q.Page == 1 {
			total, q.PageSize = *data.Total, data.PageSize
			if total > maxProbeBillPages*q.PageSize {
				return nil, &Error{Kind: "page_limit"}
			}
		}
		// 分页期间新增记录、缺页或页长变化都会使本轮结果不可靠，交由下轮重新核账。
		if *data.Total != total || data.PageSize != q.PageSize || len(data.Items) != min(q.PageSize, total-len(seen)) {
			return nil, &Error{Kind: "malformed"}
		}
		for _, raw := range data.Items {
			row, err := subBill(raw)
			if err != nil || row.APIKeyID != wantKey || seen[row.ID] {
				return nil, &Error{Kind: "malformed"}
			}
			seen[row.ID] = true
			if !row.CreatedAt.Before(q.Start) && row.CreatedAt.Before(q.End) {
				rows = append(rows, row)
			}
		}
		if len(seen) == total {
			return rows, nil
		}
	}
	return nil, &Error{Kind: "page_limit"}
}

// 补测与业务并发时，按账户读取账单，不能只查补测专属密钥。
// 原站按整日返回记录。只有找到原补测、核对完窗口且没有业务账单时才能忽略最后使用时间。
func (c *Client) AccountBusinessUse(ctx context.Context, auth Auth, accountID int64, probeBillID string, start, now time.Time) (*time.Time, error) {
	if accountID <= 0 || probeBillID == "" || !start.Before(now) {
		return nil, &Error{Kind: "invalid_input"}
	}
	q := BillingQuery{Start: start, End: now.Add(time.Nanosecond), Page: 1, PageSize: 100}
	want := strconv.FormatInt(accountID, 10)
	seen := make(map[string]bool)
	total := 0
	for ; q.Page <= maxProbeBillPages; q.Page++ {
		data, err := c.usagePage(ctx, auth, q, 0, accountID)
		if err != nil {
			return nil, err
		}
		if q.Page == 1 {
			total, q.PageSize = *data.Total, data.PageSize
		}
		if *data.Total != total || data.PageSize != q.PageSize || len(data.Items) != min(q.PageSize, total-len(seen)) {
			return nil, &Error{Kind: "malformed"}
		}
		var latest *time.Time
		for _, raw := range data.Items {
			row, err := subBill(raw)
			if err != nil || row.AccountID != want || seen[row.ID] {
				return nil, &Error{Kind: "malformed"}
			}
			seen[row.ID] = true
			if row.ID == probeBillID || row.ProbeMarker != "" || row.CreatedAt.Before(start) || row.CreatedAt.After(now) {
				continue
			}
			if latest == nil || row.CreatedAt.After(*latest) {
				latest = &row.CreatedAt
			}
		}
		// 账单按时间倒序。找到真实调用即可确认业务活动，无需读取更早的页面。
		if latest != nil {
			return latest, nil
		}
		if len(seen) == total {
			if !seen[probeBillID] {
				return nil, &Error{Kind: "malformed"}
			}
			return nil, nil
		}
	}
	return nil, &Error{Kind: "page_limit"}
}

func (c *Client) usagePage(ctx context.Context, auth Auth, q BillingQuery, keyID, accountID int64) (usagePage, error) {
	if !auth.AdminKey || auth.Token == "" || c.kind != KindSub2API || !c.network.localOnly {
		return usagePage{}, &Error{Kind: "unsupported"}
	}
	if q.Page < 1 || q.Page > 10000 || q.PageSize < 1 || q.PageSize > 500 ||
		!q.Start.Before(q.End) || q.End.Sub(q.Start) > 31*24*time.Hour {
		return usagePage{}, &Error{Kind: "invalid_input"}
	}
	const path = "/api/v1/admin/usage"
	query := url.Values{
		"page": {strconv.Itoa(q.Page)}, "timezone": {BillingZone.String()},
		"start_date": {q.Start.In(BillingZone).Format(time.DateOnly)},
		"end_date":   {q.End.Add(-time.Nanosecond).In(BillingZone).Format(time.DateOnly)},
		"sort_by":    {"created_at"}, "sort_order": {"desc"}, "exact_total": {"true"},
	}
	if keyID > 0 {
		query.Set("api_key_id", strconv.FormatInt(keyID, 10))
	}
	if accountID > 0 {
		query.Set("account_id", strconv.FormatInt(accountID, 10))
	}
	query.Set("page_size", strconv.Itoa(q.PageSize))
	raw, err := c.Call(ctx, auth, http.MethodGet, path+"?"+query.Encode(), nil)
	if err != nil {
		return usagePage{}, err
	}
	var data usagePage
	if json.Unmarshal(raw, &data) != nil || data.Total == nil || *data.Total < 0 ||
		data.Items == nil && *data.Total != 0 || data.Page != 0 && data.Page != q.Page ||
		data.PageSize < 0 || data.PageSize > q.PageSize {
		return usagePage{}, &Error{Kind: "malformed"}
	}
	if data.PageSize == 0 {
		data.PageSize = q.PageSize
	}
	if len(data.Items) > data.PageSize || len(data.Items) > *data.Total {
		return usagePage{}, &Error{Kind: "malformed"}
	}
	return data, nil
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

func subBill(raw json.RawMessage) (ProbeBill, error) {
	var row struct {
		UserAgent string `json:"user_agent"`
		Stream    *bool  `json:"stream"`
		AccountID int64  `json:"account_id"`
		UserID    int64  `json:"user_id"`
		APIKeyID  int64  `json:"api_key_id"`
		Account   struct {
			Name string `json:"name"`
		} `json:"account"`
		Group struct {
			Name string `json:"name"`
		} `json:"group"`
		ID                    int64       `json:"id"`
		CreatedAt             time.Time   `json:"created_at"`
		GroupID               *int64      `json:"group_id"`
		Model                 string      `json:"model"`
		ResponseModel         string      `json:"response_model"`
		UpstreamResponseModel string      `json:"upstream_response_model"`
		InputTokens           int64       `json:"input_tokens"`
		OutputTokens          int64       `json:"output_tokens"`
		CacheReadTokens       *int64      `json:"cache_read_tokens"`
		CacheWriteTokens      *int64      `json:"cache_creation_tokens"`
		DurationMS            *int64      `json:"duration_ms"`
		FirstTokenMS          *int64      `json:"first_token_ms"`
		RateMultiplier        *float64    `json:"rate_multiplier"`
		BillingType           *int        `json:"billing_type"`
		BillingMode           string      `json:"billing_mode"`
		TotalCost             *float64    `json:"total_cost"`
		AccountStatsCost      *float64    `json:"account_stats_cost"`
		AccountMultiplier     *float64    `json:"account_rate_multiplier"`
		ActualCost            json.Number `json:"actual_cost"`
	}
	if json.Unmarshal(raw, &row) != nil || row.ID <= 0 || row.CreatedAt.IsZero() ||
		row.InputTokens < 0 || row.OutputTokens < 0 || len(row.Model) > 256 || len(row.ResponseModel) > 256 || len(row.UpstreamResponseModel) > 256 ||
		row.CacheReadTokens != nil && *row.CacheReadTokens < 0 ||
		row.CacheWriteTokens != nil && *row.CacheWriteTokens < 0 {
		return ProbeBill{}, &Error{Kind: "malformed"}
	}
	cost, ok := decimalCost(row.ActualCost)
	if !ok {
		return ProbeBill{}, &Error{Kind: "malformed"}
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
	if row.UpstreamResponseModel != "" {
		row.ResponseModel = row.UpstreamResponseModel
	}
	item := BillingItem{
		BaseCost: row.TotalCost, BillingMode: row.BillingMode, Stream: row.Stream,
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
	if probeMarker.MatchString(row.UserAgent) {
		item.ProbeMarker = row.UserAgent
	}
	return ProbeBill{BillingItem: item, UserAgent: row.UserAgent}, nil
}
