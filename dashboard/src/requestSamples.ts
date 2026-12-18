export const unitLabels = { balance: '余额', subscription: '订阅', unknown: '计费类型未知' };
export type SampleIdentity = {
  id: string;
  model: string;
  account_id?: string;
  account_name?: string;
  source_site_name?: string;
  group_id: string;
  group_name?: string;
  rate_multiplier: number | null;
  unit: keyof typeof unitLabels;
};
export type RequestSample = SampleIdentity & { duration_ms: number | null; first_token_ms: number | null };
export type SamplePage<Row> = {
  snapshot: string;
  read_at: string;
  items: Row[];
  page: number;
  page_size: number;
  total: number;
  models?: string[];
  syncing?: boolean;
  choices?: Row[];
  base_id?: string;
};
export type PageLoader<Row> = (query: URLSearchParams, signal: AbortSignal) => Promise<SamplePage<Row>>;

export function beijingDate(daysAgo = 0, now = Date.now()): string {
  return new Date(now + (8 - daysAgo * 24) * 3_600_000).toISOString().slice(0, 10);
}

// 上游账户同名时仍按 ID 区分。缺少 ID 的历史记录才按名称归类。
export function groupSamples<Row extends SampleIdentity>(rows: Row[], scope: 'account' | 'group' = 'group') {
  const groups = new Map<string, Row[]>();
  for (const row of rows) {
    const account = row.account_id ? ['id', row.account_id] : ['name', row.account_name || ''];
    const key = JSON.stringify(scope === 'account' ? account : [
      ...account, row.model, row.group_id || null, row.group_id ? null : row.group_name, row.rate_multiplier, row.unit,
    ]);
    const group = groups.get(key);
    if (group) group.push(row);
    else groups.set(key, [row]);
  }
  return groups;
}
