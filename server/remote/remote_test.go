package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(t *testing.T, kind string, legacy bool, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Config{
		Kind: kind, Legacy: legacy, BaseURL: server.URL + "/mount", GatewayURL: server.URL + "/proxy/v1",
		AllowPrivate: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func checkKind(t *testing.T, err error, want string) {
	t.Helper()
	var actual *Error
	if !errors.As(err, &actual) || actual.Kind != want {
		t.Fatalf("error = %v, want kind %s", err, want)
	}
}

func TestSub2APISessionAndCatalog(t *testing.T) {
	ctx := context.Background()
	var catalogCalls atomic.Int64
	client := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mount/api/v1/auth/login":
			var payload map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				payload["email"] != "user@example.test" || payload["turnstile_token"] != "challenge" {
				t.Error("unexpected login payload")
			}
			fmt.Fprint(w, `{"code":0,"data":{"requires_2fa":true,"temp_token":"temporary"}}`)
		case "/mount/api/v1/auth/login/2fa":
			var payload map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				payload["temp_token"] != "temporary" || payload["totp_code"] != "123456" {
				t.Error("unexpected TOTP payload")
			}
			fmt.Fprint(w, `{"code":0,"data":{"access_token":"user-session","refresh_token":"refresh-session","user":{"id":19}}}`)
		case "/mount/api/v1/auth/refresh":
			var payload map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				payload["refresh_token"] != "refresh-session" {
				t.Error("unexpected refresh payload")
			}
			fmt.Fprint(w, `{"code":0,"data":{"access_token":"new-session","refresh_token":"new-refresh"}}`)
		case "/mount/api/v1/model-plaza":
			catalogCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer new-session" {
				t.Error("missing user auth")
			}
			fmt.Fprint(w, `{"code":0,"data":{"groups":[{"id":1,"models":[{"name":"z"},{"name":"a"}]},{"id":2,"models":[{"name":"b"}]}]}}`)
		case "/mount/api/v1/admin/groups/1":
			if r.Header.Get("X-Api-Key") != "admin" || r.Header.Get("Authorization") != "" {
				t.Error("admin authentication was not isolated")
			}
			fmt.Fprint(w, `{"code":0,"data":{"id":1}}`)
		default:
			http.NotFound(w, r)
		}
	})
	state, err := client.Login(ctx, "user@example.test", "pass", "challenge")
	if err != nil || !state.Requires2FA || state.TempToken != "temporary" {
		t.Fatalf("login stage: %v, %v", state.Requires2FA, err)
	}
	state, err = client.LoginTOTP(ctx, state.TempToken, "123456")
	if err != nil || state.AccessToken != "user-session" {
		t.Fatalf("TOTP stage: %v", err)
	}
	state, err = client.Refresh(ctx, state.RefreshToken)
	if err != nil || state.RefreshToken != "new-refresh" {
		t.Fatalf("refresh stage: %v", err)
	}
	catalog, err := client.GroupCatalog(ctx, Auth{Token: state.AccessToken}, []string{"1", "2", "3"})
	if err != nil || strings.Join(catalog["1"], ",") != "a,z" || strings.Join(catalog["2"], ",") != "b" ||
		len(catalog) != 2 || catalogCalls.Load() != 1 {
		t.Fatalf("catalog = %v, error = %v", catalog, err)
	}
	if _, err := client.Call(ctx, Auth{Token: "admin", AdminKey: true}, "GET", "/api/v1/admin/groups/1", nil); err != nil {
		t.Fatal(err)
	}
}

func TestNewAPIKeyContract(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
	}{
		{"v0.12.0", true}, {"v1.0.0-rc.52", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			name := "单测"
			operation := "create-1"
			wantName := NewAPIKeyName(name, operation)
			record := map[string]any{
				"id": 12, "name": wantName, "status": 1, "key": "ab*****yz", "group": "auto",
				"remain_quota": 233, "expired_time": int64(-1), "unlimited_quota": false,
				"model_limits": "model-a,model-b", "model_limits_enabled": true,
				"allow_ips": "192.0.2.0/24", "auto_groups": []string{"a", "b"}, "cross_group_retry": true,
			}
			created := false
			createCount := 0
			client := testClient(t, KindNewAPI, tc.legacy, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer personal-token" ||
					tc.legacy != (r.Header.Get("New-Api-User") == "8") {
					t.Error("unexpected New API authorization")
				}
				switch r.URL.Path + ":" + r.Method {
				case "/mount/api/token/:GET":
					if r.URL.Query().Get("p") != "1" {
						t.Error("wrong page query")
					}
					items := []map[string]any{}
					if created {
						items = append(items, record)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"success": true,
						"data": map[string]any{"total": len(items), "p": 1, "items": items}})
				case "/mount/api/token/:POST":
					createCount++
					var payload map[string]any
					if json.NewDecoder(r.Body).Decode(&payload) != nil || payload["name"] != wantName {
						t.Error("invalid create request")
					}
					created = true
					fmt.Fprint(w, `{"success":true,"message":""}`)
				case "/mount/api/token/12:GET":
					_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": record})
				case "/mount/api/token/12/key:POST":
					fmt.Fprint(w, `{"success":true,"data":{"key":"full-secret"}}`)
				case "/mount/api/token/:PUT":
					var payload map[string]any
					_ = json.NewDecoder(r.Body).Decode(&payload)
					if r.URL.Query().Get("status_only") == "true" {
						if len(payload) != 2 || payload["status"] != float64(2) {
							t.Error("status-only update must be minimal")
						}
						record["status"] = 2
					} else {
						if payload["allow_ips"] != record["allow_ips"] || payload["model_limits"] != record["model_limits"] ||
							payload["key"] != nil || payload["auto_groups"] != nil || payload["cross_group_retry"] != true {
							t.Error("full update did not preserve restrictions or included sensitive fields")
						}
						record["name"] = payload["name"]
					}
					fmt.Fprint(w, `{"success":true}`)
				default:
					http.NotFound(w, r)
				}
			})
			auth := Auth{Token: "personal-token"}
			if tc.legacy {
				auth.UserID = 8
			}
			key, err := client.CreateKey(ctx, auth, KeyInput{Name: &name}, operation)
			if err != nil || key.ID != "12" || key.Secret != "" || createCount != 1 {
				t.Fatalf("creation failed: %v", err)
			}
			_, err = client.CreateKey(ctx, auth, KeyInput{Name: &name}, operation)
			checkKind(t, err, "uncertain")
			if createCount != 1 {
				t.Fatal("repeated operation created another key")
			}
			secret, err := client.RevealKey(ctx, auth, key.ID)
			if err != nil || secret != "sk-full-secret" {
				t.Fatalf("reveal failed: %v", err)
			}
			name = "renamed"
			disabled := false
			key, err = client.UpdateKey(ctx, auth, key.ID, KeyInput{Name: &name, Enabled: &disabled})
			if err != nil || key.Enabled || key.Name != name || key.Status != "inactive" {
				t.Fatalf("update failed: %v", err)
			}
		})
	}
}

func TestRedirectAndRemoteErrorContainNoCredential(t *testing.T) {
	redirectTargetCalled := atomic.Bool{}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetCalled.Store(true)
	}))
	defer target.Close()
	client := testClient(t, KindNewAPI, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mount/api/user/self" {
			http.Redirect(w, r, target.URL, http.StatusFound)
			return
		}
		fmt.Fprint(w, `{"success":false,"message":"sensitive-token"}`)
	})
	_, err := client.Profile(context.Background(), Auth{Token: "sensitive-token"})
	checkKind(t, err, "redirect")
	if redirectTargetCalled.Load() {
		t.Fatal("followed redirect")
	}
	_, err = client.Groups(context.Background(), Auth{Token: "sensitive-token"})
	checkKind(t, err, "remote_rejected")
	if strings.Contains(err.Error(), "sensitive-token") {
		t.Fatal("upstream data leaked into error")
	}
	_, err = client.Call(context.Background(), Auth{}, "GET", "/api/../outside", nil)
	checkKind(t, err, "invalid_address")
}

func TestOutboundAddressPolicy(t *testing.T) {
	for _, dest := range []string{"http://8.8.8.8", "https://127.0.0.1", "https://169.254.169.254", "https://100.64.0.1", "https://[::ffff:127.0.0.1]"} {
		_, err := New(Config{Kind: KindGateway, BaseURL: dest})
		checkKind(t, err, "blocked_address")
	}
	for _, dest := range []string{"https://unsafe.example/", "https://unsafe.example/\t", "https://unsafe.example/x/%2e%2e", "https://user@unsafe.example/#item"} {
		_, err := New(Config{Kind: KindGateway, BaseURL: dest})
		if dest == "https://unsafe.example/" {
			if err != nil {
				t.Fatal(err)
			}
		} else {
			checkKind(t, err, "invalid_address")
		}
	}
	c, err := New(Config{Kind: KindGateway, BaseURL: "http://localhost",
		AllowPrivate: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateGateway(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayModelsAndProbe(t *testing.T) {
	client := testClient(t, KindGateway, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer inference-key" {
			t.Error("incorrect inference auth")
		}
		switch r.URL.Path {
		case "/proxy/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"model-a"},{"id":"model-a"},{"id":"model-b"}]}`)
		case "/proxy/v1/chat/completions":
			var input map[string]any
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&input) != nil ||
				input["max_completion_tokens"] != float64(16) || input["model"] != "model-a" {
				t.Error("invalid bounded inference request")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := client.GatewayModels(ctx, "inference-key", "openai_chat")
	if err != nil || strings.Join(got, ",") != "model-a,model-b" {
		t.Fatalf("models = %v, error = %v", got, err)
	}
	if err := client.Probe(ctx, "inference-key", "openai_chat", "model-a"); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayProbeMapsNetworkTimeouts(t *testing.T) {
	client := testClient(t, KindGateway, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxy/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var request struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Model == "gateway-timeout" {
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		<-r.Context().Done()
	})
	for _, tc := range []struct {
		name string
		wait time.Duration
	}{
		{name: "request_deadline", wait: 100 * time.Millisecond},
		{name: "gateway-timeout", wait: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), tc.wait)
			defer cancel()
			err := client.Probe(ctx, "inference-key", "openai_chat", tc.name)
			checkKind(t, err, "timeout")
		})
	}
}

func TestPriceDataKeepsAuthenticatedRatesSeparate(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		group string
	}{
		{KindSub2API, `{"7":1.2}`}, {KindNewAPI, `{"plus":{"ratio":1.2}}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			client := testClient(t, tc.kind, tc.kind == KindNewAPI, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer demo" {
					t.Error("price request lost account authorization")
				}
				switch r.URL.Path {
				case "/mount/api/pricing":
					fmt.Fprint(w, `{"success":true,"group_ratio":{"plus":1},"data":[{"model_name":"test-model"}]}`)
				case "/mount/api/status":
					fmt.Fprint(w, `{"success":true,"data":{"quota_per_unit":500000}}`)
				case "/mount/api/user/self/groups":
					fmt.Fprint(w, `{"success":true,"data":`+tc.group+`}`)
				case "/mount/api/v1/model-plaza":
					fmt.Fprint(w, `{"code":0,"data":{"groups":[]}}`)
				case "/mount/api/v1/groups/rates":
					fmt.Fprint(w, `{"code":0,"data":`+tc.group+`}`)
				default:
					http.NotFound(w, r)
				}
			})
			data, err := client.Pricing(context.Background(), Auth{Token: "demo", UserID: 8})
			if err != nil || string(data.Groups) != tc.group || len(data.Raw) == 0 {
				t.Fatalf("unexpected pricing snapshot: %+v, %v", data, err)
			}
			if tc.kind == KindNewAPI && (string(data.Status) != `{"quota_per_unit":500000}` ||
				!strings.Contains(string(data.Raw), `"group_ratio":{"plus":1}`)) {
				t.Fatal("New API pricing snapshot omitted billing context")
			}
		})
	}
}

func TestSub2APIPricingFallsBackToChannelsWithoutReadingUsage(t *testing.T) {
	calls := make([]string, 0, 4)
	client := testClient(t, KindSub2API, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer demo" {
			t.Error("missing read-only account request")
		}
		calls = append(calls, r.URL.Path)
		switch r.URL.Path {
		case "/mount/api/v1/model-plaza":
			http.NotFound(w, r)
		case "/mount/api/v1/channels/available":
			fmt.Fprint(w, `{"code":0,"data":[{"platforms":[]}]}`)
		case "/mount/api/v1/groups/rates":
			fmt.Fprint(w, `{"code":0,"data":{"8":0.5}}`)
		default:
			http.NotFound(w, r)
		}
	})
	auth := Auth{Token: "demo"}
	data, err := client.Pricing(context.Background(), auth)
	if err != nil || len(data.Raw) > 0 || string(data.Channels) != `[{"platforms":[]}]` || string(data.Groups) != `{"8":0.5}` {
		t.Fatalf("unexpected fallback: %+v, %v", data, err)
	}
	if len(calls) != 3 || calls[2] != "/mount/api/v1/groups/rates" {
		t.Fatalf("pricing request called unexpected endpoints: %v", calls)
	}
}
