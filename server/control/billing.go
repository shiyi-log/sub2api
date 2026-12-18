package control

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
	if q.Page < 1 || q.PageSize < 1 || q.PageSize > 500 || q.Page > 2_147_483_647/q.PageSize {
		return remote.BillingQuery{}, issue(400, "invalid_billing_page", "账单页码超出范围，每页最多 500 条")
	}
	return q, nil
}

type billingPage struct {
	remote.BillingPage
	Snapshot    string    `json:"snapshot"`
	CacheID     string    `json:"cache_id,omitempty"`
	CacheParent string    `json:"cache_parent,omitempty"`
	ReadAt      time.Time `json:"read_at"`
	Syncing     bool      `json:"syncing"`
	Models      []string  `json:"models,omitempty"`
}

func (s *Server) localBilling(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("compare") == "1" {
		s.billingComparison(w, r)
		return
	}
	page, err := s.readLocalBill(r)
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, page)
}

type billingCacheBypassKey struct{}

func billingCacheBypassed(ctx context.Context) bool {
	bypassed, _ := ctx.Value(billingCacheBypassKey{}).(bool)
	return bypassed
}

type localPanel struct {
	site        Site
	client      *remote.Client
	auth        remote.Auth
	snapshotKey []byte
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
	return localPanel{site: site, client: client, auth: auth, snapshotKey: s.store.billingSnapshotKey}, nil
}

// 同一账单按本机站点和当前管理凭证隔离。热数据与转存后的副本重叠时只返回一次。
const billingViewSQL = `
 WITH hot AS (
  SELECT * FROM jsonb_to_recordset($5::jsonb)` + billingColumns + `
  WHERE created_at >= $3 AND created_at < $4 AND (created_at,id)<=($6,$7)
 ), bills AS (
  SELECT id,created_at,item,marker FROM manager_billing_records r
  WHERE site_id=$1 AND credential_hash=$2 AND visible AND created_at >= $3 AND created_at < $4
      AND (created_at,id)<=($6,$7) AND NOT EXISTS (SELECT 1 FROM hot WHERE hot.id=r.id)
  UNION ALL SELECT id,created_at,item,marker FROM hot
 )`

type billingView struct {
	SQL      string
	Args     []any
	SiteID   string
	ReadAt   time.Time
	Syncing  bool
	Snapshot string
	Query    remote.BillingQuery
	panel    localPanel
	fetched  remote.BillingPage
	anchor   billingAnchor
}

type billingAnchor struct {
	At    time.Time
	ID    int64
	Total int
	Known int
}

func (p localPanel) snapshot(q remote.BillingQuery, values url.Values, a billingAnchor) string {
	payload := base64.RawURLEncoding.EncodeToString(jsonData(a))
	mac := hmac.New(sha256.New, p.snapshotKey)
	mac.Write(jsonData([]any{p.billingScope(), q.Start, q.End, q.PageSize, values.Get("model"), values.Get("source"), values.Get("record"), payload}))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func changedBill() error {
	return issue(409, "billing_query_changed", "账单查询条件或历史记录已变化，请刷新后重试。")
}

func (p localPanel) anchor(q remote.BillingQuery, values url.Values) (billingAnchor, error) {
	var a billingAnchor
	raw := values.Get("snapshot")
	if q.Page == 1 && raw == "" {
		return a, nil
	}
	payload, _, ok := strings.Cut(raw, ".")
	if !ok || len(payload) > 512 {
		return a, changedBill()
	}
	buf, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || json.Unmarshal(buf, &a) != nil || !hmac.Equal([]byte(raw), []byte(p.snapshot(q, values, a))) {
		return a, changedBill()
	}
	return a, nil
}

func upstreamBill(ctx context.Context, p localPanel, q remote.BillingQuery) (remote.BillingPage, error) {
	data, err := p.client.Billing(ctx, p.auth, q)
	var upstream *remote.Error
	if errors.As(err, &upstream) && upstream.Kind == "permission" {
		return remote.BillingPage{}, issue(403, "local_billing_permission", "本机 Sub2API 拒绝读取用量明细，请检查自有站点管理凭证的用量记录读取权限。")
	}
	return data, err
}

func (s *Server) billingView(r *http.Request) (billingView, error) {
	now := time.Now().UTC()
	ctx, v := r.Context(), r.URL.Query()
	q, err := billingQuery(v, now)
	if err != nil {
		return billingView{}, err
	}
	p, err := s.localPanel(ctx)
	if err != nil {
		return billingView{}, err
	}
	a, err := p.anchor(q, v)
	if err != nil {
		return billingView{}, err
	}
	resumed := v.Get("snapshot") != ""
	request := q
	// 每次访问都向原站重新核实授权。完整历史翻页只核实一条，不再下载原站整页。
	if resumed && (a.Known == a.Total || q.Page > 10_000) {
		request.Page, request.PageSize = 1, 1
	}
	page, err := upstreamBill(ctx, p, request)
	if err != nil {
		return billingView{}, err
	}
	if resumed && page.Total < a.Total {
		return billingView{}, changedBill()
	}
	if !resumed {
		a.Total = page.Total
		if len(page.Items) > 0 {
			a.At = page.Items[0].CreatedAt
			a.ID, _ = strconv.ParseInt(page.Items[0].ID, 10, 64)
		} else if page.Total != 0 {
			return billingView{}, changedBill()
		} else {
			a.At = q.End
		}
	}
	if err = s.archiveExpired(ctx, p, now); err != nil && ctx.Err() != nil {
		return billingView{}, ctx.Err()
	}
	hot, err := s.ingestBills(ctx, p, page.Items, now)
	if err != nil {
		return billingView{}, err
	}
	hot = s.recentBills(ctx, p, now, hot)
	view := billingView{Query: q, ReadAt: now, SiteID: p.site.ID, SQL: billingViewSQL, panel: p, fetched: page,
		Args: []any{p.site.ID, p.billingScope(), q.Start, q.End, jsonData(hot), a.At.Truncate(time.Microsecond), a.ID}}
	var known int
	if err = s.store.db.QueryRowContext(ctx, view.SQL+" SELECT count(*) FROM bills", view.Args...).Scan(&known); err != nil {
		return billingView{}, err
	}
	if known > a.Total {
		if resumed {
			return billingView{}, changedBill()
		}
		// 先再次核对原站，避免在总数与首页之间恰有新增时使整段历史失效。
		check, err := upstreamBill(ctx, p, request)
		if err != nil {
			return billingView{}, err
		}
		if check.Total != a.Total || len(check.Items) != len(page.Items) || len(check.Items) > 0 && check.Items[0].ID != page.Items[0].ID {
			return billingView{}, changedBill()
		}
		if err = s.invalidateRange(ctx, p, q); err != nil {
			return billingView{}, err
		}
		hot, err = s.ingestBills(ctx, p, check.Items, now)
		if err != nil {
			return billingView{}, err
		}
		view.Args[4] = jsonData(hot)
		known = len(check.Items)
	}
	view.Syncing = known < a.Total
	if view.Syncing {
		select {
		case s.billingWindows <- q:
		default:
		}
	}
	if !resumed {
		a.Known = known
	} else if known != a.Known && (v.Get("model") != "" || v.Get("source") != "" && v.Get("source") != "all" || v.Get("record") != "") {
		return billingView{}, changedBill()
	}
	view.Snapshot = p.snapshot(q, v, a)
	view.anchor = a
	return view, nil
}

// 冷启动期间只补当前页。新增记录会把旧页向后推移，按首轮总数重新定位页首。
// 需要跨两个物理分页时，如果总数又改变则放弃此次拼接，避免漏单或重复。
func (s *Server) requestedBills(ctx context.Context, v billingView) ([]remote.BillingItem, error) {
	q, page := v.Query, v.fetched
	offset := (q.Page - 1) * q.PageSize
	count := min(q.PageSize, v.anchor.Total-offset)
	if count <= 0 {
		return []remote.BillingItem{}, nil
	}
	total := page.Total
	delta := total - v.anchor.Total
	// 网关按创建时间倒序。只有原首条恰好后移了新增笔数时，才能修正翻页偏移。
	if delta > 0 {
		head := q
		head.Page = 1 + delta/q.PageSize
		if head.Page > 10_000 {
			return nil, changedBill()
		}
		anchor, err := upstreamBill(ctx, v.panel, head)
		if err != nil {
			return nil, err
		}
		i := delta % q.PageSize
		if anchor.Total != total || anchor.PageSize != q.PageSize || i >= len(anchor.Items) ||
			anchor.Items[i].ID != strconv.FormatInt(v.anchor.ID, 10) || !anchor.Items[i].CreatedAt.Equal(v.anchor.At) {
			return nil, changedBill()
		}
	}
	pos := offset + delta
	if (pos+count-1)/q.PageSize >= 10_000 {
		return nil, issue(503, "billing_syncing", "该页历史账单正在同步，请稍后重新查询或缩小日期范围。")
	}
	q.Page = 1 + pos/q.PageSize
	skip := pos % q.PageSize
	items := make([]remote.BillingItem, 0, count)
	for len(items) < count {
		if page.Page != q.Page || page.PageSize != q.PageSize {
			var err error
			page, err = upstreamBill(ctx, v.panel, q)
			if err != nil {
				return nil, err
			}
			if page.Total != total || page.PageSize != q.PageSize {
				return nil, changedBill()
			}
			if _, err = s.ingestBills(ctx, v.panel, page.Items, v.ReadAt); err != nil {
				return nil, err
			}
		}
		if skip >= len(page.Items) || len(page.Items) != min(q.PageSize, total-(q.Page-1)*q.PageSize) {
			return nil, changedBill()
		}
		n := min(count-len(items), len(page.Items)-skip)
		items = append(items, page.Items[skip:skip+n]...)
		q.Page++
		skip = 0
	}
	return items, nil
}

func scanStoredBill(row interface{ Scan(...any) error }) (remote.BillingItem, error) {
	var raw []byte
	var marker sql.NullString
	var item remote.BillingItem
	if err := row.Scan(&raw, &marker); err != nil {
		return item, err
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return item, err
	}
	item.ProbeMarker = marker.String
	return item, nil
}

const filteredBillsSQL = `
 , chosen AS (SELECT item FROM bills WHERE id=$10::bigint),
 selected AS (
  SELECT id,created_at,item,marker FROM bills b
  WHERE ($8::text='' OR b.item->>'model'=$8)
    AND ($9::text='all' OR ($9='probes')=EXISTS (
     SELECT 1 FROM manager_records p WHERE p.kind='probe_attempt' AND p.scope=$1 AND p.external_key<>'' AND p.external_key=b.marker))
    AND ($10 IS NULL OR ($9='probes' AND b.id=$10) OR ($9<>'probes' AND EXISTS (
     SELECT 1 FROM chosen c WHERE
       ROW(COALESCE(c.item->>'account_id','name:'||COALESCE(c.item->>'account_name','')),c.item->>'model',
           COALESCE(NULLIF(c.item->>'group_id',''),'name:'||COALESCE(c.item->>'group_name','')),c.item->'rate_multiplier',c.item->>'unit')
       IS NOT DISTINCT FROM
       ROW(COALESCE(b.item->>'account_id','name:'||COALESCE(b.item->>'account_name','')),b.item->>'model',
           COALESCE(NULLIF(b.item->>'group_id',''),'name:'||COALESCE(b.item->>'group_name','')),b.item->'rate_multiplier',b.item->>'unit')
    )))
 )`

func (s *Server) readLocalBill(r *http.Request) (billingPage, error) {
	ctx, v := r.Context(), r.URL.Query()
	if billingCacheBypassed(ctx) {
		return s.liveScoreBills(r)
	}
	model, source := v.Get("model"), v.Get("source")
	if source == "" {
		source = "all"
	}
	if len(model) > 256 || !utf8.ValidString(model) || strings.ContainsRune(model, 0) || source != "all" && source != "probes" && source != "other" {
		return billingPage{}, issue(400, "invalid_billing_filter", "账单筛选条件无效。")
	}
	var record *int64
	if raw := v.Get("record"); raw != "" {
		id, err := numericID(raw)
		if err != nil {
			return billingPage{}, err
		}
		record = &id
	}
	view, err := s.billingView(r)
	if err != nil {
		return billingPage{}, err
	}
	q := view.Query
	result := billingPage{BillingPage: remote.BillingPage{Total: view.anchor.Total, Page: q.Page, PageSize: q.PageSize, Items: []remote.BillingItem{}},
		Syncing: view.Syncing, Snapshot: view.Snapshot, ReadAt: view.ReadAt}
	if r.URL.Path == "/api/v1/local/billing" {
		var models []byte
		if err = s.store.db.QueryRowContext(ctx, view.SQL+` SELECT COALESCE(json_agg(DISTINCT item->>'model' ORDER BY item->>'model'),'[]') FROM bills WHERE item->>'model'<>''`, view.Args...).Scan(&models); err != nil {
			return billingPage{}, err
		}
		if err = json.Unmarshal(models, &result.Models); err != nil {
			return billingPage{}, err
		}
	}
	filtered := model != "" || source != "all" || record != nil
	if !filtered && view.Syncing {
		result.Items, err = s.requestedBills(ctx, view)
		if err != nil {
			return billingPage{}, err
		}
	} else {
		// 无筛选时直接让数据库按时间索引取这一页，避免为组内明细物化全部行。
		query := view.SQL + " SELECT item,marker FROM bills ORDER BY created_at DESC,id DESC LIMIT $8 OFFSET $9"
		args := view.Args
		if filtered {
			prefix := view.SQL + filteredBillsSQL
			args = append(view.Args, model, source, record)
			if err = s.store.db.QueryRowContext(ctx, prefix+" SELECT count(*) FROM selected", args...).Scan(&result.Total); err != nil {
				return billingPage{}, err
			}
			query = prefix + " SELECT item,marker FROM selected ORDER BY created_at DESC,id DESC LIMIT $11 OFFSET $12"
		}
		rows, err := s.store.db.QueryContext(ctx, query, append(args, q.PageSize, (q.Page-1)*q.PageSize)...)
		if err != nil {
			return billingPage{}, err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanStoredBill(rows)
			if err != nil {
				return billingPage{}, err
			}
			result.Items = append(result.Items, item)
		}
		if err = rows.Err(); err != nil {
			return billingPage{}, err
		}
		if len(result.Items) != min(q.PageSize, max(0, result.Total-(q.Page-1)*q.PageSize)) {
			return billingPage{}, changedBill()
		}
	}
	if err = s.labelProbeBills(ctx, view.SiteID, result.Items); err != nil {
		return billingPage{}, err
	}
	return result, nil
}

// 实时评分有独立的窗口和完整性检查，不使用已归档的历史数据。
func (s *Server) liveScoreBills(r *http.Request) (billingPage, error) {
	q, err := billingQuery(r.URL.Query(), time.Now())
	if err != nil {
		return billingPage{}, err
	}
	p, err := s.localPanel(r.Context())
	if err != nil {
		return billingPage{}, err
	}
	token := p.snapshot(q, url.Values{}, billingAnchor{})
	if q.Page > 1 && r.URL.Query().Get("snapshot") != token {
		return billingPage{}, changedBill()
	}
	page, err := upstreamBill(r.Context(), p, q)
	if err != nil {
		return billingPage{}, err
	}
	if err = s.labelProbeBills(r.Context(), p.site.ID, page.Items); err != nil {
		return billingPage{}, err
	}
	return billingPage{BillingPage: page, Snapshot: token, ReadAt: time.Now().UTC()}, nil
}
