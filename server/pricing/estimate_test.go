package pricing

import (
	"testing"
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
