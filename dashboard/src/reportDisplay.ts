import type { SampleIdentity } from './requestSamples';

export function seconds(ms: number | null) {
  return ms && ms > 0 ? (ms / 1000).toLocaleString('zh-CN', { maximumFractionDigits: 3 }) + ' s' : '—';
}

// 旧账户名称可能直接使用邮箱，遇到这类名称仅显示本地编号。
function displayName(name: string | undefined, id: string | undefined, fallback: string) {
  const label = name && !/@|\bsk-/i.test(name) ? name : '';
  if (!id) return label || `未标注${fallback}`;
  return label && label !== id ? `${label} (#${id})` : `${fallback} #${id}`;
}
export function accountName(row: Pick<SampleIdentity, 'account_name' | 'account_id'>) {
  return displayName(row.account_name, row.account_id, '上游账户');
}
export function externalSiteName(row: SampleIdentity) {
  if (row.source_site_name?.trim()) return row.source_site_name.trim();
  return '本机原生账户';
}
export function groupName(row: Pick<SampleIdentity, 'group_id' | 'group_name'>) {
  return displayName(row.group_name, row.group_id, '分组');
}
export function rate(row: SampleIdentity) {
  return row.rate_multiplier === null ? '—' : row.rate_multiplier + '×';
}
