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
	var reads, total atomic.Int32
	var forbidden atomic.Bool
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
		n := int(total.Load())
		items := []any{}
		for i := n - (page-1)*size; i > max(n-page*size, 0); i-- {
			row := map[string]any{
				"id": baseID + int64(i), "created_at": start.Add(time.Duration(i) * time.Second),
				"account_id": 7, "group_id": 3, "api_key_id": 42, "user_id": 90, "model": "m",
				"input_tokens": 100, "actual_cost": json.Number("0.000000000000000001"),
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
	checkPages := func(path string, wantReads int32) string {
		t.Helper()
		before := reads.Load()
		first := fetch(path, 200)
		n := int(total.Load())
		if first.Total != n || first.PageSize != 500 || first.Snapshot == "" {
			t.Fatal("首页总数、分页大小或快照错误")
		}
		for p, page := 1, first; ; p++ {
			if p > 1 {
				page = fetch(path+"&page="+strconv.Itoa(p)+"&snapshot="+url.QueryEscape(first.Snapshot), 200)
			}
			if path == report && (page.CacheID == "" || page.CacheID != first.CacheID || page.CacheParent != first.CacheParent) {
				t.Fatal("消费汇总缺少一致的缓存版本信息")
			}
			if page.Snapshot != first.Snapshot || page.Page != p || page.Total != first.Total || len(page.Items) != min(500, n) {
				t.Fatalf("第 %d 页与首页不一致", p)
			}
			for _, item := range page.Items {
				if item.ID != strconv.FormatInt(baseID+int64(n), 10) || item.Cost != "0.000000000000000001" {
					t.Fatalf("第 %d 页存在重复、遗漏或金额精度损失", p)
				}
				if path == bills && n == 1 && item.ProbeSource != "idle" {
					t.Fatal("历史账单丢失补测标记")
				}
				n--
			}
			if n == 0 {
				break
			}
		}
		if got := reads.Load() - before; got != wantReads {
			t.Fatalf("读取 %s 请求了 %d 次原站，期望 %d 次", path, got, wantReads)
		}
		return first.Snapshot
	}
	checkPages(bills, 3)
	// 重建管理台实例，验证新进程能通过同一 Redis 实例复用历史页。
	app = newManager()
	checkPages(bills, 1)
	total.Add(1)
	snapshot := checkPages(bills, 1)
	checkPages(report, 1)
	fetch(bills+"&page=2&snapshot=wrong", 409)
	forbidden.Store(true)
	fetch(bills, 403)
	source.Secret = []byte{}
	if source, err = store.Update(ctx, source); err != nil {
		t.Fatal(err)
	}
	before := reads.Load()
	fetch(bills+"&page=2&snapshot="+url.QueryEscape(snapshot), 403)
	if reads.Load() != before {
		t.Fatal("移除本地管理凭证后仍向原站发送了请求")
	}

	// 整次查询开始前缓存断开，翻页仍应能沿用原站直读的快照。
	source.Secret = jsonData(remote.Auth{AdminKey: true, Token: "test-billing-admin"})
	if _, err = store.Update(ctx, source); err != nil {
		t.Fatal(err)
	}
	forbidden.Store(false)
	cache.Close()
	checkPages(bills, 3)
}
