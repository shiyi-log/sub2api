package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func testBillingQuery() BillingQuery {
	start := time.Date(2025, 1, 31, 0, 0, 0, 0, BillingZone)
	return BillingQuery{Start: start, End: start.AddDate(0, 0, 2), Page: 2, PageSize: 500}
}

func TestSubBilling(t *testing.T) {
	c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/mount/api/v1/admin/usage" || r.Header.Get("X-API-Key") != "test-admin" || r.Header.Get("Authorization") != "" || q.Get("exact_total") != "true" ||
			q.Get("timezone") != "Asia/Shanghai" || q.Get("start_date") != "2025-01-31" || q.Get("end_date") != "2025-02-01" ||
			q.Get("page") != "2" || q.Get("page_size") != "500" {
			t.Error("本地账单的路径、授权或分页日期错误")
		}
		fmt.Fprint(w, `{"code":0,"data":{"page":2,"page_size":500,"total":503,"items":[
		 {"id":9007199254740993,"created_at":"2025-02-01T15:59:59.999Z","model":"request","response_model":"response",
		  "request_id":"private","api_key":{"key":"private"},"ip_address":"private","user_id":777,"account_id":123,"api_key_id":654,"group":{"name":"fast"},"account":{"name":"west","credentials":"private"},
		  "group_id":19,"rate_multiplier":0.05,"input_tokens":40,"output_tokens":9,"cache_read_tokens":32,
		  "cache_creation_tokens":2,"duration_ms":900,"first_token_ms":40,"billing_type":0,"billing_mode":"token","total_cost":2,"account_rate_multiplier":0.25,"actual_cost":0.1000000001},
		 {"id":2,"created_at":"2025-01-30T16:00:00Z","billing_type":1,"actual_cost":1e-10},
		 {"id":1,"created_at":"2025-01-30T16:00:00Z","actual_cost":0}
		]}}`)
	})
	c.network.localOnly = true
	result, err := c.Billing(context.Background(), Auth{Token: "test-admin", AdminKey: true}, testBillingQuery())
	if err != nil || len(result.Items) != 3 || result.Total != 503 {
		t.Fatalf("读取账单失败: %+v, %v", result, err)
	}
	row := result.Items[0]
	if row.ID != "9007199254740993" || row.GroupID != "19" || row.Model != "request" || row.ResponseModel != "response" ||
		row.InputTokens != 40 || row.OutputTokens != 9 || *row.CacheReadTokens != 32 || *row.CacheWriteTokens != 2 ||
		*row.DurationMS != 900 || *row.FirstTokenMS != 40 || *row.RateMultiplier != 0.05 || row.Cost != "0.1000000001" || row.Unit != "balance" ||
		result.Items[1].Unit != "subscription" || result.Items[1].Cost != "0.0000000001" || result.Items[2].Cost != "0" || result.Items[2].Unit != "unknown" {
		t.Fatalf("账单映射错误: %+v", result)
	}
	raw, _ := json.Marshal(result)
	if !strings.Contains(string(raw), `"base_cost":2`) || !strings.Contains(string(raw), `"upstream_ratio":0.25`) ||
		row.BillingMode != "token" || result.Items[1].BaseCost != nil || result.Items[1].UpstreamRatio != nil {
		t.Fatal("账单比价应保留标准费用和上游相对价，缺价不能按零处理")
	}
	if strings.Contains(string(raw), "private") || row.UserID != "777" || row.AccountID != "123" || row.AccountName != "west" || row.APIKeyID != "654" || row.GroupName != "fast" {
		t.Fatal("账单包含无关的上游私有字段")
	}
}

func TestBillingBoundaries(t *testing.T) {
	q := testBillingQuery()
	admin := Auth{Token: "test-admin", AdminKey: true}
	for _, body := range []string{
		`{}`, `{"total":1}`, `{"items":[],"total":-1}`, `{"page":1,"total":0,"items":[]}`,
		`{"total":1,"items":[{"id":1,"created_at":"2025-02-01T16:00:00Z","actual_cost":0.1}]}`,
		`{"total":1,"items":[{"id":1,"created_at":"2025-01-31T16:00:00Z","total_cost":5}]}`,
		`{"total":1,"items":[{"id":1,"created_at":"2025-01-31T16:00:00Z","actual_cost":1e-90000}]}`,
	} {
		c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"code":0,"data":%s}`, body)
		})
		c.network.localOnly = true
		_, err := c.Billing(context.Background(), admin, q)
		checkKind(t, err, "malformed")
	}
	c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":0,"data":{"items":[],"total":0}}`)
	})
	_, err := c.Billing(context.Background(), admin, q)
	checkKind(t, err, "unsupported")
	c.network.localOnly = true
	page, err := c.Billing(context.Background(), admin, q)
	if err != nil || page.Items == nil || page.Total != 0 {
		t.Fatal("空账单应返回空数组")
	}
	_, err = c.Billing(context.Background(), Auth{Token: "user"}, q)
	checkKind(t, err, "unsupported")
	_, err = c.Billing(context.Background(), Auth{}, q)
	checkKind(t, err, "unsupported")
}

func TestScorePriceRatio(t *testing.T) {
	for _, tc := range []struct {
		fields string
		want   float64
	}{
		{`"total_cost":2,"account_rate_multiplier":0.1`, 0.1},
		{`"total_cost":20,"account_rate_multiplier":0.1`, 0.1},
		{`"total_cost":2,"account_rate_multiplier":0.1,"account_stats_cost":1`, 0.05},
		{`"total_cost":2,"account_rate_multiplier":0`, 0},
		{`"total_cost":2`, -1},
		{`"total_cost":0,"account_rate_multiplier":0.5`, -1},
		{`"total_cost":2,"account_rate_multiplier":0.1,"account_stats_cost":-2`, -1},
	} {
		row, err := subBill([]byte(`{"id":1,"created_at":"2026-01-01T00:00:00Z","actual_cost":6,"rate_multiplier":3,` + tc.fields + `}`))
		if err != nil || tc.want < 0 && row.UpstreamRatio != nil || tc.want >= 0 && (row.UpstreamRatio == nil || *row.UpstreamRatio != tc.want) {
			t.Fatalf("相对价格不正确 %s", tc.fields)
		}
	}
}

func TestActualResponseModel(t *testing.T) {
	row, err := subBill([]byte(`{"id":811,"created_at":"2026-01-01T00:00:00Z","actual_cost":0.001,"model":"a","response_model":"a","upstream_response_model":"b"}`))
	if err != nil || row.Model != "a" || row.ResponseModel != "b" {
		t.Fatal("没有区分请求与上游实际响应模型")
	}
}
