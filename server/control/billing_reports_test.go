package control

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"sub2api-manager/server/remote"
)

func TestBillingReports(t *testing.T) {
	dsn := os.Getenv("MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("需要隔离的 PostgreSQL 测试库")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	s := New(store, nil, nil)
	siteID := randomID(12)
	now := time.Date(2026, 12, 18, 8, 0, 0, 999, time.UTC)
	type entry struct {
		remote.BillingItem
		Marker string `json:"marker,omitempty"`
	}
	bill := func(id, account string, age time.Duration) entry {
		rate, ratio := 1.0, 0.1
		return entry{BillingItem: remote.BillingItem{
			ID: id, CreatedAt: now.Add(-age), AccountID: account, AccountName: "同名",
			GroupID: "3", GroupName: "分组", Model: "m", Unit: "balance", BillingMode: "token",
			RateMultiplier: &rate, UpstreamRatio: &ratio, Cost: "0.1",
			APIKeyID: "42", UserID: "99", InputTokens: 10,
		}}
	}
	// 直接构造热、冷账单合并后的视图，验证报表在 PostgreSQL 中的筛选和聚合。
	view := func(items []entry) billingView {
		return billingView{
			SQL: `WITH bills AS (
				SELECT (e->>'id')::bigint AS id, (e->>'created_at')::timestamptz AS created_at,
				       e-'marker' AS item, COALESCE(e->>'marker','') AS marker
				FROM jsonb_array_elements($1::jsonb) e
			)`,
			Args: []any{string(jsonData(items))}, SiteID: siteID, ReadAt: now, Snapshot: "x", Syncing: true,
			Query: remote.BillingQuery{Page: 1, PageSize: 100},
		}
	}
	t.Run("按历史倍率、模型、账户、分组和计费类型精确汇总", func(t *testing.T) {
		rows := []entry{bill("1", "7", time.Hour), bill("2", "7", 0), bill("3", "7", 0),
			bill("4", "7", 0), bill("5", "8", 0), bill("6", "7", 0), bill("7", "7", 0)}
		rows[0].AccountName, rows[0].GroupName = "账户旧名", "分组旧名"
		rows[1].Cost = "0.000000000000000001"
		*rows[2].RateMultiplier = 0.5
		rows[3].Model = "n"
		rows[5].GroupID = "4"
		rows[6].Unit = "subscription"
		got, err := s.aggregateConsumption(ctx, view(rows))
		if err != nil {
			t.Fatal(err)
		}
		if !got.Syncing || got.Total != len(rows) || len(got.Items) != 6 {
			t.Fatalf("汇总范围或笔数错误: %+v", got)
		}
		var count int
		found := false
		for _, group := range got.Items {
			count += group.Count
			if group.ID == "2" {
				found = true
				if group.Count != 2 || group.Cost != "0.100000000000000001" || group.AccountName != "同名" || group.GroupName != "分组" {
					t.Fatalf("同组应取最新名称和代表账单，金额精确到 18 位: %+v", group)
				}
			}
		}
		if !found || count != got.Total {
			t.Fatal("汇总未保留最新账单，或各组笔数与总数不符")
		}
		raw := jsonData(got)
		for _, field := range []string{"user_id", "api_key_id", "input_tokens", "upstream_ratio", "marker"} {
			if bytes.Contains(raw, []byte(`"`+field+`"`)) {
				t.Fatalf("汇总泄露明细字段 %s", field)
			}
		}
	})
	t.Run("较早基准和各账户最新可比记录独立于下拉框窗口", func(t *testing.T) {
		rows := []entry{bill("1", "7", time.Hour), bill("9007199254740992", "8", 30*time.Minute),
			bill("9007199254740993", "8", 30*time.Minute), bill("4", "8", 0),
			bill("5", "8", 0), bill("6", "8", 0), bill("7", "8", 0), bill("8", "8", 0)}
		rows[2].UpstreamRatio = nil
		rows[3].GroupID = "4"
		rows[4].ResponseModel = "n"
		rows[5].BillingMode = "image"
		rows[6].Unit = "subscription"
		rows[7].Model = "n"
		for i := 0; i < 110; i++ {
			rows = append(rows, bill(strconv.Itoa(100+i), "9", time.Duration(i+1)*time.Second))
		}
		v := view(rows)
		got, err := s.compareBilling(ctx, v, "1", "")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Syncing || got.BaseID != "1" || len(got.Choices) != 101 || !slices.Contains(got.Models, "n") || !slices.Contains(got.Models, "m") {
			t.Fatalf("基准账单、模型或选项不符: %s %v %d", got.BaseID, got.Models, len(got.Choices))
		}
		choices := make(map[string]bool)
		for _, option := range got.Choices {
			if choices[option.ID] || option.Model != "m" {
				t.Fatal("基准候选重复或包含其他模型")
			}
			choices[option.ID] = true
		}
		if !choices["1"] || !choices["100"] || choices["209"] {
			t.Fatal("应只额外保留选中的旧基准")
		}
		byID := make(map[string]remote.BillingItem)
		for _, item := range got.Items {
			byID[item.ID] = item
		}
		latest := byID["9007199254740993"]
		if len(got.Items) != 3 || byID["1"].AccountID != "7" || byID["100"].AccountID != "9" || latest.AccountID != "8" || latest.UpstreamRatio != nil {
			t.Fatalf("同一时间取大编号，缺价不能由旧价替代: %+v", got.Items)
		}
		selected, err := s.compareBilling(ctx, v, "", "n")
		if err != nil || selected.BaseID != "8" || len(selected.Choices) != 1 || selected.Choices[0].Model != "n" {
			t.Fatalf("指定模型时应选择该模型最新一笔: %+v %v", selected, err)
		}
		missing, err := s.compareBilling(ctx, v, "999", "")
		if err != nil || missing.BaseID != "" || len(missing.Items) != 0 {
			t.Fatalf("基准账单不存在时不能偷偷换单: %s %v", missing.BaseID, err)
		}
	})
	t.Run("补测必须核验且仅可按相同倍率跨分组比价", func(t *testing.T) {
		rows := []entry{bill("1", "7", time.Minute), bill("2", "8", time.Minute),
			bill("3", "9", time.Minute), bill("4", "10", time.Minute), bill("5", "11", time.Minute)}
		rows[1].GroupID = "4"
		*rows[2].RateMultiplier = 0.5
		for i := range rows[:4] {
			r := &rows[i]
			r.Marker = fmt.Sprintf("sub2api-manager-probe/%032x", i+1)
			a := probeAttempt{VerifiedBillID: r.ID, InferenceSucceeded: i != 3, Source: "idle",
				AccountID: r.AccountID, GroupID: r.GroupID, Model: r.Model, APIKeyID: 42, Started: r.CreatedAt}
			rec, err := store.Insert(ctx, Record{Kind: probeAttemptKind, Scope: siteID, Key: r.Marker, Data: jsonData(a)})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Delete(ctx, rec.Kind, rec.ID, rec.Version)
		}
		v := view(rows)
		got, err := s.compareBilling(ctx, v, "1", "")
		if err != nil || len(got.Items) != 2 {
			t.Fatalf("仅应保留两笔同倍率且已核验的补测: %+v %v", got.Items, err)
		}
		for _, item := range got.Items {
			if item.ProbeSource != "idle" || item.ProbeUnverified || (item.ID != "1" && item.ID != "2") {
				t.Fatalf("不符合补测比价条件: %+v", item)
			}
		}
		business, err := s.compareBilling(ctx, v, "5", "")
		if err != nil || len(business.Items) != 1 || business.Items[0].ID != "5" {
			t.Fatalf("业务账单不应混入补测: %+v %v", business.Items, err)
		}
		for i := 0; i < 101; i++ {
			rows = append(rows, bill(strconv.Itoa(100+i), "11", 0))
		}
		choices, err := s.compareBilling(ctx, view(rows), "", "m")
		if err != nil || choices.BaseID != "200" || len(choices.Choices) != 101 || !slices.ContainsFunc(choices.Choices, func(b remote.BillingItem) bool {
			return b.ID == "3" && b.ProbeSource == "idle" && !b.ProbeUnverified
		}) {
			t.Fatalf("超过 100 条时仍应提供最近已核验补测: %s %d %v", choices.BaseID, len(choices.Choices), err)
		}
	})
	t.Run("交接期间同一账单只算一次，凭证范围与快照之外的记录不参与", func(t *testing.T) {
		p := localPanel{site: Site{ID: siteID}, auth: remote.Auth{Token: "report-test"}}
		other := p
		other.auth.Token = "previous-report-test"
		defer db.ExecContext(ctx, "DELETE FROM manager_billing_records WHERE site_id=$1", siteID)
		older := stored(bill("1", "7", 15*time.Minute).BillingItem)
		fresh := stored(bill("2", "8", time.Minute).BillingItem)
		duplicate := fresh
		duplicate.Item.Cost = "10"
		if err := s.saveArchived(ctx, p, []storedBill{older, duplicate}); err != nil {
			t.Fatal(err)
		}
		if err := s.saveArchived(ctx, other, []storedBill{stored(bill("7", "9", 10*time.Minute).BillingItem)}); err != nil {
			t.Fatal(err)
		}
		hot := []storedBill{fresh, stored(bill("3", "10", time.Minute).BillingItem)}
		v := billingView{SiteID: siteID, SQL: billingViewSQL, ReadAt: now, anchor: billingAnchor{Total: 2}, Args: []any{
			siteID, p.billingScope(), now.Add(-time.Hour), now.Add(time.Hour), jsonData(hot), fresh.CreatedAt, int64(2),
		}}
		summary, err := s.aggregateConsumption(ctx, v)
		if err != nil || summary.Syncing || summary.Total != 2 || len(summary.Items) != 2 || summary.Items[0].ID != "2" || summary.Items[0].Cost != "0.1" {
			t.Fatalf("跨层汇总未正确排重、隔离或应用时间边界: %+v %v", summary, err)
		}
		got, err := s.compareBilling(ctx, v, "1", "")
		if err != nil || got.BaseID != "1" || len(got.Items) != 2 || got.Items[0].ID != "2" || got.Items[0].Cost != "0.1" {
			t.Fatalf("未能使用数据库中的基准单与热账单比价: %+v %v", got, err)
		}
		v.anchor.Total = 3
		if partial, err := s.aggregateConsumption(ctx, v); err != nil || !partial.Syncing {
			t.Fatal("查询期间账单数变化时不能把分组小计标为完整账单", err)
		}
	})
	t.Run("Redis停用时可定位刚翻到的第一百一十笔热账单", func(t *testing.T) {
		p := localPanel{site: Site{ID: randomID(12)}, auth: remote.Auth{Token: "report-offline"}}
		defer db.ExecContext(ctx, "DELETE FROM manager_billing_records WHERE site_id=$1", p.site.ID)
		var recent []remote.BillingItem
		for i := 1; i <= 120; i++ {
			recent = append(recent, bill(strconv.Itoa(i), "7", time.Duration(i)*time.Second).BillingItem)
		}
		if _, err := s.ingestBills(ctx, p, recent[100:], now); err != nil {
			t.Fatal(err)
		}
		hot := make([]storedBill, 100)
		for i := range hot {
			hot[i] = stored(recent[i])
		}
		v := billingView{SiteID: p.site.ID, SQL: billingViewSQL, ReadAt: now, anchor: billingAnchor{Total: 120}, Args: []any{
			p.site.ID, p.billingScope(), now.Add(-time.Hour), now.Add(time.Hour), jsonData(hot), now, int64(200),
		}}
		got, err := s.compareBilling(ctx, v, "110", "")
		if err != nil || got.BaseID != "110" || len(got.Items) != 2 {
			t.Fatalf("第六页基准单丢失: %s %v", got.BaseID, err)
		}
	})
	t.Run("空区间返回数组", func(t *testing.T) {
		empty := view([]entry{})
		summary, err := s.aggregateConsumption(ctx, empty)
		if err != nil || summary.Total != 0 || summary.Items == nil || len(summary.Items) != 0 {
			t.Fatalf("空汇总不应包含记录: %+v %v", summary, err)
		}
		got, err := s.compareBilling(ctx, empty, "", "")
		if err != nil || got.BaseID != "" || got.Items == nil || got.Models == nil || got.Choices == nil {
			t.Fatalf("空比价不应返回空指针: %+v %v", got, err)
		}
	})
}
