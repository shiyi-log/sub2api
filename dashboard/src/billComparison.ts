import { isProbeBill, type Bill } from './billing.ts';
import type { PageLoader } from './requestSamples.ts';

export type ComparisonSelection = { model: string; bill: string };

// 只请求一次比价所需的备选账单和上游样本，明确指定的基准单不能用最新一笔替代。
export async function readComparison(
  load: PageLoader<Bill>, start: string, end: string, selection: ComparisonSelection, signal: AbortSignal,
) {
  const query = new URLSearchParams({ start_date: start, end_date: end, page: '1', page_size: '100', compare: '1' });
  if (selection.bill) query.set('bill', selection.bill);
  else if (selection.model) query.set('model', selection.model);
  const page = await load(query, signal);
  signal.throwIfAborted();
  if (!Array.isArray(page.items) || !Array.isArray(page.choices) || !Array.isArray(page.models)
    || typeof page.base_id !== 'string') throw new Error('比价记录格式异常，请重新查询。');
  const base = page.items.find(row => row.id === page.base_id);
  if (page.base_id && (!base || (selection.bill && base.id !== selection.bill)
    || (!selection.bill && selection.model && base.model !== selection.model))) {
    throw new Error('基准账单与查询条件不符，请重新查询。');
  }
  const model = base?.model || selection.model || page.models[0] || '';
  const models = [...new Set([model, ...page.models].filter(Boolean))];
  const matching = page.choices.filter(row => row.model === model).sort(newestFirst);
  const choices = matching.slice(0, 100);
  if (base && !choices.some(row => row.id === base.id)) choices.push(base);
  return {
    model, models, base, choices, syncing: page.syncing,
    latestProbe: matching.find(row => isProbeBill(row) && !row.probe_unverified),
    latestBusiness: matching.find(row => !isProbeBill(row)),
    results: base ? compareBills(page.items, base) : [],
  };
}

export function newestFirst(a: Bill, b: Bill) {
  return Date.parse(b.created_at) - Date.parse(a.created_at)
    || b.id.length - a.id.length || b.id.localeCompare(a.id);
}

function sameBasis(a: Bill, b: Bill) {
  if (a.probe_unverified || b.probe_unverified) return false;
  if (a.model !== b.model || (a.response_model || a.model) !== (b.response_model || b.model)
    || a.unit !== b.unit || a.billing_mode !== b.billing_mode) return false;
  // 每个补测上游独占一个本机分组。仅核对过的补测可以按相同分组倍率跨组比价。
  if (isProbeBill(a) || isProbeBill(b)) {
    return isProbeBill(a) && isProbeBill(b) && !!a.group_id && !!b.group_id && !!a.billing_mode
      && a.rate_multiplier != null && Number.isFinite(a.rate_multiplier) && a.rate_multiplier >= 0
      && a.rate_multiplier === b.rate_multiplier;
  }
  return a.group_id === b.group_id && (!!a.group_id || a.group_name === b.group_name);
}

// 先选各上游的最新记录再判断缺价，防止旧的低价替代当前未知的价格。
export function compareBills(rows: Bill[], base: Bill) {
  const latest = new Map<string, Bill>();
  if (!base.model || base.unit === 'unknown') return [];
  for (const row of rows) {
    if (!row.account_id || !sameBasis(row, base)) continue;
    const previous = latest.get(row.account_id);
    if (!previous || newestFirst(row, previous) < 0) latest.set(row.account_id, row);
  }
  const sorted = [...latest.values()].map(row => {
    const ratio = row.upstream_ratio;
    const amount = base.base_cost != null && base.base_cost > 0 && ratio != null && ratio >= 0
      ? base.base_cost * ratio : NaN;
    return { row, amount: Number.isFinite(amount) ? amount : null, rank: null as number | null };
  }).sort((a, b) => (a.amount ?? Infinity) - (b.amount ?? Infinity) || newestFirst(a.row, b.row));
  for (const [i, entry] of sorted.entries()) {
    const previous = sorted[i - 1];
    if (entry.amount !== null) entry.rank = previous?.amount === entry.amount ? previous.rank : i + 1;
  }
  return sorted;
}
