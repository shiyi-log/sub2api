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
		if r.Method != "GET" || r.URL.Path != "/mount/api/v1/usage" || r.Header.Get("Authorization") != "Bearer user" ||
			q.Get("timezone") != "Asia/Shanghai" || q.Get("start_date") != "2025-01-31" || q.Get("end_date") != "2025-02-01" ||
			q.Get("page") != "2" || q.Get("page_size") != "500" {
			t.Error("用户账单的路径、授权或分页日期错误")
		}
		fmt.Fprint(w, `{"code":0,"data":{"page":2,"page_size":500,"total":503,"items":[
		 {"id":9007199254740993,"created_at":"2025-02-01T15:59:59.999Z","model":"request","response_model":"response",
		  "request_id":"private","api_key":{"key":"private"},"ip_address":"private","user_id":777,
		  "group_id":19,"rate_multiplier":0.05,"input_tokens":40,"output_tokens":9,"cache_read_tokens":32,
		  "cache_creation_tokens":2,"duration_ms":900,"first_token_ms":40,"billing_type":0,"total_cost":2,"actual_cost":0.1000000001},
		 {"id":2,"created_at":"2025-01-30T16:00:00Z","billing_type":1,"actual_cost":1e-10},
		 {"id":1,"created_at":"2025-01-30T16:00:00Z","actual_cost":0}
		]}}`)
	})
	result, err := c.Billing(context.Background(), Auth{Token: "user"}, testBillingQuery())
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
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "user_id") {
		t.Fatal("账单包含无关的上游私有字段")
	}
}

func TestNewAPIBilling(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		query := testBillingQuery()
		c := testClient(t, KindNewAPI, legacy, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if r.URL.Path != "/mount/api/log/self" || r.Header.Get("New-Api-User") != "42" || q.Get("p") != "2" ||
				q.Get("type") != "2" || q.Get("page_size") != "100" || q.Get("start_timestamp") != fmt.Sprint(query.Start.Unix()) ||
				q.Get("end_timestamp") != fmt.Sprint(query.End.Unix()-1) {
				t.Error("New API 消费记录的分页、身份或时间范围不正确")
			}
			fmt.Fprintf(w, `{"success":true,"data":{"total":101,"items":[{"id":101,"created_at":%d,"type":2,
			 "model_name":"m","group":"g","prompt_tokens":15,"completion_tokens":10,"quota":31,
			 "use_time":2,"other":"private","content":"private","token_name":"private"}]}}`, query.Start.Unix())
		})
		page, err := c.Billing(context.Background(), Auth{Token: "user", UserID: 42}, query)
		if err != nil || page.PageSize != 100 || len(page.Items) != 1 {
			t.Fatalf("读取 New API 消费记录失败: %v %v", page, err)
		}
		row := page.Items[0]
		raw, _ := json.Marshal(page)
		if strings.Contains(string(raw), "private") || row.Cost != "31" || row.Unit != "quota" || row.GroupID != "g" || row.Model != "m" ||
			row.InputTokens != 15 || row.OutputTokens != 10 || *row.DurationMS != 2000 || row.FirstTokenMS != nil || row.CacheReadTokens != nil {
			t.Fatalf("New API 消费字段错误: %s", raw)
		}
	}
}

func TestBillingBoundaries(t *testing.T) {
	q := testBillingQuery()
	user := Auth{Token: "user"}
	for _, body := range []string{
		`{}`, `{"total":1}`, `{"items":[],"total":-1}`, `{"page":1,"total":0,"items":[]}`,
		`{"total":1,"items":[{"id":1,"created_at":"2025-02-01T16:00:00Z","actual_cost":0.1}]}`,
		`{"total":1,"items":[{"id":1,"created_at":"2025-01-31T16:00:00Z","total_cost":5}]}`,
		`{"total":1,"items":[{"id":1,"created_at":"2025-01-31T16:00:00Z","actual_cost":1e-90000}]}`,
	} {
		c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"code":0,"data":%s}`, body)
		})
		_, err := c.Billing(context.Background(), user, q)
		checkKind(t, err, "malformed")
	}
	c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":0,"data":{"items":[],"total":0}}`)
	})
	page, err := c.Billing(context.Background(), user, q)
	if err != nil || page.Items == nil || page.Total != 0 {
		t.Fatal("空账单应返回空数组")
	}
	_, err = c.Billing(context.Background(), Auth{AdminKey: true, Token: "admin"}, q)
	checkKind(t, err, "unsupported")
	_, err = c.Billing(context.Background(), Auth{}, q)
	checkKind(t, err, "unsupported")
}
