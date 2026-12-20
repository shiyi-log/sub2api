package control

import (
	"net/http"
	"time"
)

// 目录刷新、编辑和普通巡检不算模型请求。上次失败也占用间隔，避免故障时重复扣费。
func idleDueAt(key GatewayKey, created time.Time) *time.Time {
	if key.ProbeSchedule == nil || !key.ProbeSchedule.IdleOnly || key.ProbeCooling {
		return nil
	}
	latest := created
	for _, t := range []*time.Time{key.ProbeStartedAt, key.ProbedAt, key.UsageChangedAt} {
		if t != nil && t.After(latest) {
			latest = *t
		}
	}
	next := latest.Add(time.Duration(key.ProbeSchedule.IntervalMinutes) * time.Minute)
	if key.IdleNextAt != nil && key.IdleNextAt.After(next) {
		next = *key.IdleNextAt
	}
	return &next
}

type idleProbeResult struct {
	probeReceipt
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Site     string     `json:"site"`
	Group    string     `json:"group"`
	Ratio    *float64   `json:"ratio"`
	Model    string     `json:"model"`
	Interval int        `json:"interval"`
	Status   string     `json:"status"`
	Next     *time.Time `json:"next,omitempty"`
	Latency  *int64     `json:"latency,omitempty"`
	At       *time.Time `json:"at,omitempty"`
	Result   string     `json:"result,omitempty"`
}

func (s *Server) listIdleProbes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.store.List(ctx, gatewayKeyKind, "")
	if err != nil {
		problem(w, err)
		return
	}
	catalog, err := s.probeCatalog(ctx)
	if err != nil {
		problem(w, err)
		return
	}
	out := []idleProbeResult{}
	now := time.Now().UTC()
	accounts := map[string]Account{}
	sites := map[string]Site{}
	for _, row := range rows {
		k, err := keyRecord(row)
		if err != nil {
			problem(w, err)
			return
		}
		p := k.ProbeSchedule
		if p == nil || !p.IdleOnly {
			continue
		}
		item := idleProbeResult{ID: k.ID, Name: k.Name, Site: "独立网关", Group: k.GroupID, Model: p.Model, Interval: p.IntervalMinutes, Status: k.IdleStatus, Next: idleDueAt(k, row.CreatedAt)}
		if k.ProbeCooling {
			item.Status = "cooldown"
		}
		if k.ProbeSource == "idle" && k.ProbedModel == p.Model && k.ProbedProtocol == p.Protocol && k.ProbedAt != nil {
			item.At, item.Result, item.probeReceipt = k.ProbedAt, k.ProbeStatus, k.probeReceipt
			if k.ProbeStatus == "ok" && k.ProbeBillID != "" && item.Next != nil && now.Before(k.ProbedAt.Add(time.Duration(p.IntervalMinutes)*time.Minute)) {
				item.Latency = k.ProbeLatencyMS
			}
		}
		if k.SiteID != "" {
			site, ok := sites[k.SiteID]
			if !ok {
				_, site, err = s.siteRecord(ctx, k.SiteID, anySite)
				if err != nil {
					problem(w, err)
					return
				}
				sites[k.SiteID] = site
			}
			item.Site = site.Name
			if !site.Poll {
				item.Status = "paused"
			}
		}
		if !activeGatewayKey(k, now) || !k.StoredSecret {
			item.Status = "paused"
		}
		if k.AccountID != "" {
			a, ok := accounts[k.AccountID]
			if !ok {
				rec, err := s.store.Get(ctx, "account", k.AccountID)
				if err != nil {
					problem(w, err)
					return
				}
				a, err = accountDTO(rec)
				if err != nil {
					problem(w, err)
					return
				}
				accounts[k.AccountID] = a
			}
			if a.SiteID == k.SiteID {
				for _, g := range a.Groups {
					if g.ID == k.GroupID {
						item.Group = g.Name
						if a.CheckedAt != nil && now.Sub(*a.CheckedAt) <= 24*time.Hour && (a.CheckStatus == "ok" || a.CheckStatus == "partial") && (g.Status == "active" || g.Status == "available") {
							item.Ratio = g.Ratio
						}
						break
					}
				}
			}
		}
		if model := catalog.resolve(k); model != "" {
			if model != p.Model {
				item.Model = model
				item.Latency, item.At, item.Result, item.probeReceipt = nil, nil, "", probeReceipt{}
			}
		} else {
			item.Status = "paused"
			item.Latency = nil
			item.Next = nil
		}
		out = append(out, item)
	}
	reply(w, 200, out)
}
