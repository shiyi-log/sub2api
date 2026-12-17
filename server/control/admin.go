package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"sub2api-manager/server/remote"
)

const (
	adminPreviewKind = "admin_preview"
	bindingKind      = "binding"
	subAccountsPath  = "/api/v1/admin/accounts"
	subGroupsPath    = "/api/v1/admin/groups"
	newChannelsPath  = "/api/channel/"
	newOptionsPath   = "/api/option/"
)

type managedAllowlist struct {
	Enabled bool     `json:"enabled"`
	Models  []string `json:"models"`
}

type managedGroup struct {
	ID        int64            `json:"id,string"`
	Name      string           `json:"name"`
	Platform  string           `json:"platform"`
	Status    string           `json:"status"`
	Allowlist managedAllowlist `json:"model_allowlist"`
}

type managedChannel struct {
	ID     int64    `json:"id,string"`
	Name   string   `json:"name"`
	Models []string `json:"models"`
	Groups []string `json:"groups"`
	Status int      `json:"status"`
}

type managedAccount struct {
	ScoreExcluded bool     `json:"score_excluded,omitempty"`
	ID            int64    `json:"id,string"`
	Name          string   `json:"name"`
	Platform      string   `json:"platform"`
	Type          string   `json:"type"`
	Status        string   `json:"status"`
	GroupIDs      []string `json:"group_ids"`
	Priority      int      `json:"priority"`
	Concurrency   *int     `json:"concurrency,omitempty"`
	LoadFactor    *int     `json:"load_factor"`
	Schedulable   bool     `json:"schedulable"`

	PriorityMissing bool   `json:"priority_unavailable,omitempty"`
	Notes           string `json:"-"`
	CanReadLoad     bool   `json:"load_factor_available"`
}

type nativeGroup struct {
	ID        int64            `json:"id"`
	Name      string           `json:"name"`
	Platform  string           `json:"platform"`
	Status    string           `json:"status"`
	Allowlist managedAllowlist `json:"model_allowlist"`
}

type nativeChannel struct {
	ID     int64  `json:"id"`
	Type   int    `json:"type"`
	Name   string `json:"name"`
	Models string `json:"models"`
	Group  string `json:"group"`
	Status int    `json:"status"`
}

type nativeAccount struct {
	ID          int64           `json:"id"`
	Name        string          `json:"name"`
	Notes       string          `json:"notes"`
	Platform    string          `json:"platform"`
	Type        string          `json:"type"`
	Status      string          `json:"status"`
	GroupIDs    []int64         `json:"group_ids"`
	Priority    *int            `json:"priority"`
	Concurrency *int            `json:"concurrency"`
	LoadFactor  json.RawMessage `json:"load_factor"`
	Schedulable bool            `json:"schedulable"`
	UpdatedAt   *time.Time      `json:"updated_at"`
	Credentials map[string]any  `json:"credentials"`
	Extra       struct {
		ResponsesMode string `json:"openai_responses_mode"`
	} `json:"extra"`
}

func (v nativeAccount) public() managedAccount {
	var priority int
	if v.Priority != nil {
		priority = *v.Priority
	}
	var loadFactor *int
	// 受限管理接口可能省略负载因子，但明确返回的并发容量可作为安全基准。
	canReadLoad := v.UpdatedAt != nil || (len(v.LoadFactor) == 0 && v.Concurrency != nil && *v.Concurrency > 0)
	if len(v.LoadFactor) > 0 {
		canReadLoad = json.Unmarshal(v.LoadFactor, &loadFactor) == nil
	}
	groupIDs := make([]string, 0, len(v.GroupIDs))
	for _, id := range v.GroupIDs {
		groupIDs = append(groupIDs, strconv.FormatInt(id, 10))
	}
	return managedAccount{ID: v.ID, Name: v.Name, Platform: v.Platform, Type: v.Type, Status: v.Status,
		GroupIDs: groupIDs, Priority: priority, PriorityMissing: v.Priority == nil, Concurrency: v.Concurrency, LoadFactor: loadFactor, Schedulable: v.Schedulable,
		Notes: v.Notes, CanReadLoad: canReadLoad}
}

func (v nativeChannel) public() managedChannel {
	return managedChannel{ID: v.ID, Name: v.Name, Models: splitCSV(v.Models), Groups: splitCSV(v.Group), Status: v.Status}
}

func splitCSV(s string) []string {
	out := []string{}
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func adminRead[T any](ctx context.Context, c *remote.Client, auth remote.Auth, path string) (T, error) {
	var result T
	raw, err := c.Call(ctx, auth, http.MethodGet, path, nil)
	if err != nil {
		return result, err
	}
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &result) != nil {
		return result, issue(502, "invalid_remote_response", "远端返回了无法识别的管理数据")
	}
	return result, nil
}

func adminPage[T any](ctx context.Context, c *remote.Client, auth remote.Auth, path string, query url.Values, numberField string) ([]T, error) {
	out := []T{}
	if query == nil {
		query = make(url.Values)
	}
	for page := 1; page <= 50; page++ {
		query.Set(numberField, strconv.Itoa(page))
		query.Set("page_size", "100")
		result, err := adminRead[struct {
			Items []T `json:"items"`
			Total int `json:"total"`
		}](ctx, c, auth, path+"?"+query.Encode())
		if err != nil {
			return nil, err
		}
		if result.Items == nil && result.Total > 0 {
			return nil, issue(502, "invalid_remote_page", "远端返回了无法识别的分页数据")
		}
		out = append(out, result.Items...)
		if len(result.Items) == 0 || len(out) >= result.Total {
			return out, nil
		}
	}
	return nil, issue(502, "remote_page_limit", "远端记录超过管理台单次读取上限")
}

func groupRatios(ctx context.Context, c *remote.Client, auth remote.Auth) (map[string]float64, error) {
	options, err := adminRead[[]struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}](ctx, c, auth, newOptionsPath)
	if err != nil {
		return nil, err
	}
	for _, row := range options {
		if row.Key != "GroupRatio" {
			continue
		}
		var ratios map[string]float64
		if json.Unmarshal([]byte(row.Value), &ratios) != nil || ratios == nil {
			break
		}
		for name, value := range ratios {
			if strings.TrimSpace(name) == "" || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
				return nil, issue(502, "invalid_group_ratio", "远端分组倍率格式无效")
			}
		}
		return ratios, nil
	}
	return nil, issue(502, "missing_group_ratio", "远端没有返回有效的全站分组倍率")
}

func (s *Server) registerAdmin(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/sites/{site}/admin/{resource}", s.adminList)
	mux.HandleFunc("POST /api/v1/owned-sites/{site}/accounts/{account}/score-exclusion", s.setScoreExclusion)
	mux.HandleFunc("POST /api/v1/sites/{site}/admin/preview", s.adminPreview)
	mux.HandleFunc("POST /api/v1/sites/{site}/admin/apply", s.adminApply)
	mux.HandleFunc("GET /api/v1/bindings", s.listBindings)
	mux.HandleFunc("DELETE /api/v1/bindings/{id}", s.detachBinding)
	mux.HandleFunc("POST /api/v1/bindings/preview", s.bindingPreview)
	mux.HandleFunc("POST /api/v1/bindings/apply", s.bindingApply)
}

func (s *Server) adminList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("site")
	site, client, err := s.loadSite(ctx, id)
	if err != nil {
		problem(w, err)
		return
	}
	auth, err := s.adminAuth(ctx, id)
	if err != nil {
		problem(w, err)
		return
	}
	var result any
	switch r.PathValue("resource") {
	case "groups":
		if site.Kind != "sub2api" {
			err = invalidAdminTarget()
			break
		}
		var rows []nativeGroup
		rows, err = adminRead[[]nativeGroup](ctx, client, auth, subGroupsPath+"/all")
		if err == nil {
			groups := make([]managedGroup, 0, len(rows))
			for _, row := range rows {
				groups = append(groups, managedGroup(row))
			}
			result = groups
		}
	case "channels":
		if site.Kind != "newapi" {
			err = invalidAdminTarget()
			break
		}
		var rows []nativeChannel
		rows, err = adminPage[nativeChannel](ctx, client, auth, newChannelsPath, nil, "p")
		if err == nil {
			channels := make([]managedChannel, 0, len(rows))
			for _, row := range rows {
				channels = append(channels, row.public())
			}
			result = channels
		}
	case "ratios":
		if site.Kind != "newapi" {
			err = invalidAdminTarget()
			break
		}
		var ratios map[string]float64
		ratios, err = groupRatios(ctx, client, auth)
		if err == nil {
			type item struct {
				ID    string  `json:"id"`
				Name  string  `json:"name"`
				Ratio float64 `json:"ratio"`
			}
			items := make([]item, 0, len(ratios))
			for name, ratio := range ratios {
				items = append(items, item{name, name, ratio})
			}
			slices.SortFunc(items, func(a, b item) int { return strings.Compare(a.ID, b.ID) })
			result = items
		}
	case "accounts":
		if site.Kind != "sub2api" || !site.Owned {
			err = invalidAdminTarget()
			break
		}
		var rows []nativeAccount
		rows, err = adminPage[nativeAccount](ctx, client, auth, subAccountsPath, nil, "page")
		if err == nil {
			excluded, loadErr := s.scoreExclusions(ctx, site.ID)
			if loadErr != nil {
				problem(w, loadErr)
				return
			}
			accounts := make([]managedAccount, 0, len(rows))
			for _, row := range rows {
				item := row.public()
				item.ScoreExcluded = excluded[strconv.FormatInt(row.ID, 10)]
				accounts = append(accounts, item)
			}
			result = accounts
		}
	default:
		err = ErrNotFound
	}
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, result)
}

func invalidAdminTarget() error {
	return issue(400, "invalid_admin_target", "该站点不支持此管理操作")
}

type adminInput struct {
	Kind        string   `json:"kind"`
	ResourceID  string   `json:"resource_id"`
	Enabled     *bool    `json:"enabled,omitempty"`
	Models      []string `json:"models,omitempty"`
	Groups      []string `json:"groups,omitempty"`
	Ratio       *float64 `json:"ratio,omitempty"`
	Priority    *int     `json:"priority,omitempty"`
	LoadFactor  *int     `json:"load_factor,omitempty"`
	Schedulable *bool    `json:"schedulable,omitempty"`
}

type adminPreviewData struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Before    json.RawMessage `json:"before"`
	After     json.RawMessage `json:"after"`
	ExpiresAt time.Time       `json:"expires_at"`
}

type adminPreviewRecord struct {
	adminPreviewData
	Status    string        `json:"status"`
	SiteStamp string        `json:"site_stamp"`
	Stamp     string        `json:"stamp"`
	Admin     *adminInput   `json:"admin,omitempty"`
	Binding   *bindingInput `json:"binding,omitempty"`
}

func numericID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, issue(400, "invalid_resource_id", "远端资源 ID 无效")
	}
	return id, nil
}

func normalizeNames(names []string, min, max int, allowComma bool) ([]string, error) {
	out := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	if len(names) < min || len(names) > max {
		return nil, issue(400, "invalid_items", "所选项目数量无效")
	}
	for _, item := range names {
		item = strings.TrimSpace(item)
		if item == "" || len(item) > 256 || strings.ContainsAny(item, "\r\n\x00") ||
			!allowComma && strings.Contains(item, ",") || seen[item] {
			return nil, issue(400, "invalid_items", "所选项目含有空值、重复值或不支持的字符")
		}
		seen[item] = true
		out = append(out, item)
	}
	return out, nil
}

func validWeight(priority, load *int) error {
	if priority != nil && (*priority < 0 || *priority > 1000000) ||
		load != nil && (*load < 0 || *load > 10000) {
		return issue(400, "invalid_weight", "优先级或负载因子超出范围")
	}
	return nil
}

type adminStage struct {
	before json.RawMessage
	after  json.RawMessage
	stamp  string
	apply  func() error
	check  func() (json.RawMessage, error)
}

func adminSignature(v any) string {
	sum := sha256.Sum256(jsonData(v))
	return hex.EncodeToString(sum[:])
}

func siteSignature(site Site) string {
	return adminSignature([]any{site.ID, site.Kind, site.BaseURL, site.GatewayURL, site.Owned, site.Legacy})
}

func invalidAdminInput() error {
	return issue(400, "invalid_admin_input", "管理操作参数不完整或无效")
}

func stageAdmin(ctx context.Context, site Site, c *remote.Client, auth remote.Auth, input adminInput) (adminStage, error) {
	var stage adminStage
	if input.Kind != "group_ratio" {
		if _, err := numericID(input.ResourceID); err != nil {
			return stage, err
		}
	}
	var err error
	switch input.Kind {
	case "group_allowlist":
		if site.Kind != "sub2api" {
			return stage, invalidAdminTarget()
		}
		if input.Enabled == nil {
			return stage, invalidAdminInput()
		}
		minimum := 0
		if *input.Enabled {
			minimum = 1
		}
		models, err := normalizeNames(input.Models, minimum, 500, true)
		if err != nil {
			return stage, err
		}
		path := subGroupsPath + "/" + input.ResourceID
		before, err := adminRead[nativeGroup](ctx, c, auth, path)
		if err != nil {
			return stage, err
		}
		next := before
		next.Allowlist = managedAllowlist{Enabled: *input.Enabled, Models: models}
		stage.before, stage.after = jsonData(managedGroup(before)), jsonData(managedGroup(next))
		stage.stamp = adminSignature(before)
		stage.apply = func() error {
			_, err := c.Call(ctx, auth, http.MethodPut, path, map[string]any{"model_allowlist": next.Allowlist})
			return err
		}
		stage.check = func() (json.RawMessage, error) {
			actual, err := adminRead[nativeGroup](ctx, c, auth, path)
			if err == nil && (actual.Allowlist.Enabled != next.Allowlist.Enabled || !slices.Equal(actual.Allowlist.Models, next.Allowlist.Models)) {
				err = errAdminReadback()
			}
			return jsonData(managedGroup(actual)), err
		}
	case "channel_models":
		if site.Kind != "newapi" {
			return stage, invalidAdminTarget()
		}
		models, err := normalizeNames(input.Models, 1, 500, false)
		if err != nil {
			return stage, err
		}
		groups, err := normalizeNames(input.Groups, 1, 100, false)
		if err != nil {
			return stage, err
		}
		path := newChannelsPath + input.ResourceID
		before, err := adminRead[nativeChannel](ctx, c, auth, path)
		if err != nil {
			return stage, err
		}
		next := before
		next.Models, next.Group = strings.Join(models, ","), strings.Join(groups, ",")
		stage.before, stage.after = jsonData(before.public()), jsonData(next.public())
		stage.stamp = adminSignature(before)
		stage.apply = func() error {
			// A zero, omitted type preserves the original. Sending type
			// would needlessly activate plugin or Vertex validation and
			// require sending fields beyond the requested edit.
			_, err := c.Call(ctx, auth, http.MethodPut, newChannelsPath, map[string]any{
				"id": next.ID, "models": next.Models, "group": next.Group,
			})
			return err
		}
		stage.check = func() (json.RawMessage, error) {
			actual, err := adminRead[nativeChannel](ctx, c, auth, path)
			if err == nil && (!slices.Equal(splitCSV(actual.Models), models) || !slices.Equal(splitCSV(actual.Group), groups)) {
				err = errAdminReadback()
			}
			return jsonData(actual.public()), err
		}
	case "group_ratio":
		if site.Kind != "newapi" {
			return stage, invalidAdminTarget()
		}
		if input.Ratio == nil || *input.Ratio < 0 || math.IsNaN(*input.Ratio) || math.IsInf(*input.Ratio, 0) || strings.TrimSpace(input.ResourceID) == "" {
			return stage, invalidAdminInput()
		}
		all, err := groupRatios(ctx, c, auth)
		if err != nil {
			return stage, err
		}
		old, ok := all[input.ResourceID]
		if !ok {
			return stage, ErrNotFound
		}
		ratioImpact := func(value float64) json.RawMessage {
			return jsonData(map[string]any{"id": input.ResourceID, "ratio": value, "scope": "site"})
		}
		stage.before, stage.after = ratioImpact(old), ratioImpact(*input.Ratio)
		stage.stamp = adminSignature(all)
		all[input.ResourceID] = *input.Ratio
		stage.apply = func() error {
			_, err := c.Call(ctx, auth, http.MethodPut, newOptionsPath, map[string]any{
				"key": "GroupRatio", "value": string(jsonData(all)),
			})
			return err
		}
		stage.check = func() (json.RawMessage, error) {
			actual, err := groupRatios(ctx, c, auth)
			if err == nil && adminSignature(actual) != adminSignature(all) {
				err = errAdminReadback()
			}
			return ratioImpact(actual[input.ResourceID]), err
		}
	case "scheduler":
		if site.Kind != "sub2api" || !site.Owned {
			return stage, invalidAdminTarget()
		}
		if input.Priority == nil && input.LoadFactor == nil && input.Schedulable == nil {
			return stage, invalidAdminInput()
		}
		if err = validWeight(input.Priority, input.LoadFactor); err != nil {
			return stage, err
		}
		path := subAccountsPath + "/" + input.ResourceID
		native, err := adminRead[nativeAccount](ctx, c, auth, path)
		if err != nil {
			return stage, err
		}
		before := native.public()
		if input.Priority != nil && before.PriorityMissing {
			return stage, issue(412, "priority_unavailable", "该站点未返回可核对的优先级")
		}
		if input.LoadFactor != nil && !before.CanReadLoad {
			return stage, issue(412, "load_factor_unavailable", "该站点未返回可核对的负载因子，请升级自有站或检查管理凭证范围")
		}
		next := before
		patch := make(map[string]any)
		if input.Priority != nil {
			next.Priority = *input.Priority
			patch["priority"] = next.Priority
		}
		if input.LoadFactor != nil {
			next.LoadFactor = input.LoadFactor
			if *input.LoadFactor == 0 {
				next.LoadFactor = nil
			}
			patch["load_factor"] = *input.LoadFactor
		}
		if input.Schedulable != nil {
			next.Schedulable = *input.Schedulable
		}
		stage.before, stage.after = jsonData(before), jsonData(next)
		stage.stamp = adminSignature(before)
		if input.Schedulable != nil && auth.AdminKey {
			// Scoped native keys allow the schedulable field in the same
			// account PUT as priority and load factor.
			patch["schedulable"] = next.Schedulable
		}
		stage.apply = func() error {
			if len(patch) > 0 {
				if _, err := c.Call(ctx, auth, http.MethodPut, path, patch); err != nil {
					return err
				}
			}
			if input.Schedulable != nil && auth.AdminKey {
				actual, err := adminRead[nativeAccount](ctx, c, auth, path)
				if err != nil {
					return errAdminReadback()
				}
				if actual.Schedulable == next.Schedulable {
					return nil
				}
			}
			if input.Schedulable != nil {
				_, err := c.Call(ctx, auth, http.MethodPost, path+"/schedulable", map[string]bool{"schedulable": next.Schedulable})
				if err != nil && len(patch) > 0 {
					return errAdminReadback()
				}
				return err
			}
			return nil
		}
		stage.check = func() (json.RawMessage, error) {
			actualNative, err := adminRead[nativeAccount](ctx, c, auth, path)
			actual := actualNative.public()
			if err == nil && ((input.Priority != nil && (actual.PriorityMissing || actual.Priority != next.Priority)) ||
				(input.LoadFactor != nil && (!actual.CanReadLoad || loadValue(actual.LoadFactor) != loadValue(next.LoadFactor))) ||
				(input.Schedulable != nil && actual.Schedulable != next.Schedulable)) {
				err = errAdminReadback()
			}
			return jsonData(actual), err
		}
	default:
		return stage, invalidAdminInput()
	}
	return stage, err
}

func loadValue(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func errAdminReadback() error {
	return issue(409, "needs_review", "远端写入结果未能核对，请重新读取站点状态后再操作")
}

func (s *Server) storePreview(ctx context.Context, site Site, meta adminPreviewRecord) (adminPreviewData, error) {
	meta.ID = randomID(18)
	meta.ExpiresAt = time.Now().UTC().Add(10 * time.Minute)
	meta.Status, meta.SiteStamp = "pending", siteSignature(site)
	_, err := s.store.Insert(ctx, Record{ID: meta.ID, Kind: adminPreviewKind, Scope: site.ID, Data: jsonData(meta)})
	return meta.adminPreviewData, err
}

func (s *Server) getPreview(ctx context.Context, id string) (Record, adminPreviewRecord, error) {
	var preview adminPreviewRecord
	record, err := s.store.Get(ctx, adminPreviewKind, id)
	if err != nil {
		return record, preview, err
	}
	if json.Unmarshal(record.Data, &preview) != nil {
		return record, preview, errors.New("invalid stored preview")
	}
	if time.Now().After(preview.ExpiresAt) || preview.Status != "pending" {
		return record, preview, issue(409, "preview_inactive", "该预览已过期或使用，请重新预览")
	}
	return record, preview, nil
}

func (s *Server) markPreview(ctx context.Context, r Record, p adminPreviewRecord, status string) error {
	p.Status = status
	r.Data = jsonData(p)
	_, err := s.store.Update(ctx, r)
	return err
}

func (s *Server) adminPreview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input adminInput
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	site, client, err := s.loadSite(ctx, r.PathValue("site"))
	if err != nil {
		problem(w, err)
		return
	}
	auth, err := s.adminAuth(ctx, site.ID)
	if err != nil {
		problem(w, err)
		return
	}
	stage, err := stageAdmin(ctx, site, client, auth, input)
	if err != nil {
		problem(w, err)
		return
	}
	preview, err := s.storePreview(ctx, site, adminPreviewRecord{
		adminPreviewData: adminPreviewData{Kind: input.Kind, Before: stage.before, After: stage.after},
		Stamp:            stage.stamp, Admin: &input,
	})
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, preview)
}

type applyInput struct {
	PreviewID string `json:"preview_id"`
}

func (s *Server) adminApply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input applyInput
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	siteID := r.PathValue("site")
	var result json.RawMessage
	err := s.store.WithLock(ctx, "remote-bindings", func() error {
		record, preview, err := s.getPreview(ctx, input.PreviewID)
		if err != nil {
			return err
		}
		if record.Scope != siteID || preview.Admin == nil {
			return ErrNotFound
		}
		site, client, err := s.loadSite(ctx, siteID)
		if err != nil {
			return err
		}
		if siteSignature(site) != preview.SiteStamp {
			return stalePreview()
		}
		auth, err := s.adminAuth(ctx, site.ID)
		if err != nil {
			return err
		}
		stage, err := stageAdmin(ctx, site, client, auth, *preview.Admin)
		if err != nil {
			return err
		}
		if stage.stamp != preview.Stamp {
			return stalePreview()
		}
		if err := s.markPreview(ctx, record, preview, "submitted"); err != nil {
			return err
		}
		var status = "failed"
		defer func() { s.audit(ctx, preview.Kind, site.ID, preview.Admin.ResourceID, status) }()
		if err := stage.apply(); err != nil {
			if remoteWriteIsUncertain(err) {
				status = "needs_review"
				return errAdminReadback()
			}
			return err
		}
		result, err = stage.check()
		if err != nil {
			status = "needs_review"
			return errAdminReadback()
		}
		status = "succeeded"
		return nil
	})
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, result)
}

func stalePreview() error {
	return issue(409, "stale_preview", "远端或本地配置已变化，请重新预览")
}

func remoteWriteIsUncertain(err error) bool {
	var failure *remote.Error
	if errors.As(err, &failure) {
		switch failure.Kind {
		case "authorization", "permission", "invalid_address", "blocked_address", "invalid_input", "rate_limited", "missing_user_id":
			return false
		case "network", "uncertain", "malformed":
			return true
		}
		return failure.Status >= 500 || failure.Status == http.StatusRequestTimeout
	}
	return true
}
