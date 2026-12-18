import { strict as assert } from 'node:assert';
import test from 'node:test';
import { isProbeBill, probeLabel, readBillPage, sumCosts } from '../src/billing.ts';
import { beijingDate, groupSamples } from '../src/requestSamples.ts';
import { accountName, groupName } from '../src/reportDisplay.ts';
import { experience, sortGroups } from '../src/scoring.ts';

const record = (id, fields = {}) => ({
  id: String(id), model: 'm', group_id: '1', rate_multiplier: 0.1, unit: 'balance',
  duration_ms: 4000, first_token_ms: 200, cost: '0.01', ...fields,
});
const page = (n, total, ids) => ({ snapshot: 'batch-1', page: n, page_size: 20, total, items: ids.map(id => record(id)) });
const filters = { start: '2026-12-15', end: '2026-12-16', source: 'all', model: '', record: '' };

test('按账单标记识别空闲和固定补测，不根据站点、分组、账户名猜测', () => {
  const idle = record(1, { probe_source: 'idle', probe_site: 'PP', probe_group: '25' });
  const scheduled = record(2, { probe_source: 'scheduled', probe_site: 'wdlink', probe_group: '特色组', model: 'n' });
  const regular = record(3, { account_name: '补测', probe_site: 'PP', probe_group: '25' });
  const rows = [regular, idle, scheduled];
  assert.deepEqual(rows.map(isProbeBill), [false, true, true]);
  assert.deepEqual(rows.map(probeLabel), ['', '空闲补测 · PP · 外站分组 #25', '定时补测 · wdlink · 特色组']);
  assert.equal(probeLabel({ ...idle, probe_site: 'test@example.test', probe_group: 'sk-test' }), '空闲补测');
});

test('使用北京时间跨年，日期不依赖浏览器时区', () => {
  const now = Date.parse('2026-12-31T16:00:00Z');
  assert.equal(beijingDate(0, now), '2027-01-01');
  assert.equal(beijingDate(6, now), '2026-12-26');
});

test('只读取请求的一页，大于两万条时不会启动全量翻页', async () => {
  const calls = [];
  const signal = new AbortController().signal;
  const load = async (query, passed) => {
    calls.push(Object.fromEntries(query));
    assert.equal(passed, signal);
    const n = Number(query.get('page'));
    return page(n, 200_001, Array.from({length: 20}, (_, i) => 200_001 - (n - 1) * 20 - i));
  };
  const first = await readBillPage(load, filters, signal);
  assert.deepEqual(calls, [{ start_date: filters.start, end_date: filters.end, page: '1', page_size: '20' }]);
  assert.equal(first.items.length,20);
  assert.equal(first.total,200_001);
  const next = await readBillPage(load, filters, signal, 2, first.snapshot);
  assert.equal(calls.length,2);
  assert.deepEqual(calls[1], { ...calls[0], page: '2', snapshot: first.snapshot });
  assert.equal(next.items[0].id,'199981');
});

test('模型、来源与分组账单在服务端分页前筛选，补测明细保留大整数编号', async () => {
  const calls = [];
  const load = async query => {
    calls.push(Object.fromEntries(query));
    return { ...page(1,0,[]), syncing: true, models: ['m', 'm2'] };
  };
  const signal = new AbortController().signal;
  const record = '9007199254740993';
  const direct = await readBillPage(load, { ...filters, record, source: 'probes' }, signal);
  await readBillPage(load, { ...filters, record }, signal);
  await readBillPage(load, { ...filters, model: 'm + /', source: 'other' }, signal);
  const common = {start_date: filters.start, end_date: filters.end, page: '1', page_size: '20'};
  assert.deepEqual(calls, [{ ...common, record, source: 'probes' }, { ...common, record }, { ...common, model:'m + /',source:'other' }]);
  assert.equal(direct.syncing, true);
  assert.deepEqual(direct.models,['m','m2']);
});

test('快照变化、页码错位、旧接口未按要求分页及重复账单均不会作为当前页展示', async () => {
  const next = page(2, 22, [2,1]);
  for (const mismatch of [{snapshot:'changed'}, {page:3}, {page_size:500}, {items:[record(1),record(1)]}]) {
    await assert.rejects(readBillPage(async () => ({ ...next, ...mismatch }), filters, new AbortController().signal, 2, next.snapshot), /请重新查询/);
  }
  const controller = new AbortController();
  await assert.rejects(readBillPage(async () => {
    controller.abort();
    return next;
  }, filters, controller.signal, 2, next.snapshot), {name:'AbortError'});
});

test('分组保留历史倍率、模型、扣费来源，余额精确到 18 位小数', () => {
  const rows = [record(1), record(2, { group_id: '2' }), record(3, { model: 'm2' }),
    record(4, { rate_multiplier: 1 }), record(5, { unit: 'subscription' }), record(6, { cost: '0.000000000000000001' })];
  const groups = [...groupSamples(rows).values()];
  assert.equal(groups.length, 5);
  assert.equal(sumCosts(groups[0]), '0.010000000000000001');
  assert.equal(sumCosts([record(8, { cost: '9007199254740993' }), record(9)]), '9007199254740993.01');
});

test('同一上游账户的两档历史倍率分别按各自消费评分', () => {
  const rows = [0.25, 0.25, 0.25, 0.5, 0.5, 0.5].map((rate_multiplier, i) =>
    record(i, { account_id: '11', rate_multiplier }));
  const stats = [...groupSamples(rows).values()].map(group => experience(group, 'duration_ms', 10, true));
  assert.deepEqual(stats.map(({ samples, score }) => [samples, score]), [[3, 100], [3, 100]]);
});

test('临界值计入达标和较慢，单条有效耗时即可评分，无有效耗时或未读完不评分', () => {
  const rows = [1000, 2000, 2001, 8000, 8001, null, 0].map((duration_ms, i) => record(i, { duration_ms }));
  assert.deepEqual(experience(rows, 'duration_ms', 2, true),
    { score: 60, samples: 5, fast: 2, fair: 2, slow: 1, median: 2001, p95: 8001 });
  assert.equal(experience(rows, 'first_token_ms', 2, true).score, 100);
  assert.equal(experience(rows, 'duration_ms', 2, false).score, null);
  assert.equal(experience(rows.slice(0, 1), 'duration_ms', 2, true).score, 100);
  assert.equal(experience(rows.slice(5), 'duration_ms', 2, true).score, null);
  assert.equal(experience([], 'duration_ms', 2, true).score, null);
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

test('同名上游账户独立统计，用户和密钥编号不影响上游分组', () => {
  const rows = Array.from({ length: 10 }, (_, i) => record(i, {
    account_id: i < 5 ? '21' : '22', account_name: '中转', user_id: String(i), api_key_id: String(i),
    duration_ms: i < 5 ? 800 : 12_000,
  }));
  for (const scope of ['account', 'group']) {
    const groups = [...groupSamples(rows, scope).values()];
    assert.deepEqual(groups.map(group => accountName(group[0])), ['中转 (#21)', '中转 (#22)']);
    assert.deepEqual(groups.map(sumCosts), ['0.05', '0.05']);
    assert.deepEqual(groups.map(group => experience(group, 'duration_ms', 2, true).score), [100, 0]);
  }
});

test('有上游账户编号时按编号合并历史名称，缺失编号时按名称区分', () => {
  const rows = [
    record(1, { account_id: '21', account_name: '旧名' }),
    record(2, { account_id: '21', account_name: '新名', group_id: '2' }),
    record(3, { account_name: '21' }), record(4, { account_name: '旧名' }), record(5),
  ];
  assert.equal(groupSamples(rows, 'account').size, 4);
  assert.equal(groupSamples(rows).size, 5);
  assert.equal(accountName(rows[4]), '未标注上游账户');
  assert.equal(groupName(record(7, { group_name: '标准' })), '标准 (#1)');
});

test('显示名称含邮箱或调用密钥时回退到本地编号', () => {
  assert.equal(accountName(record(1, { account_id: '12', account_name: 'test@example.test' })), '上游账户 #12');
  assert.equal(groupName(record(2, { group_name: 'sk-test' })), '分组 #1');
});
