<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, shallowRef } from 'vue';
import { Button, Card, Switch } from '@vben-core/shadcn-ui';
import { api } from '../api';
import { localTime } from '../domain';
import { accountName } from '../reportDisplay';
import { minimumSamples, type LiveSample, type Metric } from '../scoring';
import { useWork } from '../workflow';
import Feedback from './Feedback.vue';
import PanelDialog from './PanelDialog.vue';

type PriorityTier = { min: number; step: number };
type PriorityTiers = { overnight: PriorityTier; long_term: PriorityTier; ordinary: PriorityTier; self: PriorityTier };
type Policy = { model: string; metric: Metric; target: number; price: number; speed: number; adjust_load: boolean; interval_seconds: number; priority_tiers: PriorityTiers; use_concurrency_base?: boolean };
type Decision = {
  id: string; model?: string; samples: number; score?: number; cycle_eligible?: boolean; before: number; priority: number;
  load?: number | null; next_load?: number | null; reason: string; probe_valid_until?: string;
};
type Target = {
  id: string; model?: string; priority: number; load: number | null; base_load: number | null;
  last_change?: string; last_score?: number;
};
type State = {
  has_probe_routes?: boolean;
  all_accounts?: boolean;
  enabled: boolean; revision: string; status: string; checked?: string; policy: Policy;
  decisions: Decision[] | null; targets: Target[] | null;
};
type Preview = { id: string; expires_at: string; after: State };

const props = defineProps<{ rows: LiveSample[]; showHistory?: boolean; policy: Omit<Policy, 'adjust_load' | 'interval_seconds' | 'priority_tiers'> & Partial<Pick<Policy, 'interval_seconds' | 'priority_tiers'>> }>();
const emit = defineEmits<{ stateChange: [state: State | undefined] }>();
const endpoint = '/local/score-scheduler';
const defaultPriorityTiers = (): PriorityTiers => ({ overnight: { min: 0, step: 25 }, long_term: { min: 500, step: 25 }, ordinary: { min: 1000, step: 500 }, self: { min: 11000, step: 25 } });
function draftFrom(rule: Partial<Policy>) {
  const tiers = defaultPriorityTiers();
  for (const key of Object.keys(tiers) as (keyof PriorityTiers)[]) {
    const saved = rule.priority_tiers?.[key];
    if (saved && saved.step > 0) tiers[key] = { ...saved };
  }
  return { interval_seconds: displayInterval(rule.interval_seconds), priority_tiers: tiers, use_concurrency_base: rule.use_concurrency_base ?? false };
}
const draft = reactive(draftFrom(props.policy));
const edited = shallowRef(false);
const { busy, error, run } = useWork();
const state = shallowRef<State>();
const preview = shallowRef<Preview>();
const selected = shallowRef<string[]>([]);
const enabled = computed(() => state.value?.enabled === true);
const model = computed(() => props.policy.model || props.rows[0]?.model || '');
const names = computed(() => new Map(props.rows.map(row => [row.account_id, accountName(row)])));
const history = computed(() => {
  const decisions = new Map(state.value?.decisions?.map(d => [d.id, d]));
  return (state.value?.targets ?? [])
    .filter(t => t.last_change || decisions.has(t.id))
    .map(target => ({ target, item: decisions.get(target.id) }));
});
const options = computed(() => {
  const plan = preview.value?.after;
  const bases = new Map(plan?.targets?.map(t => [t.id, t.base_load]));
  return (plan?.decisions ?? []).map(item => {
    const cycleEligible = item.cycle_eligible === true;
    return {
      ...item, selectable: cycleEligible, loadText: loadChange(item, bases.get(item.id)),
    };
  });
});
let timer: number | undefined;
let seq = 0;

function applyState(data: State) {
  state.value = data;
  // 定时刷新只更新运行状态，保留用户正在编辑的草稿。
  if (data.enabled) edited.value = false;
  if (!edited.value) Object.assign(draft, draftFrom(data.policy.model ? data.policy : props.policy));
  emit('stateChange', data);
}
async function load() {
  const request = ++seq;
  const data = await api<State>(endpoint);
  if (request === seq) applyState(data);
}
function describe(rule: Policy) {
  return [rule.model === '*' ? '按各账户模型评分' : rule.model, rule.metric === 'first_token_ms' ? '首 Token' : '总耗时',
    rule.target + ' 秒', rule.price + '× 标准价', '速度 ' + rule.speed + '%', '价格 ' + (100 - rule.speed) + '%',
    rule.adjust_load ? (rule.use_concurrency_base ? '优先级和负载因子（以并发上限为基准）' : '优先级和负载因子（优先以原负载为基准）') : '仅优先级',
    '每 ' + displayInterval(rule.interval_seconds) + ' 秒'].join(' · ');
}
function displayInterval(value?: number) {
  return value && value >= 5 ? value : 60;
}
function loadChange(item: Decision, base?: number | null) {
  const fallback = base ? `默认（${base}）` : '沿用并发数';
  return `${item.load ?? fallback} → ${item.next_load ?? fallback}`;
}
function close() {
  preview.value = undefined;
  selected.value = [];
  error.value = '';
}
function showPreview() {
  return run(async () => {
    if (!model.value) throw new Error('当前没有可用于联动的模型记录。');
    if (!Number.isInteger(draft.interval_seconds) || draft.interval_seconds < 5 || draft.interval_seconds > 300) {
      throw new Error('检查间隔须为 5 至 300 秒之间的整数。');
    }
    if (Object.values(draft.priority_tiers).some(t => !Number.isInteger(t.min) || t.min < 0 || !Number.isInteger(t.step) || t.step < 1)) {
      throw new Error('请填写全部优先级区间，起点须为非负整数，步长须为正整数。');
    }
    selected.value = [];
    const plan = await api<Preview>(endpoint + '/preview', 'POST', {
      ...props.policy, ...draft, model: model.value, adjust_load: true,
    });
    if (!plan.after.policy.adjust_load) throw new Error('预览未包含负载因子，请更新管理服务后重试。');
    if (!!plan.after.policy.use_concurrency_base !== draft.use_concurrency_base) throw new Error('预览中的负载基准与所选设置不符，请刷新后重试。');
    preview.value = plan;
    selected.value = (plan.after.decisions ?? []).filter(item => item.cycle_eligible).map(item => item.id);
  });
}
function save(enable: boolean) {
  return run(async () => {
    const revision = enable ? preview.value?.after.revision : state.value?.revision;
    ++seq;
    const saved = await api<State>(endpoint, 'PUT', {
      enabled: enable, revision,
      ...(enable ? { preview_id: preview.value?.id, account_ids: selected.value } : {}),
    });
    edited.value = false;
    applyState(saved);
    close();
  });
}
function toggle(value: boolean) {
  if (value) void showPreview();
  else void save(false);
}
onMounted(() => {
  void run(load);
  timer = window.setInterval(() => {
    if (!document.hidden && !busy.value && !preview.value) void run(load);
  }, 30_000);
});
onUnmounted(() => { ++seq; window.clearInterval(timer); });
</script>

<template>
  <Card class="section-card">
    <div class="schedule-row">
      <div>
        <div class="toolbar">
          <h2>上游调度联动</h2>
          <Switch aria-label="上游调度联动" :model-value="enabled" :disabled="busy || !state || (!enabled && !model)" @update:model-value="toggle" />
          <span class="tag">{{ state ? enabled ? '已开启' : '已关闭' : error ? '读取失败' : '正在读取' }}</span>
        </div>
        <p v-if="enabled && state" class="hint">{{ describe(state.policy) }} · {{ state.targets?.length }} 个账户</p>
        <p v-else class="hint">同时调整所选账户的优先级和负载因子。{{ model ? '本次按 ' + model + ' 的账户分计算。' : '等待近期账单或可沿用的补测。' }}</p>
      </div>
      <Button v-if="!enabled" variant="outline" size="sm" :disabled="busy || !state || !model" @click="showPreview">预览调度</Button>
      <Button v-else variant="outline" size="sm" :disabled="busy" @click="run(load)">刷新状态</Button>
    </div>
    <div v-if="state && !enabled" class="priority-config" @input="edited = true">
      <label class="checkrow"><input v-model="draft.use_concurrency_base" type="checkbox" />以并发上限为负载基准</label>
      <label>实时间隔（秒）<input v-model.number="draft.interval_seconds" type="number" min="5" max="300" step="1" /></label>
      <label>过夜车起点<input v-model.number="draft.priority_tiers.overnight.min" type="number" min="0" /></label>
      <label>过夜车步长<input v-model.number="draft.priority_tiers.overnight.step" type="number" min="1" /></label>
      <label>长效车起点<input v-model.number="draft.priority_tiers.long_term.min" type="number" min="0" /></label>
      <label>长效车步长<input v-model.number="draft.priority_tiers.long_term.step" type="number" min="1" /></label>
      <label>普通起点<input v-model.number="draft.priority_tiers.ordinary.min" type="number" min="0" /></label>
      <label>普通步长<input v-model.number="draft.priority_tiers.ordinary.step" type="number" min="1" /></label>
      <label>自用起点<input v-model.number="draft.priority_tiers.self.min" type="number" min="0" /></label>
      <label>自用步长<input v-model.number="draft.priority_tiers.self.step" type="number" min="1" /></label>
    </div>
    <Feedback v-if="!preview" :error="error" />
    <Button v-if="!state && error" variant="outline" size="sm" @click="run(load)">重试</Button>
    <p v-if="state?.status" role="status" class="hint">{{ state.status }}<template v-if="state.checked"> · 最近检查 {{ localTime(state.checked) }}</template></p>
    <template v-if="enabled">
      <p v-if="!state?.policy.adjust_load" role="alert" class="feedback feedback-error">旧规则仅包含优先级。请关闭联动，重新预览并确认开启，才能同时调整负载因子。</p>
      <p v-else class="hint">每 {{ displayInterval(state.policy.interval_seconds) }} 秒按已保存的规则检查。页面筛选和权重调整不影响运行中的规则。关闭后停止写入，保留已应用的值。</p>
      <p v-if="!state?.all_accounts" class="hint" role="status">当前规则只检查已经确认的账户。要自动纳入新增账户，请关闭联动，重新预览并确认开启。</p>
      <p v-if="state?.has_probe_routes === false" class="hint" role="status">当前站点未配置专用补测路由。无有效账单的账户仍会留在周期检查中，但不会主动请求。若要启用主动补测，请在「API Key」配置本机专用路由和空闲计划。满足条件后后台按周期尝试，每把密钥两次主动请求至少间隔两小时。</p>
      <ul v-if="props.showHistory !== false && state?.checked && history.length" class="history">
        <li v-for="{ target, item } in history" :key="target.id">
          {{ names.get(target.id) || '账户 #' + target.id }}
          <template v-if="item?.score != null">
            · 本轮 {{ item.score }} 分 · {{ item.samples }} 条有效样本
            <template v-if="item.probe_valid_until"> · 沿用补测，有效至 {{ localTime(item.probe_valid_until) }}</template>
          </template>
          <template v-if="item?.score != null && (item.reason === '已应用' || (!target.last_change && item.reason === '无需调整'))">
            · 优先级 {{ item.before }} → {{ item.priority }}
            <template v-if="state.policy.adjust_load"> · 负载因子 {{ loadChange(item) }}</template>
          </template>
          <template v-if="item"> · {{ item.reason }}</template>
          <p v-if="target.last_change && item?.reason !== '已应用'" class="hint">
            上次成功应用于 {{ localTime(target.last_change) }}
            <template v-if="target.last_score != null"> · {{ target.last_score }} 分</template>
            · 优先级 {{ target.priority }}
            <template v-if="state.policy.adjust_load"> · 负载因子 {{ target.load ?? '沿用并发数' }}</template>
          </p>
        </li>
      </ul>
    </template>
  </Card>

  <PanelDialog v-if="preview" title="预览上游调度联动" wide :busy="busy" @close="close">
    <div class="form-stack">
      <p>{{ describe(preview.after.policy) }}</p>
      <p class="hint">确认后每 {{ displayInterval(preview.after.policy.interval_seconds) }} 秒重新评分并逐个检查本周期纳入的账户。<template v-if="preview.after.all_accounts">后续新增的账户也会自动加入。</template>{{ preview.after.policy.model === '*' ? '每个账户按近期最新调用模型评分，有专用补测计划时按计划模型补测。' : '所有账户按 ' + preview.after.policy.model + ' 评分。' }}具备有效样本和负载基准的账户会同时调整优先级和负载因子，两项设置对账户的所有模型和分组生效。标记为「已排除自动调度」的账户只进入检查，不自动写入或补测。</p>
      <details class="hint">
        <summary>优先级区间由 API 请求中的 priority_tiers 配置。数值越小越优先。查看当前配置</summary>
        <ul class="bands"><li>过夜车 {{ preview.after.policy.priority_tiers.overnight.min }} 起，每档 {{ preview.after.policy.priority_tiers.overnight.step }}</li><li>长效车 {{ preview.after.policy.priority_tiers.long_term.min }} 起，每档 {{ preview.after.policy.priority_tiers.long_term.step }}</li><li>普通 {{ preview.after.policy.priority_tiers.ordinary.min }} 起，每档 {{ preview.after.policy.priority_tiers.ordinary.step }}</li><li>自用 {{ preview.after.policy.priority_tiers.self.min }} 起，每档 {{ preview.after.policy.priority_tiers.self.step }}</li></ul>
      </details>
      <p class="hint">有 {{ minimumSamples }} 条有效账单即可参与调度。没有匹配账单的账户在配置专用补测路由和空闲计划后，后台会在满足条件时按周期尝试主动请求，每把密钥的主动请求至少间隔两小时。核账成功后进入评分和调度。同一账户和对应模型近 1 小时没有业务账单时，可沿用有效期内最新的已核验补测。暂停的账户保持暂停。优先级区间和刷新间隔按 API 请求中的配置实时生效。同档内仍按最新得分计算负载因子，两项都不变时跳过写入。</p>
      <p class="hint">负载因子 = 开启时的基准值 ×（50 + 实际综合分）%，四舍五入后取 1 至 10000。{{ preview.after.policy.use_concurrency_base ? '使用已核对的并发上限作为基准，当前负载因子用于核对人工调整。' : '优先使用已设置的负载因子，缺失时使用已核对的并发数。' }}调度不改变并发上限。</p>
      <div v-if="options.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th>账户</th><th>评分模型</th><th>本周期</th><th>有效样本</th><th>综合分</th><th>优先级</th><th>负载因子</th><th>状态</th></tr></thead>
          <tbody><tr v-for="item in options" :key="item.id">
            <td>{{ names.get(item.id) || '账户 #' + item.id }}</td><td>{{ item.model || '待有样本或补测计划' }}</td><td>{{ item.selectable ? '纳入' : '需重新预览' }}</td>
            <td>{{ item.samples }}
              <span v-if="item.probe_valid_until" class="subtext">沿用补测，有效至 {{ localTime(item.probe_valid_until) }}</span>
            </td>
            <td>{{ item.score ?? '—' }}</td><td>{{ item.before }} → {{ item.priority }}</td>
            <td>{{ item.loadText }}</td>
            <td>{{ item.reason || '可调整' }}</td>
          </tr></tbody>
        </table>
      </div>
      <p v-else class="hint">当前没有匹配的上游账户。</p>
      <Feedback :error="error" />
      <p class="hint">预览有效至 {{ localTime(preview.expires_at) }}。关闭联动不会恢复历史调度值。</p>
      <div class="form-actions">
        <Button variant="outline" :disabled="busy" @click="close">取消</Button>
        <Button :disabled="busy || !selected.length" @click="save(true)">确认开启（{{ selected.length }} 个账户）</Button>
      </div>
    </div>
  </PanelDialog>
</template>

<style scoped>
.schedule-row { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px; }
.priority-config { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 8px 12px; margin-top: 12px; }
.priority-config label { display: flex; flex-direction: column; gap: 3px; font-size: 12px; }
.priority-config .checkrow { flex-direction: row; gap: 7px; grid-column: 1 / -1; }
.priority-config input { min-width: 0; }
h2 { font-size: 16px; font-weight: 650; }
.history { border-top: 1px solid var(--line); margin-top: 12px; padding-top: 8px; font-size: 13px; line-height: 2; }
.checkrow { display: inline-flex; gap: 7px; align-items: center; }
summary { cursor: pointer; color: var(--action); }
.bands { display: grid; grid-template-columns: repeat(auto-fit, minmax(140px, 1fr)); gap: 4px 12px; margin-top: 8px; font-variant-numeric: tabular-nums; }
</style>
