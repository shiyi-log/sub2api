package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"time"

	"sub2api-manager/server/remote"
)

const probeAttemptKind = "probe_attempt"

// 保留发出时的外站归属，改名、解绑、轮换密钥后仍能核对历史账单。这里不复制原站账单或推理内容。
type probeAttempt struct {
	VerifiedBillID     string    `json:"verified_bill_id,omitempty"`
	Site               string    `json:"site"`
	Group              string    `json:"group"`
	Source             string    `json:"source"`
	Model              string    `json:"model"`
	Protocol           string    `json:"protocol"`
	AccountID          string    `json:"account_id"`
	GroupID            string    `json:"group_id"`
	APIKeyID           int64     `json:"api_key_id"`
	Started            time.Time `json:"started"`
	InferenceSucceeded bool      `json:"inference_succeeded,omitempty"`
}

func (a probeAttempt) matches(b remote.BillingItem) bool {
	return b.ID != "" && b.AccountID == a.AccountID && b.GroupID == a.GroupID && b.APIKeyID == strconv.FormatInt(a.APIKeyID, 10) &&
		b.Model == a.Model && !b.CreatedAt.Before(a.Started.Add(-5*time.Second)) && b.CreatedAt.Before(a.Started.Add(5*time.Minute)) &&
		(b.InputTokens > 0 || b.OutputTokens > 0)
}

func (s *Server) labelProbeBills(ctx context.Context, siteID string, items []remote.BillingItem) error {
	var markers []string
	for _, b := range items {
		if b.ProbeMarker != "" {
			markers = append(markers, b.ProbeMarker)
		}
	}
	if len(markers) == 0 {
		return nil
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT external_key,data FROM manager_records WHERE kind=$1 AND scope=$2 AND external_key=ANY($3::text[])`, probeAttemptKind, siteID, markers)
	if err != nil {
		return err
	}
	defer rows.Close()
	attempts := map[string]probeAttempt{}
	for rows.Next() {
		var marker string
		var raw []byte
		var a probeAttempt
		if err = rows.Scan(&marker, &raw); err != nil {
			return err
		}
		if err = json.Unmarshal(raw, &a); err != nil {
			return err
		}
		attempts[marker] = a
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for i := range items {
		b := &items[i]
		a, ok := attempts[b.ProbeMarker]
		b.ProbeAttempt = ok
		if ok {
			// 即使本轮路由或响应核验失败，原始标记仍要让账单行显示为补测，便于查账。
			b.ProbeSource, b.ProbeSite, b.ProbeGroup = a.Source, a.Site, a.Group
			b.ProbeMatched = a.VerifiedBillID == b.ID && a.matches(*b) && a.InferenceSucceeded
			b.ProbeUnverified = !b.ProbeMatched
		}
	}
	return nil
}

func (s *Server) startProbe(ctx context.Context, panel localPanel, p probeRoute, k GatewayKey, site, source string, now time.Time) (Record, error) {
	a := probeAttempt{Site: site, Group: k.GroupID, Source: source, Model: k.ProbeSchedule.Model, Protocol: k.ProbeSchedule.Protocol, Started: now, AccountID: strconv.FormatInt(p.AccountID, 10), GroupID: strconv.FormatInt(p.GroupID, 10), APIKeyID: p.APIKeyID}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Record{}, err
	}
	return s.store.Insert(ctx, Record{Kind: probeAttemptKind, Scope: panel.site.ID, Key: "sub2api-manager-probe/" + hex.EncodeToString(nonce[:]), Data: jsonData(a)})
}

func probeBillingQuery(start time.Time) remote.BillingQuery {
	return remote.BillingQuery{Start: start.Add(-5 * time.Second), End: start.Add(5 * time.Minute), Page: 1, PageSize: 100}
}

// 每次只重读用量接口。响应超时或账单异步写入时，不能靠补发推理来确认是否计费。
func (s *Server) probeReceiptFor(ctx context.Context, panel localPanel, record Record) (probeReceipt, string) {
	var a probeAttempt
	if record.Scope != panel.site.ID || json.Unmarshal(record.Data, &a) != nil {
		return probeReceipt{}, "billing_mismatch"
	}
	rows, err := panel.client.ProbeBills(ctx, panel.auth, probeBillingQuery(a.Started), a.APIKeyID)
	if err != nil {
		return probeReceipt{}, "billing_pending"
	}
	var result probeReceipt
	for _, b := range rows {
		if b.UserAgent != record.Key {
			continue
		}
		if result.ProbeBillID != "" || !a.matches(b.BillingItem) {
			return probeReceipt{}, "billing_mismatch"
		}
		result = probeReceipt{ProbeBillID: b.ID, ProbeBillAt: &b.CreatedAt, ProbeBillCost: b.Cost, ProbeAccountID: b.AccountID}
	}
	if result.ProbeBillID == "" {
		return result, "billing_pending"
	}
	if !a.InferenceSucceeded {
		return result, "inference_unconfirmed"
	}
	// 只有查完整个时间窗并找到唯一账单后才允许该笔进入评分和比价。
	if a.VerifiedBillID != "" && a.VerifiedBillID != result.ProbeBillID {
		return probeReceipt{}, "billing_mismatch"
	}
	if a.VerifiedBillID == "" {
		a.VerifiedBillID = result.ProbeBillID
		record.Data = jsonData(a)
		if _, err = s.store.Update(ctx, record); err != nil {
			return probeReceipt{}, "billing_pending"
		}
	}
	return result, "ok"
}

func (s *Server) reconcileProbe(ctx context.Context, row Record, k GatewayKey) error {
	record, err := s.store.Get(ctx, probeAttemptKind, k.ProbeAttemptID)
	if err != nil {
		return err
	}
	panel, err := s.localPanel(ctx)
	if err != nil {
		return err
	}
	receipt, status := s.probeReceiptFor(ctx, panel, record)
	if status == "billing_pending" {
		return nil
	}
	// 重启可能发生在计费后、保存耗时前。以本轮尝试为准，不能沿用先前手动测速的模型或时间。
	var a probeAttempt
	if err = json.Unmarshal(record.Data, &a); err != nil {
		return err
	}
	k.ProbedModel, k.ProbedProtocol, k.ProbeSource = a.Model, a.Protocol, a.Source
	if k.ProbedAt == nil || k.ProbedAt.Before(a.Started) {
		k.ProbedAt = &a.Started
		if receipt.ProbeBillAt != nil && receipt.ProbeBillAt.After(a.Started) {
			k.ProbedAt = receipt.ProbeBillAt
		}
	}
	if status != "ok" && status != "billing_pending" {
		// 只读核账确认请求失败或账单错配后，停止该计划，避免重启恢复后重复扣费。
		k.ProbeSchedule = nil
		k.IdleStatus, k.IdleNextAt = "paused", nil
	} else if k.ProbeSchedule != nil && k.ProbeSchedule.IdleOnly {
		k.IdleStatus = status
		k.IdleNextAt = idleDueAt(k, row.CreatedAt)
	}
	k.probeReceipt, k.ProbeStatus = receipt, status
	row.Data, row.Secret = jsonData(k), nil
	if _, err = s.store.Update(ctx, row); err == nil {
		s.audit(ctx, "key.probe_reconcile", k.SiteID, k.ID, status)
	}
	return err
}
