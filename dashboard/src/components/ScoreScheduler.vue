<script setup lang="ts">
import { computed, onMounted, onUnmounted, shallowRef } from 'vue';
import { Button, Card, Switch } from '@vben-core/shadcn-ui';
import { api } from '../api';
import { localTime } from '../domain';
import { accountName } from '../reportDisplay';
import { minimumSamples, type LiveSample, type Metric } from '../scoring';
import { useWork } from '../workflow';
import Feedback from './Feedback.vue';
import PanelDialog from './PanelDialog.vue';

type Policy = { model: string; metric: Metric; target: number; price: number; speed: number; adjust_load: boolean };
type Decision = {
  id: string; samples: number; score?: number; before: number; priority: number;
  load?: number | null; next_load?: number | null; reason: string; probe_valid_until?: string;
};
type Target = {
  id: string; priority: number; load: number | null; base_load: number | null;
  last_change?: string; last_score?: number;
};
type State = {
  enabled: boolean; revision: string; status: string; checked?: string; policy: Policy;
  decisions: Decision[] | null; targets: Target[] | null;
};
type Preview = { id: string; expires_at: string; after: State };

const props = defineProps<{ rows: LiveSample[]; policy: Omit<Policy, 'adjust_load'> }>();
const endpoint = '/local/score-scheduler';
const priorityBands = Array.from({ length: 20 }, (_, index) => {
  const min = 95 - index * 5;
  return { min, max: index === 0 ? 100 : min + 4, priority: Math.max(1000, index * 500) };
});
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
    const eligible = item.samples >= minimumSamples && item.score != null && (!item.reason || item.reason === '无需调整');
    const hasLoad = item.next_load != null && item.next_load > 0;
    return {
      ...item, selectable: eligible && hasLoad, loadText: loadChange(item, bases.get(item.id)),
      reason: eligible && !hasLoad ? '缺少目标负载因子，请重新预览' : item.reason,
    };
  });
});
let timer: number | undefined;
let seq = 0;

async function load() {
  const request = ++seq;
  const data = await api<State>(endpoint);
  if (request === seq) state.value = data;
}
function describe(rule: Policy) {
  return [rule.model, rule.metric === 'first_token_ms' ? '首 Token' : '总耗时',
    rule.target + ' 秒', rule.price + '× 标准价', '速度 ' + rule.speed + '%', '价格 ' + (100 - rule.speed) + '%',
    rule.adjust_load ? '优先级和负载因子' : '仅优先级'].join(' · ');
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
    selected.value = [];
    const plan = await api<Preview>(endpoint + '/preview', 'POST', {
      ...props.policy, model: model.value, adjust_load: true,
    });
    if (!plan.after.policy.adjust_load) throw new Error('预览未包含负载因子，请更新管理服务后重试。');
    preview.value = plan;
  });
}
function save(enable: boolean) {
  return run(async () => {
    const revision = enable ? preview.value?.after.revision : state.value?.revision;
    ++seq;
    state.value = await api<State>(endpoint, 'PUT', {
      enabled: enable, revision,
      ...(enable ? { preview_id: preview.value?.id, account_ids: selected.value } : {}),
    });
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
    <Feedback v-if="!preview" :error="error" />
    <Button v-if="!state && error" variant="outline" size="sm" @click="run(load)">重试</Button>
    <p v-if="state?.status" role="status" class="hint">{{ state.status }}<template v-if="state.checked"> · 最近检查 {{ localTime(state.checked) }}</template></p>
    <template v-if="enabled">
      <p v-if="!state?.policy.adjust_load" role="alert" class="feedback feedback-error">旧规则仅包含优先级。请关闭联动，重新预览并确认开启，才能同时调整负载因子。</p>
      <p v-else class="hint">每分钟按已保存的规则检查。页面筛选和权重调整不影响运行中的规则。关闭后停止写入，保留已应用的值。</p>
      <ul v-if="state?.checked && history.length" class="history">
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
      <p class="hint">确认后每分钟重新评分，同时调整所选本机账户的优先级和负载因子。两项设置对账户的所有模型和分组生效。</p>
      <details class="hint">
        <summary>普通渠道 85 分及以上的优先级均为 1000，低于 85 分后每档增加 500。查看各档</summary>
        <ul class="bands">
          <li v-for="band in priorityBands" :key="band.min">{{ band.min }}～{{ band.max }} 分 → {{ band.priority }}</li>
        </ul>
      </details>
      <p class="hint">有 {{ minimumSamples }} 条有效账单即可参与调度。同一账户和模型近 1 小时没有账单时，可沿用有效期内最新的已核验补测。暂停的账户保持暂停。优先级数值越小越优先。「过夜车」为 0～475，「长效车」为 500～975，普通渠道为 1000～9500，「自用」为 10000～10475。三个指定名称的账户每档相差 25。同档内仍按最新得分计算负载因子，两项都不变时跳过写入。</p>
      <p class="hint">负载因子 = 开启时的基准值 ×（50 + 实际综合分）%，四舍五入后取 1 至 10000。基准值取已设置的负载因子，未设置时取并发数，最低为 1。调度不改变并发上限。</p>
      <div v-if="options.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th>参与账户</th><th>有效样本</th><th>综合分</th><th>优先级</th><th>负载因子</th><th>状态</th></tr></thead>
          <tbody><tr v-for="item in options" :key="item.id">
            <td><label class="checkrow"><input v-model="selected" :value="item.id" type="checkbox" :disabled="busy || !item.selectable" />{{ names.get(item.id) || '账户 #' + item.id }}</label></td>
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
        <Button :disabled="busy || !selected.length || selected.length > 50" @click="save(true)">确认开启（{{ selected.length }}/50）</Button>
      </div>
    </div>
  </PanelDialog>
</template>

<style scoped>
.schedule-row { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px; }
h2 { font-size: 16px; font-weight: 650; }
.history { border-top: 1px solid var(--line); margin-top: 12px; padding-top: 8px; font-size: 13px; line-height: 2; }
.checkrow { display: inline-flex; gap: 7px; align-items: center; }
summary { cursor: pointer; color: var(--action); }
.bands { display: grid; grid-template-columns: repeat(auto-fit, minmax(140px, 1fr)); gap: 4px 12px; margin-top: 8px; font-variant-numeric: tabular-nums; }
</style>
