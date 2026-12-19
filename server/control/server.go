package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"sub2api-manager/server/remote"
)

type Server struct {
	store                     *Store
	auth                      *Auth
	allowPrivate              []netip.Prefix
	localBillingURL           string
	billingCacheMu            sync.RWMutex
	billingCache              *redis.Client
	billingWindows            chan remote.BillingQuery
	scoreProbeDispatchMu      sync.Mutex
	scoreProbeDispatchClosing atomic.Int32 // 尚未完成的关闭意图计数
}

func New(store *Store, auth *Auth, allowPrivate []netip.Prefix) *Server {
	return &Server{store: store, auth: auth, allowPrivate: slices.Clone(allowPrivate), billingWindows: make(chan remote.BillingQuery, 64)}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.auth.Register(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.store.Ping(ctx); err != nil {
			reply(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		reply(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	api := http.NewServeMux()
	s.registerSites(api)
	s.registerAccounts(api)
	s.registerBilling(api)
	s.registerScores(api)
	s.registerAdmin(api)
	s.registerKeys(api)
	s.registerPrices(api)
	api.HandleFunc("GET /api/v1/audit", s.listAudit)
	mux.Handle("/api/v1/", s.auth.Require(api))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		ctx, cancel := context.WithTimeout(r.Context(), 80*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

type apiIssue struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *apiIssue) Error() string { return e.Code }

func issue(status int, code, message string) error {
	return &apiIssue{Status: status, Code: code, Message: message}
}

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if status != http.StatusNoContent {
		_ = json.NewEncoder(w).Encode(data)
	}
}

func asIssue(err error) *apiIssue {
	var p *apiIssue
	var upstream *remote.Error
	switch {
	case errors.As(err, &p):
		return p
	case errors.Is(err, ErrNotFound):
		return &apiIssue{404, "not_found", "未找到该记录"}
	case errors.Is(err, ErrConflict):
		return &apiIssue{409, "conflict", "记录已变化，请刷新后重试"}
	case errors.Is(err, context.DeadlineExceeded):
		return &apiIssue{504, "timeout", "操作超时"}
	case errors.As(err, &upstream):
		switch upstream.Kind {
		case "timeout":
			return &apiIssue{504, "timeout", "远端站点响应超时，请稍后重试"}
		case "turnstile_required":
			return &apiIssue{422, upstream.Kind, "该站点要求 Turnstile 人机验证，尚未向外站提交密码。"}
		case "turnstile_failed":
			return &apiIssue{422, upstream.Kind, "外站未通过 Turnstile 验证，请重新完成人机验证。"}
		case "turnstile_unavailable":
			return &apiIssue{502, upstream.Kind, "外站人机验证配置异常，请联系站点管理员。"}
		case "invalid_credential":
			return &apiIssue{422, upstream.Kind, "外站未接受登录凭证，请核对邮箱和密码。"}
		case "authorization", "auth":
			return &apiIssue{409, "authorization", "站点授权失效，请重新绑定凭证"}
		case "permission":
			return &apiIssue{403, "permission", "站点拒绝操作，请检查远端权限"}
		case "admin_compliance_required":
			return &apiIssue{423, "admin_compliance_required", "请先登录该 Sub2API 原后台，完成管理员合规确认"}
		case "rate_limited":
			return &apiIssue{429, "rate_limited", "站点限流，请稍后重试"}
		case "not_found":
			return &apiIssue{404, "not_found", "远端站点未找到该记录或接口"}
		case "model_unavailable":
			return &apiIssue{422, "model_unavailable", "远端站点不支持该模型"}
		case "conflict":
			return &apiIssue{409, "conflict", "远端配置冲突，请刷新后重试"}
		case "blocked_address", "invalid_address", "invalid_input", "missing_user_id":
			return &apiIssue{400, upstream.Kind, "请检查站点地址、访问策略或输入参数"}
		case "unsupported":
			return &apiIssue{422, "unsupported", "当前站点或分组不支持此操作"}
		case "quota", "quotas":
			return &apiIssue{422, "quota", "站点额度不足"}
		case "uncertain":
			return &apiIssue{409, "uncertain", "结果待核对，请刷新远端记录"}
		case "network":
			return &apiIssue{502, "network", "无法连接远端站点"}
		default:
			return &apiIssue{502, "remote_rejected", "远端站点拒绝操作或返回了无效响应"}
		}
	default:
		return &apiIssue{500, "internal", "管理台无法完成操作"}
	}
}

func problem(w http.ResponseWriter, err error) {
	p := asIssue(err)
	reply(w, p.Status, map[string]any{"error": p})
}

func decode(r *http.Request, dst any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return issue(400, "invalid_request", "请求内容有误")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return issue(400, "invalid_request", "请求内容有误")
	}
	return nil
}

func jsonData(data any) json.RawMessage {
	encoded, err := json.Marshal(data)
	if err != nil {
		panic("cannot encode management record")
	}
	return encoded
}

type auditEntry struct {
	At       time.Time `json:"time"`
	Action   string    `json:"action"`
	SiteID   string    `json:"site_id"`
	Resource string    `json:"resource"`
	Status   string    `json:"status"`
}

func (s *Server) audit(ctx context.Context, action, siteID, resource, status string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	data := jsonData(auditEntry{At: time.Now().UTC(), Action: action, SiteID: siteID, Resource: resource, Status: status})
	if _, err := s.store.Insert(ctx, Record{Kind: "audit", Scope: siteID, Data: data}); err != nil {
		slog.Warn("could not write management audit entry", "action", action, "site_id", siteID, "status", status)
	}
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	site := r.URL.Query().Get("site_id")
	rows, err := s.store.db.QueryContext(r.Context(), `
		SELECT data FROM manager_records WHERE kind='audit'
		AND ($1='' OR scope=$1) ORDER BY created_at DESC, id DESC LIMIT 200`, site)
	if err != nil {
		problem(w, err)
		return
	}
	defer rows.Close()
	out := make([]json.RawMessage, 0)
	for rows.Next() {
		var raw json.RawMessage
		if err := rows.Scan(&raw); err != nil {
			problem(w, err)
			return
		}
		out = append(out, raw)
	}
	if err := rows.Err(); err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, out)
}
