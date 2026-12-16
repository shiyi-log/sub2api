import { unitLabels, type RequestSample, type SampleIdentity } from './requestSamples.ts';

export type Consumption = SampleIdentity & { cost: string };

export type Bill = RequestSample & {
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
