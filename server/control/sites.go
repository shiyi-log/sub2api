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
	rec, err := s.store.Get(ctx, "site", id)
	if err != nil {
		return Site{}, nil, err
	}
	v, err := siteDTO(rec)
	if err != nil {
		return Site{}, nil, err
	}
	client, err := s.makeClient(v)
	return v, client, err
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
}

func (s *Server) listSites(w http.ResponseWriter, r *http.Request) {
	recs, err := s.store.List(r.Context(), "site", "")
	if err != nil {
		problem(w, err)
		return
	}
	out := make([]Site, 0, len(recs))
	for _, rec := range recs {
		v, err := siteDTO(rec)
		if err != nil {
			problem(w, err)
			return
		}
		out = append(out, v)
	}
	reply(w, 200, out)
}

func (s *Server) getSite(w http.ResponseWriter, r *http.Request) {
	v, _, err := s.loadSite(r.Context(), r.PathValue("site"))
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
	rec, err := s.store.Insert(r.Context(), Record{Kind: "site", Key: input.Kind + ":" + input.BaseURL, Data: jsonData(input)})
	if err != nil {
		problem(w, err)
		return
	}
	input.ID = rec.ID
	s.audit(r.Context(), "site.create", input.ID, input.ID, "ok")
	reply(w, 201, input)
}

func (s *Server) updateSite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rec, err := s.store.Get(ctx, "site", r.PathValue("site"))
	if err != nil {
		problem(w, err)
		return
	}
	v, err := siteDTO(rec)
	if err == nil {
		var input Site
		err = decode(r, &input)
		if err == nil {
			err = validateSite(&input)
		}
		if err == nil {
			var client *remote.Client
			client, err = s.makeClient(input)
			if err == nil {
				input.BaseURL = client.BaseURL()
				if input.GatewayURL != "" {
					input.GatewayURL = client.GatewayURL()
				}
			}
		}
		if err == nil {
			if input.Kind != v.Kind || input.BaseURL != v.BaseURL ||
				input.GatewayURL != v.GatewayURL || input.Legacy != v.Legacy {
				err = issue(409, "site_origin_fixed", "请为新地址建立独立站点，避免把原有密钥发送到其他站点")
			} else {
				v.Name, v.Owned, v.Poll = input.Name, input.Owned, input.Poll
			}
		}
	}
	if err != nil {
		problem(w, err)
		return
	}
	rec.Data = jsonData(v)
	rec.Secret = nil
	if _, err := s.store.Update(ctx, rec); err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "site.update", v.ID, v.ID, "ok")
	reply(w, 200, v)
}

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("site")
	err := s.store.withLocks(ctx, []string{"remote-bindings", "site:" + id}, func() error {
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
	v, client, err := s.loadSite(ctx, id)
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
	rec, err := s.store.Get(ctx, "site", id)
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
	rec, err := s.store.Get(ctx, "site", id)
	if err == nil {
		rec.Secret = []byte{}
		_, err = s.store.Update(ctx, rec)
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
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
