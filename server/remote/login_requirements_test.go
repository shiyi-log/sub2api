package remote

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestLoginVerification(t *testing.T) {
	for _, tc := range []struct {
		name, settings, proof, reason, want string
	}{
		{"缺少验证", `{"turnstile_enabled":true}`, " ", "", "turnstile_required"},
		{"不需要验证", `{"turnstile_enabled":false}`, "", "", ""},
		{"旧版面板", `{}`, "", "", ""},
		{"验证过期", "", "proof", "TURNSTILE_VERIFICATION_FAILED", "turnstile_failed"},
		{"验证通过", "", "proof", "", ""},
		{"密码错误", `{}`, "", "INVALID_CREDENTIALS", "invalid_credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logins atomic.Int32
			c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/mount/api/v1/settings/public":
					if tc.settings == "" || r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" || r.ContentLength != 0 {
						t.Error("公开设置请求不符合预期")
					}
					fmt.Fprintf(w, `{"code":0,"data":%s}`, tc.settings)
				case "/mount/api/v1/auth/login":
					logins.Add(1)
					if tc.reason != "" {
						w.WriteHeader(400)
						fmt.Fprintf(w, `{"code":400,"reason":%q,"message":"private-detail"}`, tc.reason)
						return
					}
					fmt.Fprint(w, `{"code":0,"data":{"access_token":"test-session"}}`)
				default:
					t.Error("请求了非预期的地址")
				}
			})
			_, err := c.Login(context.Background(), "user@example.test", "unit-test", tc.proof)
			if tc.want != "" {
				checkKind(t, err, tc.want)
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.want == "turnstile_required" && logins.Load() != 0 {
				t.Fatal("缺少验证时不应发送密码")
			}
		})
	}
}

func TestBackendModeClassification(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"code":403,"message":"Backend mode is active. User self-service is disabled."}`, "backend_mode"},
		{`{"reason":"BACKEND_MODE_ADMIN_ONLY","message":"private-detail"}`, "backend_mode"},
		{`{"code":403,"message":"private-detail"}`, "permission"},
	} {
		c := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, tc.body)
		})
		_, err := c.Profile(context.Background(), Auth{Token: "test-session"})
		checkKind(t, err, tc.want)
	}
}
