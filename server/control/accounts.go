package control

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"sub2api-manager/server/remote"
)

type Group struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	SiteID      string   `json:"site_id,omitempty"`
	AccountID   string   `json:"account_id,omitempty"`
	Platform    string   `json:"platform,omitempty"`
	Status      string   `json:"status"`
	Ratio       *float64 `json:"ratio,omitempty"`
	Models      []string `json:"models"`
	ModelStatus string   `json:"model_status"`
}

type AccountProfile struct {
	Username    string   `json:"username,omitempty"`
	Email       string   `json:"email,omitempty"`
	Balance     *float64 `json:"balance,omitempty"`
	Quota       *float64 `json:"quota,omitempty"`
	UsedQuota   *float64 `json:"used_quota,omitempty"`
	RemoteGroup string   `json:"group,omitempty"`
}

type Account struct {
	ID             string         `json:"id"`
	SiteID         string         `json:"site_id"`
	Name           string         `json:"name"`
	RemoteID       string         `json:"remote_id"`
	Profile        AccountProfile `json:"profile"`
	Groups         []Group        `json:"groups"`
	CheckedAt      *time.Time     `json:"checked_at,omitempty"`
	CheckStatus    string         `json:"check_status"`
	CheckError     string         `json:"check_error,omitempty"`
	PriceStatus    string         `json:"price_status"`
	PriceCheckedAt *time.Time     `json:"price_checked_at,omitempty"`
	KeysStatus     string         `json:"keys_status"`
}

type accountSecret struct {
	Access  string `json:"access"`
	Refresh string `json:"refresh,omitempty"`
	UserID  int64  `json:"user_id,omitempty"`
}

func (a accountSecret) auth() remote.Auth {
	return remote.Auth{Token: a.Access, UserID: a.UserID}
}

func accountDTO(r Record) (Account, error) {
	var v Account
	if err := json.Unmarshal(r.Data, &v); err != nil {
		return Account{}, err
	}
	v.ID, v.SiteID = r.ID, r.Scope
	if v.Groups == nil {
		v.Groups = []Group{}
	}
	return v, nil
}

func (s *Server) openAccountSecret(rec Record) (accountSecret, error) {
	raw, err := s.store.OpenSecret(rec)
	if err != nil {
		return accountSecret{}, err
	}
	var sec accountSecret
	if err := json.Unmarshal(raw, &sec); err != nil {
		return accountSecret{}, err
	}
	return sec, nil
}

func expiryNear(token string, now time.Time) bool {
	segments := strings.Split(token, ".")
	if len(segments) != 3 || len(segments[1]) > 8192 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		return false
	}
	var claims struct {
		Expiry int64 `json:"exp"`
	}
	return json.Unmarshal(payload, &claims) == nil && claims.Expiry > 0 &&
		time.Unix(claims.Expiry, 0).Before(now.Add(time.Minute))
}

func (s *Server) loadAccount(ctx context.Context, id string) (Account, *remote.Client, remote.Auth, error) {
	// Most requests only need a stored session. Re-read it under the same
	// account lock as writes when its refresh token needs to rotate.
	account, client, secret, err := s.accountSession(ctx, id)
	if err != nil || !shouldRefresh(client, secret) {
		return account, client, secret.auth(), err
	}
	var auth remote.Auth
	err = s.store.WithLock(ctx, "account.sync:"+id, func() error {
		var lockedErr error
		account, client, auth, lockedErr = s.loadAccountLocked(ctx, id)
		return lockedErr
	})
	return account, client, auth, err
}

func (s *Server) accountSession(ctx context.Context, id string) (Account, *remote.Client, accountSecret, error) {
	rec, err := s.store.Get(ctx, "account", id)
	if err != nil {
		return Account{}, nil, accountSecret{}, err
	}
	account, err := accountDTO(rec)
	if err != nil {
		return Account{}, nil, accountSecret{}, err
	}
	_, client, err := s.loadSite(ctx, account.SiteID)
	if err != nil {
		return account, nil, accountSecret{}, err
	}
	sec, err := s.openAccountSecret(rec)
	return account, client, sec, err
}

func shouldRefresh(client *remote.Client, secret accountSecret) bool {
	return client != nil && secret.Refresh != "" && expiryNear(secret.Access, time.Now())
}

// loadAccountLocked runs with the account's advisory lock already held.
func (s *Server) loadAccountLocked(ctx context.Context, id string) (Account, *remote.Client, remote.Auth, error) {
	account, client, sec, err := s.accountSession(ctx, id)
	if err != nil || !shouldRefresh(client, sec) {
		return account, client, sec.auth(), err
	}
	session, err := client.Refresh(ctx, sec.Refresh)
	if err != nil {
		return account, client, remote.Auth{}, err
	}
	if !credentialValid(session.AccessToken) || !credentialValid(session.RefreshToken) {
		return account, client, remote.Auth{}, issue(502, "invalid_session", "站点未返回可用会话")
	}
	sec.Access, sec.Refresh = session.AccessToken, session.RefreshToken
	rec, err := s.store.Get(ctx, "account", id)
	if err != nil {
		return account, client, remote.Auth{}, err
	}
	rec.Secret = jsonData(sec)
	_, err = s.store.Update(ctx, rec)
	return account, client, sec.auth(), err
}

type totpChallenge struct {
	Name      string `json:"name"`
	AccountID string `json:"account_id,omitempty"`
}

func (s *Server) startTOTP(ctx context.Context, siteID, accountID, name, token string) (string, error) {
	rec, err := s.store.Insert(ctx, Record{
		Kind: "totp", Scope: siteID, Secret: []byte(token),
		Data: jsonData(totpChallenge{Name: name, AccountID: accountID}),
	})
	return rec.ID, err
}

type accountInput struct {
	Name           string `json:"name"`
	Email          string `json:"email"`
	Password       string `json:"password"`
	TurnstileToken string `json:"turnstile_token"`
	Token          string `json:"token"`
	UserID         int64  `json:"user_id"`
}

func (s *Server) registerAccounts(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/accounts", s.listAccounts)
	mux.HandleFunc("GET /api/v1/sites/{site}/accounts", s.listAccounts)
	mux.HandleFunc("POST /api/v1/sites/{site}/accounts", s.createAccount)
	mux.HandleFunc("POST /api/v1/sites/{site}/accounts/totp", s.completeTOTP)
	mux.HandleFunc("GET /api/v1/accounts/{account}", s.getAccount)
	mux.HandleFunc("PUT /api/v1/accounts/{account}", s.updateAccount)
	mux.HandleFunc("DELETE /api/v1/accounts/{account}", s.deleteAccount)
	mux.HandleFunc("GET /api/v1/accounts/{account}/groups", s.listAccountGroups)
	mux.HandleFunc("GET /api/v1/groups", s.listGroups)
	mux.HandleFunc("POST /api/v1/accounts/{account}/sync", s.syncAccountRequest)

	mux.HandleFunc("GET /api/v1/external-sites/accounts", externalSite.handler(s.listAccounts))
	mux.HandleFunc("GET /api/v1/external-sites/{site}/login-requirements", externalSite.handler(s.loginRequirements))
	mux.HandleFunc("POST /api/v1/external-sites/{site}/accounts", externalSite.handler(s.createAccount))
	mux.HandleFunc("POST /api/v1/external-sites/{site}/accounts/totp", externalSite.handler(s.completeTOTP))
	mux.HandleFunc("GET /api/v1/external-accounts/{account}", externalSite.handler(s.getAccount))
	mux.HandleFunc("PUT /api/v1/external-accounts/{account}", externalSite.handler(s.updateAccount))
	mux.HandleFunc("DELETE /api/v1/external-accounts/{account}", externalSite.handler(s.deleteAccount))
	mux.HandleFunc("POST /api/v1/external-accounts/{account}/sync", externalSite.handler(s.syncAccountRequest))
}

func (s *Server) loginRequirements(w http.ResponseWriter, r *http.Request) {
	_, client, err := s.requestSite(r)
	if err != nil {
		problem(w, err)
		return
	}
	settings, err := client.LoginRequirements(r.Context())
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, settings)
}

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) {
	ctx, siteID := r.Context(), r.PathValue("site")
	role := requestSiteRole(ctx)
	var includedSites map[string]bool
	if role != anySite && siteID == "" {
		sites, err := s.sites(ctx)
		if err != nil {
			problem(w, err)
			return
		}
		includedSites = make(map[string]bool, len(sites))
		for _, site := range sites {
			includedSites[site.ID] = role.matches(site)
		}
	}
	records, err := s.store.List(ctx, "account", siteID)
	if err != nil {
		problem(w, err)
		return
	}
	out := make([]Account, 0, len(records))
	for _, rec := range records {
		if includedSites != nil && !includedSites[rec.Scope] {
			continue
		}
		v, err := accountDTO(rec)
		if err != nil {
			problem(w, err)
			return
		}
		out = append(out, v)
	}
	reply(w, 200, out)
}

func (s *Server) requestAccountRecord(ctx context.Context, id string) (Record, error) {
	rec, err := s.store.Get(ctx, "account", id)
	if role := requestSiteRole(ctx); err == nil && role != anySite {
		_, _, err = s.siteRecord(ctx, rec.Scope, role)
	}
	return rec, err
}

func (s *Server) getAccount(w http.ResponseWriter, r *http.Request) {
	rec, err := s.requestAccountRecord(r.Context(), r.PathValue("account"))
	if err != nil {
		problem(w, err)
		return
	}
	v, err := accountDTO(rec)
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, v)
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input accountInput
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 120 {
		problem(w, issue(400, "invalid_name", "请输入账号名称"))
		return
	}
	site, client, err := s.requestSite(r)
	if err != nil {
		problem(w, err)
		return
	}
	var secret accountSecret
	switch site.Kind {
	case remote.KindSub2API:
		var session remote.Session
		input.Email = strings.TrimSpace(input.Email)
		if input.Email == "" || len(input.Email) > 320 || input.Password == "" ||
			len(input.Password) > 4096 || len(input.TurnstileToken) > 8192 {
			err = issue(400, "invalid_credential", "登录邮箱或密码有误")
		} else {
			session, err = client.Login(ctx, input.Email, input.Password, input.TurnstileToken)
		}
		if err == nil && session.Requires2FA {
			challengeID, challengeErr := s.startTOTP(ctx, site.ID, "", input.Name, session.TempToken)
			if challengeErr != nil {
				problem(w, challengeErr)
				return
			}
			reply(w, 202, map[string]any{"requires_2fa": true, "challenge_id": challengeID})
			return
		}
		secret = accountSecret{Access: session.AccessToken, Refresh: session.RefreshToken}
	case remote.KindNewAPI:
		secret = accountSecret{Access: strings.TrimSpace(input.Token), UserID: input.UserID}
		if input.UserID < 0 || (site.Legacy && input.UserID == 0) {
			err = issue(400, "missing_user_id", "旧版 New API 需要账号的数字用户 ID")
		}
	default:
		err = issue(422, "unsupported", "此站点只支持已有调用密钥")
	}
	if err != nil {
		s.audit(ctx, "account.attach", site.ID, "", asIssue(err).Code)
		problem(w, err)
		return
	}
	v, err := s.attachAccount(ctx, site, client, input.Name, secret)
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 201, v)
}

func (s *Server) attachAccount(ctx context.Context, site Site, client *remote.Client, name string, sec accountSecret) (Account, error) {
	if !credentialValid(sec.Access) {
		return Account{}, issue(400, "invalid_credential", "站点授权令牌无效")
	}
	id, profile, err := readProfile(ctx, client, sec.auth())
	if err != nil {
		s.audit(ctx, "account.attach", site.ID, "", asIssue(err).Code)
		return Account{}, err
	}
	if sec.UserID > 0 && strconv.FormatInt(sec.UserID, 10) != id {
		return Account{}, issue(409, "identity_mismatch", "令牌与所填用户 ID 不匹配")
	}
	v := Account{SiteID: site.ID, Name: name, RemoteID: id, Profile: profile, CheckStatus: "unchecked", PriceStatus: "unchecked", KeysStatus: "unchecked", Groups: []Group{}}
	err = s.store.WithLock(ctx, "site:"+site.ID, func() error {
		if _, _, err := s.siteRecord(ctx, site.ID, requestSiteRole(ctx)); err != nil {
			return err
		}
		rec, err := s.store.Insert(ctx, Record{Kind: "account", Scope: site.ID, Key: id, Data: jsonData(v), Secret: jsonData(sec)})
		v.ID = rec.ID
		return err
	})
	if err != nil {
		return Account{}, err
	}
	s.audit(ctx, "account.attach", site.ID, v.ID, "ok")
	return v, nil
}

func (s *Server) completeTOTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input struct {
		ID   string `json:"challenge_id"`
		Code string `json:"totp_code"`
	}
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	if input.ID == "" || len(input.Code) != 6 || strings.Trim(input.Code, "0123456789") != "" {
		problem(w, issue(400, "invalid_totp", "请输入六位验证码"))
		return
	}
	site, client, err := s.requestSite(r)
	if err != nil {
		problem(w, err)
		return
	}
	if site.Kind != remote.KindSub2API {
		problem(w, issue(422, "unsupported", "此站点不使用 Sub2API 二次验证"))
		return
	}
	var session remote.Session
	var challenge totpChallenge
	err = s.store.WithLock(ctx, "totp:"+input.ID, func() error {
		rec, err := s.store.Get(ctx, "totp", input.ID)
		if err != nil {
			return err
		}
		if rec.Scope != site.ID || time.Since(rec.CreatedAt) > 5*time.Minute {
			return issue(409, "expired_totp", "登录验证已过期，请重新登录")
		}
		if err := json.Unmarshal(rec.Data, &challenge); err != nil {
			return err
		}
		raw, err := s.store.OpenSecret(rec)
		if err != nil {
			return err
		}
		session, err = client.LoginTOTP(ctx, string(raw), input.Code)
		if err != nil {
			return err
		}
		return s.store.Delete(ctx, "totp", rec.ID, rec.Version)
	})
	if err != nil {
		problem(w, err)
		return
	}
	sec := accountSecret{Access: session.AccessToken, Refresh: session.RefreshToken}
	var v Account
	status := http.StatusCreated
	if challenge.AccountID != "" {
		status = http.StatusOK
		err = s.store.WithLock(ctx, "account.sync:"+challenge.AccountID, func() error {
			rec, err := s.requestAccountRecord(ctx, challenge.AccountID)
			if err != nil {
				return err
			}
			v, err = accountDTO(rec)
			if err != nil {
				return err
			}
			if v.SiteID != site.ID {
				return ErrNotFound
			}
			v.Name = challenge.Name
			return s.replaceSession(ctx, rec, &v, client, sec)
		})
		if err == nil {
			s.audit(ctx, "account.reauthorize", site.ID, v.ID, "ok")
		}
	} else {
		v, err = s.attachAccount(ctx, site, client, challenge.Name, sec)
	}
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, status, v)
}

func readProfile(ctx context.Context, client *remote.Client, auth remote.Auth) (string, AccountProfile, error) {
	raw, err := client.Profile(ctx, auth)
	if err != nil {
		return "", AccountProfile{}, err
	}
	var v struct {
		ID json.RawMessage `json:"id"`
		AccountProfile
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", AccountProfile{}, issue(502, "malformed", "站点未返回有效账号资料")
	}
	id := strings.Trim(string(v.ID), "\"")
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return "", AccountProfile{}, issue(502, "malformed", "站点未返回有效用户 ID")
	}
	return strconv.FormatInt(n, 10), v.AccountProfile, nil
}

func (s *Server) updateAccount(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("account")
	var input accountInput
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 120 {
		problem(w, issue(400, "invalid_name", "请输入账号名称"))
		return
	}
	var v Account
	var challengeID string
	err := s.store.WithLock(ctx, "account.sync:"+id, func() error {
		rec, err := s.requestAccountRecord(ctx, id)
		if err != nil {
			return err
		}
		v, err = accountDTO(rec)
		if err != nil {
			return err
		}
		v.Name = input.Name
		rec.Secret = nil
		// An expired Sub2API session can be reauthorized in place without losing its key and binding records.
		if input.Token != "" || input.Password != "" {
			site, client, err := s.loadSiteForRole(ctx, v.SiteID, requestSiteRole(ctx))
			if err != nil {
				return err
			}
			sec := accountSecret{Access: strings.TrimSpace(input.Token), UserID: input.UserID}
			if site.Kind == remote.KindSub2API {
				session, err := client.Login(ctx, strings.TrimSpace(input.Email), input.Password, input.TurnstileToken)
				if err != nil {
					return err
				}
				if session.Requires2FA {
					challengeID, err = s.startTOTP(ctx, site.ID, v.ID, input.Name, session.TempToken)
					return err
				}
				sec = accountSecret{Access: session.AccessToken, Refresh: session.RefreshToken}
			}
			return s.replaceSession(ctx, rec, &v, client, sec)
		}
		rec.Data = jsonData(v)
		_, err = s.store.Update(ctx, rec)
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	if challengeID != "" {
		reply(w, 202, map[string]any{"requires_2fa": true, "challenge_id": challengeID})
		return
	}
	s.audit(ctx, "account.update", v.SiteID, v.ID, "ok")
	reply(w, 200, v)
}

func (s *Server) replaceSession(ctx context.Context, rec Record, v *Account, client *remote.Client, sec accountSecret) error {
	if !credentialValid(sec.Access) {
		return issue(400, "invalid_credential", "无效的访问令牌")
	}
	remoteID, profile, err := readProfile(ctx, client, sec.auth())
	if err != nil {
		return err
	}
	if remoteID != v.RemoteID {
		return issue(409, "identity_mismatch", "请使用此记录原有的远端账号")
	}
	v.Profile, v.CheckStatus, v.CheckError = profile, "unchecked", ""
	rec.Secret, rec.Data = jsonData(sec), jsonData(v)
	_, err = s.store.Update(ctx, rec)
	return err
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("account")
	var sid string
	err := s.store.withLocks(ctx, []string{"remote-bindings", "account.sync:" + id}, func() error {
		if requestSiteRole(ctx) != anySite {
			if _, err := s.requestAccountRecord(ctx, id); err != nil {
				return err
			}
		}
		var err error
		sid, err = s.detachAccount(ctx, id)
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "account.delete", sid, id, "ok")
	reply(w, 204, nil)
}

// detachAccount removes only local state. Locking of remote writes and
// bindings is done by the caller before opening this transaction.
func (s *Server) detachAccount(ctx context.Context, id string) (string, error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var sid string
	err = tx.QueryRowContext(ctx, `SELECT scope FROM manager_records WHERE kind='account' AND id=$1 FOR UPDATE`, id).Scan(&sid)
	if err != nil {
		return "", classifyStoreError(err)
	}
	var bound bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM manager_records b WHERE b.kind='binding'
			AND (b.data->>'source_account_id'=$1 OR b.data->>'key_id' IN
				(SELECT k.id FROM manager_records k WHERE k.kind='gateway_key' AND k.scope=$1)))`, id).Scan(&bound); err != nil {
		return "", err
	}
	if bound {
		return "", issue(409, "account_in_use", "请先解除该账号的自有站上游关联")
	}
	var pending bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM manager_records WHERE kind='key_operation' AND scope=$1
			AND data->>'state' IN ('pending','needs_reconciliation'))`, id).Scan(&pending); err != nil {
		return "", err
	}
	if pending {
		return "", issue(409, "pending_operations", "请先核对仍未完成的密钥创建操作")
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM manager_records WHERE
			(kind='account' AND id=$1) OR
			(kind='gateway_key' AND scope=$1) OR
			(kind='price_snapshot' AND scope=$2 AND external_key=$1) OR
			(kind='manual_price' AND scope=$2 AND data->>'account_id'=$1)`, id, sid); err != nil {
		return "", err
	}
	return sid, tx.Commit()
}

func (s *Server) listAccountGroups(w http.ResponseWriter, r *http.Request) {
	rec, err := s.store.Get(r.Context(), "account", r.PathValue("account"))
	if err != nil {
		problem(w, err)
		return
	}
	v, err := accountDTO(rec)
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, v.Groups)
}

func (s *Server) listGroups(w http.ResponseWriter, r *http.Request) {
	recs, err := s.store.List(r.Context(), "account", r.URL.Query().Get("site_id"))
	if err != nil {
		problem(w, err)
		return
	}
	out := make([]Group, 0)
	for _, rec := range recs {
		v, err := accountDTO(rec)
		if err != nil {
			problem(w, err)
			return
		}
		for _, group := range v.Groups {
			group.SiteID, group.AccountID = v.SiteID, v.ID
			out = append(out, group)
		}
	}
	reply(w, 200, out)
}

func normalizeGroups(kind string, raw json.RawMessage) ([]Group, error) {
	out := make([]Group, 0)
	if kind == remote.KindSub2API {
		var groups []struct {
			ID         int64    `json:"id"`
			Name       string   `json:"name"`
			Platform   string   `json:"platform"`
			Status     string   `json:"status"`
			Multiplier *float64 `json:"rate_multiplier"`
		}
		if err := json.Unmarshal(raw, &groups); err != nil {
			return nil, err
		}
		for _, v := range groups {
			if v.ID <= 0 {
				continue
			}
			out = append(out, Group{ID: strconv.FormatInt(v.ID, 10), Name: v.Name, Platform: v.Platform,
				Status: v.Status, Ratio: v.Multiplier, Models: []string{}, ModelStatus: "unchecked"})
		}
	} else {
		var groups map[string]struct {
			Description string          `json:"desc"`
			Ratio       json.RawMessage `json:"ratio"`
		}
		if err := json.Unmarshal(raw, &groups); err != nil {
			return nil, err
		}
		for id, v := range groups {
			if id == "" {
				continue
			}
			var ratio *float64
			_ = json.Unmarshal(v.Ratio, &ratio)
			var name = id
			if v.Description != "" && v.Description != id {
				name += " · " + v.Description
			}
			out = append(out, Group{ID: id, Name: name, Ratio: ratio, Status: "available", Models: []string{}, ModelStatus: "unchecked"})
		}
		slices.SortFunc(out, func(a, b Group) int { return strings.Compare(a.ID, b.ID) })
	}
	return out, nil
}

func applyGroupRates(groups []Group, raw json.RawMessage) {
	var rates map[string]float64
	if json.Unmarshal(raw, &rates) != nil {
		return
	}
	for i := range groups {
		if ratio, ok := rates[groups[i].ID]; ok {
			groups[i].Ratio = &ratio
		}
	}
}
