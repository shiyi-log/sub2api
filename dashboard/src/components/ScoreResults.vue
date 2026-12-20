<script setup lang="ts">
import { computed, shallowRef, watch } from 'vue';
import { Button, Card } from '@vben-core/shadcn-ui';
import { unitLabels } from '../requestSamples';
import { minimumSamples, rankingAccounts, samplesForAccountModels, scoreGroupDirectory, scoreRoutes, type LiveSample, type Metric, type ScoreGroup } from '../scoring';
import IdleProbeResults from './IdleProbeResults.vue';
import ScoreScheduler from './ScoreScheduler.vue';
import { accountName, externalSiteName, groupName, seconds } from '../reportDisplay';

const props = defineProps<{ rows: LiveSample[]; ready: boolean; directory?: ScoreGroup[]; directoryFailure: string }>();
const model = shallowRef('');
const scope = shallowRef<'group' | 'account'>('group');
const metric = shallowRef<Metric>('first_token_ms');
const target = shallowRef(2);
const priceTarget = shallowRef(0.1);
const speedWeight = shallowRef(50);
const selectedGroup = shallowRef('');
const models = computed(() => [...new Set(props.rows.map(row => row.model))].sort());
const selected = computed(() => model.value === '*'
  ? samplesForAccountModels(props.rows, metric.value)
  : props.rows.filter(row => !model.value || row.model === model.value));
const allGroups = computed(() => scoreRoutes(selected.value, metric.value, target.value, priceTarget.value, speedWeight.value, scope.value));
const groups = computed(() => allGroups.value.filter(group => {
  if (scope.value !== 'group' || !selectedGroup.value) return true;
  return (group.first.group_id || `name:${group.first.group_name || ''}`) === selectedGroup.value;
}));
const ranked = computed(() => groups.value.filter(group => group.stats.score !== null).length);
const groupDirectory = computed(() => scope.value === 'group' ? scoreGroupDirectory(allGroups.value, props.directory) : []);
const filteredDirectory = computed(() => scope.value === 'group' && selectedGroup.value
  ? props.directory?.filter(group => group.id === selectedGroup.value)
  : props.directory);
const coverage = computed(() => filteredDirectory.value && rankingAccounts(groups.value, filteredDirectory.value, scope.value));
const directoryNames = computed(() => new Map(props.directory?.map(group => [group.id, group.name])));
const clock = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', timeStyle: 'medium', hour12: false });
const probeTime = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', dateStyle: 'short', timeStyle: 'medium', hour12: false });
const schedulerState = shallowRef<{ enabled: boolean; status: string; checked?: string; policy: { interval_seconds?: number; adjust_load: boolean }; targets: { id: string; priority: number; load: number | null; last_change?: string; last_score?: number }[] | null; decisions: { id: string; samples: number; score?: number; before: number; priority: number; load?: number | null; next_load?: number | null; reason: string }[] | null }>();
const schedulerHistory = computed(() => {
  const state = schedulerState.value;
  if (!state?.enabled || !state.targets) return [];
  const decisions = new Map(state.decisions?.map(item => [item.id, item]));
  return state.targets.filter(target => target.last_change || decisions.has(target.id)).map(target => ({ target, item: decisions.get(target.id) }));
});
const schedulerNames = computed(() => {
  const names = new Map(props.rows.map(row => [row.account_id, accountName(row)]));
  for (const group of props.directory ?? []) {
    for (const account of group.accounts ?? []) {
      names.set(account.id, accountName({ account_id: account.id, account_name: account.name }));
    }
  }
  return names;
});
watch(groupDirectory, list => {
  if (selectedGroup.value && !list.some(group => group.id === selectedGroup.value)) selectedGroup.value = '';
});
function schedulerLoadText(item: { load?: number | null; next_load?: number | null }, target: { load: number | null }) {
  const base = target.load ? `默认（${target.load}）` : '沿用并发数';
  return `${item.load ?? base} → ${item.next_load ?? base}`;
}
function schedulerInterval(value?: number) {
  return value && value >= 5 ? value : 60;
}

watch(metric, value => { target.value = value === 'duration_ms' ? 10 : 2; });

function ratio(value: number | null) {
  return value === null ? '缺少价格' : Number(value.toPrecision(4)) + '×';
}
function label(row: LiveSample) {
  const name = directoryNames.value.get(row.group_id);
  return groupName({ group_id: row.group_id, group_name: name || row.group_name });
}
</script>

<template>
  <div class="score-results">
    <Card class="section-card">
      <div class="filters">
        <label class="field">请求模型
          <select v-model="model">
            <option value="">全部模型</option>
            <option value="*">按账户模型评分</option>
            <option v-if="model && model !== '*' && !models.includes(model)" :value="model">{{ model }}（暂无新记录）</option>
            <option v-for="name in models" :key="name">{{ name }}</option>
          </select>
        </label>
        <label class="field">速度依据
          <select v-model="metric"><option value="first_token_ms">首 Token 耗时</option><option value="duration_ms">总耗时</option></select>
        </label>
        <label class="field">目标耗时
          <select v-model="target"><option v-for="n in [0.5, 1, 2, 3, 5, 10, 15, 20, 30, 60]" :key="n" :value="n">{{ n }} 秒</option></select>
        </label>
        <label class="field">目标价格
          <select v-model="priceTarget"><option v-for="n in [0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5]" :key="n" :value="n">{{ n }}× 标准价</option></select>
        </label>
        <label class="weight">
          <span><b>速度 {{ speedWeight }}%</b><b>价格 {{ 100 - speedWeight }}%</b></span>
          <input v-model.number="speedWeight" type="range" aria-label="速度权重" min="10" max="90" step="5" />
        </label>
      </div>
    </Card>

    <ScoreScheduler :rows="rows" :show-history="false" :policy="{ model, metric, target, price: priceTarget, speed: speedWeight }" @state-change="schedulerState = $event" />
    <Card class="table-card">
      <header class="section-heading">
        <div>
          <h2>实时排名
            <span v-if="coverage && ready" class="tag">{{ coverage.scored }} / {{ coverage.total }} 个账户可评分</span>
            <span v-else-if="coverage" class="tag">{{ coverage.total }} 个账户 · 等待读取样本</span>
            <span v-else class="tag">{{ ranked }} / {{ groups.length }} 项可评分</span>
          </h2>
          <p v-if="coverage && ready" class="hint">
            {{ groups.length }} 个排名项 · {{ coverage.missing }} 个账户暂无匹配调用<template v-if="coverage.incomplete"> · {{ coverage.incomplete }} 个账户样本不完整</template>。
            账户按编号去重，{{ scope === 'group' ? '按分组、模型和计费方式分别排名。' : '同一模型内按综合分排序。' }}
          </p>
          <p v-else-if="!coverage" class="hint">{{ directoryFailure || '正在读取账户目录…' }}</p>
          <p v-if="scope === 'group' && selectedGroup" role="status" class="hint">仅显示分组 #{{ selectedGroup }} 的排名项</p>
        </div>
        <div class="tabs">
          <button type="button" :aria-pressed="scope === 'group'" @click="scope = 'group'">按分组</button>
          <button type="button" :aria-pressed="scope === 'account'" @click="scope = 'account'">按账户</button>
        </div>
      </header>
      <div v-if="groups.length || coverage?.pending.length" class="table-scroll ranking-scroll" tabindex="0" role="region" aria-label="实时排名账户列表">
        <table class="data-table">
          <thead><tr>
            <th>模型 / 上游账户 / 外部网站 / 分组</th><th v-if="scope === 'group'">计费</th>
            <th>综合分</th><th>速度分</th><th>价格分</th>
            <th>中位耗时 / P95</th><th>上游相对价</th><th>有效 / 总样本</th><th>最新调用（北京时间）</th>
          </tr></thead>
          <tbody>
            <tr v-for="group in groups" :key="group.key" :data-account-id="group.first.account_id">
              <td class="wide-cell">
                <strong>{{ group.first.model }}</strong>
                <span class="subtext">{{ group.first.account_id && schedulerNames.get(group.first.account_id) || accountName(group.first) }}</span>
                <span class="subtext source-name">{{ externalSiteName(group.first) }}</span>
                <span class="subtext group-name">{{ label(group.first) }}</span>
              </td>
              <td v-if="scope === 'group'" class="small-break">
                <span>{{ unitLabels[group.first.unit] }}
                  <template v-if="directory && group.first.group_id && !directoryNames.has(group.first.group_id)"> · 不在当前目录</template>
                </span>
              </td>
              <td class="nonwrap">
                <strong v-if="group.stats.score !== null" class="total">{{ group.stats.score }}</strong>
                <span v-else class="hint">{{ group.priced === 0 ? '缺少价格' : !group.stats.samples ? '缺少耗时' : '耗时和价格未配对' }}</span>
              </td>
              <td class="metric">
                {{ group.speedScore ?? '—' }}
                <div v-if="group.speedScore !== null" class="meter"><i :style="{ width: group.speedScore + '%' }"></i></div>
              </td>
              <td class="metric">
                {{ group.priceScore ?? '—' }}
                <div v-if="group.priceScore !== null" class="meter price"><i :style="{ width: group.priceScore + '%' }"></i></div>
              </td>
              <td class="nonwrap">{{ seconds(group.stats.median) }} / {{ seconds(group.stats.p95) }}
                <span v-if="metric === 'first_token_ms' && group.rows.some(row => row.duration_fallback)" class="subtext">含非流式总耗时</span>
              </td>
              <td class="nonwrap">{{ ratio(group.ratio) }}</td>
              <td class="nonwrap">{{ group.paired }} / {{ group.rows.length }}</td>
              <td class="nonwrap">
                <template v-if="group.first.probe_valid_until">
                  <span class="tag">沿用补测</span>
                  <span class="subtext">原调用 {{ probeTime.format(new Date(group.first.created_at)) }}</span>
                  <span class="subtext">有效至 {{ probeTime.format(new Date(group.first.probe_valid_until)) }}</span>
                </template>
                <template v-else>{{ clock.format(new Date(group.first.created_at)) }}</template>
              </td>
            </tr>
            <tr v-for="entry in coverage?.pending" :key="'pending-' + entry.key" :data-account-id="entry.account.id" class="pending-account">
              <td class="wide-cell">
                <strong>{{ schedulerNames.get(entry.account.id) }}</strong>
                <span class="subtext group-name">{{ entry.groups.map(g => groupName({ group_id: g.id, group_name: g.name })).join('、') }}</span>
              </td>
              <td v-if="scope === 'group'" class="hint-cell">—</td>
              <td class="nonwrap"><span class="tag">{{ ready ? '待评分' : '等待读取' }}</span></td>
              <td colspan="6" class="hint-cell">
                <template v-if="entry.account.status === 'error'">账户异常 · </template>
                <template v-else-if="entry.account.status !== 'active' || entry.account.schedulable === false">账户已暂停 · </template>
                {{ ready ? (model === '*' ? '本轮未读到账户评分模型的匹配调用' : model ? '本轮未读到 ' + model + ' 的匹配调用' : '本轮未读到匹配调用') : '等待最新样本' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="empty">{{ ready ? '暂无符合条件的近期账单或可沿用的补测。' : '等待读取最新调用。' }}</p>
      <footer class="hint">
        <p>有 {{ minimumSamples }} 条账单同时包含有效耗时和上游相对价即可评分。非流式调用缺少首 Token 耗时时使用总耗时。两项都达到目标时综合分为 50。越快、越便宜，得分越高。</p>
        <details>
          <summary>查看计分方式和价格来源</summary>
          <p>每次调用按 100 ÷（1 + 实际值 ÷ 目标值）分别打分。速度和价格从最新一条往前，每条权重减半。20 条完整账单中，最新一条约占 50%，最近三条合计约占 87.5%。两项加权平均后按上方比例合成。中位耗时和 P95 不加权。</p>
          <p>上游相对价为账户统计费用与标准费用的比值，按新旧加权。采用本机倍率快照，不能据此确认外站实际采购价。缺失数据不补零，仅统计已出账的调用。</p>
        </details>
      </footer>
      <section v-if="schedulerState?.enabled" class="scheduler-summary" aria-label="上游调度联动状态">
        <div class="scheduler-summary-heading">
          <div><h3>上游调度联动</h3><p class="hint">每 {{ schedulerInterval(schedulerState.policy.interval_seconds) }} 秒检查 · {{ schedulerState.status }}</p></div>
          <span class="tag">{{ schedulerHistory.length }} 个账户有状态</span>
        </div>
        <ul v-if="schedulerHistory.length" class="scheduler-history">
          <li v-for="{ target, item } in schedulerHistory" :key="target.id">
            <strong>{{ schedulerNames.get(target.id) || '账户 #' + target.id }}</strong>
            <span v-if="item?.score != null">本轮 {{ item.score }} 分 · {{ item.samples }} 条有效样本</span>
            <span v-if="item?.score != null">优先级 {{ item.before }} → {{ item.priority }} · 负载因子 {{ schedulerLoadText(item, target) }}</span>
            <span>{{ item?.reason || '已应用' }}</span>
          </li>
        </ul>
        <p v-else class="hint">当前没有需要展示的联动账户状态。</p>
      </section>
    </Card>
    <Card v-if="scope === 'group'" class="section-card group-index-card">
      <header class="section-heading">
        <div>
          <h2>全部分组 <span class="tag">{{ directory ? groupDirectory.length : '已见 ' + groupDirectory.length }}</span></h2>
          <p class="hint">按分组列出远端完整账户目录及本轮排名状态，包括没有近期账单的账户。页面每 30 秒刷新，新账户会自动出现。</p>
        </div>
        <Button v-if="selectedGroup" size="sm" variant="outline" @click="selectedGroup = ''">显示全部</Button>
      </header>
      <p v-if="directoryFailure" role="status" class="hint directory-warning">{{ directoryFailure }}</p>
      <div v-if="groupDirectory.length" class="group-index" aria-label="全部分组列表">
        <section v-for="group in groupDirectory" :key="group.id" class="group-card">
          <button type="button" class="group-select"
            :aria-pressed="selectedGroup === group.id" @click="selectedGroup = selectedGroup === group.id ? '' : group.id">
            <strong>{{ group.name }} <small>#{{ group.id }}</small></strong>
            <span>{{ group.platform || '平台未知' }} · {{ group.status === 'active' ? '启用' : group.status === 'inactive' || group.status === 'disabled' ? '停用' : '状态未知' }}</span>
            <span>{{ group.accounts.length }} 个账户 · {{ group.items }} 个排名项 · {{ group.scored }} 项可评分</span>
          </button>
          <div v-if="group.accounts.length" class="group-accounts" :aria-label="`${group.name} 的全部账户`">
            <span v-for="account in group.accounts" :key="account.id" class="group-account">
              <span class="account-state" :class="{ pending: !group.scoredAccounts.has(account.id) }"></span>
              <span>{{ schedulerNames.get(account.id) }}
                <small>{{ account.status === 'active' ? account.schedulable === false ? '已暂停' : '启用' : account.status === 'error' ? '异常' : account.status || '状态未知' }}
                  · {{ !ready ? '等待读取' : group.scoredAccounts.has(account.id) ? '已评分' : group.rankedAccounts.has(account.id) ? '样本不完整' : '待评分' }}</small>
              </span>
            </span>
          </div>
          <p v-else class="group-empty">暂无关联账户</p>
        </section>
      </div>
      <p v-else class="empty">{{ directory ? '远端没有可见分组。' : '读取分组目录和调用记录后显示。' }}</p>
    </Card>
    <IdleProbeResults :model="model === '*' ? '' : model" :price-target="priceTarget" :speed-weight="speedWeight" :target="metric === 'duration_ms' ? target : 10" />
  </div>
</template>

<style scoped>
.score-results { font-variant-numeric: tabular-nums; margin-top: 12px; }
.group-index-card { margin-bottom: 12px; padding: 16px; }
.group-index-card .section-heading { margin-bottom: 10px; }
.group-index-card .section-heading h2 { margin: 0; font-size: 16px; }
.directory-warning { margin: 0 0 10px; }
.group-index { display: grid; grid-template-columns: repeat(auto-fill, minmax(220px, 1fr)); gap: 8px; max-height: 280px; overflow: auto; }
.group-card { min-width: 0; border: 1px solid var(--line); border-radius: 8px; padding: 9px 11px; }
.group-select { display: flex; flex-direction: column; align-items: flex-start; gap: 3px; width: 100%; min-width: 0; text-align: left; font-size: 12px; }
.group-empty { margin: 4px 0 0; color: var(--ink-muted); font-size: 12px; }
.group-accounts { display: flex; flex-direction: column; width: 100%; max-height: 190px; margin-top: 5px; overflow: auto; border-top: 1px solid var(--line); }
.group-account { display: flex; align-items: center; gap: 6px; padding: 3px 0; overflow-wrap: anywhere; }
.group-account small { display: block; color: var(--ink-muted); }
.account-state { flex: 0 0 7px; width: 7px; height: 7px; border-radius: 50%; background: var(--action); }
.account-state.pending { background: #a1aab5; }
.group-select[aria-pressed="true"] { color: var(--action); }
.group-index strong, .group-index span { max-width: 100%; overflow-wrap: anywhere; }
.group-index strong { font-size: 13px; }
.group-index small { color: var(--ink-muted); font-size: 11px; font-weight: 400; }
.group-index span { color: var(--ink-muted); }
.filters { display: grid; grid-template-columns: minmax(160px, 1.5fr) repeat(3, minmax(115px, 1fr)) minmax(170px, 1.4fr); gap: 16px; align-items: end; }
.filters .field, .weight { font-size: 13px; font-weight: 500; min-width: 0; }
.field select { display: block; margin-top: 7px; }
.weight span { display: flex; align-items: center; justify-content: space-between; }
.weight b:first-child { color: var(--action); }
.weight b:last-child { color: #4661ba; }
.weight input { display: block; width: 100%; margin: 7px 0 0; height: 36px; accent-color: var(--action); }
.tabs { display: flex; padding: 3px; border-radius: 8px; background: #f0f4f8; }
.tabs button { padding: 6px 12px; border-radius: 6px; font-size: 13px; color: var(--ink-muted); }
.tabs [aria-pressed="true"] { background: white; color: var(--action); font-weight: 600; box-shadow: 0 1px 3px #16334d1c; }
.total { color: var(--action); font-size: 24px; }
.metric { min-width: 90px; font-weight: 600; }
.meter { height: 5px; background: var(--line); margin-top: 6px; border-radius: 4px; }
.meter i { display: block; background: var(--action); height: 100%; border-radius: inherit; }
.price i { background: #5877cf; }
.wide-cell { overflow-wrap: anywhere; }
.source-name, .group-name { display: block; overflow-wrap: anywhere; white-space: normal; }
footer.hint { margin: 0; padding: 13px 16px; border-top: 1px solid var(--line); }
.scheduler-summary { border-top: 1px solid var(--line); padding: 16px; }
.scheduler-summary-heading { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.scheduler-summary-heading h3 { margin: 0; font-size: 16px; }
.scheduler-summary-heading p { margin: 4px 0 0; }
.scheduler-history { display: grid; grid-template-columns: repeat(auto-fit, minmax(280px, 1fr)); gap: 8px 16px; margin: 12px 0 0; padding: 0; list-style: none; }
.scheduler-history li { display: flex; flex-direction: column; gap: 2px; min-width: 0; font-size: 13px; line-height: 1.5; overflow-wrap: anywhere; }
.ranking-scroll { max-height: min(72vh, 900px); }
.ranking-scroll th { position: sticky; top: 0; z-index: 1; }
.pending-account { font-size: 13px; }
.hint-cell { color: var(--ink-muted); }
summary { cursor: pointer; color: var(--action); margin-top: 4px; }
details p { margin-top: 6px; }
@media(max-width: 1100px) { .filters { grid-template-columns: repeat(2, minmax(0, 1fr)); } .weight { grid-column: 1/-1; } }
</style>
