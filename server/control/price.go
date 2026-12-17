package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"sub2api-manager/server/pricing"
	"sub2api-manager/server/remote"
)

const priceFreshness = 24 * time.Hour

type priceSource struct {
	SiteID         string     `json:"site_id"`
	AccountID      string     `json:"account_id"`
	Status         string     `json:"status"`
	CheckedAt      *time.Time `json:"checked_at,omitempty"`
	ObservedAt     *time.Time `json:"observed_at,omitempty"`
	QuoteCount     int        `json:"quote_count"`
	EstimableCount int        `json:"estimable_count"`
	ReferenceCount int        `json:"reference_count"`
	Stale          bool       `json:"stale"`
	Source         string     `json:"source,omitempty"`
}

func (s *Server) registerPrices(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/prices/manual", s.manualPrices)
	mux.HandleFunc("POST /api/v1/prices/manual", s.saveManualPrice)
	mux.HandleFunc("PUT /api/v1/prices/manual/{id}", s.saveManualPrice)
	mux.HandleFunc("DELETE /api/v1/prices/manual/{id}", s.deleteManualPrice)
	mux.HandleFunc("GET /api/v1/prices/models", s.priceModels)
	mux.HandleFunc("GET /api/v1/prices/sources", s.priceSources)
	mux.HandleFunc("POST /api/v1/prices/sources/{account}/refresh", s.refreshPriceSource)
	mux.HandleFunc("POST /api/v1/prices/estimate", s.estimatePrice)
}

func catalogQuotes(kind string, data remote.PricingData) ([]pricing.Quote, error) {
	switch {
	case kind == remote.KindNewAPI:
		return pricing.NewAPI(data.Raw, data.Status, data.Groups)
	case len(data.Channels) > 0:
		return pricing.Sub2APIChannels(data.Channels, data.Groups)
	case len(data.Raw) > 0:
		return pricing.Sub2API(data.Raw, data.Groups)
	default:
		return nil, errors.New("missing price catalog")
	}
}

func readPriceSnapshot(raw json.RawMessage, now time.Time) ([]pricing.Quote, error) {
	var quotes []pricing.Quote
	if err := json.Unmarshal(raw, &quotes); err != nil {
		return nil, err
	}
	// 旧快照可能混有从账单反推出的单价，升级后即使外站采集失败也不能继续使用。
	quotes = slices.DeleteFunc(quotes, func(quote pricing.Quote) bool {
		return quote.Source == "sub2api_usage"
	})
	for i := range quotes {
		if now.Sub(quotes[i].ObservedAt) > priceFreshness && quotes[i].Unavailable == "" {
			quotes[i].Unavailable = "stale_price"
		}
	}
	return quotes, nil
}

func (s *Server) collectPrices(ctx context.Context, client *remote.Client, auth remote.Auth, account Account, kind string) (remote.PricingData, string, error) {
	now := time.Now().UTC()
	catalogCtx, cancelCatalog := context.WithTimeout(ctx, 12*time.Second)
	data, catalogErr := client.Pricing(catalogCtx, auth)
	cancelCatalog()
	if catalogErr != nil {
		return data, syncStatus(catalogErr), nil
	}
	catalog, err := catalogQuotes(kind, data)
	if err != nil {
		return data, "malformed", nil
	}
	coverage := make(map[string]bool, len(account.Groups))
	for _, group := range account.Groups {
		if priceGroupAvailable(group) {
			coverage[group.ID] = false
		}
	}
	catalog = slices.DeleteFunc(catalog, func(q pricing.Quote) bool {
		_, allowed := coverage[q.GroupID]
		return !allowed
	})
	if len(catalog) == 0 {
		// 已成功读到空目录或所有分组均已撤销，旧报价不能再参与估算。
		return data, "unsupported", s.savePriceSnapshot(ctx, account.SiteID, account.ID, catalog, now)
	}
	status := "ok"
	for _, quote := range catalog {
		if quote.Basis == pricing.BasisReference || !pricing.QuoteEstimateReady(quote) {
			status = "partial"
		}
		coverage[quote.GroupID] = true
	}
	for _, covered := range coverage {
		if !covered {
			status = "partial"
			break
		}
	}
	return data, status, s.savePriceSnapshot(ctx, account.SiteID, account.ID, catalog, now)
}

func (s *Server) savePriceSnapshot(ctx context.Context, siteID, accountID string, quotes []pricing.Quote, now time.Time) error {
	for i := range quotes {
		quotes[i].SiteID = siteID
		quotes[i].AccountID = accountID
		if quotes[i].ObservedAt.IsZero() {
			quotes[i].ObservedAt = now
		}
	}
	current, err := s.store.GetByKey(ctx, "price_snapshot", siteID, accountID)
	if errors.Is(err, ErrNotFound) {
		_, err = s.store.Insert(ctx, Record{Kind: "price_snapshot", Scope: siteID, Key: accountID, Data: jsonData(quotes)})
	} else if err == nil {
		current.Data = jsonData(quotes)
		_, err = s.store.Update(ctx, current)
	}
	return err
}

func sourceSummary(account Account, quotes []pricing.Quote, now time.Time) priceSource {
	result := priceSource{
		SiteID: account.SiteID, AccountID: account.ID, Status: account.PriceStatus, CheckedAt: account.PriceCheckedAt,
	}
	if result.Status == "" {
		result.Status = "unchecked"
	}
	if result.CheckedAt == nil && result.Status != "unchecked" {
		result.CheckedAt = account.CheckedAt
	}
	for _, quote := range quotes {
		if !accountHasGroup(account, quote.GroupID) {
			continue
		}
		result.QuoteCount++
		if result.Source == "" {
			result.Source = quote.Source
		} else if result.Source != quote.Source {
			result.Source = "mixed"
		}
		if !quote.ObservedAt.IsZero() && (result.ObservedAt == nil || quote.ObservedAt.After(*result.ObservedAt)) {
			observed := quote.ObservedAt
			result.ObservedAt = &observed
		}
		if !pricing.QuoteEstimateReady(quote) {
			continue
		}
		if pricing.QuoteBasis(quote) == pricing.BasisReference {
			result.ReferenceCount++
		} else {
			result.EstimableCount++
		}
	}
	result.Stale = result.QuoteCount > 0 && (result.ObservedAt == nil || now.Sub(*result.ObservedAt) > priceFreshness)
	return result
}

func (s *Server) priceSources(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accounts, err := s.store.List(ctx, "account", "")
	if err != nil {
		problem(w, err)
		return
	}
	records, err := s.store.List(ctx, "price_snapshot", "")
	if err != nil {
		problem(w, err)
		return
	}
	snapshots := make(map[[2]string]json.RawMessage, len(records))
	for _, row := range records {
		snapshots[[2]string{row.Scope, row.Key}] = row.Data
	}
	result := make([]priceSource, 0, len(accounts))
	now := time.Now().UTC()
	for _, row := range accounts {
		account, err := accountDTO(row)
		if err != nil {
			problem(w, err)
			return
		}
		var quotes []pricing.Quote
		if raw := snapshots[[2]string{account.SiteID, account.ID}]; raw != nil {
			quotes, err = readPriceSnapshot(raw, now)
			if err != nil {
				problem(w, err)
				return
			}
		}
		result = append(result, sourceSummary(account, quotes, now))
	}
	reply(w, http.StatusOK, result)
}

func (s *Server) refreshPriceSource(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("account")
	var result priceSource
	err := s.store.WithLock(ctx, "account.sync:"+id, func() error {
		account, client, auth, connectionErr := s.loadAccountLocked(ctx, id)
		if account.ID == "" {
			return connectionErr
		}
		row, err := s.store.Get(ctx, "account", id)
		if err != nil {
			return err
		}
		checked := time.Now().UTC()
		account.PriceCheckedAt = &checked
		account.PriceStatus = syncStatus(connectionErr)
		if connectionErr == nil {
			site, _, err := s.loadSite(ctx, account.SiteID)
			if err != nil {
				return err
			}
			poll, cancel := context.WithTimeout(ctx, 28*time.Second)
			defer cancel()
			profile, groups, err := readAccountCatalog(poll, client, auth, site.Kind, account.RemoteID)
			if err != nil {
				account.PriceStatus = syncStatus(err)
			} else {
				priorGroups := account.Groups
				account.Groups = groups
				data, status, err := s.collectPrices(poll, client, auth, account, site.Kind)
				if err != nil {
					return err
				}
				account.PriceStatus = status
				account.Profile = profile
				attachCatalogModels(poll, client, auth, site, groups, priorGroups, data)
			}
		}
		row.Data, row.Secret = jsonData(account), nil
		if _, err := s.store.Update(ctx, row); err != nil {
			return err
		}
		var quotes []pricing.Quote
		now := time.Now().UTC()
		record, err := s.store.GetByKey(ctx, "price_snapshot", account.SiteID, id)
		if err == nil {
			quotes, err = readPriceSnapshot(record.Data, now)
			if err != nil {
				return err
			}
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		result = sourceSummary(account, quotes, now)
		return nil
	})
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "price.refresh", result.SiteID, id, result.Status)
	reply(w, http.StatusOK, result)
}

func (s *Server) readManual(ctx context.Context) ([]pricing.Quote, error) {
	rows, err := s.store.List(ctx, "manual_price", "")
	if err != nil {
		return nil, err
	}
	out := make([]pricing.Quote, 0, len(rows))
	for _, row := range rows {
		var q pricing.Quote
		if err := json.Unmarshal(row.Data, &q); err != nil {
			return nil, err
		}
		q.ID = row.ID
		out = append(out, q)
	}
	return out, nil
}

func (s *Server) manualPrices(w http.ResponseWriter, r *http.Request) {
	out, err := s.readManual(r.Context())
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, out)
}

func (s *Server) saveManualPrice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var q pricing.Quote
	if err := decode(r, &q); err != nil {
		problem(w, err)
		return
	}
	if err := pricing.ValidateManual(&q); err != nil {
		problem(w, issue(400, "invalid_quote", "请检查模型、分组、币种、计费方式和非负报价"))
		return
	}
	if _, err := s.store.Get(ctx, "site", q.SiteID); err != nil {
		problem(w, err)
		return
	}
	if q.AccountID != "" {
		account, err := s.store.Get(ctx, "account", q.AccountID)
		if err != nil {
			problem(w, err)
			return
		}
		if account.Scope != q.SiteID {
			problem(w, issue(400, "invalid_account", "该账号不属于选中的站点"))
			return
		}
	}
	key := strings.Join([]string{q.AccountID, q.GroupID, q.Model, q.Currency}, "\x1f")
	var row Record
	var err error
	status := http.StatusCreated
	if id := r.PathValue("id"); id != "" {
		row, err = s.store.Get(ctx, "manual_price", id)
		if err == nil {
			row.Scope, row.Key, row.Data = q.SiteID, key, jsonData(q)
			row, err = s.store.Update(ctx, row)
		}
		status = http.StatusOK
	} else {
		row, err = s.store.Insert(ctx, Record{Kind: "manual_price", Scope: q.SiteID, Key: key, Data: jsonData(q)})
	}
	if err != nil {
		problem(w, err)
		return
	}
	q.ID = row.ID
	s.audit(ctx, "price.save", q.SiteID, q.ID, "success")
	reply(w, status, q)
}

func (s *Server) deleteManualPrice(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	row, err := s.store.Get(ctx, "manual_price", r.PathValue("id"))
	if err == nil {
		err = s.store.Delete(ctx, row.Kind, row.ID, row.Version)
	}
	if err != nil {
		problem(w, err)
		return
	}
	s.audit(ctx, "price.delete", row.Scope, row.ID, "success")
	reply(w, 204, nil)
}

func (s *Server) allQuotes(ctx context.Context) ([]pricing.Quote, error) {
	manual, err := s.readManual(ctx)
	if err != nil {
		return nil, err
	}
	sites, err := s.store.List(ctx, "site", "")
	if err != nil {
		return nil, err
	}
	activeSites := make(map[string]bool, len(sites))
	for _, site := range sites {
		activeSites[site.ID] = true
	}
	accounts, err := s.store.List(ctx, "account", "")
	if err != nil {
		return nil, err
	}
	activeAccounts := make(map[string]Account, len(accounts))
	for _, row := range accounts {
		account, err := accountDTO(row)
		if err != nil {
			return nil, err
		}
		activeAccounts[account.ID] = account
	}
	rows, err := s.store.List(ctx, "price_snapshot", "")
	if err != nil {
		return nil, err
	}
	out := []pricing.Quote{}
	now := time.Now().UTC()
	for _, q := range manual {
		if activeSites[q.SiteID] && (q.AccountID == "" || activeAccounts[q.AccountID].SiteID == q.SiteID) {
			out = append(out, q)
		}
	}
	for _, row := range rows {
		if !activeSites[row.Scope] || activeAccounts[row.Key].SiteID != row.Scope {
			continue
		}
		quotes, err := readPriceSnapshot(row.Data, now)
		if err != nil {
			return nil, err
		}
		for _, quote := range quotes {
			if accountHasGroup(activeAccounts[row.Key], quote.GroupID) {
				out = append(out, quote)
			}
		}
	}
	keys, err := s.keysFor(ctx, "")
	if err != nil {
		return nil, err
	}
	return includeUnpricedModels(out, activeAccounts, keys, now), nil
}

func accountHasGroup(account Account, groupID string) bool {
	return slices.ContainsFunc(account.Groups, func(g Group) bool { return g.ID == groupID && priceGroupAvailable(g) })
}

func priceGroupAvailable(group Group) bool {
	return group.Status == "active" || group.Status == "available"
}

func priceDirectoryCurrent(account Account, key GatewayKey, now time.Time) bool {
	return account.ID != "" && account.ID == key.AccountID && account.SiteID == key.SiteID &&
		accountHasGroup(account, key.GroupID) && key.Status == "active" && freshModels(key, now)
}

func includeUnpricedModels(quotes []pricing.Quote, accounts map[string]Account, keys []GatewayKey, now time.Time) []pricing.Quote {
	existing := make(map[[4]string]bool, len(quotes))
	for _, quote := range quotes {
		existing[[4]string{quote.SiteID, quote.AccountID, quote.GroupID, quote.Model}] = true
	}
	for _, key := range keys {
		account := accounts[key.AccountID]
		if !priceDirectoryCurrent(account, key, now) {
			continue
		}
		for _, model := range key.Models {
			ref := [4]string{key.SiteID, key.AccountID, key.GroupID, model}
			if model == "" || existing[ref] || existing[[4]string{key.SiteID, "", key.GroupID, model}] {
				continue
			}
			existing[ref] = true
			quotes = append(quotes, pricing.Quote{
				SiteID: key.SiteID, AccountID: key.AccountID, GroupID: key.GroupID, Model: model,
				Currency: "USD", Source: "gateway_directory", Basis: pricing.BasisReference,
				ObservedAt: *key.DirectorySyncedAt, Unavailable: "missing_price",
			})
		}
	}
	return quotes
}

func (s *Server) priceModels(w http.ResponseWriter, r *http.Request) {
	quotes, err := s.allQuotes(r.Context())
	if err != nil {
		problem(w, err)
		return
	}
	models := map[string]bool{}
	for _, q := range quotes {
		models[q.Model] = true
		for _, alias := range q.Aliases {
			models[alias] = true
		}
	}
	out := make([]string, 0, len(models))
	for model := range models {
		out = append(out, model)
	}
	sort.Strings(out)
	reply(w, 200, out)
}

func (s *Server) estimatePrice(w http.ResponseWriter, r *http.Request) {
	var req pricing.Request
	if err := decode(r, &req); err != nil {
		problem(w, err)
		return
	}
	quotes, err := s.allQuotes(r.Context())
	if err != nil {
		problem(w, err)
		return
	}
	result, err := pricing.Estimate(req, quotes)
	if err != nil {
		problem(w, issue(400, "invalid_estimate", "请选择模型并填写有效的 Token 用量"))
		return
	}
	reply(w, 200, result)
}
