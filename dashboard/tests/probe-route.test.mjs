import { strict as assert } from 'node:assert';
import test from 'node:test';
import { manualProbeBlocked, probeRouteError, probeRouteIds } from '../src/probeRoute.ts';

test('路由只提交正整数编号，防止科学计数或大整数丢失精度时误绑', () => {
  assert.deepEqual(probeRouteIds('72', '42', '11'), { account_id: 72, group_id: 42, api_key_id: 11 });
  for (const value of ['', '0', '1e3', '1.5', '-1', '42x', '9007199254740993']) {
    assert.equal(probeRouteIds(value, '42', '11'), undefined);
    assert.equal(probeRouteIds('72', value, '11'), undefined);
    assert.equal(probeRouteIds('72', '42', value), undefined);
  }
});

test('仅开启计划且待核账或账单不符时阻止手动验证', () => {
  for (const probe_status of ['billing_pending', 'billing_mismatch']) {
    assert.equal(manualProbeBlocked({ probe_status, probe_schedule: {} }), true);
    assert.equal(manualProbeBlocked({ probe_status }), false);
  }
  for (const probe_status of ['ok', 'network', 'route_unavailable', 'billing_unavailable', undefined]) {
    assert.equal(manualProbeBlocked({ probe_status, probe_schedule: {} }), false);
  }
});

test('补测路由失败仅展示本地提示，不回显接口返回值', () => {
  assert.match(probeRouteError('probe_enabled'), /关闭定时测速/);
  assert.match(probeRouteError('probe_route_conflict'), /已经用于其他/);
  assert.match(probeRouteError('route_unavailable'), /密钥限额/);
  assert.doesNotMatch(probeRouteError('private-test-value'), /private-test-value/);
});
