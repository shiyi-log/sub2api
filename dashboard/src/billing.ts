import { groupSamples, unitLabels, type RequestSample, type SampleIdentity } from './requestSamples.ts';

export type Consumption = SampleIdentity & { cost: string };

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

export function billDetails(rows: Bill[], model: string, source: BillSource, record: string) {
  const matches = rows.filter(row => {
    if (model && row.model !== model) return false;
    return source === 'all' || (source === 'probes') === isProbeBill(row);
  });
  if (!record) return matches;
  // 从补测结果进入时只定位本次调用，消费汇总仍按分组展开。
  if (source === 'probes') return matches.filter(row => row.id === record);
  return [...groupSamples(matches).values()].find(group => group.some(row => row.id === record)) ?? [];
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
    return entries.length ? [{ label: unitLabels[unit], count: entries.length, cost: sumCosts(entries) }] : [];
  });
}
