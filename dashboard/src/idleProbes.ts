import { beijingDate } from './requestSamples.ts';

export type ProbeBill = {
  probe_bill_id?: string;
  probe_bill_at?: string;
  probe_bill_cost?: string;
  probe_account_id?: string;
};

// 账单登记可能跨过北京时间零点，跳转日期只能取自账单。
export function probeBillQuery(row: ProbeBill) {
  const record = row.probe_bill_id;
  const at = Date.parse(row.probe_bill_at ?? '');
  if (!record || !/^[1-9]\d*$/.test(record) || !Number.isFinite(at)) return;
  const date = beijingDate(0, at);
  return { start: date, end: date, record, probe: '1' };
}

export const idleLabels: Record<string, string> = {
  active: '近期有调用', paused: '暂停补测', unavailable: '状态待核对', running: '补测中', waiting: '等待空闲',
  cooldown: '连续 3 小时无主动调用，补测已暂停',
  billing_pending: '只核账，不重发', billing_mismatch: '账单不符，请核对', inference_unconfirmed: '账单已记，响应待确认',
  route_unavailable: '请检查本机专用路由', billing_unavailable: '无法读取本地账单',
};

export type IdleProbe = ProbeBill & {
  id: string;
  name: string;
  site: string;
  group: string;
  ratio: number | null;
  model: string;
  interval: number;
  status: string;
  next?: string;
  at?: string;
  latency?: number;
  result?: string;
};

// 短请求只有完整响应耗时，单独比较，不代替真实调用的首 Token 耗时。
export function idleCandidates(rows: IdleProbe[], model: string, target: number, price: number, speed: number) {
  return rows.filter(row => !model || row.model === model).map(row => {
    const valid = row.result === 'ok' && !!probeBillQuery(row) && row.latency != null && row.latency >= 0
      && row.ratio != null && row.ratio >= 0 && ['ok', 'active', 'waiting'].includes(row.status);
    const score = valid
      ? Math.round(speed / (1 + row.latency! / (1000 * target)) + (100 - speed) / (1 + row.ratio! / price))
      : null;
    return { ...row, score };
  }).sort((a, b) => a.model.localeCompare(b.model) || (b.score ?? -1) - (a.score ?? -1)
    || (a.latency ?? Infinity) - (b.latency ?? Infinity) || a.id.localeCompare(b.id));
}

export type IdleKey = {
  id: string;
  name: string;
  site_id?: string;
  account_id?: string;
  group_id?: string;
  protocol?: string;
  models?: string[];
  probe_schedule?: unknown;
  probe_route_ready?: boolean;
  directory_status?: string;
  directory_synced_at?: string;
  enabled: boolean;
  stored_secret: boolean;
  expires_at?: string;
  status: string;
};

export function eligibleIdleKey(key: IdleKey, now: number) {
  const age = now - Date.parse(key.directory_synced_at ?? '');
  return key.probe_route_ready === true && !key.probe_schedule && key.enabled && key.stored_secret &&
    ['active', 'imported'].includes(key.status) && (!key.expires_at || Date.parse(key.expires_at) > now) &&
    key.directory_status === 'ok' && age >= 0 && age <= 86_400_000 && !!key.models?.length && !!key.protocol;
}

// 只在站点、账号和分组均明确时合并。未分组的导入密钥须单独勾选。
export function recommendIdleKeys(keys: IdleKey[], model: string) {
  const groups = new Map<string, string>();
  for (const key of keys) {
    if (!key.site_id || !key.account_id || !key.group_id || !key.models?.includes(model)) continue;
    const group = JSON.stringify([key.site_id, key.account_id, key.group_id]);
    if (!groups.has(group)) groups.set(group, key.id);
  }
  return [...groups.values()];
}

// 旧任务只允许使用服务端确认的同型号后继，不能自动改测列表首项。
export function probeDefault(existing: boolean, resolved: string | undefined, choices: string[]) {
  if (!existing) return choices[0] ?? '';
  return resolved && choices.includes(resolved) ? resolved : '';
}

export async function afterScheduleSave(saved: string, refresh: () => Promise<void>) {
  try {
    await refresh();
    return saved;
  } catch {
    return saved + '模型目录刷新失败，请刷新列表核对。';
  }
}
