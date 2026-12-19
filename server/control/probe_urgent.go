package control

import (
	"context"
	"slices"
	"strconv"
	"time"
)

type unscoredProbe struct {
	accountID int64
	model     string
	siteID    string
	revision  string
}

const unscoredProbeInterval = 2 * time.Hour
const probeRouteCoolingAfter = 3 * time.Hour

func probeCoolingDecision(cooling bool, coolingAt, lastUsed, lastProbe *time.Time, now time.Time) (nextCooling, resumed bool) {
	if cooling {
		if coolingAt != nil && lastUsed != nil && lastUsed.After(*coolingAt) {
			return false, true
		}
		return true, false
	}
	baseline := lastUsed
	if baseline == nil {
		baseline = lastProbe
	}
	if baseline != nil && now.Sub(*baseline) >= probeRouteCoolingAfter {
		return true, false
	}
	return false, false
}

func (u unscoredProbe) eligible(k GatewayKey, now time.Time) bool {
	p := k.ProbeSchedule
	if p == nil || !p.IdleOnly || !protocolAllowed(p.Protocol) || !k.StoredSecret || !freshModels(k, now) ||
		(p.IntervalMinutes != 120 && p.IntervalMinutes != 360 && p.IntervalMinutes != 1440) ||
		!slices.Contains(k.Models, u.model) || (!p.FollowLatest && p.Model != u.model) {
		return false
	}
	switch k.ProbeStatus {
	case "billing_pending", "billing_mismatch", "paused":
		return false
	}
	// 本机核账标识与发起时间在请求前一起保存，重启或同一分钟重复执行也不能再次扣费。
	// 无匹配账单的账户最多每两小时主动请求一次，成功核账后才会进入评分和调度。
	return k.IdleStatus != "paused" && (k.ProbeStartedAt == nil || now.Sub(*k.ProbeStartedAt) >= unscoredProbeInterval)
}

// 调用方已选定未评分目标。请求派发前会再次核对联动版本，关闭开关时最多等待请求发出。
// 返回 true 表示已持久化本次尝试，即使之后网关超时或核账失败，本轮也不能再发请求。
func (s *Server) probeUnscored(ctx context.Context, keyID, model string, accountID int64) (bool, error) {
	return s.probeUnscoredTarget(ctx, keyID, unscoredProbe{accountID: accountID, model: model})
}

func (s *Server) probeUnscoredForScheduler(ctx context.Context, keyID, model string, accountID int64, siteID, revision string) (bool, error) {
	return s.probeUnscoredTarget(ctx, keyID, unscoredProbe{accountID: accountID, model: model, siteID: siteID, revision: revision})
}

func (s *Server) probeUnscoredTarget(ctx context.Context, keyID string, u unscoredProbe) (bool, error) {
	if keyID == "" || u.model == "" || u.accountID <= 0 {
		return false, nil
	}
	row, err := s.store.Get(ctx, gatewayKeyKind, keyID)
	if err != nil {
		return false, err
	}
	k, err := keyRecord(row)
	if err != nil || !u.eligible(k, time.Now()) {
		return false, err
	}
	var reserved bool
	err = s.store.withLocks(ctx, []string{"probe:" + keyID, "remote-bindings"}, func() error {
		// 与配置专属路由的加锁顺序保持一致。双向唯一，避免换绑时尝试另一个账户。
		panel, err := s.localPanel(ctx)
		if err != nil {
			return err
		}
		var unique bool
		err = s.store.db.QueryRowContext(ctx, `
			SELECT count(*)=1 AND count(*) FILTER (
			    WHERE data->>'key_id'=$3 AND data->>'account_id'=$4 AND data->>'status'='bound'
			)=1
			FROM manager_records WHERE kind=$1 AND scope=$2 AND (data->>'key_id'=$3 OR data->>'account_id'=$4)`,
			bindingKind, panel.site.ID, keyID, strconv.FormatInt(u.accountID, 10)).Scan(&unique)
		if err != nil || !unique {
			return err
		}
		reserved, err = s.runProbe(ctx, keyID, &u)
		return err
	})
	return reserved, err
}
