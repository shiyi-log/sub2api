// Package pricing normalizes model quotes and estimates the cost of one request.
package pricing

import (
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
)

var decimal = regexp.MustCompile(`^[0-9]{1,18}(\.[0-9]{1,18})?$`)
var currency = regexp.MustCompile(`^[A-Z]{3,6}$`)

type Quote struct {
	ID          string    `json:"id,omitempty"`
	SiteID      string    `json:"site_id"`
	AccountID   string    `json:"account_id,omitempty"`
	GroupID     string    `json:"group_id"`
	Model       string    `json:"model"`
	Aliases     []string  `json:"aliases,omitempty"`
	Currency    string    `json:"currency"`
	BillingMode string    `json:"billing_mode"`
	Source      string    `json:"source"`
	ObservedAt  time.Time `json:"observed_at"`
	Input       *string   `json:"input_price"`
	Output      *string   `json:"output_price"`
	CacheRead   *string   `json:"cache_read_price"`
	CacheWrite  *string   `json:"cache_write_price"`
	PerRequest  *string   `json:"per_request_price"`
	Unavailable string    `json:"unavailable,omitempty"`
}

type Request struct {
	Model      string `json:"model"`
	Input      int64  `json:"input_tokens"`
	Output     int64  `json:"output_tokens"`
	CacheRead  int64  `json:"cache_read_tokens"`
	CacheWrite int64  `json:"cache_write_tokens"`
}

type Item struct {
	Quote   Quote             `json:"quote"`
	Total   *string           `json:"total"`
	Charges map[string]string `json:"charges"`
	Reason  string            `json:"reason,omitempty"`
}

type Response struct {
	Items []Item `json:"items"`
}

func ValidateManual(q *Quote) error {
	q.Model = strings.TrimSpace(q.Model)
	q.GroupID = strings.TrimSpace(q.GroupID)
	q.Currency = strings.ToUpper(strings.TrimSpace(q.Currency))
	if q.SiteID == "" || q.GroupID == "" || q.Model == "" ||
		len(q.GroupID) > 256 || len(q.Model) > 256 || !currency.MatchString(q.Currency) {
		return errors.New("site, group, model, and currency are required")
	}
	for _, p := range []*string{q.Input, q.Output, q.CacheRead, q.CacheWrite, q.PerRequest} {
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
		if q.PerRequest == nil || q.Input != nil || q.Output != nil || q.CacheRead != nil || q.CacheWrite != nil {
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
	q.Unavailable = ""
	q.ObservedAt = time.Now().UTC()
	return nil
}

// Estimate computes charges with exact decimal arithmetic. A nil component
// cannot be priced if the request uses any tokens of that component.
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

	matching := make([]Quote, 0)
	manual := map[[3]string]bool{}
	for _, q := range quotes {
		if q.Model != req.Model && !slices.Contains(q.Aliases, req.Model) {
			continue
		}
		matching = append(matching, q)
		if q.Source == "manual" {
			manual[[3]string{q.SiteID, q.AccountID, q.GroupID}] = true
		}
	}
	result := Response{Items: make([]Item, 0, len(matching))}
	for _, q := range matching {
		item := Item{Quote: q, Charges: map[string]string{}}
		if q.Source != "manual" && (manual[[3]string{q.SiteID, q.AccountID, q.GroupID}] || manual[[3]string{q.SiteID, "", q.GroupID}]) {
			item.Reason = "manual_override"
		} else {
			item.Total, item.Reason = estimateOne(req, q, item.Charges)
		}
		result.Items = append(result.Items, item)
	}
	slices.SortStableFunc(result.Items, func(a, b Item) int {
		if n := strings.Compare(a.Quote.Currency, b.Quote.Currency); n != 0 {
			return n
		}
		if a.Total != nil && b.Total != nil {
			left, _ := new(big.Rat).SetString(*a.Total)
			right, _ := new(big.Rat).SetString(*b.Total)
			if n := left.Cmp(right); n != 0 {
				return n
			}
		} else if a.Total != nil {
			return -1
		} else if b.Total != nil {
			return 1
		}
		return strings.Compare(a.Quote.SiteID, b.Quote.SiteID)
	})
	return result, nil
}

func estimateOne(req Request, q Quote, charges map[string]string) (*string, string) {
	if q.Unavailable != "" {
		return nil, q.Unavailable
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
		components := []struct {
			name   string
			price  *string
			tokens int64
		}{
			{"input", q.Input, req.Input}, {"output", q.Output, req.Output},
			{"cache_read", q.CacheRead, req.CacheRead}, {"cache_write", q.CacheWrite, req.CacheWrite},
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
	value := format(&total)
	return &value, ""
}

func rate(s *string) (*big.Rat, bool) {
	if s == nil || !decimal.MatchString(*s) {
		return nil, false
	}
	return new(big.Rat).SetString(*s)
}

func format(r *big.Rat) string {
	return strings.TrimRight(strings.TrimRight(r.FloatString(24), "0"), ".")
}
