package control

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"sub2api-manager/server/remote"
)

func (s *Server) registerScores(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/local/score-samples", s.localScoreSamples)
	mux.HandleFunc("GET /api/v1/local/score-groups", s.localScoreGroups)
	mux.HandleFunc("GET /api/v1/local/score-scheduler", s.schedulerStatus)
	mux.HandleFunc("POST /api/v1/local/score-scheduler/preview", s.schedulerPreview)
	mux.HandleFunc("PUT /api/v1/local/score-scheduler", s.schedulerSwitch)
}

// 仅传递评分所需的相对价格，不返回原始金额、用户和密钥编号。
type scoreSample struct {
	ProbeValidUntil  *time.Time `json:"probe_valid_until,omitempty"`
	DurationFallback bool       `json:"duration_fallback,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpstreamRatio    *float64   `json:"upstream_ratio"`
	AccountID        string     `json:"account_id,omitempty"`
	AccountName      string     `json:"account_name,omitempty"`
	SourceSiteName   string     `json:"source_site_name,omitempty"`
	GroupName        string     `json:"group_name,omitempty"`
	ID               string     `json:"id"`
	Model            string     `json:"model"`
	GroupID          string     `json:"group_id"`
	RateMultiplier   *float64   `json:"rate_multiplier"`
	Unit             string     `json:"unit"`
	DurationMS       *int64     `json:"duration_ms"`
	FirstTokenMS     *int64     `json:"first_token_ms"`
}

type scoreSamplePage struct {
	Items       []scoreSample `json:"items"`
	Total       int           `json:"total"`
	Page        int           `json:"page"`
	PageSize    int           `json:"page_size"`
	Snapshot    string        `json:"snapshot"`
	CacheID     string        `json:"cache_id,omitempty"`
	CacheParent string        `json:"cache_parent,omitempty"`
	ReadAt      time.Time     `json:"read_at"`
}

func (s *Server) localScoreSamples(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("recent") == "1" {
		result, err := s.recentScores(r.Context())
		if err != nil {
			problem(w, err)
			return
		}
		reply(w, http.StatusOK, result)
		return
	}
	page, err := s.readLocalBill(r)
	if err != nil {
		problem(w, err)
		return
	}
	result := scoreSamplePage{
		Items: make([]scoreSample, len(page.Items)), Total: page.Total, Page: page.Page,
		PageSize: page.PageSize, Snapshot: page.Snapshot, CacheID: page.CacheID,
		CacheParent: page.CacheParent, ReadAt: page.ReadAt,
	}
	for i, row := range page.Items {
		result.Items[i] = scoreRow(row)
	}
	if panel, panelErr := s.localPanel(r.Context()); panelErr == nil {
		_ = s.attachScoreSourceSites(r.Context(), panel.site.ID, result.Items)
	}
	reply(w, http.StatusOK, result)
}

func (s *Server) scoreSourceSites(ctx context.Context, siteID string) (map[string]string, error) {
	bindings, err := s.store.List(ctx, bindingKind, siteID)
	if err != nil {
		return nil, err
	}
	sites, err := s.sites(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(sites))
	for _, site := range sites {
		names[site.ID] = site.Name
	}
	result := make(map[string]string)
	for _, row := range bindings {
		binding, err := decodeBinding(row)
		if err != nil || binding.Status != "bound" || binding.AccountID == "" || binding.SourceSiteID == "" {
			continue
		}
		if name := names[binding.SourceSiteID]; name != "" {
			result[binding.AccountID] = name
		}
	}
	return result, nil
}

func (s *Server) attachScoreSourceSites(ctx context.Context, siteID string, items []scoreSample) error {
	names, err := s.scoreSourceSites(ctx, siteID)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].SourceSiteName = names[items[i].AccountID]
	}
	return nil
}

func scoreRow(row remote.BillingItem) scoreSample {
	// 非流式调用可能只有总耗时。单独标记回退，不改写原始首 Token 数据。
	fallback := row.Stream != nil && !*row.Stream && (row.FirstTokenMS == nil || *row.FirstTokenMS <= 0) && row.DurationMS != nil && *row.DurationMS > 0
	return scoreSample{
		DurationFallback: fallback,
		CreatedAt:        row.CreatedAt, UpstreamRatio: row.UpstreamRatio,
		AccountID: row.AccountID, AccountName: row.AccountName, GroupName: row.GroupName,
		ID: row.ID, Model: row.Model, GroupID: row.GroupID, RateMultiplier: row.RateMultiplier,
		Unit: row.Unit, DurationMS: row.DurationMS, FirstTokenMS: row.FirstTokenMS,
	}
}

type recentScorePage struct {
	Items     []scoreSample `json:"items"`
	ReadAt    time.Time     `json:"read_at"`
	Truncated bool          `json:"truncated"`
}

// 评分窗口由服务端时钟决定，忽略账单页的日期和页码。每轮从最新一页开始，跨午夜时也能读到上一天的样本。
func (s *Server) recentScores(ctx context.Context) (recentScorePage, error) {
	ctx = context.WithValue(ctx, billingCacheBypassKey{}, true)
	now := time.Now().UTC()
	cutoff := now.Add(-time.Hour)
	params := url.Values{
		"start_date": {cutoff.In(remote.BillingZone).Format(time.DateOnly)},
		"end_date":   {now.In(remote.BillingZone).Format(time.DateOnly)},
	}
	result := recentScorePage{Items: []scoreSample{}, ReadAt: now}
	seen := make(map[string]bool)
	latest := make(map[scorePair]remote.BillingItem)
	var size, previousTotal int
	for n := 1; n <= 10; n++ {
		params.Set("page", strconv.Itoa(n))
		req := (&http.Request{URL: &url.URL{}}).WithContext(ctx)
		req.URL.RawQuery = params.Encode()
		page, err := s.readLocalBill(req)
		if err != nil {
			return recentScorePage{}, err
		}
		params.Set("snapshot", page.Snapshot)
		if n == 1 {
			size = page.PageSize
		}
		expected := min(size, page.Total-(n-1)*size)
		if size <= 0 || page.PageSize != size || page.Total < previousTotal || expected != len(page.Items) {
			result.Truncated = true
			break
		}
		older := false
		before := len(seen)
		overlap := 0
		for _, row := range page.Items {
			// 记录整页最新调用，哪怕已超出一小时或缺价，也不能再让更旧的补测补位。
			pair := scorePair{row.AccountID, row.Model}
			if _, ok := latest[pair]; !ok {
				latest[pair] = row
			}
			if row.CreatedAt.Before(cutoff) {
				older = true
				continue
			}
			if seen[row.ID] {
				overlap++
				continue
			}
			seen[row.ID] = true
			// 补测只有在本机账单与发出记录匹配时才参与评分，错配记录不影响其他账户。
			if row.CreatedAt.After(now) || (row.ProbeMarker != "" && !row.ProbeMatched) {
				continue
			}
			result.Items = append(result.Items, scoreRow(row))
		}
		// 新调用可能将已读记录推到下一页，只有总数的增长才能解释跨页重叠。
		allowedOverlap := 0
		if n > 1 {
			allowedOverlap = page.Total - previousTotal
		}
		if overlap > allowedOverlap || (!older && len(page.Items) > 0 && before == len(seen)) {
			result.Truncated = true
			break
		}
		previousTotal = page.Total
		if older || n*size >= page.Total {
			break
		}
		if n == 10 {
			result.Truncated = true
			break
		}
	}
	if !result.Truncated {
		s.appendRetainedScores(ctx, &result, latest)
		if panel, panelErr := s.localPanel(ctx); panelErr == nil {
			_ = s.attachScoreSourceSites(ctx, panel.site.ID, result.Items)
		}
	}
	return result, nil
}
