package pricing

import (
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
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

type sub2Model struct {
	Name    string      `json:"name"`
	Pricing *basePrices `json:"pricing"`
	Timing  *struct {
		Periods []json.RawMessage `json:"periods"`
	} `json:"time_pricing"`
}

type sub2Group struct {
	ID               int64       `json:"id"`
	GroupRate        json.Number `json:"rate_multiplier"`
	UserRate         json.Number `json:"user_rate_multiplier"`
	Peak             bool        `json:"peak_rate_enabled"`
	ImageIndependent bool        `json:"image_rate_independent"`
	ImageRate        json.Number `json:"image_rate_multiplier"`
	VideoIndependent bool        `json:"video_rate_independent"`
	VideoRate        json.Number `json:"video_rate_multiplier"`
	Models           []sub2Model `json:"models"`
}

func sub2Overrides(raw json.RawMessage) (map[string]json.Number, error) {
	var overrides map[string]json.Number
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &overrides); err != nil {
			return nil, err
		}
	}
	return overrides, nil
}

func Sub2API(raw, userGroupRates json.RawMessage) ([]Quote, error) {
	var plaza struct {
		Groups []sub2Group `json:"groups"`
	}
	if err := json.Unmarshal(raw, &plaza); err != nil {
		return nil, err
	}
	if plaza.Groups == nil {
		return nil, errors.New("missing Sub2API model plaza groups")
	}
	overrides, err := sub2Overrides(userGroupRates)
	if err != nil {
		return nil, err
	}
	result := []Quote{}
	for _, group := range plaza.Groups {
		// 空对象表示已确认没有专属倍率。未取得倍率表时，公开倍率不能代替账号价。
		if overrides == nil && group.UserRate == "" {
			continue
		}
		result = addSub2Quotes(result, group, group.Models, overrides, "sub2api", BasisCurrency)
	}
	return result, nil
}

// Sub2APIChannels 只采用账号可见的渠道价格。此接口可能用全局目录补齐价格，
// 也不提供分组覆盖的所有字段，因此报价注明参考且不参加正式排名。
func Sub2APIChannels(raw, userGroupRates json.RawMessage) ([]Quote, error) {
	var channels []struct {
		Platforms []struct {
			Groups []sub2Group `json:"groups"`
			Models []sub2Model `json:"supported_models"`
		} `json:"platforms"`
	}
	if err := json.Unmarshal(raw, &channels); err != nil {
		return nil, err
	}
	if channels == nil {
		return nil, errors.New("missing Sub2API available channels")
	}
	overrides, err := sub2Overrides(userGroupRates)
	if err != nil {
		return nil, err
	}
	result := []Quote{}
	for _, channel := range channels {
		for _, section := range channel.Platforms {
			for _, group := range section.Groups {
				result = addSub2Quotes(result, group, section.Models, overrides, "sub2api_channels", BasisReference)
			}
		}
	}
	return result, nil
}

func addSub2Quotes(result []Quote, group sub2Group, models []sub2Model, overrides map[string]json.Number, source, basis string) []Quote {
	if group.ID <= 0 {
		return result
	}
	id := strconv.FormatInt(group.ID, 10)
	multiplier := overrides[id]
	if multiplier == "" {
		multiplier = group.UserRate
	}
	if multiplier == "" {
		multiplier = group.GroupRate
	}
	for _, model := range models {
		if model.Name == "" {
			continue
		}
		q := Quote{GroupID: id, Model: model.Name, Currency: "USD", Source: source, Basis: basis}
		p := model.Pricing
		switch {
		case p == nil:
			q.Unavailable = "missing_price"
		case group.Peak || model.Timing != nil && len(model.Timing.Periods) > 0:
			q.Unavailable = "time_dependent_pricing"
		case len(p.Reasoning) > 0 || len(p.Intervals) > 0:
			q.Unavailable = "tiered_pricing"
		default:
			applySub2Rates(&q, p, group, multiplier)
		}
		result = append(result, q)
	}
	return result
}

func applySub2Rates(q *Quote, p *basePrices, group sub2Group, multiplier json.Number) {
	switch p.Mode {
	case "", Token:
		q.BillingMode = Token
		q.Input = product(p.Input, multiplier, "1000000")
		q.Output = product(p.Output, multiplier, "1000000")
		q.CacheRead = product(p.Read, multiplier, "1000000")
		q.CacheWrite = product(p.Write, multiplier, "1000000")
		q.CacheWrite1h = product(p.Write1h, multiplier, "1000000")
		q.CacheWrite12h = product(p.Write12h, multiplier, "1000000")
	case PerRequest, "image", "video":
		q.BillingMode = PerRequest
		// 渠道摘要缺少分组媒体独立倍率，不将默认倍率套用为媒体采购价。
		if q.Basis == BasisReference && (p.Mode == "image" || p.Mode == "video") {
			q.Unavailable = "unsupported_pricing"
			return
		}
		if p.Mode == "image" && group.ImageIndependent {
			multiplier = group.ImageRate
		}
		if p.Mode == "video" && group.VideoIndependent {
			multiplier = group.VideoRate
		}
		q.PerRequest = product(p.Request, multiplier)
	default:
		q.Unavailable = "unsupported_pricing"
		return
	}
	if !QuoteEstimateReady(*q) {
		q.Unavailable = "missing_price"
	}
}

func NewAPI(raw, status, userGroups json.RawMessage) ([]Quote, error) {
	var catalog struct {
		Data []struct {
			Name       string            `json:"model_name"`
			Type       *int              `json:"quota_type"`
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
	if catalog.Data == nil {
		return nil, errors.New("missing New API price catalog")
	}
	quotaUnit, present := parseRatio(site.Quota)
	// 只把已知标准换算作为名义 USD。自定义额度单位需要实际采购价验证。
	standardUnit := present && quotaUnit.Cmp(big.NewRat(500000, 1)) == 0
	result := []Quote{}
	groupIDs := slices.Sorted(maps.Keys(groups))
	for _, m := range catalog.Data {
		if m.Name == "" {
			continue
		}
		for _, group := range groupIDs {
			info := groups[group]
			if group == "auto" || !slices.Contains(m.Groups, group) && !slices.Contains(m.Groups, "all") {
				continue
			}
			q := Quote{GroupID: group, Model: m.Name, Currency: "USD", Source: "newapi_nominal", Basis: BasisNominalQuota}
			var ratio json.Number
			_ = json.Unmarshal(info.Ratio, &ratio)
			switch {
			case m.Expression != "" || len(m.Variants) > 0 || m.Mode != "" && m.Mode != "ratio":
				q.Unavailable = "dynamic_pricing"
			case !standardUnit:
				q.Unavailable = "unverified_quota_conversion"
			case m.Type != nil && *m.Type == 0:
				q.BillingMode = Token
				q.Input = product(m.Model, ratio, "2")
				q.Output = product(m.Model, ratio, m.Completion, "2")
				q.CacheRead = product(m.Model, ratio, m.Read, "2")
				q.CacheWrite = product(m.Model, ratio, m.Write, "2")
			case m.Type != nil && *m.Type == 1:
				q.BillingMode = PerRequest
				q.PerRequest = product(m.Fixed, ratio)
			default:
				q.Unavailable = "unsupported_pricing"
			}
			if q.Unavailable == "" && !QuoteEstimateReady(q) {
				q.Unavailable = "missing_price"
			}
			result = append(result, q)
		}
	}
	return result, nil
}

func parseRatio(value json.Number) (*big.Rat, bool) {
	text := value.String()
	if len(text) == 0 || len(text) > 40 {
		return nil, false
	}
	approx, err := strconv.ParseFloat(text, 64)
	if err != nil || approx < 0 || approx > 1e18 {
		return nil, false
	}
	// 在解析精确有理数前限制指数，避免异常报价分配过多内存。
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		exponent, err := strconv.Atoi(text[i+1:])
		if err != nil || exponent < -100 || exponent > 100 {
			return nil, false
		}
	}
	out, ok := new(big.Rat).SetString(text)
	return out, ok && out.Sign() >= 0
}

func product(values ...json.Number) *string {
	result := big.NewRat(1, 1)
	for _, value := range values {
		ratio, ok := parseRatio(value)
		if !ok {
			return nil
		}
		result.Mul(result, ratio)
	}
	value := strings.TrimRight(strings.TrimRight(result.FloatString(24), "0"), ".")
	if !providerDecimal.MatchString(value) || (result.Sign() > 0 && value == "0") {
		return nil
	}
	return &value
}
