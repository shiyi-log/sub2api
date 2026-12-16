import type { RequestSample } from './requestSamples';

export type Metric = 'duration_ms' | 'first_token_ms';
export const minimumSamples = 5;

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
