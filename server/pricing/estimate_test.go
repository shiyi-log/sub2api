package pricing

import (
	"testing"
	"time"
)

func TestEstimateAcrossPlatforms(t *testing.T) {
	s2, err := Sub2API([]byte(`{"groups":[{"id":1,"rate_multiplier":5,"user_rate_multiplier":0.5,"models":[
	  {"name":"text-model","pricing":{"billing_mode":"token","input_price":0.000002,"output_price":0.000004,"cache_read_price":0}}
	]}]}`), nil)
	if err != nil || len(s2) != 1 {
		t.Fatalf("sub2api: %v", err)
	}
	newAPI, err := NewAPI([]byte(`{"data":[{"model_name":"text-model","quota_type":0,"model_ratio":1,"completion_ratio":2,"enable_groups":["default","auto"]}]}`),
		[]byte(`{"quota_per_unit":500000}`), []byte(`{"default":{"ratio":1},"auto":{"ratio":"auto"}}`))
	if err != nil || len(newAPI) != 1 {
		t.Fatalf("newapi: %v", err)
	}
	s2[0].SiteID = "sub2api"
	newAPI[0].SiteID = "newapi"
	result, err := Estimate(Request{Model: "text-model", Input: 1000, Output: 500, CacheRead: 600}, append(s2, newAPI...))
	if err != nil || len(result.Items) != 2 {
		t.Fatalf("estimate: %v", err)
	}
	first, second := result.Items[0], result.Items[1]
	if first.Total == nil || *first.Total != "0.002" || first.Charges["cache_read"] != "0" || second.Total != nil || second.Reason != "missing_cache_read_price" {
		t.Fatalf("unexpected estimate: %+v", result)
	}
}

func TestManualPriceAndAlias(t *testing.T) {
	one := "1"
	zero := "0"
	manual := Quote{SiteID: "one", GroupID: "g", Model: "remote-alias", Aliases: []string{"requested"}, Currency: "cny", BillingMode: PerRequest, PerRequest: &one}
	if err := ValidateManual(&manual); err != nil {
		t.Fatal(err)
	}
	quotes := []Quote{manual, {SiteID: "one", GroupID: "g", Model: "requested", Currency: "USD", BillingMode: PerRequest, Source: "newapi_nominal", PerRequest: &one},
		{SiteID: "two", GroupID: "g", Model: "requested", Currency: "USD", BillingMode: PerRequest, Source: "sub2api", PerRequest: &zero}}
	result, err := Estimate(Request{Model: "requested"}, quotes)
	if err != nil || len(result.Items) != 3 {
		t.Fatalf("estimate: %v", err)
	}
	if result.Items[0].Quote.Currency != "CNY" || *result.Items[0].Total != "1" ||
		result.Items[1].Total == nil || *result.Items[1].Total != "0" || result.Items[2].Reason != "manual_override" {
		t.Fatalf("unexpected estimates: %+v", result)
	}
}

func TestUnverifiedPriceIsNotRanked(t *testing.T) {
	data := []byte(`{"data":[{"model_name":"dynamic","quota_type":1,"model_price":2,"billing_mode":"tiered_expr","enable_groups":["all"]},{"model_name":"fixed","quota_type":1,"model_price":2,"enable_groups":["all"]}]}`)
	items, err := NewAPI(data, []byte(`{"quota_per_unit":42}`), []byte(`{"default":{"ratio":1}}`))
	if err != nil || len(items) != 2 || items[0].Unavailable != "dynamic_pricing" || items[1].Unavailable != "unverified_quota_conversion" {
		t.Fatalf("unexpected pricing: %v %+v", err, items)
	}
}

func TestCurrencyAndBasisRanking(t *testing.T) {
	price := func(amount string) *string { return &amount }
	quotes := []Quote{
		{Model: "m", SiteID: "v1", GroupID: "g", Currency: "USD", BillingMode: Token, Input: price("0")},
		{Model: "m", SiteID: "v2", GroupID: "g", Currency: "USD", BillingMode: Token, Input: price("0.000")},
		{Model: "m", SiteID: "v3", GroupID: "g", Currency: "USD", BillingMode: PerRequest, PerRequest: price("0.02")},
		{Model: "m", SiteID: "nominal", GroupID: "g", Currency: "USD", BillingMode: Token, Input: price("100"), Source: "newapi_nominal"},
		{Model: "m", SiteID: "reference", GroupID: "g", Currency: "USD", BillingMode: Token, Input: price("0.01"), Basis: BasisReference},
		{Model: "m", SiteID: "china", GroupID: "g", Currency: "CNY", BillingMode: Token, Input: price("2")},
	}
	result, err := Estimate(Request{Model: "m", Input: 1_000}, quotes)
	if err != nil || len(result.Items) != len(quotes) {
		t.Fatalf("estimate: %v, %+v", err, result)
	}
	for i, check := range []struct {
		site, total string
		rank        int
	}{
		{"china", "0.002", 1}, {"v1", "0", 1}, {"v2", "0", 1}, {"v3", "0.02", 2},
		{"nominal", "0.1", 1}, {"reference", "0.00001", 0},
	} {
		item := result.Items[i]
		if item.Quote.SiteID != check.site || item.Total == nil || *item.Total != check.total || item.Rank != check.rank {
			t.Fatalf("entry %d: %+v", i, item)
		}
	}
	empty, err := Estimate(Request{Model: "m"}, quotes)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range empty.Items {
		if item.Quote.BillingMode == Token && (item.Reason != "usage_required" || item.Total != nil || item.Rank != 0) {
			t.Fatal("token quote with no request quantities was ranked as free")
		}
	}
}

func TestManualOverrideRequiresApplicableUsage(t *testing.T) {
	one, two, three := "1", "2", "3"
	quotes := []Quote{
		{SiteID: "site", GroupID: "g", AccountID: "a", Model: "m", Currency: "USD", Source: "manual", BillingMode: Token,
			Input: &one, Output: &one},
		{SiteID: "site", GroupID: "g", AccountID: "a", Model: "m", Currency: "USD", Source: "sub2api", BillingMode: Token,
			Input: &two, Output: &two, CacheWrite1h: &three},
		{SiteID: "site", GroupID: "g", AccountID: "a", Model: "m", Currency: "USD", Source: "sub2api_channels", BillingMode: Token,
			Input: &two},
		{SiteID: "site", GroupID: "g", AccountID: "b", Model: "m", Currency: "USD", Source: "sub2api", BillingMode: Token,
			Input: &two, Output: &two},
	}
	request := Request{Model: "m", Input: 1000, CacheWrite: 1000, CacheWriteTTL: "1h"}
	result, err := Estimate(request, quotes)
	if err != nil {
		t.Fatal(err)
	}
	first := result.Items[0]
	if first.Quote.Source != "sub2api" || first.Total == nil || *first.Total != "0.005" || first.Charges["cache_write"] != "0.003" {
		t.Fatalf("usable provider price was hidden by an incomplete manual quote: %+v", first)
	}
	for _, item := range result.Items[1:] {
		if item.Total != nil || len(item.Charges) != 0 || item.Reason != "missing_cache_write_price" {
			t.Fatalf("partial estimate was returned: %+v", item)
		}
	}
	request.CacheWrite = 0
	result, err = Estimate(request, quotes)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range result.Items {
		if item.Quote.Source == "sub2api" && item.Quote.AccountID == "a" && item.Reason != "manual_override" {
			t.Fatal("valid account-specific override did not replace provider ranking")
		}
		if item.Quote.Source == "sub2api" && item.Quote.AccountID == "b" && item.Total == nil {
			t.Fatal("manual override affected a different account")
		}
		if item.Quote.Basis == BasisReference && (item.Total == nil || item.Rank != 0) {
			t.Fatal("reference cost should remain available outside ranking")
		}
	}
}

func TestAmbiguousDuplicateCatalogQuote(t *testing.T) {
	one, two := "1", "2"
	now := time.Now()
	q := Quote{SiteID: "site", GroupID: "g", Model: "m", Currency: "USD", Source: "sub2api", BillingMode: Token,
		Input: &one, ObservedAt: now}
	old, conflict := q, q
	old.ObservedAt = now.Add(-time.Hour)
	request := Request{Model: "m", Input: 1000}
	duplicate, err := Estimate(request, []Quote{old, q})
	if err != nil || duplicate.Items[0].Rank != 1 || duplicate.Items[1].Reason != "duplicate_quote" {
		t.Fatalf("newest quote not selected: %v, %+v", err, duplicate)
	}
	conflict.Input = &two
	result, err := Estimate(request, []Quote{q, conflict})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range result.Items {
		if item.Total != nil || item.Rank != 0 {
			t.Fatal("one of two conflicting prices was ranked")
		}
	}
}

func TestSub2APIChannelReferenceAndCacheTiers(t *testing.T) {
	const payload = `[{"platforms":[{"groups":[{"id":118,"rate_multiplier":2}],"supported_models":[
		{"name":"deepseek-flash","pricing":{"billing_mode":"token","input_price":1e-6,
			"output_price":4e-6,"cache_read_price":2e-8,"cache_write_price":0,"cache_write_1h_price":2e-7,
			"cache_write_12h_price":5e-7,"intervals":[]}},
		{"name":"tiered","pricing":{"billing_mode":"token","input_price":1e-6,"intervals":[{}]}},
		{"name":"missing"}
	]}]}]`
	quotes, err := Sub2APIChannels([]byte(payload), []byte(`{"118":0.033}`))
	if err != nil || len(quotes) != 3 {
		t.Fatalf("normalize channels: %v, %+v", err, quotes)
	}
	q := quotes[0]
	expect := func(got *string, want string) {
		t.Helper()
		if got == nil || *got != want {
			t.Fatalf("price should be %q", want)
		}
	}
	expect(q.Input, "0.033")
	expect(q.Output, "0.132")
	expect(q.CacheRead, "0.00066")
	expect(q.CacheWrite, "0")
	expect(q.CacheWrite1h, "0.0066")
	expect(q.CacheWrite12h, "0.0165")
	if q.Basis != BasisReference || q.Source != "sub2api_channels" ||
		quotes[1].Unavailable != "tiered_pricing" || quotes[2].Unavailable != "missing_price" {
		t.Fatal("fallback source or unsupported tiers lost")
	}
	if got := product("1e-25", "1"); got != nil {
		t.Fatal("a tiny positive price was rounded to explicit free")
	}
	expect(product("0", "1"), "0")
}

func TestNewAPIFixedAndMissingPrices(t *testing.T) {
	const prices = `{"data":[
		{"model_name":"fixed","quota_type":1,"model_price":0,"enable_groups":["all"]},
		{"model_name":"missing-type","model_ratio":0,"enable_groups":["all"]},
		{"model_name":"partial","quota_type":0,"model_ratio":3,"enable_groups":["default"]}
	]}`
	quotes, err := NewAPI([]byte(prices), []byte(`{"quota_per_unit":5e5}`),
		[]byte(`{"default":{"ratio":0.5},"auto":{"ratio":"auto"}}`))
	if err != nil || len(quotes) != 3 {
		t.Fatalf("normalize New API: %v, %+v", err, quotes)
	}
	if quotes[0].PerRequest == nil || *quotes[0].PerRequest != "0" || quotes[0].Basis != BasisNominalQuota ||
		quotes[1].Unavailable != "unsupported_pricing" || quotes[2].Input == nil || *quotes[2].Input != "3" ||
		quotes[2].Output != nil || !QuoteEstimateReady(quotes[2]) {
		t.Fatalf("unexpected token/fixed normalization: %+v", quotes)
	}
}
