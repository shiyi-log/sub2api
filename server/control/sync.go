package control

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"sub2api-manager/server/remote"
)

func (s *Server) RunWorker(ctx context.Context) {
	// 首次测速前先同步远端的密钥状态。此后两个周期独立运行，慢目录不会推迟整轮测速。
	var workers sync.WaitGroup
	workers.Go(func() { s.runScoreWorker(ctx) })
	workers.Go(func() { s.runBillingWorker(ctx) })
	s.runPoll(ctx)
	workers.Go(func() { runPeriodic(ctx, credentialCheckInterval, s.runPoll) })
	s.runScheduledProbes(ctx)
	runPeriodic(ctx, time.Minute, s.runScheduledProbes)
	workers.Wait()
}

func runPeriodic(ctx context.Context, interval time.Duration, run func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run(ctx)
		}
	}
}

func (s *Server) runPoll(ctx context.Context) {
	accounts, err := s.store.List(ctx, "account", "")
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("could not list accounts for scheduled checks")
		}
		return
	}
	bySite := make(map[string][]string)
	for _, account := range accounts {
		bySite[account.Scope] = append(bySite[account.Scope], account.ID)
	}
	// Limit total work while preserving sequential requests against each
	// upstream hostname during account polling.
	work := make(chan []string)
	var workers sync.WaitGroup
	for range min(4, len(bySite)) {
		workers.Go(func() {
			for ids := range work {
				for _, id := range ids {
					if ctx.Err() != nil {
						return
					}
					checkCtx, cancel := context.WithTimeout(ctx, time.Minute)
					_, err := s.syncAccount(checkCtx, id)
					cancel()
					if err != nil && ctx.Err() == nil {
						slog.Warn("scheduled account check failed", "account_id", id, "code", asIssue(err).Code)
					}
				}
			}
		})
	}
	for sid, ids := range bySite {
		if ctx.Err() != nil {
			break
		}
		siteRec, err := s.store.Get(ctx, "site", sid)
		if err != nil {
			continue
		}
		site, err := siteDTO(siteRec)
		if err != nil || !site.Poll {
			continue
		}
		select {
		case work <- ids:
		case <-ctx.Done():
		}
	}
	close(work)
	workers.Wait()
	s.syncGatewayDirectory(ctx)
	s.clearExpiredChallenges(ctx)
}

func (s *Server) clearExpiredChallenges(ctx context.Context) {
	challenges, err := s.store.List(ctx, "totp", "")
	if err != nil {
		return
	}
	for _, record := range challenges {
		if time.Since(record.CreatedAt) > 10*time.Minute {
			_ = s.store.Delete(ctx, "totp", record.ID, record.Version)
		}
	}
}

func (s *Server) syncAccountRequest(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()
	v, err := s.syncAccount(ctx, r.PathValue("account"))
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "account.sync", v.SiteID, v.ID, v.CheckStatus)
	reply(w, 200, v)
}

func (s *Server) syncAccount(ctx context.Context, id string) (Account, error) {
	var result Account
	err := s.store.WithLock(ctx, "account.sync:"+id, func() error {
		if requestSiteRole(ctx) != anySite {
			if _, err := s.requestAccountRecord(ctx, id); err != nil {
				return err
			}
		}
		checkCtx, stopCheck := context.WithTimeout(ctx, 42*time.Second)
		defer stopCheck()
		base, client, auth, connectionErr := s.loadAccountLocked(checkCtx, id)
		if base.ID == "" {
			return connectionErr
		}
		current, err := s.store.Get(ctx, "account", id)
		if err != nil {
			return err
		}
		last, err := accountDTO(current)
		if err != nil {
			return err
		}
		priceStatus, keyStatus := last.PriceStatus, last.KeysStatus
		priceCheckedAt := last.PriceCheckedAt
		var profile AccountProfile
		var groups []Group
		now := time.Now().UTC()
		checkStatus, checkError := "ok", ""
		if connectionErr == nil {
			site, _, siteErr := s.loadSite(ctx, base.SiteID)
			if siteErr != nil {
				return siteErr
			}
			profile, groups, connectionErr = readAccountCatalog(checkCtx, client, auth, site.Kind, base.RemoteID)
			if connectionErr == nil {
				// Fetch one pricing catalog per account. Its S2 and legacy New
				// API rows also provide the advertised per-group model list.
				keyCtx, stopKeys := context.WithTimeout(checkCtx, 12*time.Second)
				base.Groups = groups
				keyStatus = syncStatus(s.syncAccountKeys(keyCtx, base, client, auth))
				stopKeys()
				pricing, status, priceErr := s.collectPrices(checkCtx, client, auth, base, site.Kind)
				priceStatus, priceCheckedAt = status, &now
				if priceErr != nil {
					priceStatus = syncStatus(priceErr)
				}
				attachCatalogModels(checkCtx, client, auth, site, groups, last.Groups, pricing)
			}
			if connectionErr == nil && (keyStatus != "ok" || !completeCatalog(groups)) {
				checkStatus = "partial"
			}
		}
		if connectionErr != nil {
			status := asIssue(connectionErr)
			checkStatus, checkError = status.Code, status.Message
		}
		// Store the last successful payload apart from its check status. If an
		// operator renames the account during a check, retain the new name.
		for attempt := 0; attempt < 3; attempt++ {
			result, err = accountDTO(current)
			if err != nil {
				return err
			}
			result.CheckedAt, result.CheckStatus, result.CheckError = &now, checkStatus, checkError
			result.KeysStatus, result.PriceStatus = keyStatus, priceStatus
			result.PriceCheckedAt = priceCheckedAt
			if connectionErr == nil {
				result.Profile, result.Groups = profile, groups
			}
			current.Data, current.Secret = jsonData(result), nil
			if _, err = s.store.Update(ctx, current); !errors.Is(err, ErrConflict) {
				return err
			}
			current, err = s.store.Get(ctx, "account", id)
			if err != nil {
				return err
			}
		}
		return ErrConflict
	})
	return result, err
}

func readAccountCatalog(ctx context.Context, client *remote.Client, auth remote.Auth, kind, expectedID string) (AccountProfile, []Group, error) {
	id, profile, err := readProfile(ctx, client, auth)
	if err != nil {
		return profile, nil, err
	}
	if id != expectedID {
		return profile, nil, issue(409, "identity_mismatch", "站点令牌对应的账号已变化")
	}
	raw, err := client.Groups(ctx, auth)
	if err != nil {
		return profile, nil, err
	}
	groups, err := normalizeGroups(kind, raw)
	if err != nil {
		return profile, nil, issue(502, "malformed", "站点返回的分组列表有误")
	}
	return profile, groups, nil
}

func attachCatalogModels(ctx context.Context, client *remote.Client, auth remote.Auth, site Site, groups, previous []Group, prices remote.PricingData) {
	previousModels := make(map[string][]string, len(previous))
	for _, group := range previous {
		previousModels[group.ID] = group.Models
	}
	if site.Kind == remote.KindSub2API {
		applyGroupRates(groups, prices.Groups)
	}
	catalogCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	modelsByGroup := advertisedModels(site, groups, prices.Raw)
	if site.Kind == remote.KindSub2API {
		for id, models := range availableChannelModels(prices.Channels) {
			modelsByGroup[id] = models
		}
	}
	for i := range groups {
		group := &groups[i]
		var models []string
		var err error
		switch {
		case site.Kind == remote.KindNewAPI && !site.Legacy:
			models, err = client.GroupModels(catalogCtx, auth, group.ID)
		default:
			var found bool
			models, found = modelsByGroup[group.ID]
			if !found {
				err = &remote.Error{Kind: "unsupported"}
			}
		}
		group.ModelStatus = syncStatus(err)
		if err == nil {
			group.Models = models
		} else if prior, ok := previousModels[group.ID]; ok {
			group.Models = prior
		}
		if group.Models == nil {
			group.Models = []string{}
		}
	}
}

func availableChannelModels(raw json.RawMessage) map[string][]string {
	result := make(map[string][]string)
	var channels []struct {
		Platforms []struct {
			Groups []struct {
				ID int64 `json:"id"`
			} `json:"groups"`
			Models []struct {
				Name string `json:"name"`
			} `json:"supported_models"`
		} `json:"platforms"`
	}
	if json.Unmarshal(raw, &channels) != nil {
		return result
	}
	for _, channel := range channels {
		for _, platform := range channel.Platforms {
			for _, group := range platform.Groups {
				id := strconv.FormatInt(group.ID, 10)
				for _, model := range platform.Models {
					result[id] = append(result[id], model.Name)
				}
			}
		}
	}
	for id, models := range result {
		slices.Sort(models)
		result[id] = slices.Compact(models)
	}
	return result
}

func advertisedModels(site Site, groups []Group, raw json.RawMessage) map[string][]string {
	result := make(map[string][]string)
	if site.Kind == remote.KindSub2API {
		var catalog struct {
			Groups []struct {
				ID     int64 `json:"id"`
				Models []struct {
					Name string `json:"name"`
				} `json:"models"`
			} `json:"groups"`
		}
		if json.Unmarshal(raw, &catalog) == nil {
			for _, group := range catalog.Groups {
				models := make([]string, 0, len(group.Models))
				for _, model := range group.Models {
					models = append(models, model.Name)
				}
				result[strconv.FormatInt(group.ID, 10)] = models
			}
		}
	} else if site.Legacy {
		var catalog struct {
			Data []struct {
				Model   string   `json:"model_name"`
				Enabled []string `json:"enable_groups"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &catalog) == nil {
			for _, row := range catalog.Data {
				for _, group := range groups {
					if group.ID != "auto" && (slices.Contains(row.Enabled, group.ID) || slices.Contains(row.Enabled, "all")) {
						result[group.ID] = append(result[group.ID], row.Model)
					}
				}
			}
		}
	}
	for id, models := range result {
		slices.Sort(models)
		result[id] = slices.Compact(models)
	}
	return result
}

func completeCatalog(groups []Group) bool {
	for _, v := range groups {
		if v.ModelStatus != "ok" && v.ModelStatus != "unsupported" && v.ModelStatus != "not_found" {
			return false
		}
	}
	return true
}

func syncStatus(err error) string {
	if err == nil {
		return "ok"
	}
	return asIssue(err).Code
}
