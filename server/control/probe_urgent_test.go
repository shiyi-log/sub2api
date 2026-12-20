package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2api-manager/server/remote"
)

func TestUnscoredProbeEligibility(t *testing.T) {
	now := time.Now().UTC()
	u := unscoredProbe{accountID: 7, model: "gpt-6.3-astra"}
	newKey := func() GatewayKey {
		return GatewayKey{Enabled: true, StoredSecret: true, DirectoryStatus: "ok", DirectorySyncedAt: &now, Models: []string{u.model},
			ProbeSchedule: &ProbeSchedule{IdleOnly: true, IntervalMinutes: 120, Protocol: "openai_chat", Model: u.model}}
	}
	for _, minutes := range []int{120, 360, 1440} {
		k := newKey()
		k.ProbeSchedule.IntervalMinutes = minutes
		k.ProbeStartedAt = &now
		k.IdleNextAt = idleDueAt(k, now)
		if u.eligible(k, now.Add(2*time.Hour-time.Nanosecond)) || !u.eligible(k, now.Add(2*time.Hour)) ||
			probeDue(k, now.Add(time.Hour)) || !probeDue(k, now.Add(time.Duration(minutes)*time.Minute)) {
			t.Errorf("主动补测应间隔至少两小时，普通计划仍按 %d 分钟执行", minutes)
		}
	}
	for name, change := range map[string]func(*GatewayKey){
		"关闭":   func(k *GatewayKey) { k.ProbeSchedule = nil },
		"固定计划": func(k *GatewayKey) { k.ProbeSchedule.IdleOnly = false },
		"间隔错误": func(k *GatewayKey) { k.ProbeSchedule.IntervalMinutes = 15 },
		"停用":   func(k *GatewayKey) { k.Enabled = false },
		"过期":   func(k *GatewayKey) { k.ExpiresAt = &now },
		"缺少凭证": func(k *GatewayKey) { k.StoredSecret = false },
		"目录过期": func(k *GatewayKey) { k.DirectorySyncedAt = nil },
		"模型不符": func(k *GatewayKey) { k.ProbeSchedule.Model = "gpt-5" },
		"缺少模型": func(k *GatewayKey) { k.Models = nil },
		"协议不符": func(k *GatewayKey) { k.ProbeSchedule.Protocol = "unknown" },
		"待核":   func(k *GatewayKey) { k.ProbeStatus = "billing_pending" },
		"错配":   func(k *GatewayKey) { k.ProbeStatus = "billing_mismatch" },
		"暂停":   func(k *GatewayKey) { k.IdleStatus = "paused" },
	} {
		k := newKey()
		change(&k)
		if u.eligible(k, now) {
			t.Errorf("%s 不应发起主动补测", name)
		}
	}
}

func TestUnscoredProbeWorkflow(t *testing.T) {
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
	st, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const (
		normal = iota
		incompatibleMode
		wrongPlatform
		paused
		limited
		shared
		overBudget
		rotated
		cannotRead
		conflict
		delayed
		mismatch
	)
	const model = "gpt-999.9-astra"
	const token = "local-probe-only"
	var state, calls atomic.Int32
	type bill struct {
		id     int32
		at     time.Time
		marker string
	}
	var latest atomic.Pointer[bill]
	keyID := randomID(18)
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := state.Load()
		if r.Method == "POST" && r.URL.Path == "/v1/chat/completions" {
			var payload struct {
				Model string `json:"model"`
			}
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Model != model || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-API-Key") != "" {
				t.Error("补测必须使用目标模型和本机下游专属密钥")
			}
			rec, err := st.Get(ctx, gatewayKeyKind, keyID)
			k, e := keyRecord(rec)
			attempt, attemptErr := st.Get(ctx, probeAttemptKind, k.ProbeAttemptID)
			if err != nil || e != nil || attemptErr != nil || k.ProbeStartedAt == nil || k.ProbeStatus != "billing_pending" || attempt.Key != r.UserAgent() {
				t.Error("发送请求前必须持久化本次尝试")
			}
			latest.Store(&bill{100 + calls.Add(1), time.Now().UTC(), r.UserAgent()})
			reply(w, 200, map[string]any{"choices": []any{map[string]any{}}})
			return
		}
		if r.Method != "GET" || r.Header.Get("X-API-Key") != "admin-test" {
			t.Error("只允许从本机管理接口读取")
			w.WriteHeader(403)
			return
		}
		data := func(v any) { reply(w, 200, map[string]any{"code": 0, "data": v}) }
		switch r.URL.Path {
		case "/api/v1/admin/accounts/7":
			row := map[string]any{"id": 7, "status": "active", "type": "apikey", "platform": "openai", "schedulable": mode != paused,
				"last_used_at": time.Now(), "group_ids": []int{41}}
			if mode == incompatibleMode {
				row["extra"] = map[string]any{"openai_responses_mode": "force_responses"}
			}
			if mode == limited {
				row["rate_limit_reset_at"] = time.Now().Add(time.Hour)
			}
			data(row)
		case "/api/v1/admin/groups/41":
			count := 1
			if mode == shared {
				count++
			}
			platform := "openai"
			if mode == wrongPlatform {
				platform = "deepseek"
			}
			data(map[string]any{"id": 41, "status": "active", "platform": platform, "is_exclusive": true, "account_count": count,
				"rate_multiplier": 1, "subscription_type": "standard"})
		case "/api/v1/admin/groups/41/api-keys":
			limit, secret := 0.05, token
			if mode == overBudget {
				limit = 0.06
			}
			if mode == rotated {
				secret = "changed"
			}
			data(map[string]any{"total": 1, "items": []any{map[string]any{"id": 90, "group_id": 41, "key": secret, "rate_limit_1d": limit, "status": "active"}}})
		case "/api/v1/admin/usage":
			if mode == cannotRead {
				w.WriteHeader(403)
				return
			}
			if mode == conflict {
				if _, err := db.Exec("UPDATE manager_records SET version=version+1 WHERE id=$1", keyID); err != nil {
					t.Error(err)
				}
			}
			items := []any{}
			if b := latest.Load(); b != nil && mode != delayed {
				account := 7
				if mode == mismatch {
					account = 8
				}
				items = append(items, map[string]any{"id": b.id, "account_id": account, "group_id": 41, "api_key_id": 90, "model": model,
					"user_agent": b.marker, "created_at": b.at, "input_tokens": 6, "stream": false, "duration_ms": 400,
					"actual_cost": 0.00012, "total_cost": 0.0012, "account_rate_multiplier": 0.1})
			}
			data(map[string]any{"total": len(items), "items": items})
		default:
			t.Errorf("不应访问 %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	insert := func(r Record) Record {
		t.Helper()
		saved, err := st.Insert(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	site := insert(Record{Kind: "site", Key: "sub2api:" + panel.URL, Data: jsonData(Site{Kind: "sub2api", Owned: true, BaseURL: panel.URL}), Secret: jsonData(remote.Auth{Token: "admin-test", AdminKey: true})})
	defer func() {
		if _, err := db.Exec(`DELETE FROM manager_records WHERE id IN ($1,$2) OR scope=$1 OR (kind='audit' AND data->>'resource'=$2)`, site.ID, keyID); err != nil {
			t.Error(err)
		}
	}()
	now := time.Now().UTC()
	key := GatewayKey{GroupID: "25", Enabled: true, Status: "active", DirectoryStatus: "ok", DirectorySyncedAt: &now, Models: []string{model},
		Protocol: "openai_chat", Endpoint: "https://example.invalid", ProbeSchedule: &ProbeSchedule{IdleOnly: true, IntervalMinutes: 120, Model: model, Protocol: "openai_chat"},
		IdleStatus: "active", UsageChangedAt: &now}
	key.IdleNextAt = idleDueAt(key, now)
	insert(Record{Kind: gatewayKeyKind, ID: keyID, Data: jsonData(key), Secret: []byte("fixture")})
	insert(Record{Kind: bindingKind, Scope: site.ID, Data: jsonData(bindingDTO{KeyID: keyID, AccountID: "7", Status: "bound", Protocol: key.Protocol})})
	route := Record{Kind: probeRouteKind, Scope: site.ID, Key: keyID, Secret: []byte(token), Data: jsonData(probeRoute{AccountID: 7, GroupID: 41, APIKeyID: 90, SourceGroup: key.GroupID, Endpoint: key.Endpoint})}
	newServer := func() *Server {
		s := New(st, nil, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
		s.SetLocalBillingURL(panel.URL)
		return s
	}
	read := func() GatewayKey {
		t.Helper()
		rec, err := st.Get(ctx, gatewayKeyKind, keyID)
		if err != nil {
			t.Fatal(err)
		}
		k, err := keyRecord(rec)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	skip := func(name, modelID string, id int64) {
		t.Helper()
		before := calls.Load()
		if reserved, err := newServer().probeUnscored(ctx, keyID, modelID, id); err != nil || reserved || calls.Load() != before {
			t.Fatalf("%s 不应发起补测，实际占用 %t，错误 %v", name, reserved, err)
		}
	}
	skip("无专属路由", model, 7)
	insert(route)
	skip("错误账户", model, 8)
	skip("错误模型", "gpt-5", 7)
	for _, r := range []Record{
		{Kind: exclusionKind, Scope: site.ID, Key: "7"},
		{Kind: bindingKind, Scope: site.ID, Data: jsonData(bindingDTO{KeyID: "other", AccountID: "7", Status: "bound"})},
	} {
		saved := insert(r)
		skip("排除或重复绑定", model, 7)
		if err := st.Delete(ctx, saved.Kind, saved.ID, saved.Version); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []int32{incompatibleMode, wrongPlatform, paused, limited, shared, overBudget, rotated, cannotRead} {
		state.Store(m)
		skip("本机路由检查未通过", model, 7)
	}
	state.Store(conflict)
	if reserved, err := newServer().probeUnscored(ctx, keyID, model, 7); reserved || !errors.Is(err, ErrConflict) || calls.Load() != 0 {
		t.Fatalf("预检期间配置变化不能发出请求，错误 %v", err)
	}
	if k := read(); k.IdleStatus != "active" || !k.IdleNextAt.Equal(*key.IdleNextAt) || k.ProbeAttemptID != "" {
		t.Fatal("未发起补测不得改变原计划")
	}

	state.Store(normal)
	var wg sync.WaitGroup
	var reserved atomic.Int32
	for range 3 {
		wg.Go(func() {
			ok, err := newServer().probeUnscored(ctx, keyID, model, 7)
			if err != nil {
				t.Error(err)
			}
			if ok {
				reserved.Add(1)
			}
		})
	}
	wg.Wait()
	skip("重启后同小时", model, 7)
	k := read()
	if reserved.Load() != 1 || calls.Load() != 1 || k.ProbeStatus != "ok" || k.ProbeSource != "idle" || k.ProbeBillID != "101" ||
		k.ProbeAccountID != "7" || k.ProbedAt == nil || !k.IdleNextAt.Equal(k.ProbedAt.Add(2*time.Hour)) {
		t.Fatalf("主动补测应只执行一次且按原计划续期，占用 %d 次，调用 %d 次，状态 %s", reserved.Load(), calls.Load(), k.ProbeStatus)
	}
	var audits int
	if err := db.QueryRow(`SELECT count(*) FROM manager_records WHERE kind='audit' AND data->>'action'='key.probe_unscored' AND data->>'resource'=$1 AND data->>'status'='ok'`, keyID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("主动补测审计数量 %d，错误 %v", audits, err)
	}
	page, err := newServer().recentScores(ctx)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != "101" {
		t.Fatalf("已核对补测应进入实时评分，错误 %v", err)
	}

	advance := func() {
		t.Helper()
		if _, err := db.Exec(`UPDATE manager_records SET data=jsonb_set(data,'{probe_started_at}',to_jsonb(now()-interval '2 hours 1 minute')) WHERE id=$1`, keyID); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		mode   int32
		status string
	}{{delayed, "billing_pending"}, {mismatch, "billing_mismatch"}} {
		advance()
		state.Store(tc.mode)
		if ok, err := newServer().probeUnscored(ctx, keyID, model, 7); err != nil || !ok || read().ProbeStatus != tc.status {
			t.Fatalf("应记录 %s，错误 %v", tc.status, err)
		}
		advance()
		state.Store(normal)
		skip("上次请求仍需核账", model, 7)
		if tc.mode == delayed {
			if err := newServer().scheduleProbe(ctx, keyID); err != nil || read().ProbeStatus != "ok" || calls.Load() != 2 {
				t.Fatal("账单延迟时只应继续核账")
			}
		}
	}
}

func TestBusinessUseDuringIdleProbe(t *testing.T) {
	start := time.Date(2026, 12, 20, 15, 59, 55, 0, time.UTC)
	business, finish := start.Add(7*time.Second), start.Add(18*time.Second)
	previous, now := start.Add(-2*time.Hour), start.Add(2*time.Hour)
	key := GatewayKey{ProbeSource: "idle", ProbeStartedAt: &start, ProbedAt: &finish, ProbeIdleSince: &previous}
	key.ProbeBillAt, key.ProbeBillID = &finish, "101"
	after := finish.Add(10 * time.Millisecond)
	if key.overlapsIdleProbe(&after) {
		t.Fatal("同一秒内晚于补测结束的精确时间不能误判为重合")
	}
	account := probeAccount{ID: 7, LastUsedAt: &finish}
	for _, mode := range []string{"overlap", "only-probes", "incomplete", "other-account", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			var pages atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pages.Add(1)
				q := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/usage" || q.Get("api_key_id") != "" ||
					q.Get("account_id") != "7" || q.Get("start_date") != "2026-12-20" || q.Get("end_date") != "2026-12-21" {
					t.Error("仅允许按原账户跨日只读核对业务账单")
					w.WriteHeader(400)
					return
				}
				if mode == "unavailable" {
					w.WriteHeader(503)
					return
				}
				// 首页只有已知补测，下一页可能存在另一把密钥发出的真实调用。
				page := q.Get("page")
				item := map[string]any{"id": 101, "account_id": 7, "api_key_id": 90, "created_at": finish, "actual_cost": 0.01}
				total := 2
				if page == "2" {
					item["id"], item["created_at"], item["api_key_id"] = 102, business, 91
					switch mode {
					case "only-probes":
						item["user_agent"] = "sub2api-manager-probe/0123456789abcdef0123456789abcdef"
					case "incomplete":
						total = 3
					case "other-account":
						item["account_id"] = 8
					}
				}
				reply(w, 200, map[string]any{"code": 0, "data": map[string]any{"items": []any{item}, "page_size": 1, "total": total}})
			}))
			defer upstream.Close()
			client, err := remote.New(remote.Config{Kind: remote.KindSub2API, BaseURL: upstream.URL, LocalOnly: true, AllowPrivate: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
			if err != nil {
				t.Fatal(err)
			}
			panel := localPanel{client: client, auth: remote.Auth{Token: "test-admin", AdminKey: true}}
			active, err := key.businessUse(context.Background(), panel, account, now)
			switch mode {
			case "overlap":
				if err != nil || active == nil || !active.Equal(business) || pages.Load() != 2 {
					t.Fatalf("并发业务被误判为补测 active=%v err=%v", active, err)
				}
				if cooling, _ := probeCoolingDecision(false, nil, active, key.idleBaseline(), now); cooling {
					t.Fatal("最近三小时有业务时不应冷却")
				}
			case "only-probes":
				if err != nil || active != nil {
					t.Fatalf("补测账单不能延长空闲窗口 active=%v err=%v", active, err)
				}
				if cooling, _ := probeCoolingDecision(false, nil, active, key.idleBaseline(), now); !cooling {
					t.Fatal("没有业务时必须冷却")
				}
			default:
				if err == nil {
					t.Fatal("账单不可核实时应停止本次派发")
				}
			}
		})
	}
}
