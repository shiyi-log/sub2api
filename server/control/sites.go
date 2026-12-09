package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"sub2api-manager/server/remote"
)

type Site struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	BaseURL    string `json:"base_url"`
	GatewayURL string `json:"gateway_url"`
	Owned      bool   `json:"owned"`
	Poll       bool   `json:"poll"`
	Legacy     bool   `json:"legacy"`
	HasAdmin   bool   `json:"has_admin"`
}

type siteRole uint8

const (
	anySite siteRole = iota
	externalSite
	ownedSite
)

type siteRoleKey struct{}

func requestSiteRole(ctx context.Context) siteRole {
	role, _ := ctx.Value(siteRoleKey{}).(siteRole)
	return role
}

func (role siteRole) matches(site Site) bool {
	return role == anySite || site.Owned == (role == ownedSite)
}

func (role siteRole) apply(site *Site) {
	if role == anySite {
		return
	}
	site.Owned = role == ownedSite
	if site.Owned && site.Kind == "" {
		site.Kind = remote.KindSub2API
	}
}

func (role siteRole) handler(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(context.WithValue(r.Context(), siteRoleKey{}, role)))
	}
}

func siteDTO(r Record) (Site, error) {
	var v Site
	if err := json.Unmarshal(r.Data, &v); err != nil {
		return Site{}, err
	}
	v.ID = r.ID
	v.HasAdmin = len(r.Secret) != 0
	return v, nil
}

func (s *Server) makeClient(v Site) (*remote.Client, error) {
	client, err := remote.New(remote.Config{
		Kind: v.Kind, BaseURL: v.BaseURL, GatewayURL: v.GatewayURL, Legacy: v.Legacy, AllowPrivate: s.allowPrivate,
	})
	if err != nil {
		return nil, issue(http.StatusBadRequest, "invalid_site", "站点类型或网址有误")
	}
	return client, nil
}

func (s *Server) loadSite(ctx context.Context, id string) (Site, *remote.Client, error) {
	return s.loadSiteForRole(ctx, id, anySite)
}

func (s *Server) loadSiteForRole(ctx context.Context, id string, role siteRole) (Site, *remote.Client, error) {
	_, v, err := s.siteRecord(ctx, id, role)
	if err != nil {
		return Site{}, nil, err
	}
	client, err := s.makeClient(v)
	return v, client, err
}

func (s *Server) siteRecord(ctx context.Context, id string, role siteRole) (Record, Site, error) {
	rec, err := s.store.Get(ctx, "site", id)
	if err != nil {
		return Record{}, Site{}, err
	}
	v, err := siteDTO(rec)
	if err == nil && !role.matches(v) {
		err = ErrNotFound
	}
	return rec, v, err
}

func (s *Server) requestSite(r *http.Request) (Site, *remote.Client, error) {
	ctx := r.Context()
	return s.loadSiteForRole(ctx, r.PathValue("site"), requestSiteRole(ctx))
}

func (s *Server) adminAuth(ctx context.Context, id string) (remote.Auth, error) {
	rec, err := s.store.Get(ctx, "site", id)
	if err != nil {
		return remote.Auth{}, err
	}
	if len(rec.Secret) == 0 {
		return remote.Auth{}, issue(403, "missing_admin", "请先绑定该站点的管理凭证")
	}
	raw, err := s.store.OpenSecret(rec)
	if err != nil {
		return remote.Auth{}, err
	}
	var auth remote.Auth
	return auth, json.Unmarshal(raw, &auth)
}

func (s *Server) registerSites(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/sites", s.listSites)
	mux.HandleFunc("POST /api/v1/sites", s.createSite)
	mux.HandleFunc("GET /api/v1/sites/{site}", s.getSite)
	mux.HandleFunc("PUT /api/v1/sites/{site}", s.updateSite)
	mux.HandleFunc("DELETE /api/v1/sites/{site}", s.deleteSite)
	mux.HandleFunc("PUT /api/v1/sites/{site}/admin-credential", s.setAdminCredential)
	mux.HandleFunc("DELETE /api/v1/sites/{site}/admin-credential", s.clearAdminCredential)
	s.registerSiteRole(mux, "/api/v1/external-sites", externalSite)
	s.registerSiteRole(mux, "/api/v1/owned-sites", ownedSite)
}

func (s *Server) registerSiteRole(mux *http.ServeMux, path string, role siteRole) {
	mux.HandleFunc("GET "+path, role.handler(s.listSites))
	mux.HandleFunc("POST "+path, role.handler(s.createSite))
	mux.HandleFunc("GET "+path+"/{site}", role.handler(s.getSite))
	mux.HandleFunc("PUT "+path+"/{site}", role.handler(s.updateSite))
	mux.HandleFunc("DELETE "+path+"/{site}", role.handler(s.deleteSite))
	mux.HandleFunc("PUT "+path+"/{site}/admin-credential", role.handler(s.setAdminCredential))
	mux.HandleFunc("DELETE "+path+"/{site}/admin-credential", role.handler(s.clearAdminCredential))
}

func (s *Server) sites(ctx context.Context) ([]Site, error) {
	recs, err := s.store.List(ctx, "site", "")
	if err != nil {
		return nil, err
	}
	out := make([]Site, 0, len(recs))
	for _, rec := range recs {
		v, err := siteDTO(rec)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) listSites(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sites, err := s.sites(ctx)
	if err != nil {
		problem(w, err)
		return
	}
	role := requestSiteRole(ctx)
	result := make([]Site, 0, len(sites))
	for _, site := range sites {
		if role.matches(site) {
			result = append(result, site)
		}
	}
	reply(w, 200, result)
}

func (s *Server) getSite(w http.ResponseWriter, r *http.Request) {
	v, _, err := s.requestSite(r)
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, v)
}

func validateSite(v *Site) error {
	v.Name = strings.TrimSpace(v.Name)
	v.BaseURL = strings.TrimRight(strings.TrimSpace(v.BaseURL), "/")
	v.GatewayURL = strings.TrimRight(strings.TrimSpace(v.GatewayURL), "/")
	if v.Name == "" || len(v.Name) > 120 || v.BaseURL == "" ||
		(v.Owned && v.Kind != remote.KindSub2API) ||
		(v.Legacy && v.Kind != remote.KindNewAPI) {
		return issue(400, "invalid_site", "站点名称、类型或地址有误")
	}
	return nil
}

func (s *Server) createSite(w http.ResponseWriter, r *http.Request) {
	input := Site{Poll: true}
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	ctx := r.Context()
	requestSiteRole(ctx).apply(&input)
	if err := validateSite(&input); err != nil {
		problem(w, err)
		return
	}
	client, err := s.makeClient(input)
	if err != nil {
		problem(w, err)
		return
	}
	input.BaseURL = client.BaseURL()
	if input.GatewayURL != "" {
		input.GatewayURL = client.GatewayURL()
	}
	input.ID = ""
	input.HasAdmin = false
	err = s.store.WithLock(ctx, "remote-bindings", func() error {
		rec, err := s.store.Insert(ctx, Record{Kind: "site", Key: input.Kind + ":" + input.BaseURL, Data: jsonData(input)})
		input.ID = rec.ID
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "site.create", input.ID, input.ID, "ok")
	reply(w, 201, input)
}

func (s *Server) updateSite(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("site")
	role := requestSiteRole(ctx)
	var input Site
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	role.apply(&input)
	if err := validateSite(&input); err != nil {
		problem(w, err)
		return
	}
	var v Site
	err := s.store.withLocks(ctx, []string{"remote-bindings", "site:" + id}, func() error {
		rec, current, err := s.siteRecord(ctx, id, role)
		if err != nil {
			return err
		}
		addPanel := role == externalSite && current.Kind == remote.KindGateway &&
			(input.Kind == remote.KindSub2API || input.Kind == remote.KindNewAPI)
		gatewayURL := current.GatewayURL
		if addPanel {
			// 通用网关没有登录面板，新增面板时应保留原先实际使用的调用地址。
			if gatewayURL == "" {
				gatewayURL = current.BaseURL
			}
			if input.GatewayURL == "" {
				input.GatewayURL = gatewayURL
			}
		}
		client, err := s.makeClient(input)
		if err != nil {
			return err
		}
		input.BaseURL = client.BaseURL()
		if input.GatewayURL != "" {
			input.GatewayURL = client.GatewayURL()
		}
		if input.GatewayURL != gatewayURL || (!addPanel &&
			(input.Kind != current.Kind || input.BaseURL != current.BaseURL || input.Legacy != current.Legacy)) {
			return issue(409, "site_origin_fixed", "请为新地址建立独立站点，避免把原有密钥发送到其他站点")
		}
		if addPanel {
			current.Kind, current.BaseURL, current.GatewayURL, current.Legacy = input.Kind, input.BaseURL, gatewayURL, input.Legacy
			rec.Key = current.Kind + ":" + current.BaseURL
		}
		current.Name, current.Owned, current.Poll = input.Name, input.Owned, input.Poll
		rec.Data = jsonData(current)
		rec.Secret = nil
		_, err = s.store.Update(ctx, rec)
		v = current
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "site.update", v.ID, v.ID, "ok")
	reply(w, 200, v)
}

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("site")
	err := s.store.withLocks(ctx, []string{"remote-bindings", "site:" + id}, func() error {
		if role := requestSiteRole(ctx); role != anySite {
			if _, _, err := s.siteRecord(ctx, id, role); err != nil {
				return err
			}
		}
		return s.detachSite(ctx, id)
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "site.delete", id, id, "ok")
	reply(w, 204, nil)
}

func (s *Server) detachSite(ctx context.Context, id string) error {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var siteID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM manager_records WHERE kind='site' AND id=$1 FOR UPDATE`, id).Scan(&siteID)
	if err != nil {
		return classifyStoreError(err)
	}
	var used bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM manager_records WHERE
			(kind='account' AND scope=$1) OR
			(kind='binding' AND (scope=$1 OR data->>'source_site_id'=$1)) OR
			(kind='gateway_key' AND data->>'site_id'=$1))`, id).Scan(&used); err != nil {
		return err
	}
	if used {
		return issue(409, "site_in_use", "请先在管理台移除该站点的账号、导入的密钥或关联")
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM manager_records WHERE (kind='site' AND id=$1) OR
			(scope=$1 AND kind IN ('totp','admin_preview','price_snapshot','manual_price'))`, id); err != nil {
		return err
	}
	return tx.Commit()
}

type adminCredential struct {
	Token    string `json:"token"`
	UserID   int64  `json:"user_id"`
	AdminKey *bool  `json:"admin_key"`
}

func (s *Server) setAdminCredential(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("site")
	var input adminCredential
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	input.Token = strings.TrimSpace(input.Token)
	if !credentialValid(input.Token) || input.UserID < 0 {
		problem(w, issue(400, "invalid_credential", "管理令牌或用户 ID 有误"))
		return
	}
	v, client, err := s.requestSite(r)
	if err != nil {
		problem(w, err)
		return
	}
	auth := remote.Auth{Token: input.Token, UserID: input.UserID, AdminKey: v.Kind == remote.KindSub2API}
	if input.AdminKey != nil && v.Kind == remote.KindSub2API {
		auth.AdminKey = *input.AdminKey
	}
	var path string
	switch v.Kind {
	case remote.KindSub2API:
		path = "/api/v1/admin/groups"
	case remote.KindNewAPI:
		path = "/api/group/"
	default:
		problem(w, issue(422, "unsupported", "该站点类型没有管理接口"))
		return
	}
	if _, err := client.Call(ctx, auth, http.MethodGet, path, nil); err != nil {
		s.audit(ctx, "site.admin.attach", id, id, asIssue(err).Code)
		problem(w, err)
		return
	}
	rec, _, err := s.siteRecord(ctx, id, requestSiteRole(ctx))
	if err == nil {
		rec.Secret = jsonData(auth)
		_, err = s.store.Update(ctx, rec)
	}
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "site.admin.attach", id, id, "ok")
	reply(w, 200, map[string]bool{"has_admin": true})
}

func (s *Server) clearAdminCredential(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("site")
	role := requestSiteRole(ctx)
	rec, _, err := s.siteRecord(ctx, id, role)
	if err == nil {
		rec.Secret = []byte{}
		_, err = s.store.Update(ctx, rec)
	}
	if err != nil && (role != anySite || !errors.Is(err, ErrNotFound)) {
		problem(w, err)
		return
	}
	s.audit(ctx, "site.admin.remove", id, id, "ok")
	reply(w, 204, nil)
}

func credentialValid(value string) bool {
	return len(value) > 0 && len(value) <= 8192 && !strings.ContainsAny(value, " \t\r\n\x00")
}

const credentialCheckInterval = 15 * time.Minute
