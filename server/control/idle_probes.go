package control

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// 目录刷新、编辑和普通巡检不算模型请求。上次失败也占用间隔，避免故障时重复扣费。
func idleDueAt(key GatewayKey, created time.Time) *time.Time {
	if key.ProbeSchedule == nil || !key.ProbeSchedule.IdleOnly {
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

// 仅检查与该密钥关联的本机原生账户，不将下游 API Key 编号当成上游密钥编号。
func (s *Server) checkIdleActivity(ctx context.Context, key GatewayKey, now time.Time) (*time.Time, string, error) {
	rows, err := s.store.List(ctx, bindingKind, "")
	if err != nil {
		return nil, "", err
	}
	var local *localPanel
	var latest time.Time
	for _, r := range rows {
		b, err := decodeBinding(r)
		if err != nil {
			return nil, "", err
		}
		if b.KeyID != key.ID {
			continue
		}
		if local == nil {
			panel, err := s.localPanel(ctx)
			if err != nil {
				return nil, "", err
			}
			local = &panel
		}
		if b.SiteID != local.site.ID || b.Status != "bound" {
			return nil, "", invalidAdminTarget()
		}
		id, err := numericID(b.AccountID)
		if err != nil {
			return nil, "", err
		}
		a, err := adminRead[struct {
			ID          int64           `json:"id"`
			Status      string          `json:"status"`
			Schedulable bool            `json:"schedulable"`
			LastUsedAt  json.RawMessage `json:"last_used_at"`
		}](ctx, local.client, local.auth, subAccountsPath+"/"+b.AccountID)
		if err != nil {
			return nil, "", err
		}
		if a.ID != id {
			return nil, "", invalidAdminTarget()
		}
		if a.Status != "active" || !a.Schedulable {
			retry := now.Add(15 * time.Minute)
			return &retry, "paused", nil
		}
		var used *time.Time
		if json.Unmarshal(a.LastUsedAt, &used) != nil {
			return nil, "", invalidAdminTarget()
		}
		if used != nil && used.After(latest) {
			latest = *used
		}
	}
	due := latest.Add(time.Duration(key.ProbeSchedule.IntervalMinutes) * time.Minute)
	if now.Before(due) {
		return &due, "active", nil
	}
	return nil, "", nil
}

type idleProbeResult struct {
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
		if k.ProbeSource == "idle" && k.ProbedModel == p.Model && k.ProbedProtocol == p.Protocol && k.ProbedAt != nil {
			item.At, item.Result = k.ProbedAt, k.ProbeStatus
			if k.ProbeStatus == "ok" && item.Next != nil && now.Before(k.ProbedAt.Add(time.Duration(p.IntervalMinutes)*time.Minute)) {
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
				item.Latency, item.At, item.Result = nil, nil, ""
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
