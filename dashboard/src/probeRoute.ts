export function manualProbeBlocked(key: { probe_schedule?: unknown; probe_status?: string }) {
  return !!key.probe_schedule && (key.probe_status === 'billing_pending' || key.probe_status === 'billing_mismatch');
}

// 路由编号须作为 JSON 整数提交，不能把超出精度的输入舍入成另一个上游。
export function probeRouteIds(account: string, group: string, key: string) {
  if (![account, group, key].every(id => /^[1-9]\d*$/.test(id) && Number.isSafeInteger(Number(id)))) return;
  return { account_id: Number(account), group_id: Number(group), api_key_id: Number(key) };
}

export function probeRouteError(code: string) {
  switch (code) {
    case 'probe_enabled': return '请关闭定时测速后再修改路由。';
    case 'probe_route_conflict': return '上游账户、分组或密钥已经用于其他补测路由。';
    case 'route_unavailable': return '路由校验失败，请检查三个编号、本机绑定、分组设置、密钥限额和读取权限。';
    default: return '未能确认操作结果，请刷新密钥列表核对。';
  }
}
