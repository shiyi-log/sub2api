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
  cache_id?: string;
  cache_parent?: string;
  read_at: string;
  items: Row[];
  page: number;
  page_size: number;
  total: number;
};
export type PageLoader<Row> = (query: URLSearchParams, signal: AbortSignal) => Promise<SamplePage<Row>>;
export type Statement<Row> = { rows: Row[]; total?: number; cacheId?: string; error?: string };
export type CompletedStatement<Row> = { statement: Statement<Row>; start: string; end: string; load: PageLoader<Row> };

export function reusableStatement<Row>(
  previous: CompletedStatement<Row> | undefined,
  start: string,
  end: string,
  load: PageLoader<Row>,
): Statement<Row> | undefined {
  if (!previous || previous.start !== start || previous.end !== end || previous.load !== load ||
      previous.statement.error || !previous.statement.cacheId ||
      previous.statement.total !== previous.statement.rows.length) {
    return undefined;
  }
  return previous.statement;
}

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
  progress: (loaded: number, total: number, reused?: number) => void,
  previousStatement?: Statement<Row>,
): Promise<Statement<Row>> {
  const rows: Row[] = [];
  const seen = new Set<string>();
  let total: number | undefined;
  let size: number | undefined;
  let snapshot: string | undefined;
  let cacheId: string | undefined;
  let cacheIdChanged = false;
  let duplicate = false;
  let reused = 0;
  const previousRows = !previousStatement || previousStatement.error ||
      previousStatement.total !== previousStatement.rows.length || !previousStatement.cacheId ||
      previousStatement.rows.length > 20_000
    ? undefined
    : previousStatement.rows;
  const previousIds = previousRows && new Set(previousRows.map(row => row.id));
  const previousRowsUnique = previousRows !== undefined && previousIds?.size === previousRows.length;
  try {
    for (let page = 1; page <= 200; page++) {
      const data = await load(page, snapshot);
      if (page === 1) snapshot = data.snapshot;
      if (!snapshot || snapshot !== data.snapshot) throw new Error('查询快照已变化，请重新查询。');
      total ??= data.total;
      size ??= data.page_size;
      if (data.page !== page || data.page_size !== size || data.total < total ||
          data.total < data.items.length || data.items.length > size) {
        throw new Error('翻页期间明细发生变化，请重新查询。');
      }
      if (data.cache_id) {
        if (cacheId && cacheId !== data.cache_id) cacheIdChanged = true;
        else cacheId = data.cache_id;
      }
      const previousCount = rows.length;
      const pageIds = new Set<string>();
      let pageDuplicate = false;
      for (const item of data.items) {
        if (seen.has(item.id) || pageIds.has(item.id)) {
          duplicate = true;
          pageDuplicate = true;
          continue;
        }
        pageIds.add(item.id);
        seen.add(item.id);
        rows.push(item);
        if (rows.length >= total || rows.length >= 20_000) break;
      }
      const remaining = total - rows.length;
      const sameGeneration = data.cache_id === previousStatement?.cacheId && total === previousStatement?.total;
      const delta = total - (previousStatement?.total ?? total);
      const childGeneration = page === 1 && data.cache_parent === previousStatement?.cacheId &&
        delta > 0 && delta < size && rows.length === size && rows.length === data.items.length;
      if (data.cache_id && (sameGeneration || childGeneration) && previousRows && previousRowsUnique &&
          !cacheIdChanged &&
          !duplicate && !pageDuplicate && remaining > 0 && total <= 20_000 && rows.length > 0) {
        const boundaryIndex = previousRows.findIndex(row => row.id === rows.at(-1)?.id);
        const suffix = boundaryIndex < 0 ? undefined : previousRows.slice(boundaryIndex + 1);
        const alignedChild = !childGeneration || boundaryIndex === size - delta - 1;
        if (alignedChild && suffix?.length === remaining && suffix.every(row => !seen.has(row.id)) &&
            new Set(suffix.map(row => row.id)).size === suffix.length) {
          rows.push(...suffix);
          for (const row of suffix) seen.add(row.id);
          reused = suffix.length;
        }
      }
      progress(rows.length, total, reused);
      if (rows.length === total) {
        return { rows, total, ...(!cacheIdChanged && cacheId ? { cacheId } : {}) };
      }
      if (reused) throw new Error('账单缓存边界校验未能完成读取，请重新查询。');
      if (rows.length === previousCount || page * size >= data.total) {
        throw new Error('分页记录缺失或重复，请重新查询。');
      }
      if (rows.length >= 20_000) break;
    }
    throw new Error('已达单次查询 2 万条或 200 页的上限，请缩短日期范围。');
  } catch (e) {
    return { rows, total, ...(cacheId && !cacheIdChanged ? { cacheId } : {}), error: e instanceof Error ? e.message : '明细读取失败' };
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
