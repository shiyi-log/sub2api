import { strict as assert } from 'node:assert';
import test from 'node:test';
import { rankingAccounts, recentSamples, samplesForAccountModels, scoreGroupDirectory, scoreRoutes } from '../src/scoring.ts';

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

test('只沿用服务端标记且仍有效的旧补测，保留真实时间，到期即失效', () => {
  const probe = row(7200, {probe_valid_until: new Date(now + 500).toISOString(), duration_fallback:true, first_token_ms:null});
  const invalid = [
    row(3601), row(-1, {probe_valid_until:probe.probe_valid_until}),
    row(7201, {probe_valid_until:'bad'}), row(7202, {probe_valid_until:new Date(now).toISOString()}),
    row(7203, {probe_valid_until:new Date(now - 1).toISOString()}),
    row(7204, {probe_valid_until:probe.probe_valid_until, account_id:'',account_name:'同名'}),
  ];
  assert.deepEqual(recentSamples(invalid, now), []);
  assert.deepEqual(recentSamples([...invalid,probe],now+499), [probe]);
  assert.deepEqual(recentSamples([probe],now+500), []);
  assert.equal(score([probe])[0].paired,1);
  assert.equal(score([probe])[0].first.created_at,new Date(now-7200000).toISOString());
});

test('同账户同模型优先使用近期账单，跨组也只沿用最新一条，其他账户或模型独立保留', () => {
  const valid = {probe_valid_until:new Date(now + 60000).toISOString()};
  const probe = row(7200, valid);
  const older = row(7500, {...valid,group_id:'2'});
  const otherAccount = row(1, {account_id:'2',id:probe.id});
  const otherModel = row(2, {model:'m2',id:probe.id});
  const expired = row(7000, {probe_valid_until:new Date(now).toISOString()});
  const bills = [older,probe,otherModel,otherAccount,probe,expired];
  assert.deepEqual(recentSamples(bills,now), [otherAccount,otherModel,probe]);
  const fresh = row(3600,{group_id:'2',upstream_ratio:null});
  assert.deepEqual(recentSamples([...bills,fresh],now), [otherAccount,otherModel,fresh]);
  assert.equal(score([fresh,probe])[0].stats.score,null);
});

test('每个账户独立截取最新 20 条，较早的低价高速样本不改变得分', () => {
  const current = batch({},20);
  const older = batch({ upstream_ratio: 0, first_token_ms: 1 },100).slice(20);
  const other = batch({ account_id: '2' }).map((r,i) => ({...r,id:String(200+i)}));
  const result = score([...older,...current,...other]);
  assert.deepEqual(result.map(g => [g.first.account_id,g.rows.length,g.stats.score]), [['1',20,50],['2',5,50]]);
  assert.equal(score([...older, ...batch({upstream_ratio:null},20)])[0].stats.score,null);
});

test('按账户模型模式分别保留每个账户最新的有效模型账单', () => {
  const rows = [
    row(4, { model: 'A', account_id: '1' }),
    row(2, { model: 'B', account_id: '1' }),
    row(1, { model: 'C', account_id: '2' }),
    row(0, { model: 'A', account_id: '2' }),
  ];
  assert.deepEqual(samplesForAccountModels(rows, 'first_token_ms').map(item => item.model), ['B', 'A']);
});

test('最新缺价账单不会取代账户最近一笔有效评分模型', () => {
  const rows = [
    row(3, { model: 'complete', account_id: '1' }),
    row(0, { model: 'newer-missing-price', account_id: '1', upstream_ratio: null }),
    row(1, { model: 'missing-timing', account_id: '2', first_token_ms: null }),
    row(2, { model: 'valid-fallback', account_id: '2', duration_fallback: true, first_token_ms: null }),
  ];
  assert.deepEqual(samplesForAccountModels(rows, 'first_token_ms').map(item => item.model), ['complete', 'valid-fallback']);
});

test('时刻相同按十进制账单编号长度和字典序选择最新模型', () => {
  const timestamp = new Date(now).toISOString();
  const rows = [
    row(1, { id: '9007199254740992', model: 'smaller', created_at: timestamp, account_id: '1' }),
    row(2, { id: '9007199254740993', model: 'larger', created_at: timestamp, account_id: '1' }),
    row(3, { id: '10', model: 'two-digit', created_at: timestamp, account_id: '2' }),
    row(4, { id: '9', model: 'one-digit', created_at: timestamp, account_id: '2' }),
  ];
  assert.deepEqual(samplesForAccountModels(rows, 'first_token_ms').map(item => item.model), ['larger', 'two-digit']);
});

test('非流式总耗时回退仅参与首 Token 模式的模型选择', () => {
  const rows = [
    row(1, { model: 'fallback', duration_fallback: true, first_token_ms: null, duration_ms: 1500, account_id: '1' }),
  ];
  assert.equal(samplesForAccountModels(rows, 'first_token_ms').length, 1);
  assert.equal(samplesForAccountModels(rows, 'duration_ms').length, 1);
  assert.equal(samplesForAccountModels([row(1, { model: 'no-fallback', first_token_ms: null, account_id: '1' })], 'first_token_ms').length, 0);
});

test('最新样本影响更大，新增慢请求或涨价会即时扣分', () => {
  const slow = { first_token_ms: 20000 };
  const expensive = { upstream_ratio: 1 };
  const current = batch();
  for (const fields of [slow,expensive]) {
    const newest = score([row(0,fields), ...current.slice(1)])[0];
    const oldest = score([...current.slice(0,4),row(4,fields)])[0];
    const metric = fields === slow ? 'speedScore' : 'priceScore';
    assert.deepEqual([newest[metric], oldest[metric]], [29, 49]);
    assert.deepEqual([newest.stats.score, oldest.stats.score], [40, 50]);
  }
});

test('速度和价格从最新账单逐条减半，20 条中最新一条约占一半，最近三条约占 87.5%', () => {
  const fast = {first_token_ms:500,upstream_ratio:0.025};
  const slow = {first_token_ms:8000,upstream_ratio:0.4};
  const [pair] = score([row(1,slow),row(0,fast)]);
  assert.deepEqual([pair.speedScore,pair.priceScore,pair.stats.score], [60,60,60]);
  for (const [count,expected,share] of [[1,50,0.5],[3,73,0.875]]) {
    const rows = Array.from({length:20},(_,i) => row(i,i<count ? fast : slow));
    const [route] = score(rows);
    assert.deepEqual([route.speedScore,route.priceScore,route.stats.score], [expected,expected,expected]);
    assert.ok(Math.abs((slow.upstream_ratio - route.ratio)/(slow.upstream_ratio - fast.upstream_ratio) - share) < 0.000001);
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
  { id: '1', name: '同名', status: 'active', platform: 'openai', accounts: [] },
  { id: '9007199254740992', name: '同名', status: 'active', platform: 'openai', accounts: [] },
  { id: '9007199254740993', name: '停用组', status: 'inactive', platform: 'openai', accounts: [] },
];

function member(id) {
  return { id: String(id), name: '同名账户', platform: 'openai', status: 'active', type: 'apikey' };
}

test('实时排名按全部账户统计，五组只有一组产生四个排名项，仍补齐另外五十二个账户', () => {
  let next = 0;
  const groups = [8,41,3,3,1].map((count,i) => ({...directory[0], id:String(i+1),
    accounts:Array.from({length:count},()=>member(++next))}));
  const routes = score([9,11,17,28].map(id=>row(id,{account_id:String(id),group_id:'2'})));
  for (const scope of ['group','account']) {
    const all = rankingAccounts(routes, groups, scope);
    assert.deepEqual([all.scored,all.total,all.missing,all.pending.length],[4,56,52,52]);
    assert.equal(new Set([...routes.map(r=>r.first.account_id),...all.pending.map(r=>r.account.id)]).size,56);
    assert.equal(all.pending.some(r=>r.account.id==='56'),true);
  }
  const filtered = rankingAccounts(routes,[groups[1]],'group');
  assert.deepEqual([filtered.total,filtered.pending.length],[41,37]);
  groups[1].accounts.push(member(57));
  assert.equal(rankingAccounts(routes,groups,'group').total,57);
  assert.equal(rankingAccounts([],groups,'account').pending.length,57);
});

test('多模型、计费方式和跨组共享账户按编号去重，缺价样本与无调用账户分开', () => {
  const a = member('9007199254740992'), b = member('9007199254740993');
  const groups = [{...directory[0],accounts:[a,b]}, {...directory[1],accounts:[a,b]}];
  const rows = [row(1,{account_id:a.id}), row(2,{account_id:a.id,unit:'subscription'}),
    row(3,{account_id:a.id,model:'other'}),row(4,{account_id:b.id,upstream_ratio:null})];
  const byGroup = rankingAccounts(score(rows),groups,'group');
  assert.deepEqual([byGroup.scored,byGroup.total,byGroup.missing,byGroup.incomplete],[1,2,0,1]);
  assert.deepEqual(byGroup.pending.map(r=>r.groups[0].id),[groups[1].id,groups[1].id]);
  assert.equal(rankingAccounts(score(rows,50,'account'),groups,'account').pending.length,0);
  assert.equal(rankingAccounts([],groups,'account').pending.length,2);
  const filtered = rankingAccounts(score(rows.filter(r=>r.model==='other')),groups,'account');
  assert.deepEqual(filtered.pending.map(r=>r.account.id),[b.id]);
});

test('空组、停用组和历史样本仍可查看，已移出目录的账号不占用现有账户的名额', () => {
  const groups = [{...directory[0],accounts:[member(1)]},directory[1],directory[2]];
  const routes = score([row(1,{group_id:'88',account_id:'2'}),row(2,{group_id:'',account_id:'3'})]);
  const before = structuredClone(routes);
  const all = rankingAccounts(routes,groups,'group');
  assert.deepEqual([all.total,all.scored,all.pending.length],[1,0,1]);
  assert.equal(scoreGroupDirectory(routes,[...groups,groups[0]]).length,4);
  assert.equal(scoreGroupDirectory(routes).length,1);
  assert.deepEqual(routes,before);
});

test('分组索引同时列出目录空组、无样本组和历史调用组，不修改原目录或自动扩展调度范围', () => {
  const rows = [...batch(), row(1,{group_id:'88',group_name:'历史组',account_id:'2'})];
  const routes = score(rows);
  const summary = scoreGroupDirectory(routes, directory);
  assert.deepEqual(summary.map(({id,items,scored}) => [id,items,scored]), [
    ['1',1,1], ['9007199254740992',0,0], ['9007199254740993',0,0], ['88',1,1],
  ]);
  assert.equal(directory.length,3);
  assert.equal(summary.some(group => group.id === '88'),true);
  assert.deepEqual(scoreGroupDirectory([],directory).map(({id,items}) => [id,items]),[
    ['1',0], ['9007199254740992',0], ['9007199254740993',0],
  ]);
});

test('分组目录保留 5 个以上的全部账户，近期无调用账户仍保持待评分', () => {
  const accounts = Array.from({length: 41}, (_, i) => ({
    id: String(100 + i), name: `账户${i + 1}`, platform: 'openai', type: 'oauth', status: 'active',
  }));
  const groups = [{...directory[0], accounts}];
  const indexed = scoreGroupDirectory(score([row(0,{account_id:'100'})]), groups);
  assert.equal(indexed.length, 1);
  assert.equal(indexed[0].accounts.length, 41);
  assert.equal(indexed[0].rankedAccounts.has('100'), true);
  assert.equal(indexed[0].rankedAccounts.has('140'), false);
  const updated = scoreGroupDirectory(score([row(0,{account_id:'100',upstream_ratio:null}), row(1,{account_id:'141'})]),
    [{...groups[0], accounts: [...accounts, {...accounts[0], id:'141'}]}]);
  assert.equal(updated[0].accounts.length,42);
  assert.equal(updated[0].rankedAccounts.has('100'),true);
  assert.deepEqual([...updated[0].scoredAccounts],['141']);
});
