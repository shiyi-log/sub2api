package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"

	"sub2api-manager/server/remote"
)

func TestReadScoreGroupsIncludesEveryAccountAcrossPages(t *testing.T) {
	const accountTotal = 125
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-API-Key") != "test-groups-admin" {
			t.Errorf("意外账户目录请求 %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		query := r.URL.Query()
		switch r.URL.Path {
		case subGroupsPath:
			if query.Get("page") != "1" || query.Get("page_size") != "100" {
				t.Errorf("分组目录分页参数错误: %s", query.Encode())
			}
			reply(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": 1, "items": []any{map[string]any{"id": 9, "name": "OpenAI", "platform": "openai", "status": "active"}}}})
		case subAccountsPath:
			page, _ := strconv.Atoi(query.Get("page"))
			if query.Get("page_size") != "100" || query.Get("sort_by") != "id" {
				t.Errorf("账户目录查询参数错误: %s", query.Encode())
			}
			start := (page - 1) * 100
			end := min(start+100, accountTotal)
			items := make([]any, 0, end-start)
			for id := start + 1; id <= end; id++ {
				items = append(items, map[string]any{"id": id, "name": "账户 " + strconv.Itoa(id), "platform": "openai", "type": "oauth", "status": "active", "group_ids": []int{9}})
			}
			reply(w, http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"page": page, "page_size": 100, "total": accountTotal, "items": items}})
		default:
			t.Errorf("意外路径 %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	client, err := remote.New(remote.Config{Kind: remote.KindSub2API, BaseURL: target.URL, LocalOnly: true, AllowPrivate: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
	if err != nil {
		t.Fatal(err)
	}
	groups, err := readScoreGroups(t.Context(), localPanel{client: client, auth: remote.Auth{Token: "test-groups-admin", AdminKey: true}})
	if err != nil || len(groups) != 1 {
		t.Fatalf("分组目录不完整: groups=%d, err=%v", len(groups), err)
	}
	if len(groups[0].Accounts) != accountTotal {
		t.Fatalf("分组账户目录不完整: accounts=%d", len(groups[0].Accounts))
	}
	if groups[0].Accounts[0].ID != "1" || groups[0].Accounts[accountTotal-1].ID != strconv.Itoa(accountTotal) {
		t.Fatalf("账户目录排序错误: first=%s last=%s", groups[0].Accounts[0].ID, groups[0].Accounts[accountTotal-1].ID)
	}
}

func TestLocalScoreGroups(t *testing.T) {
	dsn := os.Getenv("MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("需要隔离的 PostgreSQL 测试库")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s := New(store, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	s.registerScores(mux)
	call := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/local/score-groups?status=active&site=other", nil))
		return w
	}
	if w := call(); w.Code != 503 {
		t.Fatalf("未配置本机来源时应拒绝读取，状态为 %d", w.Code)
	}
	const admin = "test-groups-admin"
	t.Run("单页正好一百个分组", func(t *testing.T) {
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == subAccountsPath {
				reply(w, 200, map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": 0, "items": []any{}}})
				return
			}
			if r.URL.Query().Get("page") != "1" {
				t.Error("整页完整时不应请求下一页")
				w.WriteHeader(400)
				return
			}
			groups := make([]nativeGroup, 100)
			for i := range groups {
				groups[i].ID = int64(i + 1)
			}
			reply(w, 200, map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": 100, "items": groups}})
		}))
		defer target.Close()
		client, err := remote.New(remote.Config{Kind: remote.KindSub2API, BaseURL: target.URL, LocalOnly: true, AllowPrivate: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
		if err != nil {
			t.Fatal(err)
		}
		groups, err := readScoreGroups(ctx, localPanel{client: client, auth: remote.Auth{Token: admin, AdminKey: true}})
		if err != nil || len(groups) != 100 || groups[99].ID != "100" {
			t.Fatal("完整目录被截断", len(groups), err)
		}
	})
	for _, tc := range []struct {
		name         string
		page1, page2 string
		want         int
	}{
		{"全部分组", `{"total":2,"items":[{"id":1,"name":"同名","status":"active","platform":"openai","model_allowlist":{"models":["内部模型"]}}]}`,
			`{"total":2,"items":[{"id":9007199254740993,"name":"同名","status":"disabled","platform":"other","rate_multiplier":3}]}`, 200},
		{"空目录", `{"total":0,"items":[]}`, "", 200},
		{"拒绝读取", "", "", 403},
		{"分组重复", `{"total":2,"items":[{"id":2}]}`, `{"total":2,"items":[{"id":2}]}`, 502},
		{"目录变化", `{"total":2,"items":[{"id":2}]}`, `{"total":3,"items":[{"id":3}]}`, 502},
		{"末页缺失", `{"total":2,"items":[{"id":2}]}`, `{"total":2,"items":[]}`, 502},
		{"缺少总数", `{"items":[]}`, "", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.Method != "GET" {
					t.Error("目录请求应仅为 GET")
					w.WriteHeader(400)
					return
				}
				if r.URL.Path == subAccountsPath {
					if q.Get("page_size") != "100" || q.Get("sort_by") != "id" || r.Header.Get("X-API-Key") != admin {
						t.Error("账户目录请求超出预期范围或缺少管理授权")
						w.WriteHeader(400)
						return
					}
					accounts := []any{map[string]any{"id": 41, "name": "账户一", "platform": "openai", "type": "oauth", "status": "active", "group_ids": []int{1}}}
					reply(w, 200, map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(accounts), "items": accounts}})
					return
				}
				if r.URL.Path != subGroupsPath || q.Get("status") != "" || q.Get("platform") != "" ||
					q.Get("page_size") != "100" || q.Get("sort_by") != "id" || r.Header.Get("X-API-Key") != admin {
					t.Error("目录请求超出预期范围或缺少管理授权")
					w.WriteHeader(400)
					return
				}
				if tc.page1 == "" {
					w.WriteHeader(403)
					return
				}
				page := q.Get("page")
				raw := map[string]string{"1": tc.page1, "2": tc.page2}[page]
				var result map[string]json.RawMessage
				if raw == "" || json.Unmarshal([]byte(raw), &result) != nil {
					t.Error("意外分页")
					w.WriteHeader(400)
					return
				}
				result["page"] = json.RawMessage(page)
				result["page_size"] = json.RawMessage("1")
				reply(w, 200, map[string]any{"code": 0, "data": result})
			}))
			defer target.Close()
			site := Site{Kind: "sub2api", Owned: true, BaseURL: target.URL}
			rec, err := store.Insert(ctx, Record{Kind: "site", Key: "sub2api:" + target.URL, Data: jsonData(site), Secret: jsonData(remote.Auth{Token: admin, AdminKey: true})})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Delete(ctx, rec.Kind, rec.ID, rec.Version)
			s.SetLocalBillingURL(target.URL)
			w := call()
			body := w.Body.String()
			if w.Code != tc.want || strings.Contains(body, admin) || strings.Contains(body, "model_allowlist") || strings.Contains(body, "rate_multiplier") {
				t.Fatalf("分组目录响应异常 %d %s", w.Code, body)
			}
			if tc.want == 200 {
				var got []scoreGroup
				if json.Unmarshal(w.Body.Bytes(), &got) != nil || got == nil {
					t.Fatal("目录未返回数组")
				}
				if tc.page2 == "" {
					if len(got) != 0 {
						t.Fatal(got)
					}
				} else if len(got) != 2 || got[0].ID != "1" || got[1].ID != "9007199254740993" || got[1].Status != "disabled" || got[1].Name != "同名" || got[1].Platform != "other" ||
					len(got[0].Accounts) != 1 || got[0].Accounts[0].ID != "41" || got[0].Accounts[0].Status != "active" || len(got[1].Accounts) != 0 {
					t.Fatal(got)
				}
			}
		})
	}
}
