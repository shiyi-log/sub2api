import { unitLabels, type PageLoader, type RequestSample, type SampleIdentity } from './requestSamples.ts';

export type Consumption = SampleIdentity & { cost: string; count: number };

export type Bill = RequestSample & {
  probe_source?: 'idle' | 'scheduled';
  probe_site?: string;
  probe_unverified?: boolean;
  probe_group?: string;
  base_cost: number | null;
  upstream_ratio: number | null;
  billing_mode?: string;
  user_id?: string;
  api_key_id?: string;
  response_model?: string;
  created_at: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number | null;
  cache_write_tokens: number | null;
  cost: string;
};

export type BillSource = 'all' | 'probes' | 'other';

// 只认账单的补测标记，不能从账户名、模型或用量猜测。
export function isProbeBill(row: Bill) {
  return row.probe_source === 'idle' || row.probe_source === 'scheduled';
}

type BillFilters = { start: string; end: string; model: string; source: BillSource; record: string };
export const billPageSize = 20;

// 筛选由服务端在分页前完成，翻页只携带当前查询的快照，不合并浏览器中的历史数据。
export async function readBillPage(
  load: PageLoader<Bill>, filters: BillFilters, signal: AbortSignal, page = 1, snapshot = '',
) {
  const query = new URLSearchParams({
    start_date: filters.start, end_date: filters.end, page: String(page), page_size: String(billPageSize),
  });
  if (filters.model) query.set('model', filters.model);
  if (filters.source !== 'all') query.set('source', filters.source);
  if (filters.record) query.set('record', filters.record);
  if (snapshot) query.set('snapshot', snapshot);
  const data = await load(query, signal);
  signal.throwIfAborted();
  if (!data.snapshot || (snapshot && data.snapshot !== snapshot)) throw new Error('查询快照已变化，请重新查询。');
  if (data.page !== page || data.page_size !== billPageSize || !Number.isSafeInteger(data.total) || data.total < 0 ||
      !Array.isArray(data.items) || data.items.length > billPageSize || data.items.length > data.total ||
      new Set(data.items.map(row => row.id)).size !== data.items.length) {
    throw new Error('账单分页数据异常，请重新查询。');
  }
  return data;
}

export function billCount(rows: Consumption[]) {
  return rows.reduce((count, row) => count + row.count, 0);
}

export async function readConsumption(load: PageLoader<Consumption>, start: string, end: string, signal: AbortSignal) {
  const data = await load(new URLSearchParams({ start_date: start, end_date: end, aggregate: '1' }), signal);
  signal.throwIfAborted();
  // 旧服务可能返回明细页，不能把明细页当作完整汇总展示。
  if (!Array.isArray(data.items) || data.items.some(row => !Number.isSafeInteger(row.count) || row.count < 1) ||
      !Number.isSafeInteger(data.total) || billCount(data.items) !== data.total) {
    throw new Error('消费汇总笔数不一致，请重新查询。');
  }
  return data;
}

export function probeLabel(row: Bill) {
  if (!isProbeBill(row)) return '';
  const kind = row.probe_source === 'idle' ? '空闲补测' : '定时补测';
  const site = row.probe_site;
  const group = row.probe_group;
  return [kind, row.probe_unverified ? '未通过完整核验' : '', site, group && (/^\d+$/.test(group) ? `外站分组 #${group}` : group)]
    .filter(value => value && !/@|\bsk-/i.test(value)).join(' · ');
}

// 服务端已将费用规范化成最多 18 位小数，逐条用整数相加，避免浮点累计误差。
export function sumCosts(rows: Pick<Consumption, 'cost'>[]): string {
  let sum = 0n;
  for (const row of rows) {
    const [whole, decimals = ''] = row.cost.split('.');
    sum += BigInt(whole + decimals.padEnd(18, '0'));
  }
  const digits = sum.toString().padStart(19, '0');
  const fraction = digits.slice(-18).replace(/0+$/, '');
  return digits.slice(0, -18) + (fraction ? '.' + fraction : '');
}

export function totalsByUnit(rows: Consumption[]) {
  return (Object.keys(unitLabels) as Consumption['unit'][]).flatMap(unit => {
    const entries = rows.filter(row => row.unit === unit);
    return entries.length ? [{ label: unitLabels[unit], count: billCount(entries), cost: sumCosts(entries) }] : [];
  });
}
