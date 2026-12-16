import { strict as assert } from 'node:assert';
import test from 'node:test';
import { idleCandidates, eligibleIdleKey, recommendIdleKeys } from '../src/idleProbes.ts';

const sample = (id, fields = {}) => ({
  id, site: 'demo', group: 'A', model: 'm', status: 'ok', result: 'ok',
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
  const key = { enabled: true, stored_secret: true, directory_status: 'ok', status: 'active',
    protocol: 'openai_chat', directory_synced_at: new Date(now).toISOString(), models: ['m'],
    account_id: '1', site_id: 'a', group_id: '7' };
  const keys = [{...key,id:'1'}, {...key,id:'2'}, {...key,id:'3',account_id:'2'},
    {...key,id:'4',group_id:''}, {...key,id:'5',site_id:'b'}, {...key,id:'6',group_id:'8',probe_schedule:{}},
    {...key,id:'7',models:['x'],group_id:'9'}];
  assert.deepEqual(recommendIdleKeys(keys.filter(k => eligibleIdleKey(k,now)), 'm'), ['1','3','5']);
  assert.equal(eligibleIdleKey(key, now+86400001),false);
  assert.equal(eligibleIdleKey({...key, enabled:false},now),false);
});
