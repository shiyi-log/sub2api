export const unitLabels = { balance: '余额', subscription: '订阅', quota: '额度', unknown: '计费类型未知' };
export type Metric = 'duration_ms' | 'first_token_ms';
export type Bill = {
  id: string;
  model: string;
  response_model?: string;
  group_id: string;
  created_at: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number | null;
  cache_write_tokens: number | null;
  duration_ms: number | null;
  first_token_ms: number | null;
  rate_multiplier: number | null;
  unit: keyof typeof unitLabels;
  cost: string;
};
export type BillPage = { items: Bill[]; page: number; page_size: number; total: number };
export type Statement = { rows: Bill[]; total?: number; error?: string };

export function beijingDate(daysAgo = 0, now = Date.now()): string {
  return new Date(now + (8 - daysAgo * 24) * 3_600_000).toISOString().slice(0, 10);
}

// Sub2API 的记录 ID 可用于跨页去重。New API 返回分页序号，总量变化时无法可靠地拼接两页。
export async function readStatement(
  load: (page: number) => Promise<BillPage>,
  progress: (loaded: number, total: number) => void,
  isNewAPI: boolean,
): Promise<Statement> {
  const rows: Bill[] = [];
  const seen = new Set<string>();
  let total: number | undefined;
  let size: number | undefined;
  try {
    for (let page = 1; page <= 200; page++) {
      const data = await load(page);
      total ??= data.total;
      size ??= data.page_size;
      if (data.page !== page || data.page_size !== size || data.total < total || (isNewAPI && total !== data.total)) {
        throw new Error('翻页期间账单发生变化，请重新读取。');
      }
      const previous = rows.length;
      for (const item of data.items) {
        if (seen.has(item.id)) continue;
        seen.add(item.id);
        rows.push(item);
        if (rows.length >= total || rows.length >= 20_000) break;
      }
      progress(rows.length, total);
      if (rows.length === total) return { rows, total };
      if (rows.length === previous || page * size >= data.total) {
        throw new Error('远端分页缺失或重复，请重新读取。');
      }
      if (rows.length >= 20_000) break;
    }
    throw new Error('已达单账号 2 万条或 200 页的上限，请缩短日期范围。');
  } catch (e) {
    return { rows, total, error: e instanceof Error ? e.message : '账单读取失败' };
  }
}

// 服务端已将费用规范化成最多 18 位小数，逐条用整数相加，避免浮点累计误差。
export function sumCosts(rows: Bill[]): string {
  let sum = 0n;
  for (const row of rows) {
    const [whole, decimals = ''] = row.cost.split('.');
    sum += BigInt(whole + decimals.padEnd(18, '0'));
  }
  const digits = sum.toString().padStart(19, '0');
  const fraction = digits.slice(-18).replace(/0+$/, '');
  return digits.slice(0, -18) + (fraction ? '.' + fraction : '');
}

export const minimumSamples = 5;

export function experience(rows: Bill[], metric: Metric, targetSeconds: number, complete: boolean) {
  const times = rows.map(row => row[metric]).filter((v): v is number => v !== null && v > 0).sort((a, b) => a - b);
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

// 同一账号下的不同请求模型、计费分组、倍率和扣费类型不能合并成一行。
export function billGroups(rows: Bill[]) {
  const groups = new Map<string, Bill[]>();
  for (const row of rows) {
    const key = JSON.stringify([row.model, row.group_id, row.rate_multiplier, row.unit]);
    const group = groups.get(key);
    if (group) group.push(row);
    else groups.set(key, [row]);
  }
  return groups;
}

// 先按请求模型的实际调用数排列，只有同模型内部才比较体验分。
export function sortGroups<T extends { first: Bill; rows: Bill[]; stats: { score: number | null } }>(groups: T[]) {
  const counts = new Map<string, number>();
  for (const { first, rows } of groups) {
    counts.set(first.model, (counts.get(first.model) ?? 0) + rows.length);
  }
  return groups.sort((a, b) => counts.get(b.first.model)! - counts.get(a.first.model)!
    || a.first.model.localeCompare(b.first.model) || (b.stats.score ?? -1) - (a.stats.score ?? -1)
    || b.rows.length - a.rows.length);
}
