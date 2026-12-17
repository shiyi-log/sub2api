package control

import (
	"testing"
	"time"

	"sub2api-manager/server/remote"
)

func TestSpliceBillingCacheHead(t *testing.T) {
	created := time.Date(2026, 12, 17, 7, 0, 0, 0, remote.BillingZone)
	oldRows := []remote.BillingItem{
		{ID: "104", CreatedAt: created},
		{ID: "103", CreatedAt: created.Add(-time.Second)},
		{ID: "102", CreatedAt: created.Add(-2 * time.Second)},
		{ID: "101", CreatedAt: created.Add(-3 * time.Second)},
	}
	old := billingCacheData{Generation: "old-generation", PageSize: 3, Total: 4, Items: billingItems(oldRows)}
	fresh := remote.BillingPage{Page: 1, PageSize: 3, Total: 5, Items: []remote.BillingItem{
		{ID: "105", CreatedAt: created.Add(time.Second)},
		oldRows[0], oldRows[1],
	}}
	merged, ok := spliceBillingHead(old, fresh, "new-generation")
	if !ok || merged.Parent != old.Generation || merged.Total != 5 || len(merged.Items) != 5 {
		t.Fatalf("新增记录没有与历史账单拼接: %+v", merged)
	}
	for i, id := range []string{"105", "104", "103", "102", "101"} {
		if merged.Items[i].Item.ID != id {
			t.Fatalf("第 %d 条缓存记录是 %s，期望 %s", i, merged.Items[i].Item.ID, id)
		}
	}
	if _, ok := spliceBillingHead(old, remote.BillingPage{
		PageSize: 3, Total: 5, Items: []remote.BillingItem{{ID: "105", CreatedAt: created.Add(time.Second)}, oldRows[0], {ID: "099", CreatedAt: created.Add(-4 * time.Second)}},
	}, "misaligned"); ok {
		t.Fatal("旧首页记录错位时仍复用了缓存尾部")
	}
}

func TestBillingCacheOrdering(t *testing.T) {
	now := time.Now()
	if !billingRowsOrdered([]remote.BillingItem{
		{ID: "9", CreatedAt: now},
		{ID: "8", CreatedAt: now},
		{ID: "7", CreatedAt: now.Add(-time.Second)},
	}) {
		t.Fatal("合法的时间和编号降序被拒绝")
	}
	for _, rows := range [][]remote.BillingItem{
		{{ID: "8", CreatedAt: now}, {ID: "9", CreatedAt: now}},
		{{ID: "8", CreatedAt: now}, {ID: "7", CreatedAt: now.Add(time.Second)}},
	} {
		if billingRowsOrdered(rows) {
			t.Fatal("顺序不一致的账单进入了缓存")
		}
	}
}
