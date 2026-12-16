import { strict as assert } from 'node:assert';
import test from 'node:test';
import { beijingDate, billGroups, experience, readStatement, sortGroups, sumCosts } from '../src/billing.ts';

const record = (id, fields = {}) => ({
  id: String(id), model: 'm', group_id: '1', rate_multiplier: 0.1, unit: 'balance',
  duration_ms: 4000, first_token_ms: 200, cost: '0.01', ...fields,
});
const page = (n, total, ids) => ({ page: n, page_size: 2, total, items: ids.map(id => record(id)) });

test('使用北京时间跨年，日期不依赖浏览器时区', () => {
  const now = Date.parse('2026-12-31T16:00:00Z');
  assert.equal(beijingDate(0, now), '2027-01-01');
  assert.equal(beijingDate(6, now), '2026-12-26');
});

test('按首次读取的总数去重，翻页新增的记录留到下次读取', async () => {
  const data = [page(1, 4, [4, 3]), page(2, 5, [3, 2]), page(3, 5, [1])];
  const result = await readStatement(async n => data[n - 1], () => {}, false);
  assert.equal(result.error, undefined);
  assert.equal(result.total, 4);
  assert.deepEqual(result.rows.map(row => row.id), ['4', '3', '2', '1']);
  assert.equal(sumCosts(result.rows), '0.04');
});

test('拒绝拼接总数变化的 New API 分页序号', async () => {
  const result = await readStatement(async n => n === 1 ? page(n, 3, [1, 2]) : page(n, 4, [3, 4]), () => {}, true);
  assert.match(result.error, /变化/);
  assert.equal(result.rows.length, 2);
});

test('空账单、读到重复页和读取中断应能区分', async () => {
  assert.deepEqual(await readStatement(async n => page(n, 0, []), () => {}, false), { rows: [], total: 0 });
  const repeat = await readStatement(async n => page(n, 100, [7, 8]), () => {}, false);
  assert.match(repeat.error, /重复/);
  const failed = await readStatement(async n => {
    if (n === 2) throw new Error('限流');
    return page(n, 10, [1, 2]);
  }, () => {}, false);
  assert.equal(failed.rows.length, 2);
  assert.equal(failed.error, '限流');
});

test('分组保留历史倍率、模型、扣费来源，余额精确到 18 位小数', () => {
  const rows = [record(1), record(2, { group_id: '2' }), record(3, { model: 'm2' }),
    record(4, { rate_multiplier: 1 }), record(5, { unit: 'subscription' }), record(6, { cost: '0.000000000000000001' })];
  const groups = [...billGroups(rows).values()];
  assert.equal(groups.length, 5);
  assert.equal(sumCosts(groups[0]), '0.010000000000000001');
  assert.equal(sumCosts([record(8, { cost: '9007199254740993' }), record(9)]), '9007199254740993.01');
});

test('临界值计入达标和较慢，排除缺失耗时，样本不足或未读完不评分', () => {
  const rows = [1000, 2000, 2001, 8000, 8001, null, 0].map((duration_ms, i) => record(i, { duration_ms }));
  assert.deepEqual(experience(rows, 'duration_ms', 2, true),
    { score: 60, samples: 5, fast: 2, fair: 2, slow: 1, median: 2001, p95: 8001 });
  assert.equal(experience(rows, 'first_token_ms', 2, true).score, 100);
  assert.equal(experience(rows, 'duration_ms', 2, false).score, null);
  assert.equal(experience(rows.slice(0, 4), 'duration_ms', 2, true).score, null);
  assert.equal(experience(rows, 'duration_ms', 0.1, true).score, 0);
});

test('常用模型排在前面，分数只在相同模型中排序', () => {
  function group(model, calls, score) {
    const first = record(1, { model });
    return { first, rows: Array(calls).fill(first), stats: { score } };
  }
  const rows = [group('a', 10, 98), group('b', 1, null), group('b', 6, 0), group('b', 6, 90)];
  assert.deepEqual(sortGroups(rows).map(row => row.stats.score), [90, 0, null, 98]);
});
