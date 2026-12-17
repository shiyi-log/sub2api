import { isProbeBill, type Bill } from './billing.ts';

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
