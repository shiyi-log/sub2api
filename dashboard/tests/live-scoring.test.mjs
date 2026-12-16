import { strict as assert } from 'node:assert';
import test from 'node:test';
import { groupCoverage, recentSamples, scoreRoutes } from '../src/scoring.ts';

const now = Date.parse('2026-12-16T00:05:00+08:00');
function row(i, fields = {}) {
  return { id: String(i), created_at: new Date(now - i * 1000).toISOString(),
    account_id: '1', group_id: '1', unit: 'balance', model: 'm', first_token_ms: 2000, duration_ms: 10000,
    upstream_ratio: 0.1, ...fields };
}
const batch = (fields = {}, count = 5) => Array.from({ length: count }, (_, i) => row(i, fields));
const score = (rows, weight = 50, scope = 'group') =>
  scoreRoutes(recentSamples(rows, now), 'first_token_ms', 2, 0.1, weight, scope);

test('跨午夜只取最近一小时，按时间和大整数 ID 降序，去重并排除未来记录', () => {
  const rows = [row(3601), row(-1), row(3599), row(1), row(1), row(2,{ created_at: 'bad' }),
    row(0,{ id: '9007199254740992' }), row(0,{ id: '9007199254740993' })];
  assert.deepEqual(recentSamples(rows, now).map(r => r.id), ['9007199254740993','9007199254740992','1','3599']);
});

test('每个账户独立截取最新 20 条，较早的低价高速样本不改变得分', () => {
  const current = batch({},20);
  const older = batch({ upstream_ratio: 0, first_token_ms: 1 },100).slice(20);
  const other = batch({ account_id: '2' }).map((r,i) => ({...r,id:String(200+i)}));
  const result = score([...older,...current,...other]);
  assert.deepEqual(result.map(g => [g.first.account_id,g.rows.length,g.stats.score]), [['1',20,50],['2',5,50]]);
  assert.equal(score([...older, ...batch({upstream_ratio:null},20)])[0].stats.score,null);
});

test('最新样本影响更大，新增慢请求或涨价会即时扣分', () => {
  const slow = { first_token_ms: 20000 };
  const expensive = { upstream_ratio: 1 };
  const current = batch();
  for (const fields of [slow,expensive]) {
    const newest = score([row(0,fields), ...current.slice(1)])[0];
    const oldest = score([...current.slice(0,4),row(4,fields)])[0];
    assert.ok(newest.stats.score < oldest.stats.score && oldest.stats.score < 50);
  }
});

test('速度优先和价格优先得到不同的排名，同名不同模型、不同分组互相隔离', () => {
  const fast = batch({first_token_ms:500, upstream_ratio:0.4});
  const cheap = batch({account_id:'2', first_token_ms:8000, upstream_ratio:0.025}).map((r,i) => ({...r,id:String(i+10)}));
  assert.equal(score([...fast,...cheap],80)[0].first.account_id,'1');
  assert.equal(score([...fast,...cheap],20)[0].first.account_id,'2');
  const mixed = [...fast, row(7,{group_id:'2'}), row(8,{model:'other'}),row(9,{unit:'subscription'})];
  assert.equal(score(mixed).length,4);
  assert.equal(score(mixed,50,'account').length,2);
});

test('单条账单即可参与账户和分组评分，已入账补测按普通账单计分', () => {
  for (const scope of ['group', 'account']) {
    for (const bill of [row(1), row(1, { probe_source: 'idle' })]) {
      const [route] = score([bill], 50, scope);
      assert.equal(route.paired, 1);
      assert.equal(route.stats.score, 50);
    }
  }
  assert.equal(scoreRoutes([row(1, {first_token_ms:null})], 'duration_ms', 10, 0.1, 50)[0].stats.score, 50);
  const probe = row(1, {first_token_ms:null, duration_ms:2000, duration_fallback:true});
  const [route] = score([probe]);
  assert.equal(route.stats.score,50);
  assert.equal(route.stats.median,2000);
  assert.equal(route.paired,1);
  assert.equal(route.first.first_token_ms,null);
  assert.equal(score([row(1,{first_token_ms:null})])[0].stats.score,null);
  assert.deepEqual(score([{id:'probe',model:'m',account_id:'1',latency:100,ratio:0.1,score:95}]), []);
});

test('单条账单区分缺价和零价，不拼接不同账单的耗时与价格', () => {
  const missing = score(batch({upstream_ratio:null}))[0];
  assert.equal(missing.stats.score,null);
  assert.equal(missing.priceScore,null);
  assert.equal(missing.speedScore,50);
  assert.equal(score(batch({upstream_ratio:0}))[0].priceScore,100);
  assert.equal(score([row(1,{upstream_ratio:0})])[0].stats.score,75);
  assert.equal(score([row(1,{upstream_ratio:null})])[0].stats.score,null);
  assert.equal(score([row(1,{first_token_ms:0})])[0].stats.score,null);
  const incomplete = [row(5,{first_token_ms:0}),row(6,{upstream_ratio:null})];
  assert.equal(score(incomplete)[0].stats.score,null);
  assert.equal(score([...incomplete,row(7)])[0].stats.score,50);
  assert.equal(scoreRoutes(batch(), 'duration_ms', 10, 0.1, 50)[0].stats.score,50);
});

const directory = [
  { id: '1', name: '同名', status: 'active', platform: 'openai' },
  { id: '9007199254740992', name: '同名', status: 'active', platform: 'openai' },
  { id: '9007199254740993', name: '停用组', status: 'inactive', platform: 'openai' },
];

test('全部分组动态参与，空记录、同名、停用和超大编号均按原始编号补齐', () => {
  const routes = score([]);
  const coverage = groupCoverage(routes, [...directory, directory[1]]);
  assert.deepEqual(coverage.pending, directory);
  assert.equal(coverage.total, 3);
  assert.equal(coverage.scored, 0);
  assert.equal(routes.length, 0);
  assert.equal(groupCoverage(routes, directory.slice(1)).total, 2);
});

test('同组不同账户、模型和计费方式保留独立排名，按组只计一次，筛选后补齐未出现的组', () => {
  const rows = [...batch(), ...batch({account_id:'2'}).map((r,i) => ({...r,id:String(10+i)})),
    row(40, {unit:'subscription'}), row(41, {model:'other'}), row(42, {group_id:directory[1].id,model:'other'})];
  const routes = score(rows);
  const all = groupCoverage(routes,directory);
  assert.equal(routes.length, 5);
  assert.equal(all.scored, 2);
  assert.equal(all.total, 3);
  assert.deepEqual(all.pending, [directory[2]]);
  const filtered = groupCoverage(score(rows.filter(r=>r.model==='m')),directory);
  assert.deepEqual(filtered.pending, directory.slice(1));
  assert.equal(filtered.scored, 1);
});

test('历史分组保留评分，未标注调用仅保留排名，目录读取失败也不移除真实样本', () => {
  const routes = score([...batch({group_id:'88'}),row(14,{group_id:''})]);
  const before = structuredClone(routes);
  const all = groupCoverage(routes, directory);
  assert.equal(all.scored, 1);
  assert.equal(all.total, 4);
  assert.deepEqual(all.pending, directory);
  const fallback = groupCoverage(routes);
  assert.equal(fallback.scored, 1);
  assert.equal(fallback.total, 1);
  assert.deepEqual(fallback.pending, []);
  assert.deepEqual(routes,before);
});
