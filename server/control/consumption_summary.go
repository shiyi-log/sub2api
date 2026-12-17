package control

import (
	"net/http"
	"time"
)

// 汇总页只需要去重、分组及扣费字段，不返回用户、密钥、耗时和用量明细。
type consumptionEntry struct {
	ID             string   `json:"id"`
	AccountID      string   `json:"account_id,omitempty"`
	AccountName    string   `json:"account_name,omitempty"`
	GroupID        string   `json:"group_id"`
	GroupName      string   `json:"group_name,omitempty"`
	Model          string   `json:"model"`
	RateMultiplier *float64 `json:"rate_multiplier"`
	Unit           string   `json:"unit"`
	Cost           string   `json:"cost"`
}

type consumptionPage struct {
	Items       []consumptionEntry `json:"items"`
	Total       int                `json:"total"`
	Page        int                `json:"page"`
	PageSize    int                `json:"page_size"`
	Snapshot    string             `json:"snapshot"`
	CacheID     string             `json:"cache_id,omitempty"`
	CacheParent string             `json:"cache_parent,omitempty"`
	ReadAt      time.Time          `json:"read_at"`
}

func (s *Server) consumptionSummary(w http.ResponseWriter, r *http.Request) {
	page, err := s.readLocalBill(r)
	if err != nil {
		problem(w, err)
		return
	}
	out := consumptionPage{
		Items: make([]consumptionEntry, len(page.Items)), Total: page.Total, Page: page.Page,
		PageSize: page.PageSize, Snapshot: page.Snapshot, CacheID: page.CacheID,
		CacheParent: page.CacheParent, ReadAt: page.ReadAt,
	}
	for i, row := range page.Items {
		out.Items[i] = consumptionEntry{
			ID: row.ID, AccountID: row.AccountID, AccountName: row.AccountName, GroupID: row.GroupID, GroupName: row.GroupName,
			Model: row.Model, RateMultiplier: row.RateMultiplier, Unit: row.Unit, Cost: row.Cost,
		}
	}
	reply(w, http.StatusOK, out)
}
