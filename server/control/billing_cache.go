package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"sub2api-manager/server/remote"
)

const billingHotWindow = 5 * time.Minute
const billingBatch = 500

func (s *Server) SetBillingCache(client *redis.Client) {
	s.billingCacheMu.Lock()
	s.billingCache = client
	s.billingCacheMu.Unlock()
}

func (s *Server) currentBillingCache() *redis.Client {
	s.billingCacheMu.RLock()
	defer s.billingCacheMu.RUnlock()
	return s.billingCache
}

// 站点重绑、地址或凭证变更后，从新来源独立同步，不能沿用旧授权的数据。
func (p localPanel) billingScope() string {
	key := sha256.Sum256(jsonData([]string{p.site.ID, p.site.BaseURL, p.auth.Token}))
	return hex.EncodeToString(key[:])
}

type storedBill struct {
	ID        string             `json:"id"`
	CreatedAt time.Time          `json:"created_at"`
	Item      remote.BillingItem `json:"item"`
	Marker    string             `json:"marker"`
}

func stored(item remote.BillingItem) storedBill {
	// PostgreSQL 的文本时间会四舍五入，驱动参数则截断到微秒，统一精度以免首页首条越过快照边界。
	return storedBill{item.ID, item.CreatedAt.Truncate(time.Microsecond), item, item.ProbeMarker}
}

const billingColumns = " AS b(id bigint, created_at timestamptz, item jsonb, marker text)"

func (s *Server) saveArchived(ctx context.Context, p localPanel, rows []storedBill) error {
	if len(rows) == 0 {
		return nil
	}
	_, err := s.store.db.ExecContext(ctx, `
  INSERT INTO manager_billing_records AS old (site_id,credential_hash,id,created_at,item,marker)
  SELECT $1,$2,id,created_at,item,marker FROM jsonb_to_recordset($3::jsonb)`+billingColumns+`
  ORDER BY id
  ON CONFLICT (site_id,credential_hash,id) DO UPDATE
  SET created_at=EXCLUDED.created_at,item=EXCLUDED.item,marker=EXCLUDED.marker,visible=true
  WHERE NOT old.visible OR (old.created_at,old.item,old.marker) IS DISTINCT FROM (EXCLUDED.created_at,EXCLUDED.item,EXCLUDED.marker)`,
		p.site.ID, p.billingScope(), jsonData(rows))
	return err
}

func (p localPanel) hotKeys() (string, string) {
	key := "sub2api-manager:billing:v2:" + p.billingScope()
	return key + ":time", key + ":rows"
}

func (s *Server) ingestBills(ctx context.Context, p localPanel, items []remote.BillingItem, now time.Time) ([]storedBill, error) {
	hot := make([]storedBill, 0)
	var cold []storedBill
	seen := map[string]bool{}
	for _, item := range items {
		if seen[item.ID] {
			return nil, issue(409, "billing_query_changed", "账单分页重复，请刷新后重试。")
		}
		seen[item.ID] = true
		if item.CreatedAt.After(now.Add(-billingHotWindow)) {
			hot = append(hot, stored(item))
		} else {
			cold = append(cold, stored(item))
		}
	}
	if err := s.saveArchived(ctx, p, cold); err != nil {
		return nil, err
	}
	cache := s.currentBillingCache()
	if len(hot) > 0 && cache != nil {
		idx, rows := p.hotKeys()
		// 分数用原始创建时间，重复读取不会延长热数据窗口。额外保留交接时间供失败重试。
		scores := make([]redis.Z, 0, len(hot))
		values := make(map[string]any, len(hot))
		for _, row := range hot {
			scores = append(scores, redis.Z{Score: float64(row.CreatedAt.UnixMicro()), Member: row.ID})
			values[row.ID] = string(jsonData(row))
		}
		_, err := cache.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.ZAdd(ctx, idx, scores...)
			pipe.HSet(ctx, rows, values)
			pipe.Expire(ctx, idx, 2*billingHotWindow)
			pipe.Expire(ctx, rows, 2*billingHotWindow)
			return nil
		})
		if err == nil {
			return hot, nil
		}
	}
	// 缓存停用或故障时提前持久化已读记录，跨页选择的比价基准仍可按编号找回。
	if len(hot) > 0 {
		if err := s.saveArchived(ctx, p, hot); err != nil {
			return nil, err
		}
	}
	return hot, nil
}

func billingTime(t time.Time) string { return strconv.FormatInt(t.UnixMicro(), 10) }

func hotBills(ctx context.Context, cache *redis.Client, p localPanel, rng redis.ZRangeBy) ([]storedBill, []string, error) {
	idx, rows := p.hotKeys()
	ids, err := cache.ZRangeByScore(ctx, idx, &rng).Result()
	if err != nil || len(ids) == 0 {
		return nil, nil, err
	}
	values, err := cache.HMGet(ctx, rows, ids...).Result()
	if err != nil {
		return nil, nil, err
	}
	bills := make([]storedBill, 0, len(ids))
	for i, value := range values {
		var row storedBill
		raw, ok := value.(string)
		if !ok || json.Unmarshal([]byte(raw), &row) != nil || row.ID != ids[i] || row.Item.ID != row.ID || !row.Item.CreatedAt.Truncate(time.Microsecond).Equal(row.CreatedAt) {
			continue
		}
		bills = append(bills, row)
	}
	return bills, ids, nil
}

// 先提交整批再移除缓存。提交后进程退出也可以由下轮幂等重试。
func (s *Server) archiveExpired(ctx context.Context, p localPanel, now time.Time) error {
	cache := s.currentBillingCache()
	if cache == nil {
		return nil
	}
	cutoff := now.Add(-billingHotWindow)
	expired, ids, err := hotBills(ctx, cache, p, redis.ZRangeBy{Min: "-inf", Max: billingTime(cutoff), Count: billingBatch})
	if err != nil || len(ids) == 0 {
		return err
	}
	for _, row := range expired {
		if row.CreatedAt.After(cutoff) {
			return fmt.Errorf("账单缓存时间不一致")
		}
	}
	if err = s.saveArchived(ctx, p, expired); err != nil {
		return err
	}
	idx, rows := p.hotKeys()
	_, err = cache.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.ZRem(ctx, idx, ids)
		pipe.HDel(ctx, rows, ids...)
		return nil
	})
	return err
}

func (s *Server) recentBills(ctx context.Context, p localPanel, now time.Time, fresh []storedBill) []storedBill {
	cache := s.currentBillingCache()
	if cache == nil {
		return fresh
	}
	hot, _, err := hotBills(ctx, cache, p, redis.ZRangeBy{Min: "(" + billingTime(now.Add(-billingHotWindow)), Max: "+inf"})
	if err != nil {
		return fresh
	}
	seen := make(map[string]bool, len(fresh))
	for _, item := range fresh {
		seen[item.ID] = true
	}
	for _, item := range hot {
		if !seen[item.ID] {
			fresh = append(fresh, item)
		}
	}
	return fresh
}

// 请求只登记缺口，按北京时间逐日、逐页补齐。每一天在队列内至多一份。
// 大窗口不会因为最近五分钟热数据缺失而重复下载整月历史。
type billingQueue []remote.BillingQuery

func (queue *billingQueue) add(q remote.BillingQuery) {
nextDay:
	for end := q.End; end.After(q.Start) && len(*queue) < 128; end = end.AddDate(0, 0, -1) {
		for _, w := range *queue {
			if end.Equal(w.End) {
				continue nextDay
			}
		}
		*queue = append(*queue, remote.BillingQuery{Start: end.AddDate(0, 0, -1), End: end, Page: 1, PageSize: billingBatch})
	}
}

func (s *Server) fillBillingDay(ctx context.Context, p localPanel, q remote.BillingQuery, now time.Time) (bool, error) {
	page, err := upstreamBill(ctx, p, q)
	if err != nil {
		return false, err
	}
	fresh, err := s.ingestBills(ctx, p, page.Items, now)
	if err != nil {
		return false, err
	}
	if len(page.Items) == 0 || page.Page*page.PageSize >= page.Total {
		return false, nil
	}
	// 跨过热/冷分界后，已归档的账单数充足就停止。即使缓存失效，也不必再次下载已有历史。
	if q.Page == 1 || len(fresh) > 0 {
		var archived int
		if err := s.store.db.QueryRowContext(ctx, `
   SELECT count(*) FROM manager_billing_records WHERE site_id=$1 AND credential_hash=$2 AND visible
   AND created_at >= $3 AND created_at < $4 AND created_at <= $5`,
			p.site.ID, p.billingScope(), q.Start, q.End, now.Add(-billingHotWindow)).Scan(&archived); err != nil {
			return false, err
		}
		hot := len(fresh)
		if len(fresh) > 0 {
			hot += (q.Page - 1) * q.PageSize
		}
		if archived+hot >= page.Total {
			return false, nil
		}
	}
	return true, nil
}

func (s *Server) runBillingWorker(ctx context.Context) {
	if s.localBillingURL == "" {
		return
	}
	var queue billingQueue
	var nextLive, nextHistory time.Time
	var scope string
	step := func(ctx context.Context) error {
		now := time.Now().UTC()
		p, err := s.localPanel(ctx)
		if err != nil {
			return err
		}
		if current := p.billingScope(); current != scope {
			scope = current
			nextLive, nextHistory = time.Time{}, time.Time{}
			queue = nil
		}
		if err = s.archiveExpired(ctx, p, now); err != nil && ctx.Err() == nil {
			slog.Warn("账单缓存转存延迟，将从原站补齐")
		}
		day, _ := time.ParseInLocation(time.DateOnly, now.In(remote.BillingZone).Format(time.DateOnly), remote.BillingZone)
		today := remote.BillingQuery{Start: day, End: day.AddDate(0, 0, 1), Page: 1, PageSize: billingBatch}
		if !now.Before(nextLive) {
			nextLive = now.Add(15 * time.Second)
			more, err := s.fillBillingDay(ctx, p, today, now)
			if err != nil {
				return err
			}
			if more {
				before := len(queue)
				queue.add(today)
				if len(queue) > before {
					queue[before].Page = 2
				}
			}
		}
		if !now.Before(nextHistory) {
			nextHistory = now.Add(30 * time.Minute)
			queue.add(remote.BillingQuery{Start: day.AddDate(0, 0, -30), End: day})
		}
		if len(queue) == 0 {
			return nil
		}
		q := queue[0]
		queue = queue[1:]
		more, err := s.fillBillingDay(ctx, p, q, now)
		if err != nil {
			queue = append(queue, q)
			return err
		}
		if more && q.Page < 10_000 {
			q.Page++
			// 优先补当前日期，后台仍按页限速，不在同一轮取完整窗口。
			queue = append([]remote.BillingQuery{q}, queue...)
		}
		return nil
	}
	tick := func(ctx context.Context) {
		task, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		if err := step(task); err != nil && ctx.Err() == nil {
			slog.Warn("账单同步将在下轮重试", "code", asIssue(err).Code)
		}
	}
	tick(ctx)
	timer := time.NewTicker(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case q := <-s.billingWindows:
			queue.add(q)
		case <-timer.C:
			tick(ctx)
		}
	}
}

// 原站确已删除记录时，隐藏本地对应范围并在后台按页重建；保留已归档的原始副本。
func (s *Server) invalidateRange(ctx context.Context, p localPanel, q remote.BillingQuery) error {
	if cache := s.currentBillingCache(); cache != nil {
		idx, rows := p.hotKeys()
		ids, err := cache.ZRangeByScore(ctx, idx, &redis.ZRangeBy{Min: billingTime(q.Start), Max: "(" + billingTime(q.End)}).Result()
		if err == nil && len(ids) > 0 {
			if _, err = cache.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				pipe.ZRem(ctx, idx, ids)
				pipe.HDel(ctx, rows, ids...)
				return nil
			}); err != nil {
				return err
			}
		}
	}
	_, err := s.store.db.ExecContext(ctx, `
  UPDATE manager_billing_records SET visible=false
  WHERE site_id=$1 AND credential_hash=$2 AND created_at >= $3 AND created_at < $4 AND visible`,
		p.site.ID, p.billingScope(), q.Start, q.End)
	return err
}
