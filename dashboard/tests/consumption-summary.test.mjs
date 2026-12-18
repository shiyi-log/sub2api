import { strict as assert } from 'node:assert';
import test from 'node:test';
import { readConsumption, totalsByUnit, sumCosts } from '../src/billing.ts';
import { groupSamples } from '../src/requestSamples.ts';

function entry(id, unit, cost, account_id = '7', rate_multiplier = 1) {
  return { id, unit, cost, count: 1, account_id, account_name: '同名', group_id: '5', rate_multiplier, model: 'sample' };
}

test('消费汇总独立计算，精确区分余额、订阅及未知计费', () => {
  const rows = [
    entry('1', 'balance', '0.1'), entry('2', 'balance', '0.000000000000000001','7',0.5),
    entry('3','subscription','0.2'), entry('4','unknown','0','8'),
  ];
  assert.deepEqual(totalsByUnit(rows), [
    { label: '余额', count: 2, cost: '0.100000000000000001' },
    { label: '订阅', count: 1, cost: '0.2' },
    { label: '计费类型未知', count: 1, cost: '0' },
  ]);
  assert.equal(groupSamples(rows,'account').size,2);
  assert.equal(groupSamples(rows).size,4);
  assert.deepEqual(totalsByUnit([]),[]);
});

test('汇总只请求一次聚合接口，按实际笔数累加并保留部分同步标识', async () => {
  const rows = [
    { ...entry('1','balance','0.000000000000000001'), count: 22_999 },
    { ...entry('2','balance','0.10','8'), count: 3 },
  ];
  const calls = [];
  const summary = await readConsumption(async query => {
    calls.push(Object.fromEntries(query));
    return { total: 23_002, items: rows, syncing: true };
  }, '2026-12-15', '2026-12-16', new AbortController().signal);
  assert.deepEqual(calls,[{start_date:'2026-12-15',end_date:'2026-12-16',aggregate:'1'}]);
  assert.equal(summary.syncing,true);
  const result=totalsByUnit(summary.items)[0];
  assert.equal(result.count,23_002);
  assert.equal(result.cost,'0.100000000000000001');
  const grouped=[...groupSamples(summary.items).values()].map(rows=>({cost:sumCosts(rows)}));
  assert.equal(sumCosts(grouped),result.cost);
});

test('汇总拒绝缺少笔数的旧明细页或笔数合计不一致的结果', async () => {
  for (const count of [undefined,0,2]) {
    const load = async () => ({total:1,items:[{...entry('1','balance','0.1'),count}]});
    await assert.rejects(readConsumption(load,'2026-12-15','2026-12-16',new AbortController().signal), /笔数不一致/);
  }
});
