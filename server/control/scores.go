package control

import (
	"net/http"
	"time"
)

func (s *Server) registerScores(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/local/score-samples", s.localScoreSamples)
}

// 评分只需要去重、分组和耗时字段。账单金额、用量和其他明细留在账单模块。
type scoreSample struct {
	AccountID      string   `json:"account_id,omitempty"`
	AccountName    string   `json:"account_name,omitempty"`
	GroupName      string   `json:"group_name,omitempty"`
	ID             string   `json:"id"`
	Model          string   `json:"model"`
	GroupID        string   `json:"group_id"`
	RateMultiplier *float64 `json:"rate_multiplier"`
	Unit           string   `json:"unit"`
	DurationMS     *int64   `json:"duration_ms"`
	FirstTokenMS   *int64   `json:"first_token_ms"`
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
		result.Items[i] = scoreSample{
			AccountID: row.AccountID, AccountName: row.AccountName, GroupName: row.GroupName,
			ID: row.ID, Model: row.Model, GroupID: row.GroupID, RateMultiplier: row.RateMultiplier,
			Unit: row.Unit, DurationMS: row.DurationMS, FirstTokenMS: row.FirstTokenMS,
		}
	}
	reply(w, http.StatusOK, result)
}
