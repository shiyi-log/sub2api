package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"sub2api-manager/server/remote"
)

type billingComparisonPage struct {
	remote.BillingPage
	BaseID   string               `json:"base_id"`
	Choices  []remote.BillingItem `json:"choices"`
	Models   []string             `json:"models"`
	Snapshot string               `json:"snapshot"`
	ReadAt   time.Time            `json:"read_at"`
	Syncing  bool                 `json:"syncing"`
}

func (s *Server) billingComparison(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	view, err := s.billingView(r)
	if err != nil {
		problem(w, err)
		return
	}
	result, err := s.compareBilling(r.Context(), view, query.Get("bill"), query.Get("model"))
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, result)
}

// 比价基准、选项和最新上游样本取自同一次查询。先按口径筛选再按账户取最新，
// 避免用旧价覆盖最新的缺价记录；补测必须匹配本机核账结果才允许跨分组比价。
const billingComparisonSQL = `
	, criteria AS (
		SELECT $%d::bigint AS requested_id, $%d::text AS requested_model, $%d::text AS site_id
	), chosen AS (
		SELECT b.id, b.item->>'model' AS model
		FROM bills b CROSS JOIN criteria c
		WHERE b.id=c.requested_id OR (c.requested_id IS NULL AND b.item->>'model'<>''
			AND (c.requested_model='' OR b.item->>'model'=c.requested_model))
		ORDER BY b.created_at DESC, b.id DESC LIMIT 1
	), candidates AS (
		SELECT b.id, b.created_at, b.item->>'account_id' AS account_id,
			COALESCE(NULLIF(b.item->>'response_model',''), ref.model) AS response_model,
			b.item->>'unit' AS unit, b.item->>'billing_mode' AS mode,
			b.item->>'group_id' AS group_id, b.item->>'group_name' AS group_name,
			(b.item->>'rate_multiplier')::numeric AS rate,
			p.id IS NOT NULL AS probe,
			p.id IS NULL OR (p.data->>'verified_bill_id'=b.id::text AND p.data->>'inference_succeeded'='true'
				AND p.data->>'source' IN ('idle','scheduled')
				AND p.data->>'account_id'=b.item->>'account_id' AND p.data->>'group_id'=b.item->>'group_id'
				AND p.data->>'api_key_id'=b.item->>'api_key_id' AND p.data->>'model'=ref.model
				AND b.created_at >= (p.data->>'started')::timestamptz - interval '5 seconds'
				AND b.created_at < (p.data->>'started')::timestamptz + interval '5 minutes'
				AND ((b.item->>'input_tokens')::bigint>0 OR (b.item->>'output_tokens')::bigint>0)) AS verified
		FROM bills b JOIN chosen ref ON b.item->>'model'=ref.model
		LEFT JOIN manager_records p ON p.kind='probe_attempt' AND p.scope=(SELECT site_id FROM criteria)
			AND p.external_key<>'' AND p.external_key=b.marker
	), basis AS (
		SELECT * FROM candidates WHERE id=(SELECT id FROM chosen)
	), latest AS (
		SELECT DISTINCT ON (a.account_id) a.id FROM candidates a CROSS JOIN basis b
		WHERE a.account_id<>'' AND a.unit=b.unit AND b.unit<>'unknown' AND a.response_model=b.response_model
			AND a.mode IS NOT DISTINCT FROM b.mode AND a.verified AND b.verified AND a.probe=b.probe
			AND ((b.probe AND a.group_id<>'' AND b.group_id<>'' AND b.mode<>'' AND a.rate=b.rate AND b.rate>=0)
				OR (NOT b.probe AND a.group_id=b.group_id AND (b.group_id<>'' OR a.group_name IS NOT DISTINCT FROM b.group_name)))
		ORDER BY a.account_id, a.created_at DESC, a.id DESC
	), choices AS (
		(SELECT id FROM candidates ORDER BY created_at DESC, id DESC LIMIT 100)
		UNION (SELECT DISTINCT ON (probe) id FROM candidates WHERE verified ORDER BY probe, created_at DESC, id DESC)
		UNION SELECT id FROM chosen
	), results AS (
		SELECT '' AS model, b.item, COALESCE(b.marker,'') AS marker, b.id=(SELECT id FROM chosen) AS is_base,
			c.id IS NOT NULL AS is_choice, l.id IS NOT NULL AS is_latest, b.created_at, b.id
		FROM bills b LEFT JOIN choices c ON c.id=b.id LEFT JOIN latest l ON l.id=b.id
		WHERE c.id IS NOT NULL OR l.id IS NOT NULL
		UNION ALL
		SELECT item->>'model', NULL, '', false, false, false, max(created_at), NULL
		FROM bills WHERE item->>'model'<>'' GROUP BY item->>'model'
	)
	SELECT model, item, marker, is_base, is_choice, is_latest, (SELECT count(*) FROM bills)
	FROM results ORDER BY created_at DESC, id DESC, model`

func (s *Server) compareBilling(ctx context.Context, view billingView, billID, model string) (billingComparisonPage, error) {
	var requested *int64
	if billID != "" {
		id, err := numericID(billID)
		if err != nil {
			return billingComparisonPage{}, err
		}
		requested = &id
	}
	if len(model) > 256 || !utf8.ValidString(model) || strings.ContainsRune(model, 0) {
		return billingComparisonPage{}, issue(400, "invalid_billing_model", "请求模型无效")
	}
	result := billingComparisonPage{
		BillingPage: remote.BillingPage{Items: []remote.BillingItem{}, Page: 1, PageSize: 100},
		Choices:     []remote.BillingItem{}, Models: []string{},
		Snapshot: view.Snapshot, ReadAt: view.ReadAt, Syncing: view.Syncing,
	}
	n := len(view.Args)
	args := append(slices.Clone(view.Args), requested, model, view.SiteID)
	rows, err := s.store.db.QueryContext(ctx, view.SQL+fmt.Sprintf(billingComparisonSQL, n+1, n+2, n+3), args...)
	if err != nil {
		return billingComparisonPage{}, err
	}
	defer rows.Close()
	var items []remote.BillingItem
	type role struct{ base, choice, latest bool }
	var roles []role
	var available int
	for rows.Next() {
		var name, marker string
		var raw []byte
		var flags role
		if err := rows.Scan(&name, &raw, &marker, &flags.base, &flags.choice, &flags.latest, &available); err != nil {
			return billingComparisonPage{}, err
		}
		if name != "" {
			result.Models = append(result.Models, name)
			continue
		}
		var item remote.BillingItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return billingComparisonPage{}, err
		}
		item.ProbeMarker = marker
		items = append(items, item)
		roles = append(roles, flags)
	}
	if err := rows.Err(); err != nil {
		return billingComparisonPage{}, err
	}
	if available != view.anchor.Total {
		result.Syncing = true
	}
	if err := s.labelProbeBills(ctx, view.SiteID, items); err != nil {
		return billingComparisonPage{}, err
	}
	for i, item := range items {
		flags := roles[i]
		if flags.base {
			result.BaseID = item.ID
		}
		if flags.base || (flags.latest && !item.ProbeUnverified) {
			result.Items = append(result.Items, item)
		}
		if flags.choice {
			result.Choices = append(result.Choices, item)
		}
	}
	result.Total = len(result.Items)
	return result, nil
}
