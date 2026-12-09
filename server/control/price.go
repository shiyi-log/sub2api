package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"sub2api-manager/server/pricing"
	"sub2api-manager/server/remote"
)

func (s *Server) registerPrices(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/prices/manual", s.manualPrices)
	mux.HandleFunc("POST /api/v1/prices/manual", s.saveManualPrice)
	mux.HandleFunc("PUT /api/v1/prices/manual/{id}", s.saveManualPrice)
	mux.HandleFunc("DELETE /api/v1/prices/manual/{id}", s.deleteManualPrice)
	mux.HandleFunc("GET /api/v1/prices/models", s.priceModels)
	mux.HandleFunc("POST /api/v1/prices/estimate", s.estimatePrice)
}

func (s *Server) syncPricingData(ctx context.Context, siteID, accountID string, data remote.PricingData) error {
	var quotes []pricing.Quote
	var err error
	if len(data.Status) > 0 {
		quotes, err = pricing.NewAPI(data.Raw, data.Status, data.Groups)
	} else {
		quotes, err = pricing.Sub2API(data.Raw, data.Groups)
	}
	if err != nil {
		return err
	}
	for i := range quotes {
		quotes[i].SiteID = siteID
		quotes[i].AccountID = accountID
		quotes[i].ObservedAt = time.Now().UTC()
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
	activeAccounts := make(map[string]bool, len(accounts))
	for _, account := range accounts {
		activeAccounts[account.ID] = true
	}
	rows, err := s.store.List(ctx, "price_snapshot", "")
	if err != nil {
		return nil, err
	}
	out := []pricing.Quote{}
	for _, q := range manual {
		if activeSites[q.SiteID] && (q.AccountID == "" || activeAccounts[q.AccountID]) {
			out = append(out, q)
		}
	}
	for _, row := range rows {
		if !activeSites[row.Scope] || !activeAccounts[row.Key] {
			continue
		}
		var quotes []pricing.Quote
		if err := json.Unmarshal(row.Data, &quotes); err != nil {
			return nil, err
		}
		for i := range quotes {
			if time.Since(quotes[i].ObservedAt) > 24*time.Hour && quotes[i].Unavailable == "" {
				quotes[i].Unavailable = "stale_price"
			}
		}
		out = append(out, quotes...)
	}
	return out, nil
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
