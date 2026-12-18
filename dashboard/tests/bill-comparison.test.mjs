import { strict as assert } from 'node:assert';
import test from 'node:test';
import { compareBills, readComparison } from '../src/billComparison.ts';

const base = {
  id: '9', model: 'm', created_at: '2026-12-17T00:03:05Z', account_id: '17', group_id: '3',
  unit: 'balance', billing_mode: 'token', base_cost: 10, upstream_ratio: 1, cost: '2',
};
const other = { ...base, id: '10', account_id: '72', base_cost: 500, upstream_ratio: 0.02, cost: '100' };

test('比价只读取一次，保留最近百笔之外的指定大编号，按服务端上游样本计算', async () => {
  const oldest = { ...base, id: '9007199254740993', created_at: '2026-12-16T00:00:00Z' };
  const choices = Array.from({ length: 100 }, (_, i) => ({ ...base, id: String(100 + i), upstream_ratio: 0.001 }));
  const probe = { ...base, id: '2', probe_source: 'idle' };
  const calls = [];
  const controller = new AbortController();
  const result = await readComparison(async (query, signal) => {
    calls.push(Object.fromEntries(query));
    assert.equal(signal, controller.signal);
    return {
      base_id: oldest.id, items: [oldest, other], models: ['m', 'n'], choices: [...choices, probe, oldest],
      total: 13000, page: 1, page_size: 100, syncing: true,
    };
  }, '2026-12-16', '2026-12-17', { model: '', bill: oldest.id }, controller.signal);
  assert.deepEqual(calls, [{ start_date: '2026-12-16', end_date: '2026-12-17', page: '1', page_size: '100', compare: '1', bill: oldest.id }]);
  assert.equal(result.base, oldest);
  assert.equal(result.choices.length, 101);
  assert.equal(result.choices.at(-1), oldest);
  assert.equal(result.latestProbe, probe);
  assert.equal(result.syncing, true);
  assert.deepEqual(result.results.map(item => item.amount), [0.2, 10]);
});

test('切换模型重新请求最新一笔，指定账单丢失或错配时不得自动比价', async () => {
  const data = { base_id: base.id, items: [base, other], models: ['m', 'n'], choices: [base, other] };
  const { signal } = new AbortController();
  const result = await readComparison(async query => {
    assert.equal(query.get('model'), 'm');
    assert.equal(query.has('bill'), false);
    return data;
  }, '2026-12-17', '2026-12-17', { model: 'm', bill: '' }, signal);
  assert.equal(result.base, base);
  const lookup = (response) => readComparison(async () => response, '2026-12-17', '2026-12-17', { model: '', bill: '37' }, signal);
  const missing = await lookup({ ...data, base_id: '' });
  assert.equal(missing.base, undefined);
  assert.deepEqual(missing.results, []);
  await assert.rejects(lookup(data), /基准账单/);
  await assert.rejects(lookup({ ...data, base_id: '37' }), /基准账单/);
});

test('按同一笔请求标准费用折算，按金额排名，零价有效且同价并列', () => {
  const rows = [base, other, { ...other, account_id: '33', id: '20' }, { ...other, account_id: '45', id: '25', upstream_ratio: 0 }];
  assert.deepEqual(compareBills(rows, base).map(x => [x.amount, x.rank]), [[0,1], [0.2,2], [0.2,2], [10,4]]);
  assert.equal(compareBills(rows, other).at(-1).amount, 500);
});

test('不同模型、响应、组、扣费来源、计费模式及未知上游不混排', () => {
  const different = [{model:'n'}, {response_model:'n'}, {group_id:'1'}, {unit:'subscription'}, {billing_mode:'image'}, {account_id:''}];
  assert.deepEqual(compareBills(different.map(fields => ({ ...other, ...fields })), base), []);
  assert.deepEqual(compareBills([base], { ...base, unit:'unknown' }), []);
});

test('按时间及大整数账单编号取最新，缺价不回退、不排第一', () => {
  const latest = { ...other, id: '9007199254740993', upstream_ratio: null };
  const older = { ...other, id: '9007199254740992' };
  const early = { ...other, id: '9907199254740993', created_at: '2026-12-17T08:01:05+08:00' };
  const results = compareBills([latest, older, early, base], base);
  assert.deepEqual(results.map(x => [x.row.id, x.rank]), [['9',1], [latest.id,null]]);
  for (const cost of [null, 0, -1, undefined]) assert.equal(compareBills([other], { ...base, base_cost: cost })[0].amount, null);
});

test('相同本机倍率的补测允许跨专用分组比价，与业务账单互相隔离', () => {
  const a = { ...base, probe_source:'idle', rate_multiplier:1 };
  const b = { ...other, group_id:'42', probe_source:'scheduled', rate_multiplier:1 };
  assert.deepEqual(compareBills([base, other, a, b], a).map(item => item.row), [b, a]);
  assert.deepEqual(compareBills([a, b], base), []);
  const incompatible = [
    {probe_unverified:true}, {rate_multiplier:null}, {rate_multiplier:0.5}, {model:'n'}, {response_model:'n'},
    {unit:'subscription'}, {billing_mode:'image'}, {probe_source:'manual'}, {group_id:''},
  ];
  assert.deepEqual(compareBills(incompatible.map(fields => ({...b, ...fields})), a), []);
  assert.deepEqual(compareBills([{...b, rate_multiplier:null}], {...a, rate_multiplier:null}), []);
});
