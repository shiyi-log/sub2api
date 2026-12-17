// Package pricing 归一化模型报价并估算单次请求费用。
package pricing

import (
	"cmp"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	Token      = "token"
	PerRequest = "per_request"

	BasisCurrency     = "currency"
	BasisNominalQuota = "nominal_quota"
	BasisReference    = "reference"
)

var decimal = regexp.MustCompile(`^[0-9]{1,18}(\.[0-9]{1,18})?$`)
var providerDecimal = regexp.MustCompile(`^[0-9]{1,18}(\.[0-9]{1,24})?$`)
var currency = regexp.MustCompile(`^[A-Z]{3,6}$`)

type Quote struct {
	ID            string    `json:"id,omitempty"`
	SiteID        string    `json:"site_id"`
	AccountID     string    `json:"account_id,omitempty"`
	GroupID       string    `json:"group_id"`
	Model         string    `json:"model"`
	Aliases       []string  `json:"aliases,omitempty"`
	Currency      string    `json:"currency"`
	BillingMode   string    `json:"billing_mode"`
	Source        string    `json:"source"`
	Basis         string    `json:"basis,omitempty"`
	ObservedAt    time.Time `json:"observed_at"`
	Input         *string   `json:"input_price"`
	Output        *string   `json:"output_price"`
	CacheRead     *string   `json:"cache_read_price"`
	CacheWrite    *string   `json:"cache_write_price"`
	CacheWrite1h  *string   `json:"cache_write_1h_price,omitempty"`
	CacheWrite12h *string   `json:"cache_write_12h_price,omitempty"`
	PerRequest    *string   `json:"per_request_price"`
	Unavailable   string    `json:"unavailable,omitempty"`
}

type Request struct {
	Model         string `json:"model"`
	Input         int64  `json:"input_tokens"`
	Output        int64  `json:"output_tokens"`
	CacheRead     int64  `json:"cache_read_tokens"`
	CacheWrite    int64  `json:"cache_write_tokens"`
	CacheWriteTTL string `json:"cache_write_ttl,omitempty"`
}

type Item struct {
	Quote   Quote             `json:"quote"`
	Total   *string           `json:"total"`
	Charges map[string]string `json:"charges"`
	Reason  string            `json:"reason,omitempty"`
	Rank    int               `json:"rank,omitempty"`
}

type Response struct {
	Items []Item `json:"items"`
}

func ValidateManual(q *Quote) error {
	q.SiteID = strings.TrimSpace(q.SiteID)
	q.AccountID = strings.TrimSpace(q.AccountID)
	q.Model = strings.TrimSpace(q.Model)
	q.GroupID = strings.TrimSpace(q.GroupID)
	q.Currency = strings.ToUpper(strings.TrimSpace(q.Currency))
	if q.SiteID == "" || q.GroupID == "" || q.Model == "" ||
		len(q.GroupID) > 256 || len(q.Model) > 256 || !currency.MatchString(q.Currency) {
		return errors.New("site, group, model, and currency are required")
	}
	for _, p := range []*string{q.Input, q.Output, q.CacheRead, q.CacheWrite, q.CacheWrite1h, q.CacheWrite12h, q.PerRequest} {
		if p != nil && !decimal.MatchString(*p) {
			return errors.New("price must be a nonnegative decimal with at most 18 decimal places")
		}
	}
	switch q.BillingMode {
	case Token:
		if q.Input == nil || q.Output == nil || q.PerRequest != nil {
			return errors.New("token pricing requires input and output prices")
		}
	case PerRequest:
		if q.PerRequest == nil || q.Input != nil || q.Output != nil || q.CacheRead != nil || q.CacheWrite != nil || q.CacheWrite1h != nil || q.CacheWrite12h != nil {
			return errors.New("per-request pricing requires a single price")
		}
	default:
		return errors.New("unknown billing mode")
	}
	if len(q.Aliases) > 100 {
		return errors.New("too many model aliases")
	}
	aliases := make([]string, 0, len(q.Aliases))
	for _, alias := range q.Aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" || len(alias) > 256 {
			return errors.New("invalid model alias")
		}
		if alias != q.Model && !slices.Contains(aliases, alias) {
			aliases = append(aliases, alias)
		}
	}
	q.Aliases = aliases
	q.ID = ""
	q.Source = "manual"
	q.Basis = BasisCurrency
	q.Unavailable = ""
	q.ObservedAt = time.Now().UTC()
	return nil
}

// QuoteEstimateReady 报价至少含有一个可估算的用量分项。
func QuoteEstimateReady(q Quote) bool {
	if q.Unavailable != "" {
		return false
	}
	switch q.BillingMode {
	case Token:
		for _, value := range []*string{q.Input, q.Output, q.CacheRead, q.CacheWrite, q.CacheWrite1h, q.CacheWrite12h} {
			if _, ok := rate(value); ok {
				return true
			}
		}
	case PerRequest:
		_, ok := rate(q.PerRequest)
		return ok
	}
	return false
}

type estimateKey struct {
	site, account, group, model, currency, basis, source string
}

func quoteKey(q Quote) estimateKey {
	return estimateKey{q.SiteID, q.AccountID, q.GroupID, q.Model, q.Currency, q.Basis, q.Source}
}

// QuoteBasis 兼容旧快照中只有来源、没有计价口径的报价。
func QuoteBasis(q Quote) string {
	if q.Basis != "" {
		return q.Basis
	}
	switch q.Source {
	case "newapi_nominal":
		return BasisNominalQuota
	case "sub2api_channels", "sub2api_reference":
		return BasisReference
	default:
		return BasisCurrency
	}
}

func priceFields(q Quote) []*string {
	return []*string{q.Input, q.Output, q.CacheRead, q.CacheWrite, q.CacheWrite1h, q.CacheWrite12h, q.PerRequest}
}

func sameQuote(a, b Quote) bool {
	if a.BillingMode != b.BillingMode || a.Unavailable != b.Unavailable {
		return false
	}
	return slices.EqualFunc(priceFields(a), priceFields(b), func(x, y *string) bool {
		if x == nil || y == nil {
			return x == y
		}
		if *x == *y {
			return true
		}
		left, leftOK := rate(x)
		right, rightOK := rate(y)
		return leftOK && rightOK && left.Cmp(right) == 0
	})
}

type rankedEstimate struct {
	Item
	amount *big.Rat
}

func (item *rankedEstimate) unrank(reason string) {
	item.Total, item.amount, item.Reason = nil, nil, reason
	item.Charges = map[string]string{}
}

type manualScope struct {
	site, account, group, model string
}

func estimateOrder(a, b rankedEstimate) int {
	if n := cmp.Or(
		strings.Compare(a.Quote.Currency, b.Quote.Currency),
		strings.Compare(a.Quote.Basis, b.Quote.Basis),
	); n != 0 {
		return n
	}
	if a.amount != nil && b.amount != nil {
		if n := a.amount.Cmp(b.amount); n != 0 {
			return n
		}
	} else if a.amount != nil {
		return -1
	} else if b.amount != nil {
		return 1
	}
	return cmp.Or(
		strings.Compare(a.Quote.SiteID, b.Quote.SiteID),
		strings.Compare(a.Quote.GroupID, b.Quote.GroupID),
		strings.Compare(a.Quote.AccountID, b.Quote.AccountID),
		strings.Compare(a.Quote.Model, b.Quote.Model),
		strings.Compare(a.Quote.Source, b.Quote.Source),
		strings.Compare(a.Quote.ID, b.Quote.ID),
		strings.Compare(a.Reason, b.Reason),
	)
}

// Estimate 按明确的计费口径和币种计算费用与排名。仅为请求实际使用的分项查价。
func Estimate(req Request, quotes []Quote) (Response, error) {
	req.Model = strings.TrimSpace(req.Model)
	if req.Model == "" || len(req.Model) > 256 {
		return Response{}, errors.New("model is required")
	}
	for _, v := range []int64{req.Input, req.Output, req.CacheRead, req.CacheWrite} {
		if v < 0 || v > 1_000_000_000 {
			return Response{}, errors.New("token count must be between 0 and 1000000000")
		}
	}
	switch req.CacheWriteTTL {
	case "", "default", "1h", "12h":
	default:
		return Response{}, errors.New("unsupported cache write TTL")
	}

	items := make([]rankedEstimate, 0)
	byQuote := make(map[estimateKey][]int)
	for _, q := range quotes {
		if q.Model != req.Model && !slices.Contains(q.Aliases, req.Model) {
			continue
		}
		q.Currency = strings.ToUpper(strings.TrimSpace(q.Currency))
		q.Basis = QuoteBasis(q)
		item := rankedEstimate{Item: Item{Quote: q, Charges: map[string]string{}}}
		item.amount, item.Reason = estimateOne(req, q, item.Charges)
		if item.amount != nil {
			total := format(item.amount)
			item.Total = &total
		} else {
			clear(item.Charges)
		}
		key := quoteKey(q)
		byQuote[key] = append(byQuote[key], len(items))
		items = append(items, item)
	}
	for _, positions := range byQuote {
		if len(positions) <= 1 {
			continue
		}
		preferLatestQuote(items, positions)
	}

	manual := make(map[manualScope]bool)
	for _, item := range items {
		q := item.Quote
		if q.Source != "manual" || item.amount == nil {
			continue
		}
		manual[manualScope{q.SiteID, q.AccountID, q.GroupID, q.Model}] = true
		for _, alias := range q.Aliases {
			manual[manualScope{q.SiteID, q.AccountID, q.GroupID, alias}] = true
		}
	}
	for i := range items {
		item := &items[i]
		q := item.Quote
		if q.Source != "manual" && q.Basis != BasisReference && item.Reason != "duplicate_quote" && item.Reason != "ambiguous_quote" &&
			(manual[manualScope{q.SiteID, q.AccountID, q.GroupID, q.Model}] ||
				manual[manualScope{q.SiteID, "", q.GroupID, q.Model}]) {
			item.unrank("manual_override")
		}
	}

	slices.SortStableFunc(items, estimateOrder)
	result := Response{Items: make([]Item, 0, len(items))}
	var previous *rankedEstimate
	for i := range items {
		item := &items[i]
		if item.amount != nil && item.Quote.Basis != BasisReference {
			item.Rank = 1
			if previous != nil && item.Quote.Currency == previous.Quote.Currency && item.Quote.Basis == previous.Quote.Basis {
				item.Rank = previous.Rank
				if item.amount.Cmp(previous.amount) != 0 {
					item.Rank++
				}
			}
			previous = item
		}
		result.Items = append(result.Items, item.Item)
	}
	return result, nil
}

func preferLatestQuote(items []rankedEstimate, positions []int) {
	best := positions[0]
	for _, i := range positions[1:] {
		a, b := items[i].Quote, items[best].Quote
		if a.ObservedAt.After(b.ObservedAt) || a.ObservedAt.Equal(b.ObservedAt) && a.ID < b.ID {
			best = i
		}
	}
	ambiguous := false
	for _, i := range positions {
		if i == best {
			continue
		}
		if items[i].Quote.ObservedAt.Equal(items[best].Quote.ObservedAt) && !sameQuote(items[i].Quote, items[best].Quote) {
			ambiguous = true
		}
		items[i].unrank("duplicate_quote")
	}
	if ambiguous {
		items[best].unrank("ambiguous_quote")
	}
}

func estimateOne(req Request, q Quote, charges map[string]string) (*big.Rat, string) {
	if q.Unavailable != "" {
		return nil, q.Unavailable
	}
	if !currency.MatchString(q.Currency) || (q.Basis != BasisCurrency && q.Basis != BasisNominalQuota && q.Basis != BasisReference) {
		return nil, "unsupported_price_basis"
	}
	var total big.Rat
	switch q.BillingMode {
	case PerRequest:
		price, ok := rate(q.PerRequest)
		if !ok {
			return nil, "missing_per_request_price"
		}
		total.Set(price)
		charges["request"] = format(price)
	case Token:
		if req.Input == 0 && req.Output == 0 && req.CacheRead == 0 && req.CacheWrite == 0 {
			return nil, "usage_required"
		}
		cacheWrite := q.CacheWrite
		switch req.CacheWriteTTL {
		case "1h":
			cacheWrite = q.CacheWrite1h
		case "12h":
			cacheWrite = q.CacheWrite12h
		}
		components := []struct {
			name   string
			price  *string
			tokens int64
		}{
			{"input", q.Input, req.Input}, {"output", q.Output, req.Output},
			{"cache_read", q.CacheRead, req.CacheRead}, {"cache_write", cacheWrite, req.CacheWrite},
		}
		for _, c := range components {
			if c.tokens == 0 {
				continue
			}
			price, ok := rate(c.price)
			if !ok {
				return nil, fmt.Sprintf("missing_%s_price", c.name)
			}
			charge := price.Mul(price, big.NewRat(c.tokens, 1_000_000))
			charges[c.name] = format(charge)
			total.Add(&total, charge)
		}
	default:
		return nil, "unsupported_pricing"
	}
	return &total, ""
}

func rate(s *string) (*big.Rat, bool) {
	if s == nil || !providerDecimal.MatchString(*s) {
		return nil, false
	}
	return new(big.Rat).SetString(*s)
}

func format(r *big.Rat) string {
	return strings.TrimRight(strings.TrimRight(r.FloatString(30), "0"), ".")
}
