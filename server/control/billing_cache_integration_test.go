package control

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"sub2api-manager/server/remote"
)

func TestBillingCacheWorkflow(t *testing.T) {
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
	if err = store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	const (
		baseID = int64(9007199254740992)
		marker = "sub2api-manager-probe/1234567890abcdef1234567890abcdef"
		dates  = "?start_date=2024-01-01&end_date=2024-01-01"
		bills  = "/api/v1/local/billing" + dates
		report = "/api/v1/local/consumption-summary" + dates
	)
	start := time.Date(2024, 1, 1, 8, 0, 0, 0, remote.BillingZone)
	var reads, total, lastSize atomic.Int32
	var forbidden, burst, late atomic.Bool
	total.Store(1103)
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != "GET" || r.URL.Path != "/api/v1/admin/usage" || r.Header.Get("X-API-Key") != "test-billing-admin" {
			t.Error("本机用量接口或管理凭证不正确")
			w.WriteHeader(403)
			return
		}
		if forbidden.Load() {
			w.WriteHeader(403)
			return
		}
		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		size, _ := strconv.Atoi(q.Get("page_size"))
		lastSize.Store(int32(size))
		n := int(total.Load())
		items := []any{}
		spacing := time.Second
		if burst.Load() {
			spacing = 250 * time.Millisecond
		}
		for i := n - (page-1)*size; i > max(n-page*size, 0); i-- {
			sequence := i
			if late.Load() {
				sequence--
			}
			row := map[string]any{
				"id": baseID + int64(sequence), "created_at": start.Add(time.Duration(sequence) * spacing),
				"account_id": 7, "group_id": 3, "api_key_id": 42, "user_id": 90, "model": "m",
				"input_tokens": 100, "cache_read_tokens": 24, "actual_cost": json.Number("0.000000000000000001"),
			}
			if i == 1 {
				row["user_agent"] = marker
			}
			items = append(items, row)
		}
		reply(w, 200, map[string]any{"code": 0, "data": map[string]any{
			"page": page, "page_size": size, "total": n, "items": items,
		}})
	}))
	defer panel.Close()
	site := Site{Name: "local", Owned: true, Kind: remote.KindSub2API, BaseURL: panel.URL}
	source, err := store.Insert(ctx, Record{Kind: "site", Key: "sub2api:" + panel.URL, Data: jsonData(site),
		Secret: jsonData(remote.Auth{AdminKey: true, Token: "test-billing-admin"})})
	if err != nil {
		t.Fatal(err)
	}
	attempt := probeAttempt{AccountID: "7", GroupID: "3", APIKeyID: 42, Model: "m", Started: start, Source: "idle"}
	if _, err := store.Insert(ctx, Record{Kind: probeAttemptKind, Scope: source.ID, Key: marker, Data: jsonData(attempt)}); err != nil {
		t.Fatal(err)
	}

	cache := miniredis.RunT(t)
	newManager := func() *Server {
		client := redis.NewClient(&redis.Options{Addr: cache.Addr(), MaxRetries: -1, DialerRetries: 1})
		t.Cleanup(func() { _ = client.Close() })
		app := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
		app.SetLocalBillingURL(panel.URL)
		app.SetBillingCache(client)
		return app
	}
	app := newManager()
	fetch := func(path string, status int) billingPage {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if r.URL.Path == "/api/v1/local/consumption-summary" {
			app.consumptionSummary(w, r)
			if bytes.Contains(w.Body.Bytes(), []byte(`"api_key_id"`)) || bytes.Contains(w.Body.Bytes(), []byte(`"user_id"`)) {
				t.Fatal("消费汇总返回了账单私有字段")
			}
		} else {
			app.localBilling(w, r)
		}
		if w.Code != status || bytes.Contains(w.Body.Bytes(), []byte(marker)) || bytes.Contains(w.Body.Bytes(), []byte("test-billing-admin")) {
			t.Fatalf("账单响应状态为 %d，期望 %d，或返回了内部标识", w.Code, status)
		}
		var page billingPage
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
		}
		return page
	}
	// 首屏只读取指定数量。已有账单不会因更换页大小或切换页面而重复落库。
	first := fetch(bills+"&page_size=20", 200)
	if reads.Load() != 1 || lastSize.Load() != 20 || first.Total != 1103 || len(first.Items) != 20 || !first.Syncing {
		t.Fatal("首页不应预读全部历史", reads.Load(), first.Total, len(first.Items), first.Syncing)
	}
	countRows := func(want int) {
		t.Helper()
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM manager_billing_records WHERE site_id=$1", source.ID).Scan(&count); err != nil || count != want {
			t.Fatalf("历史记录数 %d，期望 %d：%v", count, want, err)
		}
	}
	countRows(20)
	total.Add(1)
	late.Store(true)
	fetch(bills+"&page_size=20&page=2&snapshot="+url.QueryEscape(first.Snapshot), 409)
	late.Store(false)
	next := fetch(bills+"&page_size=20&page=2&snapshot="+url.QueryEscape(first.Snapshot), 200)
	if len(next.Items) != 20 || next.Items[0].ID != strconv.FormatInt(baseID+1083, 10) || next.Items[19].ID != strconv.FormatInt(baseID+1064, 10) || next.Total != 1103 || next.Snapshot != first.Snapshot {
		t.Fatal("新单挤占了原有分页")
	}
	p, err := app.localPanel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var queue billingQueue
	if len(app.billingWindows) < 2 {
		t.Fatal("历史补齐请求未入队")
	}
	for len(app.billingWindows) > 0 {
		queue.add(<-app.billingWindows)
	}
	if len(queue) != 1 || queue[0].Page != 1 || queue[0].PageSize != 500 {
		t.Fatal("历史补齐必须从首批第一页开始，且不可重复排队")
	}
	q := queue[0]
	for q.Page = 1; q.Page <= 3; q.Page++ {
		before := reads.Load()
		more, err := app.fillBillingDay(ctx, p, q, time.Now())
		if err != nil || more != (q.Page < 3) || reads.Load() != before+1 {
			t.Fatal("单轮仅补一页，按需继续", q.Page, more, err)
		}
	}
	countRows(1104)
	if len(cache.Keys()) > 0 {
		t.Fatal("历史账单仍在 Redis")
	}
	app = newManager()
	full := fetch(bills, 200)
	if full.Syncing || full.Total != 1104 || len(full.Items) != 500 || full.Items[0].Cost != "0.000000000000000001" || *full.Items[0].CacheReadTokens != 24 {
		t.Fatal("数据库读取金额、缓存字段或总数错误")
	}
	tail := fetch(bills+"&page=3&snapshot="+url.QueryEscape(full.Snapshot), 200)
	if len(tail.Items) != 104 || tail.Items[103].ProbeSource != "idle" || lastSize.Load() != 1 {
		t.Fatal("历史翻页未使用数据库或补测标记丢失")
	}
	probe := fetch(bills+"&source=probes&record="+strconv.FormatInt(baseID+1, 10), 200)
	if probe.Total != 1 || probe.Items[0].ProbeSource != "idle" {
		t.Fatal("补测筛选不正确")
	}
	other := fetch(bills+"&source=other&model=m&page_size=5", 200)
	if other.Total != 1103 || len(other.Items) != 5 {
		t.Fatal("业务筛选不正确")
	}
	fetch(bills+"&source=probes&model=m&page_size=5&page=2&snapshot="+url.QueryEscape(other.Snapshot), 409)
	if noModel := fetch(bills+"&model=none", 200); noModel.Total != 0 {
		t.Fatal("模型筛选返回了无关记录")
	}
	if summary := fetch(report, 200); summary.Total != 1104 || len(summary.Items) != 500 {
		t.Fatal("汇总页与账单不一致")
	}
	fetch(bills+"&page=2&snapshot=wrong", 409)
	forbidden.Store(true)
	fetch(bills, 403)
	fetch(bills+"&page=2&snapshot="+url.QueryEscape(full.Snapshot), 403)
	source.Secret = []byte{}
	if source, err = store.Update(ctx, source); err != nil {
		t.Fatal(err)
	}
	before := reads.Load()
	fetch(bills+"&page=2&snapshot="+url.QueryEscape(full.Snapshot), 403)
	if reads.Load() != before {
		t.Fatal("移除本地管理凭证后仍向原站发送了请求")
	}
	source.Secret = jsonData(remote.Auth{AdminKey: true, Token: "test-billing-admin"})
	if _, err = store.Update(ctx, source); err != nil {
		t.Fatal(err)
	}
	forbidden.Store(false)
	now := time.Now().UTC().Truncate(time.Microsecond)
	recent := remote.BillingItem{ID: "10", CreatedAt: now.Add(-4 * time.Minute), Cost: "0.25", Model: "m"}
	older := remote.BillingItem{ID: "11", CreatedAt: now.Add(-5 * time.Minute), Cost: "0.12"}
	if _, err = app.ingestBills(ctx, p, []remote.BillingItem{recent, older}, now); err != nil {
		t.Fatal(err)
	}
	countRows(1105)
	if rows := app.recentBills(ctx, p, now, nil); len(rows) != 1 || rows[0].ID != "10" {
		t.Fatal("近五分钟账单未保留在 Redis")
	}
	changed := p
	changed.auth.Token = "rotated"
	if len(app.recentBills(ctx, changed, now, nil)) != 0 {
		t.Fatal("不同管理凭证复用了原缓存")
	}
	app = newManager()
	if err = app.archiveExpired(ctx, p, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	countRows(1106)
	if len(cache.Keys()) != 0 {
		t.Fatal("到期账单未从 Redis 清理")
	}
	if _, err = app.ingestBills(ctx, p, []remote.BillingItem{recent}, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	countRows(1106)
	t.Run("高峰五分钟超过一批，清空缓存后可从原站继续归档", func(t *testing.T) {
		burst.Store(true)
		defer burst.Store(false)
		surge := p
		surge.site.ID = randomID(12)
		now := start.Add(276 * time.Second)
		for q.Page = 1; q.Page <= 3; q.Page++ {
			if more, err := app.fillBillingDay(ctx, surge, q, now); err != nil || more != (q.Page < 3) {
				t.Fatal(q.Page, err)
			}
		}
		if got := len(app.recentBills(ctx, surge, now, nil)); got != 1104 {
			t.Fatal("热账单被截断", got)
		}
		now = now.Add(6 * time.Minute)
		if err := app.archiveExpired(ctx, surge, now); err != nil {
			t.Fatal(err)
		}
		idx, _ := surge.hotKeys()
		if got := app.currentBillingCache().ZCard(ctx, idx).Val(); got != 604 {
			t.Fatal("转存应分批执行", got)
		}
		cache.FlushAll()
		for q.Page = 1; q.Page <= 3; q.Page++ {
			if _, err := app.fillBillingDay(ctx, surge, q, now); err != nil {
				t.Fatal(err)
			}
		}
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM manager_billing_records WHERE site_id=$1", surge.site.ID).Scan(&count); err != nil || count != 1104 {
			t.Fatal("重启后缺单或重复", count, err)
		}
	})
	cache.Close()
	if got := fetch(bills+"&page_size=20", 200); got.Total != 1104 || len(got.Items) != 20 || got.Syncing {
		t.Fatal("Redis 故障影响数据库账单")
	}

	total.Store(0)
	if got := fetch(bills, 200); got.Total != 0 || len(got.Items) != 0 || got.Syncing {
		t.Fatal("原站清除后仍显示过期账单")
	}
	total.Store(10)
	if got := fetch(bills, 200); got.Total != 10 || len(got.Items) != 10 || got.Syncing {
		t.Fatal("原站重新恢复后未同步")
	}
}
