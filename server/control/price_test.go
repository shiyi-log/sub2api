package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-manager/server/pricing"
	"sub2api-manager/server/remote"
)

func TestModelPlazaWithoutAccountRateEndpoint(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/model-plaza":
					_, _ = w.Write([]byte(`{"code":0,"data":{"groups":[
						{"id":5,"rate_multiplier":2,"models":[{"name":"m","pricing":{"input_price":0.000002}}]},
						{"id":6,"rate_multiplier":2,"user_rate_multiplier":0.5,"models":[{"name":"m","pricing":{"input_price":0.000002}}]},
						{"id":7,"rate_multiplier":2,"user_rate_multiplier":0,"models":[{"name":"m","pricing":{"input_price":0.000002}}]}
					]}}`))
				case "/api/v1/groups/rates":
					w.WriteHeader(status)
					if status == http.StatusOK {
						_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
					}
				default:
					t.Errorf("意外请求 %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(fixture.Close)
			client, err := remote.New(remote.Config{Kind: remote.KindSub2API, BaseURL: fixture.URL,
				AllowPrivate: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
			if err != nil {
				t.Fatal(err)
			}
			data, err := client.Pricing(t.Context(), remote.Auth{Token: "price-test-token"})
			if err != nil {
				t.Fatal(err)
			}
			quotes, err := catalogQuotes(remote.KindSub2API, data)
			if err != nil {
				t.Fatal(err)
			}
			result, err := pricing.Estimate(pricing.Request{Model: "m", Input: 1000000}, quotes)
			want := []string{"0", "1"}
			if status == http.StatusOK {
				want = append(want, "4")
			}
			if err != nil || len(result.Items) != len(want) {
				t.Fatalf("账号报价数量异常 %v, %+v", err, result.Items)
			}
			for i, item := range result.Items {
				if item.Total == nil || *item.Total != want[i] || item.Rank != i+1 {
					t.Fatalf("账号价格或排名异常 %+v", item)
				}
			}
		})
	}
}

func TestPriceRefreshPreservesEvidenceAcrossFailures(t *testing.T) {
	dsn := os.Getenv("MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MANAGER_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	var unavailable, missingRates, malformed, emptyCatalog atomic.Bool
	var upstreamRequests atomic.Int64
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamRequests.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer price-test-token" {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var data json.RawMessage
		switch r.URL.Path {
		case "/api/v1/user/profile":
			data = json.RawMessage(`{"id":42,"username":"pricing"}`)
		case "/api/v1/groups/available":
			data = json.RawMessage(`[{"id":5,"name":"visible pricing group","status":"active","platform":"openai"}]`)
		case "/api/v1/model-plaza":
			if malformed.Load() {
				data = json.RawMessage(`{}`)
				break
			}
			if emptyCatalog.Load() {
				data = json.RawMessage(`{"groups":[{"id":5,"models":[]}]}`)
				break
			}
			http.NotFound(w, r)
			return
		case "/api/v1/channels/available":
			data = json.RawMessage(`[{
				"platforms": [{
					"groups": [{"id":5,"rate_multiplier":1}, {"id":9,"rate_multiplier":1}],
					"supported_models": [{"name":"fixture-price-model",
						"pricing":{"billing_mode":"token","input_price":0.000002,"output_price":0.000006}}]
				}]
			}]`)
		case "/api/v1/groups/rates":
			if missingRates.Load() {
				http.NotFound(w, r)
				return
			}
			if unavailable.Load() {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			data = json.RawMessage(`{"5":0.5}`)
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(fixture.Close)
	s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	site, err := store.Insert(ctx, Record{Kind: "site", Data: jsonData(Site{Name: "price fixture", Kind: remote.KindSub2API, BaseURL: fixture.URL})})
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.Insert(ctx, Record{
		Kind: "account", Scope: site.ID,
		Data:   jsonData(Account{Name: "pricing", RemoteID: "42", PriceStatus: "unchecked"}),
		Secret: jsonData(accountSecret{Access: "price-test-token"}),
	})
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	s.registerPrices(mux)
	invoke := func(method, route, payload string, dest any) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, route, strings.NewReader(payload)))
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "price-test-token") {
			t.Fatalf("%s: unexpected response %d: %s", route, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), dest); err != nil {
			t.Fatal(err)
		}
	}

	refresh := "/api/v1/prices/sources/" + account.ID + "/refresh"
	var first priceSource
	invoke(http.MethodPost, refresh, "", &first)
	if first.Status != "partial" || first.QuoteCount != 1 || first.ReferenceCount != 1 ||
		first.EstimableCount != 0 || first.Source != "sub2api_channels" || first.ObservedAt == nil || first.CheckedAt == nil {
		t.Fatalf("unexpected initial price source: %+v", first)
	}
	snapshot, err := store.GetByKey(ctx, "price_snapshot", site.ID, account.ID)
	if err != nil || strings.Contains(string(snapshot.Data), "sub2api_usage") {
		t.Fatal("price snapshot included billing usage data")
	}
	// 模拟升级前的混合快照，新版读取旧缓存时也必须排除账单来源。
	var cached []pricing.Quote
	if err := json.Unmarshal(snapshot.Data, &cached); err != nil || len(cached) != first.QuoteCount {
		t.Fatalf("unexpected price cache: %v, %+v", err, cached)
	}
	legacy := cached[0]
	legacy.Model, legacy.Source, legacy.Basis = "historical-price-model", "sub2api_usage", ""
	snapshot.Data = jsonData(append(cached, legacy))
	if _, err := store.Update(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	var result pricing.Response
	requestsBeforeEstimate := upstreamRequests.Load()
	var models []string
	invoke(http.MethodGet, "/api/v1/prices/models", "", &models)
	if !slices.Contains(models, "fixture-price-model") || slices.Contains(models, legacy.Model) {
		t.Fatalf("unexpected cached models: %v", models)
	}
	invoke(http.MethodPost, "/api/v1/prices/estimate", `{"model":"fixture-price-model","input_tokens":1000000}`, &result)
	if len(result.Items) != 1 || result.Items[0].Quote.GroupID != "5" ||
		result.Items[0].Total == nil || *result.Items[0].Total != "1" || result.Items[0].Rank != 0 || upstreamRequests.Load() != requestsBeforeEstimate {
		t.Fatalf("unexpected account pricing: %+v", result.Items)
	}
	invoke(http.MethodPost, "/api/v1/prices/estimate", `{"model":"historical-price-model","input_tokens":1000000}`, &result)
	if len(result.Items) != 0 || upstreamRequests.Load() != requestsBeforeEstimate {
		t.Fatalf("estimate request accessed upstream usage or pricing data: %+v", result.Items)
	}

	unavailable.Store(true)
	var second priceSource
	invoke(http.MethodPost, refresh, "", &second)
	if second.Status != "rate_limited" || second.QuoteCount != first.QuoteCount || second.ObservedAt == nil ||
		!first.ObservedAt.Equal(*second.ObservedAt) || second.CheckedAt == nil || second.CheckedAt.Before(*first.CheckedAt) {
		t.Fatalf("failed refresh changed the last successful observation: %+v", second)
	}
	var statuses []priceSource
	requestsAfterFailure := upstreamRequests.Load()
	invoke(http.MethodGet, "/api/v1/prices/sources", "", &statuses)
	invoke(http.MethodPost, "/api/v1/prices/estimate", `{"model":"fixture-price-model","input_tokens":1000000}`, &result)
	if len(result.Items) != 1 || result.Items[0].Total == nil || *result.Items[0].Total != "1" ||
		upstreamRequests.Load() != requestsAfterFailure {
		t.Fatal("cached estimate was lost or retried the upstream after a failed refresh")
	}
	if !slices.ContainsFunc(statuses, func(source priceSource) bool {
		return source.AccountID == account.ID && source.Status == "rate_limited" && source.QuoteCount == first.QuoteCount &&
			source.Source == first.Source && source.ReferenceCount == first.ReferenceCount
	}) {
		t.Fatal("采集失败后应保留最近一次尝试状态")
	}

	// 429 仅代表本轮无法读取。随后确认空目录时才应移除已下架的模型。
	unavailable.Store(false)
	malformed.Store(true)
	var invalid priceSource
	invoke(http.MethodPost, refresh, "", &invalid)
	if invalid.Status != "malformed" || invalid.QuoteCount != first.QuoteCount || invalid.ObservedAt == nil || !invalid.ObservedAt.Equal(*first.ObservedAt) {
		t.Fatalf("无效目录覆盖了可用快照 %+v", invalid)
	}
	malformed.Store(false)

	// 老站点缺少广场与倍率接口时，公开的渠道价可供参考，但不能作为账号价排名。
	missingRates.Store(true)
	var reference priceSource
	invoke(http.MethodPost, refresh, "", &reference)
	invoke(http.MethodPost, "/api/v1/prices/estimate", `{"model":"fixture-price-model","input_tokens":1000000}`, &result)
	if reference.Status != "partial" || reference.ReferenceCount != 1 || reference.EstimableCount != 0 ||
		len(result.Items) != 1 || result.Items[0].Rank != 0 || result.Items[0].Total == nil || *result.Items[0].Total != "2" {
		t.Fatalf("缺少倍率接口时渠道参考价异常 %+v, %+v", reference, result.Items)
	}
	missingRates.Store(false)
	emptyCatalog.Store(true)
	var empty priceSource
	invoke(http.MethodPost, refresh, "", &empty)
	invoke(http.MethodPost, "/api/v1/prices/estimate", `{"model":"fixture-price-model","input_tokens":1000000}`, &result)
	invoke(http.MethodGet, "/api/v1/prices/models", "", &models)
	if empty.QuoteCount != 0 || len(result.Items) != 0 || slices.Contains(models, "fixture-price-model") {
		t.Fatal("成功刷新空目录后仍有已撤下的报价")
	}
}

func TestPriceSnapshotExcludesLegacyBillingAndExpiredQuotesFromRanking(t *testing.T) {
	now := time.Now().UTC()
	price := "2"
	quote := pricing.Quote{
		SiteID: "site", AccountID: "account", GroupID: "g", Model: "sample", Currency: "USD",
		Source: "sub2api", BillingMode: pricing.Token, Input: &price, ObservedAt: now.Add(-25 * time.Hour),
	}
	legacy := quote
	legacy.Source, legacy.ObservedAt = "sub2api_usage", now
	cache, err := readPriceSnapshot(jsonData([]pricing.Quote{quote, legacy}), now)
	if err != nil || len(cache) != 1 || cache[0].Source != quote.Source {
		t.Fatalf("unexpected cached prices: %+v, %v", cache, err)
	}
	result, err := pricing.Estimate(pricing.Request{Model: quote.Model, Input: 1000}, cache)
	if err != nil || len(result.Items) != 1 || result.Items[0].Rank != 0 ||
		result.Items[0].Total != nil || result.Items[0].Reason != "stale_price" {
		t.Fatalf("unexpected stale estimate: %+v, %v", result, err)
	}
	account := Account{ID: quote.AccountID, SiteID: quote.SiteID, Groups: []Group{{ID: "g", Status: "active"}}}
	source := sourceSummary(account, cache, now)
	if !source.Stale || source.QuoteCount != 1 || source.EstimableCount != 0 || source.ReferenceCount != 0 {
		t.Fatalf("unexpected cached source: %+v", source)
	}
}

func TestIncludeUnpricedModelsRequiresFreshAccessibleDirectory(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-25 * time.Hour)
	account := Account{ID: "account", SiteID: "site", Groups: []Group{
		{ID: "allowed", Status: "active"}, {ID: "inactive", Status: "inactive"},
	}}
	key := GatewayKey{
		AccountID: account.ID, SiteID: account.SiteID, GroupID: "allowed", Enabled: true, Status: "active",
		DirectoryStatus: "ok", DirectorySyncedAt: &now, CheckedAt: &now, Models: []string{"new-model", "already-priced"},
	}
	expired, inaccessible, disabled := key, key, key
	expired.DirectorySyncedAt, expired.Models = &old, []string{"stale-model"}
	inaccessible.GroupID, inaccessible.Models = "inactive", []string{"hidden-model"}
	disabled.ExpiresAt, disabled.Models = &old, []string{"expired-key-model"}
	existing := []pricing.Quote{{SiteID: account.SiteID, AccountID: account.ID, GroupID: key.GroupID, Model: "already-priced"}}
	got := includeUnpricedModels(existing, map[string]Account{account.ID: account}, []GatewayKey{key, expired, inaccessible, disabled}, now)
	if len(got) != 2 || got[1].Model != "new-model" || got[1].Unavailable != "missing_price" || got[1].Input != nil {
		t.Fatalf("unexpected directory estimates: %+v", got)
	}
}
