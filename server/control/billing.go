package control

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"sub2api-manager/server/remote"
)

func billingQuery(values url.Values, now time.Time) (remote.BillingQuery, error) {
	today := now.In(remote.BillingZone).Format(time.DateOnly)
	first, last := values.Get("start_date"), values.Get("end_date")
	if first == "" && last == "" {
		first, last = today, today
	}
	start, startErr := time.ParseInLocation(time.DateOnly, first, remote.BillingZone)
	end, endErr := time.ParseInLocation(time.DateOnly, last, remote.BillingZone)
	if startErr != nil || endErr != nil || start.Unix() < 0 || end.Before(start) || last > today || end.Sub(start) >= 31*24*time.Hour {
		return remote.BillingQuery{}, issue(400, "invalid_billing_dates", "请选择不超过 31 天的有效日期，最晚可查到北京时间今天")
	}
	q := remote.BillingQuery{Start: start, End: end.AddDate(0, 0, 1), Page: 1, PageSize: 500}
	if values.Has("page") {
		q.Page, _ = strconv.Atoi(values.Get("page"))
	}
	if values.Has("page_size") {
		q.PageSize, _ = strconv.Atoi(values.Get("page_size"))
	}
	if q.Page < 1 || q.Page > 10000 || q.PageSize < 1 || q.PageSize > 500 {
		return remote.BillingQuery{}, issue(400, "invalid_billing_page", "账单页码应为 1 至 10000，每页最多 500 条")
	}
	return q, nil
}

func (s *Server) accountBilling(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("account")
	q, err := billingQuery(r.URL.Query(), time.Now())
	if err != nil {
		problem(w, err)
		return
	}
	if _, err := s.requestAccountRecord(ctx, id); err != nil {
		problem(w, err)
		return
	}
	_, client, auth, err := s.loadAccount(ctx, id)
	if err != nil {
		problem(w, err)
		return
	}
	page, err := client.Billing(ctx, auth, q)
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, page)
}
