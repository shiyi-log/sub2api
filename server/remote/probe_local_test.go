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

const sampleProbeMarker = "sub2api-manager-probe/0123456789abcdef0123456789abcdef"

func TestLocalProbeProtocols(t *testing.T) {
	for _, tc := range []struct {
		protocol, path, auth, value, limit, output string
	}{
		{"openai_chat", "/v1/chat/completions", "Authorization", "Bearer probe-key", "max_completion_tokens", "choices"},
		{"openai_responses", "/v1/responses", "Authorization", "Bearer probe-key", "max_output_tokens", "output"},
		{"anthropic", "/v1/messages", "X-API-Key", "probe-key", "max_tokens", "content"},
		{"gemini_native", "/v1beta/models/sample:generateContent", "X-Goog-Api-Key", "probe-key", "maxOutputTokens", "candidates"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/mount"+tc.path || r.Method != "POST" || r.UserAgent() != sampleProbeMarker || r.Header.Get(tc.auth) != tc.value {
					t.Error("本地补测地址、标识或推理凭证不符合预期")
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
					return
				}
				if tc.protocol == "gemini_native" {
					payload, _ = payload["generationConfig"].(map[string]any)
				}
				if payload[tc.limit] != float64(16) {
					t.Error("未保留输出限制")
				}
				fmt.Fprintf(w, `{"%s":[{}]}`, tc.output)
			})
			c.network.localOnly, c.gateway = true, c.base
			if err := c.ProbeLocal(context.Background(), "probe-key", tc.protocol, "sample", sampleProbeMarker); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLocalProbeRejectsOtherEndpointsAndInvalidMarkers(t *testing.T) {
	c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		t.Error("配置有误时不得发起请求")
	})
	send := func(marker string) error {
		return c.ProbeLocal(context.Background(), "probe-key", "openai_chat", "sample", marker)
	}
	c.network.localOnly = true
	checkKind(t, send(sampleProbeMarker), "unsupported")
	c.gateway, c.network.localOnly = c.base, false
	checkKind(t, send(sampleProbeMarker), "unsupported")
	c.network.localOnly, c.kind = true, KindGateway
	checkKind(t, send(sampleProbeMarker), "unsupported")
	c.kind = KindSub2API
	for _, marker := range []string{"", "other", sampleProbeMarker + "1", sampleProbeMarker + "\n", strings.ToUpper(sampleProbeMarker)} {
		checkKind(t, send(marker), "invalid_input")
	}
}

func TestLocalProbeTimeout(t *testing.T) {
	c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
	})
	c.network.localOnly, c.gateway = true, c.base
	checkKind(t, c.ProbeLocal(context.Background(), "probe-key", "openai_chat", "sample", sampleProbeMarker), "timeout")
}

func TestProbeBillsRestrictByKeyAndTime(t *testing.T) {
	c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/mount/api/v1/admin/usage" || r.Method != "GET" || q.Get("start_date") != "2025-01-31" ||
			q.Get("end_date") != "2025-02-01" || q.Get("api_key_id") != "123" || r.Header.Get("X-API-Key") != "admin" {
			t.Error("应按本机密钥和北京时间读取用量")
		}
		fmt.Fprintf(w, `{"code":0,"data":{"total":3,"items":[
			{"id":3,"api_key_id":123,"actual_cost":1,"created_at":"2025-01-31T16:00:00.010Z","user_agent":"%s"},
			{"id":2,"api_key_id":123,"actual_cost":0.001,"account_id":456,"group_id":78,"created_at":"2025-01-31T15:59:59.500Z","user_agent":"%s"},
			{"id":1,"api_key_id":123,"actual_cost":2,"created_at":"2025-01-31T15:59:59.499Z"}
		]}}`, sampleProbeMarker, sampleProbeMarker)
	})
	c.network.localOnly = true
	start := time.Date(2025, 1, 31, 23, 59, 59, 500000000, BillingZone)
	q := BillingQuery{Start: start, End: start.Add(510 * time.Millisecond), Page: 1, PageSize: 10}
	rows, err := c.ProbeBills(context.Background(), Auth{Token: "admin", AdminKey: true}, q, 123)
	if err != nil || len(rows) != 1 || rows[0].ID != "2" || rows[0].AccountID != "456" || rows[0].GroupID != "78" ||
		rows[0].UserAgent != sampleProbeMarker || rows[0].ProbeMarker != sampleProbeMarker || rows[0].Cost != "0.001" {
		t.Fatalf("本机核账结果错误，返回 %d 条，错误 %v", len(rows), err)
	}
}

func TestProbeBillBoundaries(t *testing.T) {
	c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"code":0,"data":{"total":2,"items":[
			{"id":2,"api_key_id":99,"actual_cost":0.01,"created_at":"2025-01-31T16:00:00Z","user_agent":"%s"},
			{"id":1,"api_key_id":99,"actual_cost":0.02,"created_at":"2025-01-31T16:00:00Z","user_agent":"other-private-client"}
		]}}`, sampleProbeMarker)
	})
	ctx, q, auth := context.Background(), testBillingQuery(), Auth{Token: "admin", AdminKey: true}
	_, err := c.ProbeBills(ctx, auth, q, 99)
	checkKind(t, err, "unsupported")
	c.network.localOnly = true
	_, err = c.ProbeBills(ctx, Auth{Token: "user"}, q, 99)
	checkKind(t, err, "unsupported")
	_, err = c.ProbeBills(ctx, auth, q, 0)
	checkKind(t, err, "invalid_input")
	_, err = c.ProbeBills(ctx, auth, q, 100)
	checkKind(t, err, "malformed")
	page, err := c.Billing(ctx, auth, q)
	if err != nil || len(page.Items) != 2 || page.Items[0].ProbeMarker != sampleProbeMarker || page.Items[1].ProbeMarker != "" {
		t.Fatal("普通记录只应保留校验通过的内部标记")
	}
	raw, err := json.Marshal(page)
	if err != nil || strings.Contains(string(raw), "user_agent") || strings.Contains(string(raw), sampleProbeMarker) || strings.Contains(string(raw), "private-client") {
		t.Fatal("普通账单不得公开请求客户端信息或内部标记")
	}
}

// 原站可能将请求的每页条数限制为更小值。跨页同标记、不同用量编号必须全部交给调用方核对。
func TestProbeBillsReadWholeDayBeforeMatching(t *testing.T) {
	c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("api_key_id") != "123" || q.Get("exact_total") != "true" || q.Get("start_date") != "2025-01-31" || q.Get("end_date") != "2025-01-31" {
			t.Error("翻页时丢失核账筛选条件")
		}
		switch q.Get("page") {
		case "1":
			fmt.Fprintf(w, `{"code":0,"data":{"total":3,"page":1,"page_size":2,"items":[
				{"id":3,"api_key_id":123,"actual_cost":1,"created_at":"2025-01-31T07:05:00Z"},
				{"id":2,"api_key_id":123,"actual_cost":0.02,"created_at":"2025-01-31T07:01:00Z","user_agent":"%s"}
			]}}`, sampleProbeMarker)
		case "2":
			if q.Get("page_size") != "2" {
				t.Error("未按原站实际页长翻页")
			}
			fmt.Fprintf(w, `{"code":0,"data":{"total":3,"page":2,"page_size":2,"items":[
				{"id":1,"api_key_id":123,"actual_cost":0.01,"created_at":"2025-01-31T07:00:00Z","stream":true,"upstream_response_model":"v2","user_agent":"%s"}
			]}}`, sampleProbeMarker)
		default:
			t.Error("读取了总数之外的页面")
		}
	})
	c.network.localOnly = true
	start := time.Date(2025, 1, 31, 7, 0, 0, 0, time.UTC)
	q := BillingQuery{Start: start, End: start.Add(5 * time.Minute), Page: 1, PageSize: 100}
	rows, err := c.ProbeBills(context.Background(), Auth{Token: "admin", AdminKey: true}, q, 123)
	if err != nil || len(rows) != 2 || rows[0].ID != "2" || rows[1].ID != "1" || rows[0].UserAgent != sampleProbeMarker ||
		rows[1].UserAgent != sampleProbeMarker || rows[1].Stream == nil || !*rows[1].Stream || rows[1].ResponseModel != "v2" {
		t.Fatalf("应保留窗口内两笔同标记记录，实际 %d 条，错误 %v", len(rows), err)
	}
}

func TestProbeBillsRejectPartialResults(t *testing.T) {
	const first = `{"id":2,"api_key_id":123,"actual_cost":1,"created_at":"2025-01-31T07:01:00Z"}`
	const last = `{"id":1,"api_key_id":123,"actual_cost":1,"created_at":"2025-01-31T07:00:00Z"}`
	for _, tc := range []struct {
		name, second, kind string
	}{
		{"缺页", `{"total":2,"items":[]}`, "malformed"},
		{"用量编号重复", `{"total":2,"items":[` + first + `]}`, "malformed"},
		{"总数发生变化", `{"total":3,"items":[` + last + `]}`, "malformed"},
		{"页码不符", `{"total":2,"page":1,"items":[` + last + `]}`, "malformed"},
		{"超过翻页上限", "", "page_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("page") {
				case "1":
					total := 2
					if tc.kind == "page_limit" {
						total = maxProbeBillPages + 1
					}
					fmt.Fprintf(w, `{"code":0,"data":{"total":%d,"items":[%s]}}`, total, first)
				case "2":
					fmt.Fprintf(w, `{"code":0,"data":%s}`, tc.second)
				default:
					t.Error("异常分页时应立即停止核账")
				}
			})
			c.network.localOnly = true
			q := testBillingQuery()
			q.Page, q.PageSize = 1, 1
			rows, err := c.ProbeBills(context.Background(), Auth{Token: "admin", AdminKey: true}, q, 123)
			checkKind(t, err, tc.kind)
			if rows != nil {
				t.Fatal("未读全时不得返回已读部分")
			}
		})
	}
}
