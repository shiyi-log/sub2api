import { strict as assert } from 'node:assert';
import test from 'node:test';
import { totalsByUnit, sumCosts } from '../src/billing.ts';
import { groupSamples, readStatement } from '../src/requestSamples.ts';

function entry(id, unit, cost, account_id = '7', rate_multiplier = 1) {
  return { id, unit, cost, account_id, account_name: '同名', group_id: '5', rate_multiplier, model: 'sample' };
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

test('跨页重复记录只计一次，汇总与按分组核对的账单相等', async () => {
  const pages = [['1','2'],['2','3'],['4']];
  const statement = await readStatement(async page => ({
    snapshot:'fixed',page,page_size:2,total:page === 1 ? 4 : 5,
    items:pages[page-1].map(id=>entry(id,'balance','0.10', id==='3'?'8':'7')),
  }),()=>{});
  assert.equal(statement.error, undefined);
  const result=totalsByUnit(statement.rows)[0];
  assert.equal(result.count,4);
  assert.equal(result.cost,'0.4');
  const grouped=[...groupSamples(statement.rows).values()].map(rows=>({cost:sumCosts(rows)}));
  assert.equal(sumCosts(grouped),result.cost);
});
