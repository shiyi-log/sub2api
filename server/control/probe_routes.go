package control

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const probeRouteKind = "probe_route"

type probeRoute struct {
	AccountID   int64  `json:"account_id"`
	GroupID     int64  `json:"group_id"`
	APIKeyID    int64  `json:"api_key_id"`
	SourceSite  string `json:"source_site"`
	SourceGroup string `json:"source_group"`
	Endpoint    string `json:"endpoint"`
}

func routeUnavailable() error {
	return issue(409, "route_unavailable", "请为唯一绑定的本机上游配置单账号专属补测分组及限额密钥，并检查读取权限")
}

func (p probeRoute) matches(k GatewayKey) bool {
	return p.AccountID > 0 && p.GroupID > 0 && p.APIKeyID > 0 && p.SourceSite == k.SiteID && p.SourceGroup == k.GroupID && p.Endpoint == k.Endpoint
}

// 只在配置的本机站点内匹配，其他自有站点的同号账户不能参与路由。
func (s *Server) probeBinding(ctx context.Context, siteID, keyID string, accountID int64) error {
	records, err := s.store.List(ctx, bindingKind, siteID)
	if err != nil {
		return err
	}
	found := false
	for _, rec := range records {
		b, err := decodeBinding(rec)
		if err != nil {
			return err
		}
		if b.KeyID != keyID {
			continue
		}
		if found || b.Status != "bound" || b.AccountID != strconv.FormatInt(accountID, 10) {
			return routeUnavailable()
		}
		found = true
	}
	if !found {
		return routeUnavailable()
	}
	_, err = s.store.GetByKey(ctx, exclusionKind, siteID, strconv.FormatInt(accountID, 10))
	if !errors.Is(err, ErrNotFound) {
		return routeUnavailable()
	}
	return nil
}

func (s *Server) markProbeRoutes(ctx context.Context, keys []GatewayKey) error {
	if s.localBillingURL == "" {
		return nil
	}
	panel, err := s.localPanel(ctx)
	if err != nil {
		return nil
	}
	records, err := s.store.List(ctx, probeRouteKind, panel.site.ID)
	if err != nil {
		return err
	}
	configured := make(map[string]probeRoute, len(records))
	for _, record := range records {
		var route probeRoute
		if len(record.Secret) > 0 && json.Unmarshal(record.Data, &route) == nil {
			configured[record.Key] = route
		}
	}
	for i := range keys {
		route, ok := configured[keys[i].ID]
		keys[i].ProbeRouteConfigured = ok
		keys[i].ProbeRouteReady = ok && route.matches(keys[i])
	}
	return nil
}

func (s *Server) configureProbeRoute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccountID int64  `json:"account_id"`
		GroupID   int64  `json:"group_id"`
		APIKeyID  int64  `json:"api_key_id"`
		Token     string `json:"token"`
	}
	deleting := r.Method == http.MethodDelete
	if !deleting {
		if err := decode(r, &in); err != nil {
			problem(w, err)
			return
		}
		if in.AccountID <= 0 || in.GroupID <= 0 || in.APIKeyID <= 0 || in.Token == "" || len(in.Token) > 4096 || strings.ContainsAny(in.Token, " \t\r\n\x00") {
			problem(w, routeUnavailable())
			return
		}
	}
	ctx, id := r.Context(), r.PathValue("key_id")
	var k GatewayKey
	err := s.store.withLocks(ctx, []string{"probe-routes", "probe:" + id, "remote-bindings"}, func() error {
		panel, err := s.localPanel(ctx)
		if err != nil {
			return err
		}
		row, err := s.store.Get(ctx, gatewayKeyKind, id)
		if err != nil {
			return err
		}
		k, err = keyRecord(row)
		if err != nil {
			return err
		}
		if k.ProbeSchedule != nil {
			return issue(409, "probe_enabled", "请先关闭定时任务再修改补测路由")
		}
		previous, err := s.store.GetByKey(ctx, probeRouteKind, panel.site.ID, id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if deleting {
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			return s.store.Delete(ctx, previous.Kind, previous.ID, previous.Version)
		}
		route := probeRoute{AccountID: in.AccountID, GroupID: in.GroupID, APIKeyID: in.APIKeyID, SourceSite: k.SiteID, SourceGroup: k.GroupID, Endpoint: k.Endpoint}
		if err := s.probeBinding(ctx, panel.site.ID, k.ID, route.AccountID); err != nil {
			return err
		}
		existing, err := s.store.List(ctx, probeRouteKind, panel.site.ID)
		if err != nil {
			return err
		}
		for _, other := range existing {
			if other.Key == id {
				continue
			}
			var used probeRoute
			if json.Unmarshal(other.Data, &used) != nil || used.GroupID == route.GroupID || used.APIKeyID == route.APIKeyID || used.AccountID == route.AccountID {
				return issue(409, "probe_route_conflict", "该上游、分组或限额密钥已用于其他补测路由")
			}
		}
		if _, err = route.check(ctx, panel, k.Protocol, in.Token); err != nil {
			return err
		}
		if previous.ID == "" {
			_, err = s.store.Insert(ctx, Record{Kind: probeRouteKind, Scope: panel.site.ID, Key: id, Data: jsonData(route), Secret: []byte(in.Token)})
		} else {
			previous.Data, previous.Secret = jsonData(route), []byte(in.Token)
			_, err = s.store.Update(ctx, previous)
		}
		return err
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "key.probe_route", k.SiteID, id, map[bool]string{true: "removed", false: "configured"}[deleting])
	reply(w, 200, map[string]bool{"probe_route_ready": !deleting})
}

type probeAccount struct {
	ID               int64      `json:"id"`
	GroupIDs         []int64    `json:"group_ids"`
	Platform         string     `json:"platform"`
	Type             string     `json:"type"`
	Status           string     `json:"status"`
	Schedulable      bool       `json:"schedulable"`
	LastUsedAt       *time.Time `json:"last_used_at"`
	LimitedUntil     *time.Time `json:"rate_limit_reset_at"`
	OverloadUntil    *time.Time `json:"overload_until"`
	UnavailableUntil *time.Time `json:"temp_unschedulable_until"`
	Extra            struct {
		ResponsesMode string `json:"openai_responses_mode"`
	} `json:"extra"`
}

func (a probeAccount) paused(now time.Time) bool {
	if !a.Schedulable || a.Status != "active" {
		return true
	}
	for _, t := range []*time.Time{a.LimitedUntil, a.OverloadUntil, a.UnavailableUntil} {
		if t != nil && t.After(now) {
			return true
		}
	}
	return false
}

// 复核组成员、兜底和密钥归属。账号的原业务分组、优先级及调度开关始终只读。
func (p probeRoute) check(ctx context.Context, panel localPanel, protocol, token string) (probeAccount, error) {
	a, err := adminRead[probeAccount](ctx, panel.client, panel.auth, subAccountsPath+"/"+strconv.FormatInt(p.AccountID, 10))
	if err != nil {
		return a, routeUnavailable()
	}
	if a.ID != p.AccountID || a.Type != "apikey" || !bindingPlatformCompatible(a.Platform, protocol) ||
		!bindingModeCompatible(a.Platform, protocol, a.Extra.ResponsesMode) || !slices.Contains(a.GroupIDs, p.GroupID) {
		return a, routeUnavailable()
	}
	path := subGroupsPath + "/" + strconv.FormatInt(p.GroupID, 10)
	g, err := adminRead[struct {
		ID              int64   `json:"id"`
		Status          string  `json:"status"`
		Platform        string  `json:"platform"`
		Exclusive       bool    `json:"is_exclusive"`
		Count           int     `json:"account_count"`
		Rate            float64 `json:"rate_multiplier"`
		Subscription    string  `json:"subscription_type"`
		Fallback        *int64  `json:"fallback_group_id"`
		InvalidFallback *int64  `json:"fallback_group_id_on_invalid_request"`
	}](ctx, panel.client, panel.auth, path)
	if err != nil || g.ID != p.GroupID || g.Status != "active" || g.Platform != a.Platform || !g.Exclusive || g.Count != 1 || g.Rate != 1 || g.Subscription != "standard" || g.Fallback != nil || g.InvalidFallback != nil {
		return a, issue(409, "route_unavailable", "请核对本机补测专属分组的成员数量、倍率、兜底设置和分组读取权限")
	}
	keys, err := adminRead[struct {
		Total int `json:"total"`
		Items []struct {
			ID      int64      `json:"id"`
			GroupID int64      `json:"group_id"`
			Status  string     `json:"status"`
			Limit   float64    `json:"rate_limit_1d"`
			Expires *time.Time `json:"expires_at"`
			Key     string     `json:"key"`
		} `json:"items"`
	}](ctx, panel.client, panel.auth, path+"/api-keys?page=1&page_size=1")
	if err != nil || keys.Total != 1 || len(keys.Items) != 1 {
		return a, issue(409, "route_unavailable", "无法核实本机专属分组的唯一补测密钥，请检查分组密钥读取权限")
	}
	k := keys.Items[0]
	if k.ID != p.APIKeyID || k.GroupID != p.GroupID || k.Status != "active" || k.Limit <= 0 || k.Limit > 0.05 || k.Expires != nil && !k.Expires.After(time.Now()) || subtle.ConstantTimeCompare([]byte(k.Key), []byte(token)) != 1 {
		return a, issue(409, "route_unavailable", "补测密钥与分组不匹配、已失效或未设置每天不超过 $0.05 的限额")
	}
	return a, nil
}

func (s *Server) loadProbeRoute(ctx context.Context, k GatewayKey, protocol string) (localPanel, probeRoute, probeAccount, string, error) {
	var route probeRoute
	var a probeAccount
	panel, err := s.localPanel(ctx)
	if err != nil {
		return panel, route, a, "", routeUnavailable()
	}
	rec, err := s.store.GetByKey(ctx, probeRouteKind, panel.site.ID, k.ID)
	if err != nil || json.Unmarshal(rec.Data, &route) != nil || !route.matches(k) || s.probeBinding(ctx, panel.site.ID, k.ID, route.AccountID) != nil {
		return panel, route, a, "", routeUnavailable()
	}
	token, err := s.store.OpenSecret(rec)
	if err != nil || len(token) == 0 {
		return panel, route, a, "", routeUnavailable()
	}
	a, err = route.check(ctx, panel, protocol, string(token))
	return panel, route, a, string(token), err
}
