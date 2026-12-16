import { strict as assert } from 'node:assert';
import test from 'node:test';
import { afterScheduleSave, probeDefault, idleCandidates, eligibleIdleKey, probeBillQuery, recommendIdleKeys } from '../src/idleProbes.ts';

const sample = (id, fields = {}) => ({
  id, site: 'demo', group: 'A', model: 'm', status: 'ok', result: 'ok',
  probe_bill_id: '101', probe_bill_at: '2026-12-16T16:00:00Z',
  interval: 120, ratio: 0.1, latency: 10000, ...fields,
});

test('空闲补测按相同模型独立比较价格与完整耗时', () => {
  const rows = [sample('fast', { latency: 2500, ratio: 0.4 }), sample('cheap', { latency: 40000, ratio: 0.025 }), sample('other', { model: 'x' })];
  const rank = speed => idleCandidates(rows, 'm', 10, 0.1, speed).map(row => [row.id, row.score]);
  assert.deepEqual(rank(80), [['fast',68],['cheap',32]]);
  assert.deepEqual(rank(20), [['cheap',68],['fast',32]]);
  assert.equal(idleCandidates(rows, '', 10, 0.1, 50).length, 3);
});

test('缺价、过期、失败或暂停不得获得参考分，明确的零价仍有效', () => {
  const rows = [sample('zero', { ratio: 0 }), sample('missing', { ratio: null }), sample('expired', { latency: undefined }),
    sample('failed', { result: 'network', latency: 1 }), sample('paused', { status: 'paused' }), sample('unknown', { status: 'unavailable' })];
  assert.deepEqual(idleCandidates(rows, 'm', 10, 0.1, 50).map(row => row.score), [75,null,null,null,null,null]);
});

test('按站点、账号和分组预选一把，不选未分组密钥或已配置任务', () => {
  const now = Date.now();
  const key = { enabled: true, stored_secret: true, probe_route_ready: true, directory_status: 'ok', status: 'active',
    protocol: 'openai_chat', directory_synced_at: new Date(now).toISOString(), models: ['m'],
    account_id: '1', site_id: 'a', group_id: '7' };
  const keys = [{...key,id:'1'}, {...key,id:'2'}, {...key,id:'3',account_id:'2'},
    {...key,id:'4',group_id:''}, {...key,id:'5',site_id:'b'}, {...key,id:'6',group_id:'8',probe_schedule:{}},
    {...key,id:'7',models:['x'],group_id:'9'}];
  assert.deepEqual(recommendIdleKeys(keys.filter(k => eligibleIdleKey(k,now)), 'm'), ['1','3','5']);
  assert.equal(eligibleIdleKey(key, now+86400001),false);
  assert.equal(eligibleIdleKey({...key, enabled:false},now),false);
  assert.equal(eligibleIdleKey({...key, probe_route_ready:false},now),false);
  assert.equal(eligibleIdleKey({...key, probe_route_ready:undefined},now),false);
});

test('按账单的北京时间定位补测，跨日时保留完整大整数编号', () => {
  const record = '9007199254740993';
  assert.deepEqual(probeBillQuery(sample('ok', {probe_bill_id:record, at:'2026-12-16T15:59:59Z'})),
    {start:'2026-12-17', end:'2026-12-17', record, probe:'1'});
  assert.equal(probeBillQuery(sample('bad', {probe_bill_id:'0'})), undefined);
  assert.equal(probeBillQuery(sample('bad', {probe_bill_at:'invalid'})), undefined);
});

test('历史直连记录、待核账、路由异常和账单不符均不得获得补测参考分', () => {
  const rows = [sample('legacy', {probe_bill_id:undefined}), sample('missing', {probe_bill_at:undefined})];
  for (const status of ['route_unavailable','billing_pending','billing_mismatch','billing_unavailable']) {
    rows.push(sample(status, {status}), sample(status + '-result', {result:status}));
  }
  assert.equal(idleCandidates(rows, 'm', 10, 0.1, 50).every(row => row.score === null), true);
});

test('新增任务可预选首项，旧任务无同型号后继时须手动重选', () => {
  const choices = ['gpt-6.3-astra', 'gpt-6.3-sol'];
  assert.equal(probeDefault(false, undefined, choices), choices[0]);
  assert.equal(probeDefault(true, '', choices), '');
  assert.equal(probeDefault(true, 'gpt-6.2-sol', choices), '');
  assert.equal(probeDefault(true, choices[1], choices), choices[1]);
});

test('任务保存成功后，目录刷新异常单独提示', async () => {
  const saved = '已保存空闲补测设置。';
  assert.equal(await afterScheduleSave(saved, async () => {}), saved);
  const message = await afterScheduleSave(saved, async () => { throw new Error('离线'); });
  assert.equal(message, saved + '模型目录刷新失败，请刷新列表核对。');
});
