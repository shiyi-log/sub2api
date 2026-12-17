import { strict as assert } from 'node:assert';
import test from 'node:test';
import { billDetails, isProbeBill, probeLabel, sumCosts } from '../src/billing.ts';
import { beijingDate, groupSamples, readStatement, reusableStatement, sampleQuery } from '../src/requestSamples.ts';
import { accountName, groupName } from '../src/reportDisplay.ts';
import { experience, sortGroups } from '../src/scoring.ts';

const record = (id, fields = {}) => ({
  id: String(id), model: 'm', group_id: '1', rate_multiplier: 0.1, unit: 'balance',
  duration_ms: 4000, first_token_ms: 200, cost: '0.01', ...fields,
});
const page = (n, total, ids) => ({ snapshot: 'batch-1', page: n, page_size: 2, total, items: ids.map(id => record(id)) });

test('按账单标记筛选空闲和固定补测，不根据站点、分组、账户名猜测', () => {
  const idle = record(1, { probe_source: 'idle', probe_site: 'PP', probe_group: '25' });
  const scheduled = record(2, { probe_source: 'scheduled', probe_site: 'wdlink', probe_group: '特色组', model: 'n' });
  const regular = record(3, { account_name: '补测', probe_site: 'PP', probe_group: '25' });
  const rows = [regular, idle, scheduled];
  assert.deepEqual(rows.map(isProbeBill), [false, true, true]);
  assert.deepEqual(rows.map(probeLabel), ['', '空闲补测 · PP · 外站分组 #25', '定时补测 · wdlink · 特色组']);
  assert.deepEqual(billDetails(rows, '', 'probes', ''), [idle, scheduled]);
  assert.deepEqual(billDetails(rows, 'n', 'probes', ''), [scheduled]);
  assert.deepEqual(billDetails(rows, '', 'other', ''), [regular]);
  assert.equal(probeLabel({ ...idle, probe_site: 'test@example.test', probe_group: 'sk-test' }), '空闲补测');
});

test('补测跳转精确定位账单，汇总跳转保留同组全部记录', () => {
  const idle = record('9007199254740993', { probe_source: 'idle' });
  const another = record('9007199254740992', { probe_source: 'idle' });
  const regular = record(3);
  const rows = [idle, another, regular, record(4, { group_id: '2' })];
  assert.deepEqual(billDetails(rows, '', 'probes', idle.id), [idle]);
  assert.deepEqual(billDetails(rows, '', 'probes', regular.id), []);
  assert.deepEqual(billDetails(rows, '', 'probes', '0'), []);
  assert.deepEqual(billDetails(rows, '', 'all', regular.id), [idle, another, regular]);
  assert.deepEqual(billDetails(rows, '', 'all', ''), rows);
});

test('使用北京时间跨年，日期不依赖浏览器时区', () => {
  const now = Date.parse('2026-12-31T16:00:00Z');
  assert.equal(beijingDate(0, now), '2027-01-01');
  assert.equal(beijingDate(6, now), '2026-12-26');
});

test('按首次读取的总数去重，翻页新增的记录留到下次读取', async () => {
  const data = [page(1, 4, [4, 3]), page(2, 5, [3, 2]), page(3, 5, [1])];
  const snapshots = [];
  const result = await readStatement(async (n, snapshot) => {
    snapshots.push(snapshot);
    return data[n - 1];
  }, () => {});
  assert.equal(result.error, undefined);
  assert.equal(result.total, 4);
  assert.deepEqual(result.rows.map(row => row.id), ['4', '3', '2', '1']);
  assert.deepEqual(snapshots, [undefined, 'batch-1', 'batch-1']);
  assert.equal(sumCosts(result.rows), '0.04');
});

test('增量代际关联旧段且首屏对齐时拼接历史并报告复用数量', async () => {
  const previous = { rows: [6, 5, 4, 3, 2, 1].map(id => record(id)), total: 6, cacheId: 'generation-a' };
  const data = { ...page(1, 7, [7, 6]), cache_id: 'generation-b', cache_parent: 'generation-a' };
  const progress = [];
  const result = await readStatement(async () => data, (...values) => progress.push(values), previous);
  assert.equal(result.error, undefined);
  assert.equal(result.cacheId, 'generation-b');
  assert.equal(result.total, 7);
  assert.deepEqual(result.rows.map(row => row.id), ['7', '6', '5', '4', '3', '2', '1']);
  assert.deepEqual(progress, [[7, 7, 5]]);
});

test('相同代际可在中间页开始复用，页码和位置对齐后拼接剩余历史', async () => {
  const previous = { rows: [6, 5, 4, 3, 2, 1].map(id => record(id)), total: 6, cacheId: 'generation-a' };
  const data = [
    { ...page(1, 6, [6, 5]), cache_id: undefined },
    { ...page(2, 6, [4, 3]), cache_id: 'generation-a' },
  ];
  const progress = [];
  const result = await readStatement(async n => data[n - 1], (...values) => progress.push(values), previous);
  assert.equal(result.error, undefined);
  assert.deepEqual(result.rows.map(row => row.id), ['6', '5', '4', '3', '2', '1']);
  assert.deepEqual(progress, [[2, 6, 0], [6, 6, 2]]);
});

test('无匹配 cache_id、边界不连续或页内重复时不拼接旧段', async () => {
  const previous = { rows: [6, 5, 4, 3, 2, 1].map(id => record(id)), total: 6, cacheId: 'generation-a' };
  const scenarios = [
    ['无 cache_id', [undefined, undefined, undefined, undefined], [undefined, undefined, undefined, undefined], [[7, 6], [5, 4], [3, 2], [1]]],
    ['generation 不同', ['generation-b', 'generation-b', 'generation-b', 'generation-b'], [undefined, undefined, undefined, undefined], [[7, 6], [5, 4], [3, 2], [1]]],
    ['响应代际切换', ['generation-b', 'generation-c', 'generation-c', 'generation-c'], [undefined, undefined, undefined, undefined], [[7, 6], [5, 4], [3, 2], [1]]],
    ['旧 generation 不匹配', ['generation-b', 'generation-b', 'generation-b', 'generation-b'], ['another-generation', undefined, undefined, undefined], [[7, 6], [5, 4], [3, 2], [1]]],
    ['边界不连续', ['generation-b', 'generation-b', 'generation-b', 'generation-b'], ['generation-a', undefined, undefined, undefined], [[7, 44], [45, 46], [47, 48], [49]]],
    ['出现重复记录', [undefined, 'generation-a', 'generation-a', 'generation-a'], [undefined, undefined, undefined, undefined], [[7, 6], [6, 5], [4, 3], [2, 1]]],
  ];
  for (const [name, cacheIds, cacheParents, ids] of scenarios) {
    let calls = 0;
    const result = await readStatement(async n => {
      calls++;
      return {
        ...page(n, 7, ids[n - 1]),
        cache_id: cacheIds[n - 1],
        cache_parent: cacheParents[n - 1],
      };
    }, () => {}, previous);
    assert.equal(result.error, undefined, name);
    assert.equal(calls, 4, name);
    assert.equal(result.rows.length, 7, name);
    assert.equal(new Set(result.rows.map(row => row.id)).size, 7, name);
  }
});

test('仅同日期、同加载器且完整成功的账单可作为缓存来源', () => {
  const load = async () => page(1, 1, [1]);
  const statement = { rows: [record(1)], total: 1, cacheId: 'generation-a' };
  const completed = { statement, start: '2026-12-15', end: '2026-12-16', load };
  assert.equal(reusableStatement(completed, '2026-12-15', '2026-12-16', load), statement);
  assert.equal(reusableStatement(completed, '2026-12-14', '2026-12-16', load), undefined);
  assert.equal(reusableStatement(completed, '2026-12-15', '2026-12-16', async () => page(1, 1, [1])), undefined);
  assert.equal(reusableStatement({ ...completed, statement: { ...statement, error: '读取失败' } },
    '2026-12-15', '2026-12-16', load), undefined);
  assert.equal(reusableStatement({ ...completed, statement: { ...statement, total: 2 } },
    '2026-12-15', '2026-12-16', load), undefined);
});

test('缓存拼接不能绕过单次 2 万条上限', async () => {
  const previous = {
    rows: Array.from({ length: 20_000 }, (_, index) => record(20_000 - index)),
    total: 20_000,
    cacheId: 'generation-a',
  };
  let calls = 0;
  const result = await readStatement(async n => {
    calls++;
    const ids = Array.from({ length: 500 }, (_, index) => 20_001 - (n - 1) * 500 - index);
    return { ...page(n, 20_001, ids), page_size: 500, cache_id: 'generation-a' };
  }, () => {}, previous);
  assert.match(result.error, /2 万条/);
  assert.equal(result.rows.length, 20_000);
  assert.equal(calls, 40);
});

test('删除明细导致总数下降时停止翻页', async () => {
  const result = await readStatement(async n => n === 1 ? page(n, 3, [1, 2]) : page(n, 2, [3, 4]), () => {});
  assert.match(result.error, /变化/);
  assert.equal(result.rows.length, 2);
});

test('空账单、读到重复页和读取中断应能区分', async () => {
  assert.deepEqual(await readStatement(async n => page(n, 0, []), () => {}), { rows: [], total: 0 });
  const repeat = await readStatement(async n => page(n, 100, [7, 8]), () => {});
  assert.match(repeat.error, /重复/);
  const failed = await readStatement(async n => {
    if (n === 2) throw new Error('限流');
    return page(n, 10, [1, 2]);
  }, () => {});
  assert.equal(failed.rows.length, 2);
  assert.equal(failed.error, '限流');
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

test('查询快照变化时不拼接新旧页，也不对不完整的记录评分', async () => {
  const result = await readStatement(async n => ({ ...page(n, 4, [2*n-1, 2*n]), snapshot: String(n) }), () => {});
  assert.match(result.error, /查询快照/);
  assert.equal(result.rows.length, 2);
});

test('页码漂移时不使用已缓存的历史段', async () => {
  const previous = { rows: [4, 3, 2, 1].map(id => record(id)), total: 4, cacheId: 'generation-a' };
  const result = await readStatement(async n => {
    const data = n === 1
      ? page(1, 4, [4, 3])
      : { ...page(3, 4, [2, 1]), cache_id: 'generation-a' };
    return data;
  }, () => {}, previous);
  assert.match(result.error, /变化/);
  assert.equal(result.rows.length, 2);
});

test('仅按本地日期和页码查询，后续页使用同一快照', async () => {
  const queries = [];
  await readStatement(async (n, snapshot) => {
    queries.push(Object.fromEntries(sampleQuery('2026-12-15', '2026-12-16', n, snapshot)));
    return page(n, 3, n === 1 ? [3, 2] : [1]);
  }, () => {});
  assert.deepEqual(queries, [
    { start_date: '2026-12-15', end_date: '2026-12-16', page: '1' },
    { start_date: '2026-12-15', end_date: '2026-12-16', page: '2', snapshot: 'batch-1' },
  ]);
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
