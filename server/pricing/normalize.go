package pricing

import (
	"encoding/json"
	"math/big"
	"slices"
	"strconv"
)

type basePrices struct {
	Mode      string                     `json:"billing_mode"`
	Input     json.Number                `json:"input_price"`
	Output    json.Number                `json:"output_price"`
	Read      json.Number                `json:"cache_read_price"`
	Write     json.Number                `json:"cache_write_price"`
	Write1h   json.Number                `json:"cache_write_1h_price"`
	Write12h  json.Number                `json:"cache_write_12h_price"`
	Request   json.Number                `json:"per_request_price"`
	Intervals []json.RawMessage          `json:"intervals"`
	Reasoning map[string]json.RawMessage `json:"reasoning_effort_multipliers"`
}

func Sub2API(raw, userGroupRates json.RawMessage) ([]Quote, error) {
	var plaza struct {
		Groups []struct {
			ID               int64       `json:"id"`
			GroupRate        json.Number `json:"rate_multiplier"`
			UserRate         json.Number `json:"user_rate_multiplier"`
			Peak             bool        `json:"peak_rate_enabled"`
			Long             bool        `json:"long_context_pricing_enabled"`
			ImageIndependent bool        `json:"image_rate_independent"`
			ImageRate        json.Number `json:"image_rate_multiplier"`
			Models           []struct {
				Name    string      `json:"name"`
				Pricing *basePrices `json:"pricing"`
				Timing  *struct {
					Periods []json.RawMessage `json:"periods"`
				} `json:"time_pricing"`
			} `json:"models"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(raw, &plaza); err != nil {
		return nil, err
	}
	var overrides map[string]json.Number
	if len(userGroupRates) != 0 {
		if err := json.Unmarshal(userGroupRates, &overrides); err != nil {
			return nil, err
		}
	}
	result := []Quote{}
	for _, group := range plaza.Groups {
		for _, model := range group.Models {
			if group.ID <= 0 || model.Name == "" {
				continue
			}
			q := Quote{GroupID: strconv.FormatInt(group.ID, 10), Model: model.Name, Currency: "USD", Source: "sub2api"}
			p := model.Pricing
			switch {
			case p == nil:
				q.Unavailable = "missing_price"
			case group.Peak || model.Timing != nil && len(model.Timing.Periods) > 0:
				q.Unavailable = "time_dependent_pricing"
			case len(p.Reasoning) > 0 || group.Long && len(p.Intervals) > 1:
				q.Unavailable = "tiered_pricing"
			default:
				multiplier := overrides[q.GroupID]
				if multiplier == "" {
					multiplier = group.UserRate
				}
				if multiplier == "" {
					multiplier = group.GroupRate
				}
				switch p.Mode {
				case "", Token:
					q.BillingMode = Token
					q.Input = product(p.Input, multiplier, "1000000")
					q.Output = product(p.Output, multiplier, "1000000")
					q.CacheRead = product(p.Read, multiplier, "1000000")
					if p.Write1h == "" && p.Write12h == "" {
						q.CacheWrite = product(p.Write, multiplier, "1000000")
					}
					if q.Input == nil || q.Output == nil {
						q.Unavailable = "missing_price"
					}
				case PerRequest, "image":
					q.BillingMode = PerRequest
					if p.Mode == "image" && group.ImageIndependent {
						multiplier = group.ImageRate
					}
					if len(p.Intervals) > 0 {
						q.Unavailable = "tiered_pricing"
					} else {
						q.PerRequest = product(p.Request, multiplier)
					}
				default:
					q.Unavailable = "unsupported_pricing"
				}
			}
			result = append(result, q)
		}
	}
	return result, nil
}

func NewAPI(raw, status, userGroups json.RawMessage) ([]Quote, error) {
	var catalog struct {
		Data []struct {
			Name       string            `json:"model_name"`
			Type       int               `json:"quota_type"`
			Groups     []string          `json:"enable_groups"`
			Mode       string            `json:"billing_mode"`
			Expression string            `json:"billing_expr"`
			Variants   []json.RawMessage `json:"billing_plugin_variants"`
			Model      json.Number       `json:"model_ratio"`
			Completion json.Number       `json:"completion_ratio"`
			Fixed      json.Number       `json:"model_price"`
			Read       json.Number       `json:"cache_ratio"`
			Write      json.Number       `json:"create_cache_ratio"`
		} `json:"data"`
	}
	var site struct {
		Quota json.Number `json:"quota_per_unit"`
	}
	var groups map[string]struct {
		Ratio json.RawMessage `json:"ratio"`
	}
	for _, v := range []struct {
		raw json.RawMessage
		dst any
	}{{raw, &catalog}, {status, &site}, {userGroups, &groups}} {
		if err := json.Unmarshal(v.raw, v.dst); err != nil {
			return nil, err
		}
	}
	// The official ratio convention is denominated in 500,000 quota per USD.
	// Nonstandard installations need a verified procurement quote.
	result := []Quote{}
	for _, m := range catalog.Data {
		if m.Name == "" {
			continue
		}
		for group, info := range groups {
			if group == "auto" || !slices.Contains(m.Groups, group) && !slices.Contains(m.Groups, "all") {
				continue
			}
			q := Quote{GroupID: group, Model: m.Name, Currency: "USD", Source: "newapi_nominal"}
			var ratio json.Number
			_ = json.Unmarshal(info.Ratio, &ratio)
			switch {
			case m.Expression != "" || len(m.Variants) > 0 || m.Mode != "" && m.Mode != "ratio":
				q.Unavailable = "dynamic_pricing"
			case site.Quota != "500000" && site.Quota != "500000.0":
				q.Unavailable = "unverified_quota_conversion"
			case m.Type == 0:
				q.BillingMode = Token
				q.Input = product(m.Model, ratio, "2")
				q.Output = product(m.Model, ratio, m.Completion, "2")
				q.CacheRead = product(m.Model, ratio, m.Read, "2")
				q.CacheWrite = product(m.Model, ratio, m.Write, "2")
				if q.Input == nil || q.Output == nil {
					q.Unavailable = "missing_price"
				}
			case m.Type == 1:
				q.BillingMode = PerRequest
				q.PerRequest = product(m.Fixed, ratio)
			default:
				q.Unavailable = "unsupported_pricing"
			}
			result = append(result, q)
		}
	}
	return result, nil
}

func product(values ...json.Number) *string {
	result := big.NewRat(1, 1)
	for _, value := range values {
		text := value.String()
		approx, err := strconv.ParseFloat(text, 64)
		if err != nil || approx < 0 || approx > 1e18 || approx > 0 && approx < 1e-24 || len(text) > 40 {
			return nil
		}
		value, ok := new(big.Rat).SetString(text)
		if !ok {
			return nil
		}
		result.Mul(result, value)
	}
	value := result.FloatString(18)
	for value[len(value)-1] == '0' && value[len(value)-2] != '.' {
		value = value[:len(value)-1]
	}
	if !decimal.MatchString(value) {
		return nil
	}
	return &value
}
