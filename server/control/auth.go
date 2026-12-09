package control

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	sessionCookie   = "manager_session"
	sessionLifetime = 12 * time.Hour
	loginWindow     = 15 * time.Minute
	loginLimit      = 10
	loginBuckets    = 4096
)

type Auth struct {
	store      *Store
	secure     bool
	loginSlots chan struct{}
	limitsMu   sync.Mutex
	limits     map[string]attemptBucket
	lastPrune  time.Time
}

type attemptBucket struct {
	start time.Time
	count int
}

func NewAuth(store *Store, secureCookies bool) *Auth {
	return &Auth{
		store: store, secure: secureCookies, loginSlots: make(chan struct{}, 2),
		limits: make(map[string]attemptBucket),
	}
}

func hashPassword(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
}

// Bootstrap installs the admin on an empty database. Later starts use the
// existing account, even if bootstrap environment variables were removed.
func (a *Auth) Bootstrap(ctx context.Context, username, password string) error {
	var exists bool
	if err := a.store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM manager_admin WHERE id=1)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	username = strings.TrimSpace(username)
	if username == "" || len(username) > 128 || len(password) < 12 || len(password) > 512 {
		return errors.New("initial admin requires a username and a password between 12 and 512 bytes")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	_, err := a.store.db.ExecContext(ctx, `
		INSERT INTO manager_admin (id, username, password_hash, salt) VALUES (1,$1,$2,$3)
		ON CONFLICT (id) DO NOTHING`, username, hashPassword(password, salt), salt)
	return err
}

func (a *Auth) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/auth/login", a.login)
	mux.Handle("GET /api/v1/auth/session", a.Require(http.HandlerFunc(a.session)))
	mux.Handle("POST /api/v1/auth/logout", a.Require(http.HandlerFunc(a.logout)))
}

type sessionIdentity struct {
	Username  string `json:"username"`
	CSRFToken string `json:"csrf_token"`
	tokenHash [sha256.Size]byte
}

type identityContextKey struct{}

func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		cookie, err := r.Cookie(sessionCookie)
		if err != nil {
			authError(w, http.StatusUnauthorized, "unauthenticated", "请先登录")
			return
		}
		token, err := base64.RawURLEncoding.DecodeString(cookie.Value)
		if err != nil || len(token) != 32 {
			authError(w, http.StatusUnauthorized, "unauthenticated", "请先登录")
			return
		}
		identity := sessionIdentity{CSRFToken: csrfToken(token), tokenHash: sha256.Sum256(token)}
		err = a.store.db.QueryRowContext(r.Context(), `SELECT username
			FROM manager_admin JOIN manager_sessions ON token_hash=$1
			WHERE manager_admin.id=1 AND expires_at>now()`, identity.tokenHash[:]).Scan(&identity.Username)
		if errors.Is(err, sql.ErrNoRows) {
			authError(w, http.StatusUnauthorized, "unauthenticated", "登录已过期")
			return
		}
		if err != nil {
			authError(w, http.StatusServiceUnavailable, "unavailable", "暂时无法验证登录")
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(identity.CSRFToken)) != 1 {
				authError(w, http.StatusForbidden, "csrf", "登录校验失败，请刷新页面")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), identityContextKey{}, identity)))
	})
}

func csrfToken(token []byte) string {
	mac := hmac.New(sha256.New, token)
	mac.Write([]byte("sub2api-manager:csrf:v1"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Auth) allowLogin(remoteAddr string, now time.Time) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	a.limitsMu.Lock()
	defer a.limitsMu.Unlock()
	if now.Sub(a.lastPrune) >= time.Minute {
		for ip, bucket := range a.limits {
			if now.Sub(bucket.start) >= loginWindow {
				delete(a.limits, ip)
			}
		}
		a.lastPrune = now
	}
	bucket, present := a.limits[host]
	if !present && len(a.limits) >= loginBuckets {
		return false
	}
	if !present || now.Sub(bucket.start) >= loginWindow {
		bucket = attemptBucket{start: now}
	}
	if bucket.count >= loginLimit {
		return false
	}
	bucket.count++
	a.limits[host] = bucket
	return true
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		authError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "请使用 JSON 登录")
		return
	}
	var login struct{ Username, Password string }
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&login); err != nil || decoder.Decode(new(any)) != io.EOF ||
		len(login.Username) > 128 || len(login.Password) > 512 {
		authError(w, http.StatusBadRequest, "invalid_login", "用户名或密码格式错误")
		return
	}
	if !a.allowLogin(r.RemoteAddr, time.Now()) {
		w.Header().Set("Retry-After", "900")
		authError(w, http.StatusTooManyRequests, "rate_limited", "登录尝试过多，请稍后重试")
		return
	}
	select {
	case a.loginSlots <- struct{}{}:
		defer func() { <-a.loginSlots }()
	default:
		w.Header().Set("Retry-After", "1")
		authError(w, http.StatusTooManyRequests, "rate_limited", "登录请求过多，请稍后重试")
		return
	}

	var username string
	var salt, expected []byte
	if err := a.store.db.QueryRowContext(r.Context(), `SELECT username, salt, password_hash
		FROM manager_admin WHERE id=1`).Scan(&username, &salt, &expected); err != nil {
		authError(w, http.StatusServiceUnavailable, "unavailable", "登录服务暂不可用")
		return
	}
	actual := hashPassword(login.Password, salt)
	userOK := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(login.Username)), []byte(username))
	if userOK&subtle.ConstantTimeCompare(actual, expected) != 1 {
		authError(w, http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误")
		return
	}
	token := make([]byte, 32)
	rand.Read(token)
	digest := sha256.Sum256(token)
	expires := time.Now().Add(sessionLifetime)
	if _, err := a.store.db.ExecContext(r.Context(), `WITH expired AS (
	   DELETE FROM manager_sessions WHERE expires_at <= now()
	   ) INSERT INTO manager_sessions (token_hash, expires_at) VALUES ($1,$2)`, digest[:], expires); err != nil {
		authError(w, http.StatusServiceUnavailable, "unavailable", "暂时无法创建会话")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: base64.RawURLEncoding.EncodeToString(token),
		Path: "/", MaxAge: int(sessionLifetime.Seconds()), Expires: expires,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode,
	})
	authJSON(w, http.StatusOK, sessionIdentity{Username: username, CSRFToken: csrfToken(token)})
}

func (a *Auth) session(w http.ResponseWriter, r *http.Request) {
	identity, _ := r.Context().Value(identityContextKey{}).(sessionIdentity)
	authJSON(w, http.StatusOK, identity)
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	identity, _ := r.Context().Value(identityContextKey{}).(sessionIdentity)
	if _, err := a.store.db.ExecContext(r.Context(), `DELETE FROM manager_sessions WHERE token_hash=$1`, identity.tokenHash[:]); err != nil {
		authError(w, http.StatusServiceUnavailable, "unavailable", "暂时无法退出")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Path: "/", MaxAge: -1, Secure: a.secure,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
}

func authError(w http.ResponseWriter, status int, code, message string) {
	authJSON(w, status, map[string]map[string]string{
		"error": {"code": code, "message": message},
	})
}

func authJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
