package control

import (
	"context"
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
	Count          int      `json:"count,omitempty"`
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
	Syncing     bool               `json:"syncing"`
}

func (s *Server) consumptionSummary(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("aggregate") == "1" {
		view, err := s.billingView(r)
		if err != nil {
			problem(w, err)
			return
		}
		report, err := s.aggregateConsumption(r.Context(), view)
		if err != nil {
			problem(w, err)
			return
		}
		reply(w, http.StatusOK, report)
		return
	}
	page, err := s.readLocalBill(r)
	if err != nil {
		problem(w, err)
		return
	}
	out := consumptionPage{
		Items: make([]consumptionEntry, len(page.Items)), Total: page.Total, Page: page.Page,
		PageSize: page.PageSize, Snapshot: page.Snapshot, CacheID: page.CacheID,
		CacheParent: page.CacheParent, ReadAt: page.ReadAt, Syncing: page.Syncing,
	}
	for i, row := range page.Items {
		out.Items[i] = consumptionEntry{
			ID: row.ID, AccountID: row.AccountID, AccountName: row.AccountName, GroupID: row.GroupID, GroupName: row.GroupName,
			Model: row.Model, RateMultiplier: row.RateMultiplier, Unit: row.Unit, Cost: row.Cost,
		}
	}
	reply(w, http.StatusOK, out)
}

// 组内按十进制累加，最新一笔的编号用作明细入口。仅缺少编号的历史记录按名称区分。
func (s *Server) aggregateConsumption(ctx context.Context, view billingView) (consumptionPage, error) {
	result := consumptionPage{
		Items: []consumptionEntry{}, Page: 1, Snapshot: view.Snapshot,
		ReadAt: view.ReadAt, Syncing: view.Syncing,
	}
	rows, err := s.store.db.QueryContext(ctx, view.SQL+`
		, figures AS (
			SELECT id, created_at, COALESCE(item->>'account_id','') AS account_id,
				COALESCE(item->>'account_name','') AS account_name,
				COALESCE(item->>'group_id','') AS group_id, COALESCE(item->>'group_name','') AS group_name,
				item->>'model' AS model, (item->>'rate_multiplier')::numeric AS rate, item->>'unit' AS unit,
				(item->>'cost')::numeric AS cost
			FROM bills
		), totals AS (
			SELECT *, row_number() OVER (bucket ORDER BY created_at DESC, id DESC) AS position,
				sum(cost) OVER bucket AS amount, count(*) OVER bucket AS n
			FROM figures
			WINDOW bucket AS (PARTITION BY account_id, CASE WHEN account_id='' THEN account_name END,
				group_id, CASE WHEN group_id='' THEN group_name END, model, rate, unit)
		)
		SELECT id::text, account_id, account_name, group_id, group_name, model, rate::float8, unit,
			trim_scale(amount)::text, n
		FROM totals WHERE position=1 ORDER BY created_at DESC, totals.id DESC`, view.Args...)
	if err != nil {
		return consumptionPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var row consumptionEntry
		if err := rows.Scan(&row.ID, &row.AccountID, &row.AccountName, &row.GroupID, &row.GroupName,
			&row.Model, &row.RateMultiplier, &row.Unit, &row.Cost, &row.Count); err != nil {
			return consumptionPage{}, err
		}
		result.Total += row.Count
		result.Items = append(result.Items, row)
	}
	result.PageSize = len(result.Items)
	if view.anchor.Total != result.Total {
		result.Syncing = true
	}
	return result, rows.Err()
}
