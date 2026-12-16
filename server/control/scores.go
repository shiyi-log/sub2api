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
	mux.HandleFunc("GET /api/v1/local/score-scheduler", s.schedulerStatus)
	mux.HandleFunc("POST /api/v1/local/score-scheduler/preview", s.schedulerPreview)
	mux.HandleFunc("PUT /api/v1/local/score-scheduler", s.schedulerSwitch)
}

// 仅传递评分所需的相对价格，不返回原始金额、用户和密钥编号。
type scoreSample struct {
	CreatedAt      time.Time `json:"created_at"`
	UpstreamRatio  *float64  `json:"upstream_ratio"`
	AccountID      string    `json:"account_id,omitempty"`
	AccountName    string    `json:"account_name,omitempty"`
	GroupName      string    `json:"group_name,omitempty"`
	ID             string    `json:"id"`
	Model          string    `json:"model"`
	GroupID        string    `json:"group_id"`
	RateMultiplier *float64  `json:"rate_multiplier"`
	Unit           string    `json:"unit"`
	DurationMS     *int64    `json:"duration_ms"`
	FirstTokenMS   *int64    `json:"first_token_ms"`
}

type scoreSamplePage struct {
	Items    []scoreSample `json:"items"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
	Snapshot string        `json:"snapshot"`
	ReadAt   time.Time     `json:"read_at"`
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
		PageSize: page.PageSize, Snapshot: page.Snapshot, ReadAt: page.ReadAt,
	}
	for i, row := range page.Items {
		result.Items[i] = scoreRow(row)
	}
	reply(w, http.StatusOK, result)
}

func scoreRow(row remote.BillingItem) scoreSample {
	return scoreSample{
		CreatedAt: row.CreatedAt, UpstreamRatio: row.UpstreamRatio,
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
	now := time.Now().UTC()
	cutoff := now.Add(-time.Hour)
	params := url.Values{
		"start_date": {cutoff.In(remote.BillingZone).Format(time.DateOnly)},
		"end_date":   {now.In(remote.BillingZone).Format(time.DateOnly)},
	}
	result := recentScorePage{Items: []scoreSample{}, ReadAt: now}
	seen := make(map[string]bool)
	for n := 1; n <= 10; n++ {
		params.Set("page", strconv.Itoa(n))
		req := (&http.Request{URL: &url.URL{}}).WithContext(ctx)
		req.URL.RawQuery = params.Encode()
		page, err := s.readLocalBill(req)
		if err != nil {
			return recentScorePage{}, err
		}
		params.Set("snapshot", page.Snapshot)
		older := false
		before := len(seen)
		for _, row := range page.Items {
			if row.CreatedAt.Before(cutoff) {
				older = true
				continue
			}
			if seen[row.ID] || row.CreatedAt.After(now) {
				continue
			}
			seen[row.ID] = true
			result.Items = append(result.Items, scoreRow(row))
		}
		if older || n*page.PageSize >= page.Total {
			break
		}
		if n == 10 || before == len(seen) || len(page.Items) < page.PageSize {
			result.Truncated = true
			break
		}
	}
	return result, nil
}
