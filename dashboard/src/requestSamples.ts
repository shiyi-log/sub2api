export const unitLabels = { balance: '余额', subscription: '订阅', unknown: '计费类型未知' };
export type SampleIdentity = {
  id: string;
  model: string;
  account_id?: string;
  account_name?: string;
  group_id: string;
  group_name?: string;
  rate_multiplier: number | null;
  unit: keyof typeof unitLabels;
};
export type RequestSample = SampleIdentity & { duration_ms: number | null; first_token_ms: number | null };
export type SamplePage<Row> = { snapshot: string; read_at: string; items: Row[]; page: number; page_size: number; total: number };
export type PageLoader<Row> = (query: URLSearchParams, signal: AbortSignal) => Promise<SamplePage<Row>>;
export type Statement<Row> = { rows: Row[]; total?: number; error?: string };

export function beijingDate(daysAgo = 0, now = Date.now()): string {
  return new Date(now + (8 - daysAgo * 24) * 3_600_000).toISOString().slice(0, 10);
}

export function sampleQuery(start: string, end: string, page: number, snapshot?: string) {
  const query = new URLSearchParams({ start_date: start, end_date: end, page: String(page) });
  if (page > 1 && snapshot) query.set('snapshot', snapshot);
  return query;
}

// 后续页沿用第一页的快照，按本地用量记录 ID 去重。
export async function readStatement<Row extends { id: string }>(
  load: (page: number, snapshot?: string) => Promise<SamplePage<Row>>,
  progress: (loaded: number, total: number) => void,
): Promise<Statement<Row>> {
  const rows: Row[] = [];
  const seen = new Set<string>();
  let total: number | undefined;
  let size: number | undefined;
  let snapshot: string | undefined;
  try {
    for (let page = 1; page <= 200; page++) {
      const data = await load(page, snapshot);
      if (page === 1) snapshot = data.snapshot;
      if (!snapshot || snapshot !== data.snapshot) throw new Error('查询快照已变化，请重新查询。');
      total ??= data.total;
      size ??= data.page_size;
      if (data.page !== page || data.page_size !== size || data.total < total) {
        throw new Error('翻页期间明细发生变化，请重新查询。');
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
        throw new Error('分页记录缺失或重复，请重新查询。');
      }
      if (rows.length >= 20_000) break;
    }
    throw new Error('已达单次查询 2 万条或 200 页的上限，请缩短日期范围。');
  } catch (e) {
    return { rows, total, error: e instanceof Error ? e.message : '明细读取失败' };
  }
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
