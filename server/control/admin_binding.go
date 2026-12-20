package control

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"sub2api-manager/server/remote"
)

type bindingInput struct {
	SiteID     string   `json:"site_id"`
	KeyID      string   `json:"key_id"`
	GroupIDs   []string `json:"group_ids"`
	Protocol   string   `json:"protocol"`
	AccountID  string   `json:"account_id,omitempty"`
	BindingID  string   `json:"binding_id,omitempty"`
	Name       string   `json:"name,omitempty"`
	Priority   *int     `json:"priority,omitempty"`
	LoadFactor *int     `json:"load_factor,omitempty"`
}

type bindingDTO struct {
	ID              string   `json:"id"`
	SiteID          string   `json:"site_id"`
	KeyID           string   `json:"key_id"`
	AccountID       string   `json:"account_id,omitempty"`
	GroupIDs        []string `json:"group_ids"`
	Protocol        string   `json:"protocol"`
	Name            string   `json:"name"`
	SourceSiteID    string   `json:"source_site_id,omitempty"`
	SourceAccountID string   `json:"source_account_id,omitempty"`
	SourceURL       string   `json:"source_url"`
	Status          string   `json:"status"`
	OperationID     string   `json:"operation_id,omitempty"`
}

func decodeBinding(row Record) (bindingDTO, error) {
	var result bindingDTO
	err := json.Unmarshal(row.Data, &result)
	result.ID, result.SiteID = row.ID, row.Scope
	return result, err
}

func (s *Server) listBindings(w http.ResponseWriter, r *http.Request) {
	bindings, err := s.store.List(r.Context(), bindingKind, r.URL.Query().Get("site_id"))
	if err != nil {
		problem(w, err)
		return
	}
	result := make([]bindingDTO, 0, len(bindings))
	for _, row := range bindings {
		entry, err := decodeBinding(row)
		if err != nil {
			problem(w, err)
			return
		}
		result = append(result, entry)
	}
	reply(w, 200, result)
}

func platformForBinding(protocol string) string {
	switch protocol {
	case "openai_chat", "openai_responses":
		return "openai"
	case "anthropic":
		return "anthropic"
	case "gemini_native":
		return "gemini"
	default:
		return ""
	}
}

// OpenAI 兼容协议可以承载 DeepSeek 和 Grok 原生账号。补测绑定仍要求本机分组平台与目标账号平台一致，避免把跨平台账号写入错误的分组。
func bindingPlatformCompatible(accountPlatform, protocol string) bool {
	sourcePlatform := platformForBinding(protocol)
	if sourcePlatform == "" {
		return false
	}
	if accountPlatform == sourcePlatform {
		return true
	}
	return sourcePlatform == "openai" && (accountPlatform == "deepseek" || accountPlatform == "grok")
}

// 建立绑定、写入回读和每次派发补测时使用相同的协议约束。
func bindingModeCompatible(platform, protocol, mode string) bool {
	if platform != "openai" {
		return true
	}
	switch mode {
	case "force_chat_completions":
		return protocol == "openai_chat"
	case "force_responses":
		return protocol == "openai_responses"
	default:
		return true
	}
}

func effectiveBindingAccountID(input bindingInput, prior bindingDTO) string {
	if input.AccountID != "" {
		return input.AccountID
	}
	return prior.AccountID
}

func bindingGroupCompatible(targetPlatform, protocol, groupPlatform string) bool {
	if targetPlatform == "" {
		targetPlatform = platformForBinding(protocol)
	}
	return bindingPlatformCompatible(targetPlatform, protocol) && (groupPlatform == "composite" || groupPlatform == targetPlatform)
}

func nativeBindingURL(raw, protocol string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.Opaque != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", issue(400, "invalid_source_url", "上游调用地址有误")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	switch protocol {
	case "anthropic":
		u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/messages"), "/v1")
	case "gemini_native":
		u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/v1beta"), "/v1")
	case "openai_chat", "openai_responses":
		u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/chat/completions"), "/responses")
	}
	return u.String(), nil
}

func siteOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if port := u.Port(); port != "" && !(port == "443" && u.Scheme == "https") &&
		!(port == "80" && u.Scheme == "http") {
		host += "@" + port
	}
	return host
}

func reachesOrigin(graph map[string][]string, source, target string) bool {
	if source == "" || target == "" {
		return false
	}
	stack, seen := []string{source}, map[string]bool{}
	for len(stack) != 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if node == target {
			return true
		}
		if !seen[node] {
			seen[node] = true
			stack = append(stack, graph[node]...)
		}
	}
	return false
}

func checkBindingCycle(sites []Site, target Site, next bindingDTO, existing []bindingDTO) error {
	graph := make(map[string][]string)
	origins := make(map[string][]string, len(sites))
	for _, site := range sites {
		for _, candidate := range []string{site.BaseURL, site.GatewayURL} {
			host := siteOrigin(candidate)
			if host != "" && !slices.Contains(origins[site.ID], host) {
				origins[site.ID] = append(origins[site.ID], host)
			}
		}
	}
	for _, row := range existing {
		if row.ID == next.ID || row.Status == "failed" {
			continue
		}
		destinations := append(slices.Clone(origins[row.SourceSiteID]), siteOrigin(row.SourceURL))
		for _, source := range origins[row.SiteID] {
			graph[source] = append(graph[source], destinations...)
		}
	}
	for _, destination := range origins[target.ID] {
		for _, source := range append(slices.Clone(origins[next.SourceSiteID]), siteOrigin(next.SourceURL)) {
			if reachesOrigin(graph, source, destination) {
				return issue(409, "upstream_cycle", "该调用地址会形成已知的自指或循环接入")
			}
		}
	}
	return nil
}

type bindingStage struct {
	before   json.RawMessage
	after    bindingDTO
	stamp    string
	platform string
	groupIDs []int64
	secret   string
	current  Record
	native   *nativeAccount
}

func (s *Server) stageBinding(ctx context.Context, site Site, client *remote.Client, auth remote.Auth, input bindingInput) (bindingStage, error) {
	var stage bindingStage
	if site.Kind != remote.KindSub2API || !site.Owned {
		return stage, invalidAdminTarget()
	}
	if err := validWeight(input.Priority, input.LoadFactor); err != nil {
		return stage, err
	}
	groupIDs, err := normalizeNames(input.GroupIDs, 1, 100, false)
	if err != nil {
		return stage, err
	}
	platform := platformForBinding(input.Protocol)
	if platform == "" {
		return stage, invalidAdminInput()
	}
	var prior bindingDTO
	if input.BindingID != "" {
		row, err := s.store.Get(ctx, bindingKind, input.BindingID)
		if err != nil {
			return stage, err
		}
		prior, err = decodeBinding(row)
		if err != nil {
			return stage, err
		}
		if prior.SiteID != site.ID || (input.AccountID != "" && input.AccountID != prior.AccountID) ||
			prior.AccountID == "" || prior.Status != "bound" {
			return stage, issue(409, "invalid_binding", "该绑定的目标或状态不匹配")
		}
		stage.current = row
	}
	sites, err := s.sites(ctx)
	if err != nil {
		return stage, err
	}
	sources := newExternalSources(sites)
	keepExisting := prior.ID != "" && prior.KeyID == input.KeyID
	source, key, err := s.resolveGatewayKey(ctx, input.KeyID, func(key GatewayKey) error {
		if key.SiteID == site.ID || (key.Protocol != "" && key.Protocol != input.Protocol &&
			platformForBinding(key.Protocol) != platform) {
			return issue(400, "incompatible_source", "调用 Key 与所选站点或协议不兼容")
		}
		return sources.check(key, keepExisting)
	})
	if err != nil {
		return stage, err
	}
	endpoint, err := nativeBindingURL(source.Endpoint, input.Protocol)
	if err != nil {
		return stage, err
	}
	sourceClient, err := remote.New(remote.Config{Kind: remote.KindGateway, GatewayURL: endpoint, AllowPrivate: s.allowPrivate})
	if err != nil {
		return stage, err
	}
	if err := sourceClient.ValidateGateway(ctx); err != nil {
		return stage, err
	}
	// 新建使用协议对应的平台，更新时保留现有账户的真实平台，回读统一严格核对。
	stage.platform = platform
	var beforeManaged any
	effectiveAccountID := effectiveBindingAccountID(input, prior)
	if effectiveAccountID != "" {
		if _, err := numericID(effectiveAccountID); err != nil {
			return stage, err
		}
		native, err := adminRead[nativeAccount](ctx, client, auth, subAccountsPath+"/"+effectiveAccountID)
		if err != nil {
			return stage, err
		}
		account := native.public()
		stage.native = &native
		stage.platform = account.Platform
		if account.Type != "apikey" || !bindingPlatformCompatible(account.Platform, input.Protocol) {
			return stage, issue(400, "incompatible_account", "只能绑定与协议兼容的 API Key 类型账户")
		}
		if !bindingModeCompatible(account.Platform, input.Protocol, native.Extra.ResponsesMode) {
			return stage, issue(400, "incompatible_account", "目标账户的固定上游协议与所选协议不一致")
		}
		if input.Name == "" && prior.ID == "" {
			input.Name = account.Name
		}
		if input.LoadFactor != nil && !account.CanReadLoad {
			return stage, issue(412, "load_factor_unavailable", "该站点未返回可核对的负载因子，请升级自有站或检查管理凭证范围")
		}
		beforeManaged = account
	}
	selected, err := adminRead[[]nativeGroup](ctx, client, auth, subGroupsPath+"/all")
	if err != nil {
		return stage, err
	}
	groupByID := make(map[int64]nativeGroup, len(selected))
	for _, v := range selected {
		groupByID[v.ID] = v
	}
	chosen := make([]nativeGroup, 0, len(groupIDs))
	for _, id := range groupIDs {
		v, err := numericID(id)
		if err != nil {
			return stage, err
		}
		group, ok := groupByID[v]
		compatibleGroup := bindingGroupCompatible(stage.platform, input.Protocol, group.Platform)
		if !ok || !compatibleGroup {
			return stage, issue(400, "incompatible_group", "目标分组与上游协议不兼容，或凭证无权读取该分组")
		}
		chosen = append(chosen, group)
		stage.groupIDs = append(stage.groupIDs, v)
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = "上游 · " + strings.TrimSpace(source.Name)
		if chars := []rune(name); len(chars) > 80 {
			name = string(chars[:80])
		}
	}
	if len([]rune(name)) > 100 || strings.ContainsAny(name, "\r\n\x00") {
		return stage, issue(400, "invalid_name", "目标账户名称过长或包含无效字符")
	}
	next := bindingDTO{SiteID: site.ID, KeyID: input.KeyID, GroupIDs: groupIDs, Protocol: input.Protocol,
		Name: name, SourceSiteID: source.SiteID, SourceAccountID: source.AccountID, SourceURL: endpoint,
		AccountID: input.AccountID, Status: "bound"}
	if prior.ID != "" {
		next.ID, next.AccountID = prior.ID, prior.AccountID
		if input.Name == "" {
			next.Name = prior.Name
		}
	}
	rows, err := s.store.List(ctx, bindingKind, "")
	if err != nil {
		return stage, err
	}
	bindings := make([]bindingDTO, 0, len(rows))
	for _, row := range rows {
		old, err := decodeBinding(row)
		if err != nil {
			return stage, err
		}
		if old.SiteID == site.ID && old.ID != next.ID &&
			(old.KeyID == input.KeyID || (old.AccountID != "" && old.AccountID == next.AccountID)) {
			if old.Status == "pending" {
				return stage, issue(409, "binding_needs_review", "已有接入等待核对，请使用原预览继续核对")
			}
			return stage, issue(409, "binding_exists", "目标站已存在该上游或账户的绑定，请选择已有绑定进行更新")
		}
		bindings = append(bindings, old)
	}
	if err := checkBindingCycle(sites, site, next, bindings); err != nil {
		return stage, err
	}
	stage.before = jsonData(beforeManaged)
	stage.after, stage.secret = next, key
	stampDetails := nativeStamp(stage.native)
	stage.stamp = adminSignature([]any{next, stage.before, chosen, adminSignature(key), stage.current.Version, stampDetails})
	return stage, nil
}

func (s *Server) bindingPreview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input bindingInput
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	site, client, err := s.loadSite(ctx, input.SiteID)
	if err != nil {
		problem(w, err)
		return
	}
	if site.Kind != remote.KindSub2API || !site.Owned {
		problem(w, invalidAdminTarget())
		return
	}
	auth, err := s.adminAuth(ctx, site.ID)
	if err != nil {
		problem(w, err)
		return
	}
	stage, err := s.stageBinding(ctx, site, client, auth, input)
	if err != nil {
		problem(w, err)
		return
	}
	preview, err := s.storePreview(ctx, site, adminPreviewRecord{
		adminPreviewData: adminPreviewData{Kind: "binding", Before: stage.before, After: jsonData(struct {
			bindingDTO
			Priority   *int `json:"priority,omitempty"`
			LoadFactor *int `json:"load_factor,omitempty"`
		}{stage.after, input.Priority, input.LoadFactor})},
		Stamp: stage.stamp, Binding: &input,
	})
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusOK, preview)
}

func bindingOperationRowID(operation string) string { return "upstream-" + operation }

func bindingMarker(operation string) string { return "Sub2API Manager 绑定 " + operation }

func (s *Server) writeBinding(ctx context.Context, c *remote.Client, auth remote.Auth, meta bindingInput, stage bindingStage, operation string) (string, error) {
	credentials := make(map[string]any)
	// A full Sub2API account write treats the non-secret part of credentials as
	// complete replacement. Restricted keys merge permitted fields upstream.
	if stage.native != nil && stage.native.UpdatedAt != nil {
		maps.Copy(credentials, stage.native.Credentials)
	}
	credentials["base_url"] = stage.after.SourceURL
	credentials["api_key"] = stage.secret
	payload := map[string]any{"name": stage.after.Name, "group_ids": stage.groupIDs, "credentials": credentials}
	if meta.Priority != nil {
		payload["priority"] = *meta.Priority
	}
	if meta.LoadFactor != nil {
		payload["load_factor"] = *meta.LoadFactor
	}
	if stage.after.AccountID != "" {
		_, err := c.CallWithIdempotency(ctx, auth, http.MethodPut, subAccountsPath+"/"+stage.after.AccountID, payload, operation)
		return stage.after.AccountID, err
	}
	payload["platform"], payload["type"] = stage.platform, "apikey"
	payload["notes"], payload["concurrency"] = bindingMarker(operation), 1
	if meta.Priority == nil {
		payload["priority"] = 50
	}
	raw, err := c.CallWithIdempotency(ctx, auth, http.MethodPost, subAccountsPath, payload, operation)
	if err != nil {
		return "", err
	}
	var created nativeAccount
	if json.Unmarshal(raw, &created) == nil && created.ID > 0 {
		return strconv.FormatInt(created.ID, 10), nil
	}
	return "", errAdminReadback()
}

func verifyBinding(ctx context.Context, c *remote.Client, auth remote.Auth, stage bindingStage, input bindingInput, accountID string) error {
	if _, err := numericID(accountID); err != nil {
		return errAdminReadback()
	}
	native, err := adminRead[nativeAccount](ctx, c, auth, subAccountsPath+"/"+accountID)
	if err != nil {
		return err
	}
	account := native.public()
	want := slices.Clone(stage.after.GroupIDs)
	// Restricted grants return only readable group IDs, so require all
	// selected IDs while allowing additional groups retained by the server.
	for _, group := range want {
		if !slices.Contains(account.GroupIDs, group) {
			return errAdminReadback()
		}
	}
	if strconv.FormatInt(account.ID, 10) != accountID || account.Name != stage.after.Name || stage.platform == "" || account.Platform != stage.platform ||
		!bindingModeCompatible(account.Platform, input.Protocol, native.Extra.ResponsesMode) ||
		account.Type != "apikey" || (input.Priority != nil && *input.Priority != account.Priority) ||
		(input.LoadFactor != nil && (!account.CanReadLoad || loadValue(input.LoadFactor) != loadValue(account.LoadFactor))) {
		return errAdminReadback()
	}
	return nil
}

func (s *Server) finishBinding(ctx context.Context, row Record, binding bindingDTO, accountID string) (bindingDTO, error) {
	binding.ID, binding.AccountID = row.ID, accountID
	binding.Status, binding.OperationID = "bound", ""
	row.Key, row.Data = accountID, jsonData(binding)
	_, err := s.store.Update(ctx, row)
	return binding, err
}

func (s *Server) reconcileBinding(ctx context.Context, client *remote.Client, auth remote.Auth, siteID, opID string, target bindingInput) (bindingDTO, error) {
	row, err := s.store.Get(ctx, bindingKind, bindingOperationRowID(opID))
	if err != nil {
		return bindingDTO{}, err
	}
	entry, err := decodeBinding(row)
	if err != nil {
		return bindingDTO{}, err
	}
	if entry.SiteID != siteID {
		return bindingDTO{}, ErrNotFound
	}
	if entry.Status == "bound" {
		return entry, nil
	}
	if entry.OperationID != opID || entry.AccountID != "" {
		return bindingDTO{}, errAdminReadback()
	}
	items, err := adminPage[nativeAccount](ctx, client, auth, subAccountsPath, url.Values{"search": {entry.Name}}, "page")
	if err != nil {
		return bindingDTO{}, err
	}
	var matches []nativeAccount
	for _, account := range items {
		if account.Name == entry.Name && account.Notes == bindingMarker(opID) && account.Type == "apikey" &&
			account.Platform == platformForBinding(entry.Protocol) && account.ID > 0 {
			matches = append(matches, account)
		}
	}
	if len(matches) != 1 {
		return bindingDTO{}, errAdminReadback()
	}
	accountID := strconv.FormatInt(matches[0].ID, 10)
	stage := bindingStage{after: entry, platform: matches[0].Platform}
	if err := verifyBinding(ctx, client, auth, stage, target, accountID); err != nil {
		return bindingDTO{}, errAdminReadback()
	}
	return s.finishBinding(ctx, row, entry, accountID)
}

func (s *Server) bindingApply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input applyInput
	if err := decode(r, &input); err != nil {
		problem(w, err)
		return
	}
	var result bindingDTO
	err := s.store.WithLock(ctx, "remote-bindings", func() error {
		record, err := s.store.Get(ctx, adminPreviewKind, input.PreviewID)
		if err != nil {
			return err
		}
		var preview adminPreviewRecord
		if json.Unmarshal(record.Data, &preview) != nil || preview.Binding == nil {
			return ErrNotFound
		}
		target := preview.Binding
		site, client, err := s.loadSite(ctx, record.Scope)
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
		if preview.Status == "submitted" && target.AccountID == "" && target.BindingID == "" {
			result, err = s.reconcileBinding(ctx, client, auth, site.ID, record.ID, *target)
			if err == nil {
				s.audit(ctx, "binding.reconcile", site.ID, result.AccountID, "succeeded")
			}
			return err
		}
		if time.Now().After(preview.ExpiresAt) || preview.Status != "pending" {
			return issue(409, "preview_inactive", "该预览已过期或使用，请重新预览")
		}
		stage, err := s.stageBinding(ctx, site, client, auth, *target)
		if err != nil {
			return err
		}
		if stage.stamp != preview.Stamp {
			return stalePreview()
		}
		row := stage.current
		if row.ID == "" {
			// Persist intent first. The operation marker uniquely identifies a
			// native creation when the response or local write is interrupted.
			pending := stage.after
			pending.ID, pending.Status, pending.OperationID = bindingOperationRowID(record.ID), "pending", record.ID
			row, err = s.store.Insert(ctx, Record{ID: pending.ID, Kind: bindingKind, Scope: site.ID,
				Key: pending.AccountID, Data: jsonData(pending)})
			if err != nil {
				return err
			}
		}
		if err := s.markPreview(ctx, record, preview, "submitted"); err != nil {
			if stage.current.ID == "" {
				_ = s.store.Delete(ctx, bindingKind, row.ID, row.Version)
			}
			return err
		}
		status := "failed"
		defer func() { s.audit(ctx, "binding.apply", site.ID, row.ID, status) }()
		accountID, err := s.writeBinding(ctx, client, auth, *target, stage, record.ID)
		if err != nil {
			if !remoteWriteIsUncertain(err) {
				if stage.current.ID == "" {
					_ = s.store.Delete(ctx, bindingKind, row.ID, row.Version)
				}
				return err
			}
			status = "needs_review"
			return errAdminReadback()
		}
		if err := verifyBinding(ctx, client, auth, stage, *target, accountID); err != nil {
			status = "needs_review"
			return errAdminReadback()
		}
		result, err = s.finishBinding(ctx, row, stage.after, accountID)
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

func nativeStamp(account *nativeAccount) string {
	if account == nil {
		return ""
	}
	return adminSignature([]any{account.UpdatedAt, account.Credentials, account.Extra.ResponsesMode})
}

func (s *Server) detachBinding(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	err := s.store.WithLock(ctx, "remote-bindings", func() error {
		row, err := s.store.Get(ctx, bindingKind, id)
		if err != nil {
			return err
		}
		binding, err := decodeBinding(row)
		if err != nil {
			return err
		}
		if binding.Status != "bound" {
			return issue(409, "binding_needs_review", "请先核对远端创建结果")
		}
		if _, e := s.store.GetByKey(ctx, probeRouteKind, binding.SiteID, binding.KeyID); !errors.Is(e, ErrNotFound) {
			if e != nil {
				return e
			}
			return issue(409, "probe_route_in_use", "请先关闭定时任务并移除本机补测路由")
		}
		if err := s.store.Delete(ctx, bindingKind, id, row.Version); err != nil {
			return err
		}
		s.audit(ctx, "binding.detach", binding.SiteID, id, "succeeded")
		return nil
	})
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, http.StatusNoContent, nil)
}
