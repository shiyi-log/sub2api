import type { RequestSample } from './requestSamples';

export type Metric = 'duration_ms' | 'first_token_ms';
export const minimumSamples = 1;

export function experience(rows: RequestSample[], metric: Metric, targetSeconds: number, complete: boolean) {
  const times = rows.map(row => row[metric]).filter((v): v is number => v !== null && Number.isFinite(v) && v > 0).sort((a, b) => a - b);
  const target = targetSeconds * 1000;
  const samples = times.length;
  const fast = times.filter(v => v <= target).length;
  const slow = times.filter(v => v > 4 * target).length;
  const fair = samples - fast - slow;
  const score = complete && samples >= minimumSamples && target > 0
    ? Math.round((fast + 0.5 * fair) * 100 / samples) : null;
  return {
    score, samples, fast, fair, slow,
    median: times[Math.ceil(samples * 0.5) - 1] ?? null,
    p95: times[Math.ceil(samples * 0.95) - 1] ?? null,
  };
}

// 先按请求模型的实际调用数排列，只有同模型内部才比较体验分。
export function sortGroups<T extends { first: RequestSample; rows: RequestSample[]; stats: { score: number | null } }>(groups: T[]) {
  const counts = new Map<string, number>();
  for (const { first, rows } of groups) {
    counts.set(first.model, (counts.get(first.model) ?? 0) + rows.length);
  }
  return groups.sort((a, b) => counts.get(b.first.model)! - counts.get(a.first.model)!
    || a.first.model.localeCompare(b.first.model) || (b.stats.score ?? -1) - (a.stats.score ?? -1)
    || b.rows.length - a.rows.length);
}

export type LiveSample = RequestSample & {
  duration_fallback?: boolean; created_at: string; upstream_ratio: number | null;
  probe_valid_until?: string;
};
export type LivePage = { items: LiveSample[]; read_at: string; truncated: boolean };
export type ScoreGroupAccount = { id: string; name: string; platform: string; type: string; status: string; schedulable?: boolean };
export type ScoreGroup = { id: string; name: string; status: string; platform: string; accounts: ScoreGroupAccount[] };
export type ScoreGroupSummary = ScoreGroup & { items: number; scored: number; rankedAccounts: Set<string>; scoredAccounts: Set<string> };
export const sampleLimit = 20;
export const halfLife = 1;
export const windowMs = 3_600_000;

function sampleAccountKey(row: LiveSample) {
  return row.account_id || (row.account_name ? `name:${row.account_name}` : '');
}

function scoringTime(row: LiveSample, metric: Metric) {
  return metric === 'first_token_ms' && row.duration_fallback ? row.duration_ms : row[metric];
}

function compareLatestSample(a: LiveSample, b: LiveSample) {
  const timeOrder = Date.parse(b.created_at) - Date.parse(a.created_at);
  if (timeOrder !== 0) return timeOrder;
  if (a.id.length !== b.id.length) return b.id.length - a.id.length;
  return a.id === b.id ? 0 : a.id > b.id ? -1 : 1;
}

// 与后台调度一致，每个账户选择最近一笔同时具备耗时和价格的具体模型。
export function samplesForAccountModels(items: LiveSample[], metric: Metric) {
  const latest = new Map<string, LiveSample>();
  for (const row of items) {
    const key = sampleAccountKey(row);
    const timing = scoringTime(row, metric);
    if (!key || !row.model || timing === null || !Number.isFinite(timing) || timing <= 0 ||
      row.upstream_ratio === null || !Number.isFinite(row.upstream_ratio) || row.upstream_ratio < 0) continue;
    const previous = latest.get(key);
    if (!previous || compareLatestSample(row, previous) < 0) latest.set(key, row);
  }
  const models = new Map([...latest].map(([key, row]) => [key, row.model]));
  return items.filter(row => {
    const model = models.get(sampleAccountKey(row));
    return model !== undefined && row.model === model;
  });
}

export function recentSamples(items: LiveSample[], now: number) {
  const seen = new Map<string, Set<string>>();
  return items.filter(row => {
    const age = now - Date.parse(row.created_at);
    if (!row.model || !(row.account_id || row.account_name) || !Number.isFinite(age) || age < 0) return false;
    if (row.probe_valid_until === undefined) return age <= windowMs;
    return !!row.account_id && age > windowMs && Date.parse(row.probe_valid_until) > now;
  }).sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at)
    || b.id.length - a.id.length || b.id.localeCompare(a.id)).filter(row => {
    // 先处理近一小时的账单。仅在同一账户、模型没有新账单时沿用最近一条已核验补测。
    const key = JSON.stringify([row.model, row.account_id || null, row.account_id ? null : row.account_name]);
    const ids = seen.get(key);
    if (ids && (row.probe_valid_until || ids.has(row.id))) return false;
    if (ids) ids.add(row.id);
    else seen.set(key, new Set([row.id]));
    return true;
  });
}

// 先截取最新调用，再检查数据完整性，避免较早的有效记录补位。
export function scoreRoutes(items: LiveSample[], metric: Metric, targetSeconds: number, priceTarget: number,
  speedWeight: number, scope: 'account' | 'group' = 'group') {
  const buckets = new Map<string, LiveSample[]>();
  for (const row of items) {
    const key = JSON.stringify([row.model, row.account_id || null, row.account_id ? null : row.account_name,
      ...(scope === 'group' ? [row.group_id || null, row.group_id ? null : row.group_name, row.unit] : [])]);
    const group = buckets.get(key);
    if (!group) buckets.set(key, [row]);
    else if (group.length < sampleLimit) group.push(row);
  }

  const groups = [...buckets].map(([key, rows]) => {
    const first = rows[0]!;
    let speed = 0, speedMass = 0, price = 0, priceMass = 0, ratio = 0, paired = 0, priced = 0;
    // 保留原始首 Token，只有服务端确认的非流式账单才用完整耗时代替。
    const timedRows = metric === 'first_token_ms'
      ? rows.map(row => row.duration_fallback ? { ...row, first_token_ms: row.duration_ms } : row)
      : rows;
    const stats = experience(timedRows, metric, targetSeconds, false);
    for (const [index, row] of timedRows.entries()) {
      const ms = row[metric];
      const cost = row.upstream_ratio;
      const weight = 2 ** (-index / halfLife);
      const timed = ms !== null && Number.isFinite(ms) && ms > 0;
      const known = cost !== null && Number.isFinite(cost) && cost >= 0;
      if (timed) {
        speed += weight * 100 / (1 + ms / (targetSeconds * 1000));
        speedMass += weight;
      }
      if (known) {
        price += weight * 100 / (1 + cost / priceTarget);
        ratio += weight * cost;
        priceMass += weight;
        priced++;
      }
      if (timed && known) paired++;
    }
    const speedScore = speedMass && targetSeconds > 0 ? Math.round(speed / speedMass) : null;
    const priceScore = priceMass && priceTarget > 0 ? Math.round(price / priceMass) : null;
    const score = paired >= minimumSamples && speedScore !== null && priceScore !== null
      ? Math.round((speedScore * speedWeight + priceScore * (100 - speedWeight)) / 100) : null;
    return {
      key, rows, first, stats: { ...stats, score }, speedScore, priceScore, paired, priced,
      ratio: priceMass ? ratio / priceMass : null,
    };
  });
  return sortGroups(groups);
}

// 目录决定账户总数。按分组分别补齐每个成员，按账户只补一行；真实账单保留原有模型和计费维度。
export function rankingAccounts(routes: ReturnType<typeof scoreRoutes>, directory: ScoreGroup[], scope: 'group' | 'account') {
  const covered = new Set<string>();
  const scored = new Set<string>();
  const keyOf = (group: string, account: string) => scope === 'group' ? JSON.stringify([group, account]) : account;
  for (const { first, stats } of routes) {
    if (!first.account_id) continue;
    const key = keyOf(first.group_id, first.account_id);
    covered.add(key);
    if (stats.score !== null) scored.add(key);
  }

  const accounts = new Set<string>();
  const ready = new Set<string>();
  const matched = new Set<string>();
  const pending = new Map<string, { key: string; account: ScoreGroupAccount; groups: ScoreGroup[] }>();
  for (const group of directory) {
    for (const account of group.accounts ?? []) {
      const key = keyOf(group.id, account.id);
      accounts.add(account.id);
      if (scored.has(key)) ready.add(account.id);
      if (covered.has(key)) {
        matched.add(account.id);
        continue;
      }
      const entry = pending.get(key);
      if (entry) entry.groups.push(group);
      else pending.set(key, { key, account, groups: [group] });
    }
  }
  return {
    total: accounts.size, scored: ready.size, missing: accounts.size - matched.size,
    incomplete: matched.size - ready.size, pending: [...pending.values()],
  };
}

// 保留每个已配置分组，同时按模型、账户和计费方式显示独立排名项。
export function scoreGroupDirectory(routes: ReturnType<typeof scoreRoutes>, directory?: ScoreGroup[]): ScoreGroupSummary[] {
  const groups = new Map<string, ScoreGroupSummary>();
  for (const group of directory ?? []) {
    groups.set(group.id, { ...group, accounts: group.accounts ?? [], items: 0, scored: 0, rankedAccounts: new Set(), scoredAccounts: new Set() });
  }
  for (const route of routes) {
    const id = route.first.group_id || (route.first.group_name ? `name:${route.first.group_name}` : '');
    if (!id) continue;
    let group = groups.get(id);
    if (!group) {
      group = {
        id,
        name: route.first.group_name || `分组 #${id}`,
        status: 'unknown',
        platform: '',
        accounts: [],
        items: 0,
        scored: 0,
        rankedAccounts: new Set(),
        scoredAccounts: new Set(),
      };
      groups.set(id, group);
    }
    group.items++;
    if (route.first.account_id) group.rankedAccounts.add(route.first.account_id);
    if (route.stats.score !== null) {
      group.scored++;
      if (route.first.account_id) group.scoredAccounts.add(route.first.account_id);
    }
  }
  return [...groups.values()];
}
