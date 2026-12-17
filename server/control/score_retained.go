package control

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"time"

	"sub2api-manager/server/remote"
)

type scorePair struct{ account, model string }

type retainedProbe struct {
	attempt       probeAttempt
	keyID, marker string
	billAt, until time.Time
}

// 重新设置计划会清空本轮检查时间。用完成时间计算有效期，避免累计用量变化或推迟重试延长旧样本。
func retainedUntil(k GatewayKey, a probeAttempt, now time.Time) (time.Time, bool) {
	p := k.ProbeSchedule
	if p == nil || !p.IdleOnly || (p.IntervalMinutes != 120 && p.IntervalMinutes != 360 && p.IntervalMinutes != 1440) ||
		!freshModels(k, now) || k.ProbeSource != "idle" || k.ProbeStatus != "ok" || a.Source != "idle" || !a.InferenceSucceeded ||
		k.ProbeAttemptID == "" || k.ProbeBillID == "" || k.ProbeBillID != a.VerifiedBillID || k.ProbeAccountID != a.AccountID ||
		k.ProbedModel != p.Model || p.Model != a.Model || k.ProbedProtocol != p.Protocol || p.Protocol != a.Protocol ||
		k.ProbeStartedAt == nil || !k.ProbeStartedAt.Equal(a.Started) || k.IdleCheckedAt == nil || !k.IdleCheckedAt.Equal(a.Started) ||
		k.ProbedAt == nil || k.ProbedAt.Before(a.Started) || k.ProbedAt.After(now) ||
		k.ProbeBillAt == nil || !k.ProbeBillAt.Before(now.Add(-time.Hour)) {
		return time.Time{}, false
	}
	until := k.ProbedAt.Add(time.Duration(p.IntervalMinutes) * time.Minute)
	if k.IdleNextAt != nil && k.IdleNextAt.Before(until) {
		until = *k.IdleNextAt
	}
	return until, now.Before(until)
}

// 从当前计划回溯唯一一次尝试。读取同一快照中的路由和绑定，不读取凭证明文、不扫历史补测。
func (s *Server) retainedProbes(ctx context.Context, siteID, billID string, now time.Time) []retainedProbe {
	rows, err := s.store.db.QueryContext(ctx, `
		SELECT k.id, k.data, a.external_key, a.data, r.data
		FROM manager_records k
		JOIN manager_records a ON a.kind=$2 AND a.scope=$1 AND a.id=k.data->>'probe_attempt_id'
		JOIN manager_records r ON r.kind=$3 AND r.scope=$1 AND r.external_key=k.id AND r.secret IS NOT NULL
		JOIN manager_records b ON b.kind=$4 AND b.scope=$1 AND b.data->>'key_id'=k.id
		LEFT JOIN manager_records site ON site.kind='site' AND site.id=k.data->>'site_id'
		WHERE k.kind=$5 AND k.secret IS NOT NULL AND k.data ? 'probe_schedule'
		  AND k.data->>'probe_source'='idle' AND k.data->>'probe_status'='ok'
		  AND ($6='' OR k.data->>'probe_bill_id'=$6)
		  AND (COALESCE(k.data->>'site_id','')='' OR site.data->>'poll'='true')
		  AND b.data->>'status'='bound' AND b.data->>'account_id'=a.data->>'account_id'
		  AND NOT EXISTS (SELECT 1 FROM manager_records other WHERE other.kind=$4 AND other.scope=$1
		      AND other.id<>b.id AND (other.data->>'key_id'=k.id OR other.data->>'account_id'=b.data->>'account_id'))
		ORDER BY k.id`, siteID, probeAttemptKind, probeRouteKind, bindingKind, gatewayKeyKind, billID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var candidates []retainedProbe
	for rows.Next() {
		var k GatewayKey
		var route probeRoute
		var candidate retainedProbe
		var keyData, attemptData, routeData []byte
		if rows.Scan(&candidate.keyID, &keyData, &candidate.marker, &attemptData, &routeData) != nil {
			return nil
		}
		a := &candidate.attempt
		if json.Unmarshal(keyData, &k) != nil || json.Unmarshal(attemptData, a) != nil || json.Unmarshal(routeData, &route) != nil ||
			!route.matches(k) || route.APIKeyID != a.APIKeyID || k.GroupID != a.Group ||
			strconv.FormatInt(route.AccountID, 10) != a.AccountID || strconv.FormatInt(route.GroupID, 10) != a.GroupID {
			continue
		}
		until, valid := retainedUntil(k, *a, now)
		if valid {
			candidate.billAt, candidate.until = *k.ProbeBillAt, until
			candidates = append(candidates, candidate)
		}
	}
	if rows.Err() != nil || len(candidates) == 0 {
		return nil
	}
	catalog, err := s.probeCatalog(ctx)
	if err != nil {
		return nil
	}
	out := candidates[:0]
	for _, candidate := range candidates {
		if model := catalog.Resolved[candidate.keyID]; model != "" && model == candidate.attempt.Model {
			out = append(out, candidate)
		}
	}
	return out
}

func (p retainedProbe) sample(bill remote.BillingItem) (scoreSample, bool) {
	if p.marker == "" || bill.ProbeMarker != p.marker || bill.ID != p.attempt.VerifiedBillID ||
		!p.billAt.Equal(bill.CreatedAt) || !p.attempt.matches(bill) {
		return scoreSample{}, false
	}
	sample := scoreRow(bill)
	sample.ProbeValidUntil = &p.until
	return sample, true
}

func (s *Server) appendRetainedScores(ctx context.Context, page *recentScorePage, latest map[scorePair]remote.BillingItem) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	panel, err := s.localPanel(ctx)
	if err != nil {
		return
	}
	for _, p := range s.retainedProbes(ctx, panel.site.ID, "", page.ReadAt) {
		pair := scorePair{p.attempt.AccountID, p.attempt.Model}
		bill, ok := latest[pair]
		if !ok {
			// 首批账单未覆盖该账户时，只读查询其最新一笔，避免重新启用已被业务调用取代的补测。
			if ctx.Err() != nil {
				continue
			}
			read, stop := context.WithTimeout(ctx, time.Second)
			bill, err = panel.client.LatestScoreBill(read, panel.auth, pair.account, pair.model, p.billAt, page.ReadAt)
			stop()
			if err != nil {
				continue
			}
		}
		if sample, valid := p.sample(bill); valid {
			page.Items = append(page.Items, sample)
		}
	}
}

// 写入前再次读取最新账单和当前计划，防止采样后出现新调用、关停、换绑或到期。
func (s *Server) retainedScoreValid(ctx context.Context, panel localPanel, row scoreSample, now time.Time) bool {
	if row.ProbeValidUntil == nil || !now.Before(*row.ProbeValidUntil) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	bill, err := panel.client.LatestScoreBill(ctx, panel.auth, row.AccountID, row.Model, row.CreatedAt, now)
	if err != nil || bill.ID != row.ID {
		return false
	}
	for _, p := range s.retainedProbes(ctx, panel.site.ID, row.ID, now) {
		sample, valid := p.sample(bill)
		if valid && reflect.DeepEqual(sample, row) && time.Now().Before(p.until) {
			return true
		}
	}
	return false
}
