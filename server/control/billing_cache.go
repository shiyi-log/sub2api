package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"sub2api-manager/server/remote"
)

const (
	billingCacheTTL       = 30 * time.Minute
	billingCacheMaxItems  = 20_000
	billingCacheMaxBytes  = 64 << 20
	billingCacheNamespace = "sub2api-manager:local-billing:v1:"
)

type billingCacheItem struct {
	Item   remote.BillingItem `json:"item"`
	Marker string             `json:"marker,omitempty"`
}

type billingCacheData struct {
	Generation string             `json:"generation"`
	Parent     string             `json:"parent,omitempty"`
	PageSize   int                `json:"page_size"`
	Total      int                `json:"total"`
	Items      []billingCacheItem `json:"items"`
}

type billingCacheMeta struct {
	Generation string `json:"generation"`
	Parent     string `json:"parent,omitempty"`
	PageSize   int    `json:"page_size"`
	Total      int    `json:"total"`
}

func billingCacheBase(site Site, auth remote.Auth, q remote.BillingQuery) string {
	credential := sha256.Sum256([]byte(auth.Token))
	data := jsonData([]any{site.ID, site.BaseURL, hex.EncodeToString(credential[:]), q.Start, q.End, q.PageSize})
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func billingCacheKey(base, generation string) string {
	return billingCacheNamespace + base + ":" + generation + ":meta"
}

func billingCachePageKey(base, generation string, page int) string {
	return billingCacheNamespace + base + ":" + generation + ":page:" + strconv.Itoa(page)
}

func billingCacheActiveKey(base string) string {
	return billingCacheNamespace + base + ":active"
}

func billingSnapshot(base, generation string) string {
	return generation + "." + base
}

func parseBillingSnapshot(snapshot, base string) (string, bool) {
	generation, suffix, ok := strings.Cut(snapshot, ".")
	if !ok || suffix != base || len(generation) != 32 {
		return "", false
	}
	if _, err := hex.DecodeString(generation); err != nil {
		return "", false
	}
	return generation, true
}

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

func randomBillingGeneration() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func billingItems(rows []remote.BillingItem) []billingCacheItem {
	items := make([]billingCacheItem, len(rows))
	for i, row := range rows {
		items[i] = billingCacheItem{Item: row, Marker: row.ProbeMarker}
	}
	return items
}

func cachedBillingPage(data billingCacheData, base string, q remote.BillingQuery, now time.Time) billingPage {
	start := (q.Page - 1) * q.PageSize
	if start >= data.Total {
		return billingPage{
			BillingPage: remote.BillingPage{Items: []remote.BillingItem{}, Total: data.Total, Page: q.Page, PageSize: data.PageSize},
			Snapshot:    billingSnapshot(base, data.Generation), CacheID: data.Generation, CacheParent: data.Parent, ReadAt: now,
		}
	}
	end := min(start+q.PageSize, data.Total)
	expected := max(0, end-start)
	items := make([]remote.BillingItem, 0, expected)
	rows := data.Items
	if len(rows) == data.Total {
		rows = rows[start:end]
	} else if len(rows) != expected {
		rows = nil
	}
	for _, row := range rows {
		item := row.Item
		item.ProbeMarker = row.Marker
		items = append(items, item)
	}
	return billingPage{
		BillingPage: remote.BillingPage{Items: items, Total: data.Total, Page: q.Page, PageSize: data.PageSize},
		Snapshot:    billingSnapshot(base, data.Generation), CacheID: data.Generation, CacheParent: data.Parent, ReadAt: now,
	}
}

func decodeBillingCacheMeta(raw []byte, generation string, q remote.BillingQuery) (billingCacheMeta, error) {
	var meta billingCacheMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Generation != generation || meta.PageSize != q.PageSize ||
		meta.Total < 0 || meta.Total > billingCacheMaxItems {
		return billingCacheMeta{}, errors.New("账单缓存索引无效")
	}
	return meta, nil
}

func decodeBillingCacheItems(raw []byte, expected int) ([]billingCacheItem, error) {
	var items []billingCacheItem
	if json.Unmarshal(raw, &items) != nil || len(items) != expected {
		return nil, errors.New("账单缓存分页无效")
	}
	seen := make(map[string]struct{}, len(items))
	for _, row := range items {
		if row.Item.ID == "" {
			return nil, errors.New("账单缓存缺少记录编号")
		}
		if _, ok := seen[row.Item.ID]; ok {
			return nil, errors.New("账单缓存含重复记录")
		}
		seen[row.Item.ID] = struct{}{}
	}
	return items, nil
}

func readBillingCacheItems(ctx context.Context, cache *redis.Client, base string, meta billingCacheMeta, page int) ([]billingCacheItem, error) {
	start := (page - 1) * meta.PageSize
	if start >= meta.Total {
		return []billingCacheItem{}, nil
	}
	expected := min(meta.PageSize, meta.Total-start)
	raw, err := cache.Get(ctx, billingCachePageKey(base, meta.Generation, page)).Bytes()
	if err != nil {
		return nil, err
	}
	items, err := decodeBillingCacheItems(raw, expected)
	if err != nil {
		return nil, err
	}
	if !billingCachePageOrdered(items) {
		return nil, errors.New("账单缓存分页顺序无效")
	}
	return items, nil
}

func billingCachePageOrdered(items []billingCacheItem) bool {
	rows := make([]remote.BillingItem, len(items))
	for i, row := range items {
		rows[i] = row.Item
	}
	return billingRowsOrdered(rows)
}

func readFullBillingCache(ctx context.Context, cache *redis.Client, base string, meta billingCacheMeta) (billingCacheData, error) {
	data := billingCacheData{Generation: meta.Generation, Parent: meta.Parent, PageSize: meta.PageSize, Total: meta.Total}
	ids := make(map[string]struct{}, meta.Total)
	for page := 1; len(data.Items) < meta.Total; page++ {
		items, err := readBillingCacheItems(ctx, cache, base, meta, page)
		if err != nil {
			return billingCacheData{}, err
		}
		for _, row := range items {
			if _, exists := ids[row.Item.ID]; exists {
				return billingCacheData{}, errors.New("账单缓存分页含重复记录")
			}
			ids[row.Item.ID] = struct{}{}
		}
		data.Items = append(data.Items, items...)
	}
	if len(data.Items) != meta.Total || !billingCachePageOrdered(data.Items) {
		return billingCacheData{}, errors.New("账单缓存不完整")
	}
	return data, nil
}

func (d billingCacheData) metadata() billingCacheMeta {
	return billingCacheMeta{Generation: d.Generation, Parent: d.Parent, PageSize: d.PageSize, Total: d.Total}
}

func writeBillingCache(ctx context.Context, cache *redis.Client, base string, data billingCacheData) error {
	meta, err := json.Marshal(data.metadata())
	if err != nil {
		return err
	}
	encoded := [][]byte{meta}
	for start, page := 0, 1; start < data.Total; start, page = start+data.PageSize, page+1 {
		end := min(start+data.PageSize, data.Total)
		raw, encodeErr := json.Marshal(data.Items[start:end])
		if encodeErr != nil {
			return encodeErr
		}
		encoded = append(encoded, raw)
	}
	var bytes int
	for _, raw := range encoded {
		bytes += len(raw)
	}
	if bytes > billingCacheMaxBytes {
		return errors.New("账单缓存超过大小限制")
	}
	_, err = cache.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Set(ctx, billingCacheKey(base, data.Generation), meta, billingCacheTTL)
		for i, raw := range encoded[1:] {
			pipe.Set(ctx, billingCachePageKey(base, data.Generation, i+1), raw, billingCacheTTL)
		}
		return nil
	})
	return err
}

func billingItemsEqual(left, right billingCacheItem) bool {
	a, errA := json.Marshal(left)
	b, errB := json.Marshal(right)
	return errA == nil && errB == nil && string(a) == string(b)
}

func sameBillingHead(old billingCacheData, fresh []remote.BillingItem) bool {
	count := min(old.Total, old.PageSize)
	if len(fresh) != count {
		return false
	}
	for i := range fresh {
		if !billingItemsEqual(old.Items[i], billingCacheItem{Item: fresh[i], Marker: fresh[i].ProbeMarker}) {
			return false
		}
	}
	return true
}

func spliceBillingHead(old billingCacheData, fresh remote.BillingPage, generation string) (billingCacheData, bool) {
	delta := fresh.Total - old.Total
	if delta <= 0 || delta >= old.PageSize || fresh.Page != 1 || fresh.PageSize != old.PageSize ||
		len(fresh.Items) != min(fresh.Total, old.PageSize) {
		return billingCacheData{}, false
	}
	oldHead := min(old.Total, old.PageSize)
	if delta >= oldHead {
		return billingCacheData{}, false
	}
	newItems := billingItems(fresh.Items)
	overlap := min(oldHead, len(newItems)-delta)
	if overlap <= 0 || delta+overlap > len(newItems) {
		return billingCacheData{}, false
	}
	for i := 0; i < overlap; i++ {
		if !billingItemsEqual(old.Items[i], newItems[delta+i]) {
			return billingCacheData{}, false
		}
	}
	items := make([]billingCacheItem, 0, fresh.Total)
	items = append(items, newItems...)
	items = append(items, old.Items[overlap:]...)
	if len(items) != fresh.Total {
		return billingCacheData{}, false
	}
	return billingCacheData{Generation: generation, Parent: old.Generation, PageSize: old.PageSize, Total: fresh.Total, Items: items}, true
}

func (s *Server) readCachedBillingPage(ctx context.Context, panel localPanel, q remote.BillingQuery, snapshot string, now time.Time) (billingPage, bool, error) {
	cache := s.currentBillingCache()
	if cache == nil {
		return billingPage{}, false, nil
	}
	base := billingCacheBase(panel.site, panel.auth, q)
	generation, ok := parseBillingSnapshot(snapshot, base)
	if q.Page == 1 || !ok {
		return billingPage{}, false, nil
	}
	raw, err := cache.Get(ctx, billingCacheKey(base, generation)).Bytes()
	if err == nil {
		meta, decodeErr := decodeBillingCacheMeta(raw, generation, q)
		if decodeErr != nil || q.Page < 1 || (q.Page-1)*q.PageSize >= meta.Total && meta.Total != 0 {
			return billingPage{}, true, issue(409, "billing_query_changed", "本地账单缓存已失效，请重新读取。")
		}
		items, readErr := readBillingCacheItems(ctx, cache, base, meta, q.Page)
		if readErr != nil {
			if errors.Is(readErr, redis.Nil) {
				return billingPage{}, false, nil
			}
			return billingPage{}, true, issue(409, "billing_query_changed", "本地账单缓存分页不完整，请重新读取。")
		}
		data := billingCacheData{Generation: meta.Generation, Parent: meta.Parent, PageSize: meta.PageSize, Total: meta.Total, Items: items}
		return cachedBillingPage(data, base, q, now), true, nil
	}
	if errors.Is(err, redis.Nil) {
		return billingPage{}, false, nil
	}
	return billingPage{}, false, nil
}

func (s *Server) readFreshCachedBilling(ctx context.Context, panel localPanel, q remote.BillingQuery, snapshot string, now time.Time) (billingPage, bool) {
	cache := s.currentBillingCache()
	if cache == nil || q.Page != 1 {
		return billingPage{}, false
	}
	base := billingCacheBase(panel.site, panel.auth, q)
	if snapshot != "" {
		if _, valid := parseBillingSnapshot(snapshot, base); !valid {
			return billingPage{}, false
		}
	}

	// 同一进程内合并相同日期的并发缓存重建。
	s.billingRefreshMu.Lock()
	defer s.billingRefreshMu.Unlock()

	active, activeErr := cache.Get(ctx, billingCacheActiveKey(base)).Result()
	if activeErr != nil && !errors.Is(activeErr, redis.Nil) {
		return billingPage{}, false
	}
	first, err := panel.client.Billing(ctx, panel.auth, q)
	if err != nil {
		return billingPage{}, false
	}
	if first.Total > billingCacheMaxItems || first.PageSize != q.PageSize ||
		len(first.Items) != min(first.Total, q.PageSize) || !billingRowsOrdered(first.Items) {
		return billingPage{}, false
	}

	var previousMeta billingCacheMeta
	if activeErr == nil {
		if raw, getErr := cache.Get(ctx, billingCacheKey(base, active)).Bytes(); getErr == nil {
			previousMeta, _ = decodeBillingCacheMeta(raw, active, q)
		}
	}

	var data billingCacheData
	if previousMeta.Generation != "" && previousMeta.Total == first.Total {
		previousHead, headErr := readBillingCacheItems(ctx, cache, base, previousMeta, 1)
		previous := billingCacheData{
			Generation: previousMeta.Generation, Parent: previousMeta.Parent,
			PageSize: previousMeta.PageSize, Total: previousMeta.Total, Items: previousHead,
		}
		if headErr == nil && sameBillingHead(previous, first.Items) {
			data = billingCacheData{
				Generation: previousMeta.Generation, Parent: previousMeta.Parent,
				PageSize: previousMeta.PageSize, Total: previousMeta.Total, Items: billingItems(first.Items),
			}
		}
	}
	if data.Generation == "" && previousMeta.Generation != "" {
		previous, readErr := readFullBillingCache(ctx, cache, base, previousMeta)
		if readErr != nil {
			previousMeta = billingCacheMeta{}
		} else {
			generation, generationErr := randomBillingGeneration()
			if generationErr == nil {
				if merged, ok := spliceBillingHead(previous, first, generation); ok {
					data = merged
				}
			}
		}
	}
	if data.Generation == "" {
		data, err = buildBillingCache(ctx, panel, q, first)
		if err != nil {
			return billingPage{}, false
		}
	}
	if previousMeta.Generation != data.Generation {
		if writeErr := writeBillingCache(ctx, cache, base, data); writeErr != nil {
			return billingPage{}, false
		}
	}
	if cache.Set(ctx, billingCacheActiveKey(base), data.Generation, billingCacheTTL).Err() != nil {
		return billingPage{}, false
	}
	return cachedBillingPage(data, base, q, now), true
}

func buildBillingCache(ctx context.Context, panel localPanel, q remote.BillingQuery, first remote.BillingPage) (billingCacheData, error) {
	if first.Total < 0 || first.Total > billingCacheMaxItems || first.PageSize != q.PageSize ||
		len(first.Items) != min(first.Total, q.PageSize) {
		return billingCacheData{}, errors.New("账单首页不完整")
	}
	items := billingItems(first.Items)
	for page := 2; len(items) < first.Total; page++ {
		query := q
		query.Page = page
		result, err := panel.client.Billing(ctx, panel.auth, query)
		if err != nil || result.Total != first.Total || result.PageSize != q.PageSize || result.Page != page ||
			len(result.Items) != min(q.PageSize, first.Total-len(items)) {
			return billingCacheData{}, errors.New("账单分页期间发生变化")
		}
		items = append(items, billingItems(result.Items)...)
	}
	ids := make(map[string]struct{}, len(items))
	for _, row := range items {
		if row.Item.ID == "" {
			return billingCacheData{}, errors.New("账单缺少记录编号")
		}
		if _, exists := ids[row.Item.ID]; exists {
			return billingCacheData{}, errors.New("账单分页含重复记录")
		}
		ids[row.Item.ID] = struct{}{}
	}
	for i := 1; i < len(items); i++ {
		before, current := items[i-1].Item, items[i].Item
		if current.CreatedAt.After(before.CreatedAt) {
			return billingCacheData{}, errors.New("账单分页排序不一致")
		}
		if current.CreatedAt.Equal(before.CreatedAt) {
			beforeID, beforeErr := strconv.ParseInt(before.ID, 10, 64)
			currentID, currentErr := strconv.ParseInt(current.ID, 10, 64)
			if beforeErr != nil || currentErr != nil || currentID >= beforeID {
				return billingCacheData{}, errors.New("账单分页编号顺序不一致")
			}
		}
	}
	generation, err := randomBillingGeneration()
	if err != nil {
		return billingCacheData{}, err
	}
	return billingCacheData{Generation: generation, PageSize: q.PageSize, Total: first.Total, Items: items}, nil
}

func billingRowsOrdered(rows []remote.BillingItem) bool {
	for i := 1; i < len(rows); i++ {
		before, current := rows[i-1], rows[i]
		if current.CreatedAt.After(before.CreatedAt) {
			return false
		}
		if current.CreatedAt.Equal(before.CreatedAt) {
			beforeID, beforeErr := strconv.ParseInt(before.ID, 10, 64)
			currentID, currentErr := strconv.ParseInt(current.ID, 10, 64)
			if beforeErr != nil || currentErr != nil || currentID >= beforeID {
				return false
			}
		}
	}
	return true
}

func (s *Server) directBillingPage(ctx context.Context, panel localPanel, q remote.BillingQuery, snapshot string, now time.Time) (billingPage, error) {
	data, err := panel.client.Billing(ctx, panel.auth, q)
	if err != nil {
		return billingPage{}, err
	}
	if err := s.labelProbeBills(ctx, panel.site.ID, data.Items); err != nil {
		return billingPage{}, err
	}
	return billingPage{BillingPage: data, Snapshot: snapshot, ReadAt: now}, nil
}
