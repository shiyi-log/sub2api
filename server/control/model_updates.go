package control

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type probeModel struct {
	ID           string `json:"id"`
	Family       string `json:"family"`
	Version      string `json:"version"`
	Keys         int    `json:"keys"`
	tier         string
	major, minor int
}

// 只识别有明确版本号的文本模型，日期快照和浮动别名不能用来比较版本。
var probePatterns = []struct {
	family  string
	pattern *regexp.Regexp
}{
	{"GPT", regexp.MustCompile(`^gpt-([0-9]{1,3})(?:\.([0-9]{1,3}))?(?:-([a-z]+(?:-[a-z]+)*))?$`)},
	{"Claude", regexp.MustCompile(`^claude-(opus|sonnet|haiku|fable)-([0-9]{1,3})(?:[.-]([0-9]{1,3}))?$`)},
	{"Gemini", regexp.MustCompile(`^gemini-([0-9]{1,3})(?:\.([0-9]{1,3}))?(?:-([a-z]+(?:-[a-z]+)*))?$`)},
	{"DeepSeek", regexp.MustCompile(`^deepseek-v([0-9]{1,3})(?:\.([0-9]{1,3}))?(?:-([a-z]+(?:-[a-z]+)*))?$`)},
	{"Grok", regexp.MustCompile(`^grok-([0-9]{1,3})(?:\.([0-9]{1,3}))?(?:-([a-z]+(?:-[a-z]+)*))?$`)},
}

func parseProbeModel(id string) (probeModel, bool) {
	if len(id) > 256 {
		return probeModel{}, false
	}
	for _, p := range probePatterns {
		fields := p.pattern.FindStringSubmatch(strings.ToLower(id))
		if fields == nil {
			continue
		}
		major, minor, tier := fields[1], fields[2], fields[3]
		if p.family == "Claude" {
			tier, major, minor = fields[1], fields[2], fields[3]
		}
		for _, part := range strings.Split(tier, "-") {
			switch part {
			case "latest", "preview", "experimental", "exp", "beta", "alpha", "audio", "image", "imagine", "video", "vision", "embedding", "embeddings", "tts", "realtime", "transcribe", "search", "live", "native", "robotics", "review":
				return probeModel{}, false
			}
		}
		m := probeModel{ID: id, Family: p.family, tier: tier, Version: major}
		m.major, _ = strconv.Atoi(major)
		m.minor, _ = strconv.Atoi(minor)
		// 原网关的 Grok 4.20 系列对应早期 0309 快照，版本顺序在 4.3 之前。
		if p.family == "Grok" && major == "4" && minor == "20" {
			m.minor = 2
		}
		if minor != "" {
			m.Version += "." + minor
		}
		return m, m.major > 0
	}
	return probeModel{}, false
}

func (m probeModel) newer(other probeModel) bool {
	return m.major > other.major || m.major == other.major && m.minor > other.minor
}

type probeCatalog struct {
	Resolved map[string]string   `json:"resolved"`
	Latest   []probeModel        `json:"latest"`
	Choices  map[string][]string `json:"choices"`
	Checked  int                 `json:"checked"`
	Eligible int                 `json:"eligible"`
	Synced   *time.Time          `json:"synced,omitempty"`
	Blocked  int                 `json:"blocked"`
}

func freshModels(k GatewayKey, now time.Time) bool {
	return activeGatewayKey(k, now) && k.DirectoryStatus == "ok" && k.DirectorySyncedAt != nil && !k.DirectorySyncedAt.After(now) && now.Sub(*k.DirectorySyncedAt) <= 24*time.Hour
}

func buildProbeCatalog(keys []GatewayKey, now time.Time) probeCatalog {
	c := probeCatalog{Resolved: map[string]string{}, Latest: []probeModel{}, Choices: map[string][]string{}}
	best := map[string]probeModel{}
	parsed := map[string]probeModel{}
	// 保留上次已知的最高版本作为下限。新版所在密钥暂时检查失败时，不回退测试旧版。
	for _, k := range keys {
		if k.DirectorySyncedAt == nil {
			continue
		}
		if c.Synced == nil || k.DirectorySyncedAt.After(*c.Synced) {
			c.Synced = k.DirectorySyncedAt
		}
		for _, id := range k.Models {
			if _, ok := parsed[id]; ok {
				continue
			}
			m, ok := parseProbeModel(id)
			if !ok {
				continue
			}
			parsed[id] = m
			if m.newer(best[m.Family]) {
				best[m.Family] = m
			}
		}
	}
	counts := map[string]int{}
	for _, k := range keys {
		if !freshModels(k, now) {
			continue
		}
		c.Checked++
		for _, id := range k.Models {
			m, ok := parsed[id]
			if !ok || best[m.Family].newer(m) || slices.Contains(c.Choices[k.ID], id) {
				continue
			}
			c.Choices[k.ID] = append(c.Choices[k.ID], id)
			counts[id]++
		}
		slices.Sort(c.Choices[k.ID])
		if len(c.Choices[k.ID]) > 0 {
			c.Eligible++
		}
	}
	for id, m := range parsed {
		if !best[m.Family].newer(m) {
			m.Keys = counts[id]
			c.Latest = append(c.Latest, m)
		}
	}
	slices.SortFunc(c.Latest, func(a, b probeModel) int { return strings.Compare(a.ID, b.ID) })
	for _, k := range keys {
		if k.ProbeSchedule != nil {
			c.Resolved[k.ID] = c.resolve(k)
			if c.Resolved[k.ID] == "" {
				c.Blocked++
			}
		}
	}
	return c
}

// 同一系列、同一型号才可跟随升级。不同档位或无法唯一确定时必须重新选择。
func (c probeCatalog) resolve(k GatewayKey) string {
	p := k.ProbeSchedule
	if p == nil {
		return ""
	}
	if slices.Contains(c.Choices[k.ID], p.Model) {
		return p.Model
	}
	if !p.FollowLatest {
		return ""
	}
	old, ok := parseProbeModel(p.Model)
	if !ok {
		return ""
	}
	match := ""
	for _, id := range c.Choices[k.ID] {
		m, _ := parseProbeModel(id)
		if m.Family == old.Family && m.tier == old.tier && m.newer(old) {
			if match != "" {
				return ""
			}
			match = id
		}
	}
	return match
}

func (s *Server) probeCatalog(ctx context.Context) (probeCatalog, error) {
	keys, err := s.keysFor(ctx, "")
	if err != nil {
		return probeCatalog{}, err
	}
	return buildProbeCatalog(keys, time.Now()), nil
}

func (s *Server) modelUpdates(w http.ResponseWriter, r *http.Request) {
	c, err := s.probeCatalog(r.Context())
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, c)
}

func (s *Server) validateProbeModel(ctx context.Context, k GatewayKey, model string) error {
	c, err := s.probeCatalog(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(c.Choices[k.ID], model) || !slices.Contains(k.Models, model) || !freshModels(k, time.Now()) {
		return issue(409, "latest_model_required", "仅允许测试当前目录中的最新文本模型，请刷新模型目录后重选")
	}
	return nil
}

func (s *Server) refreshModelUpdates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	row, err := s.store.Get(ctx, gatewayKeyKind, r.PathValue("key_id"))
	if err != nil {
		problem(w, err)
		return
	}
	ok, err := s.syncOneDirectory(ctx, row)
	if err != nil {
		problem(w, err)
		return
	}
	reply(w, 200, map[string]bool{"updated": ok})
}
