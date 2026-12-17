package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"sub2api-manager/server/remote"
)

// 账单来源由部署配置固定，不能通过页面参数选择外站或其他自有站点。
func (s *Server) SetLocalBillingURL(raw string) {
	s.localBillingURL = strings.TrimRight(strings.TrimSpace(raw), "/")
}

func (s *Server) registerBilling(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/local/billing", s.localBilling)
	mux.HandleFunc("GET /api/v1/local/consumption-summary", s.consumptionSummary)
}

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

type billingPage struct {
	remote.BillingPage
	Snapshot string    `json:"snapshot"`
	ReadAt   time.Time `json:"read_at"`
}

func (s *Server) localBilling(w http.ResponseWriter, r *http.Request) {
	page, err := s.readLocalBill(r)
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, page)
}

func (s *Server) readLocalBill(r *http.Request) (billingPage, error) {
	ctx, query := r.Context(), r.URL.Query()
	now := time.Now().UTC()
	q, err := billingQuery(query, now)
	if err != nil {
		return billingPage{}, err
	}
	panel, err := s.localPanel(ctx)
	if err != nil {
		return billingPage{}, err
	}
	site, client, auth := panel.site, panel.client, panel.auth
	// 实时查询不落库。翻页标识绑定本地站点、日期和每页条数，新增记录由界面按用量 ID 去重。
	hash := sha256.Sum256(jsonData([]any{site.ID, q.Start, q.End, q.PageSize}))
	snapshot := hex.EncodeToString(hash[:])
	if received := query.Get("snapshot"); (q.Page > 1 || received != "") && received != snapshot {
		return billingPage{}, issue(409, "billing_query_changed", "本地账单查询条件已变化，请重新读取。")
	}
	data, err := client.Billing(ctx, auth, q)
	if err != nil {
		var upstream *remote.Error
		if errors.As(err, &upstream) && upstream.Kind == "permission" {
			return billingPage{}, issue(403, "local_billing_permission", "本机 Sub2API 拒绝读取用量明细，请检查自有站点管理凭证的用量记录读取权限。")
		}
		return billingPage{}, err
	}
	if err := s.labelProbeBills(ctx, site.ID, data.Items); err != nil {
		return billingPage{}, err
	}
	return billingPage{BillingPage: data, Snapshot: snapshot, ReadAt: now}, nil
}

type localPanel struct {
	site   Site
	client *remote.Client
	auth   remote.Auth
}

func (s *Server) localPanel(ctx context.Context) (localPanel, error) {
	if s.localBillingURL == "" {
		return localPanel{}, issue(503, "local_billing_unconfigured", "请在管理台配置 MANAGER_LOCAL_SUB2API_URL，指定本机 Sub2API 面板地址。")
	}
	client, err := remote.New(remote.Config{Kind: remote.KindSub2API, BaseURL: s.localBillingURL, AllowPrivate: s.allowPrivate, LocalOnly: true})
	if err != nil {
		return localPanel{}, issue(503, "local_billing_address", "请检查本机 Sub2API 面板地址和内网地址许可。")
	}
	rec, err := s.store.GetByKey(ctx, "site", "", remote.KindSub2API+":"+client.BaseURL())
	if errors.Is(err, ErrNotFound) {
		return localPanel{}, issue(409, "local_site_missing", "请在「自有站点」登记配置的本机 Sub2API 面板地址。")
	}
	if err != nil {
		return localPanel{}, err
	}
	site, err := siteDTO(rec)
	if err != nil {
		return localPanel{}, err
	}
	if !site.Owned || site.Kind != remote.KindSub2API || site.BaseURL != client.BaseURL() {
		return localPanel{}, issue(409, "local_site_required", "账单来源必须是已登记的本机自有 Sub2API。")
	}
	auth, err := s.adminAuth(ctx, site.ID)
	if err != nil {
		return localPanel{}, err
	}
	return localPanel{site, client, auth}, nil
}
