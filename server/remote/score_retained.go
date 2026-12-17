package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

// 跨分组核对同账户、同请求模型的最新调用。原站按自然日筛选，只取第一条，无需统计全量。
func (c *Client) LatestScoreBill(ctx context.Context, auth Auth, account, model string, since, now time.Time) (BillingItem, error) {
	if !auth.AdminKey || auth.Token == "" || c.kind != KindSub2API || !c.network.localOnly ||
		account == "" || model == "" || since.After(now) || now.Sub(since) > 25*time.Hour {
		return BillingItem{}, &Error{Kind: "invalid_input"}
	}
	query := url.Values{
		"account_id": {account}, "model": {model}, "timezone": {BillingZone.String()},
		"start_date": {since.In(BillingZone).Format(time.DateOnly)},
		"end_date":   {now.In(BillingZone).Format(time.DateOnly)},
		"page":       {"1"}, "page_size": {"1"}, "sort_by": {"created_at"}, "sort_order": {"desc"},
	}
	raw, err := c.Call(ctx, auth, http.MethodGet, "/api/v1/admin/usage?"+query.Encode(), nil)
	if err != nil {
		return BillingItem{}, err
	}
	var page usagePage
	if json.Unmarshal(raw, &page) != nil || page.Total == nil || *page.Total < 1 || len(page.Items) != 1 ||
		(page.Page != 0 && page.Page != 1) || (page.PageSize != 0 && page.PageSize != 1) {
		return BillingItem{}, &Error{Kind: "malformed"}
	}
	row, err := subBill(page.Items[0])
	if err != nil || row.AccountID != account || row.Model != model || row.CreatedAt.Before(since) || row.CreatedAt.After(now) {
		return BillingItem{}, &Error{Kind: "malformed"}
	}
	return row.BillingItem, nil
}
