<script setup lang="ts">
import { computed, onMounted, onUnmounted, shallowRef } from 'vue';
import { Button, Card, Switch } from '@vben-core/shadcn-ui';
import { api } from '../api';
import { localTime } from '../domain';
import { accountName } from '../reportDisplay';
import type { LiveSample, Metric } from '../scoring';
import { useWork } from '../workflow';
import Feedback from './Feedback.vue';
import PanelDialog from './PanelDialog.vue';

type Policy = { model: string; metric: Metric; target: number; price: number; speed: number; adjust_load: boolean };
type Decision = {
  id: string; samples: number; score?: number; before: number; priority: number;
  load?: number; next_load?: number; reason: string;
};
type State = {
  enabled: boolean; revision: string; status: string; checked?: string; policy: Policy;
  decisions: Decision[] | null; targets: { id: string }[] | null;
};
type Preview = { id: string; expires_at: string; after: State };

const props = defineProps<{ rows: LiveSample[]; policy: Omit<Policy, 'adjust_load'> }>();
const endpoint = '/local/score-scheduler';
const { busy, error, run } = useWork();
const state = shallowRef<State>();
const preview = shallowRef<Preview>();
const selected = shallowRef<string[]>([]);
const adjustLoad = shallowRef(false);
const enabled = computed(() => state.value?.enabled === true);
const model = computed(() => props.policy.model || props.rows[0]?.model || '');
const names = computed(() => new Map(props.rows.map(row => [row.account_id, accountName(row)])));
const options = computed(() => preview.value?.after.decisions ?? []);
const selectable = (item: Decision) => item.score != null && (!item.reason || item.reason === '无需调整');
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
function close() {
  preview.value = undefined;
  selected.value = [];
  error.value = '';
}
function showPreview() {
  return run(async () => {
    if (!model.value) throw new Error('当前没有可用于联动的模型记录。');
    selected.value = [];
    preview.value = await api<Preview>(endpoint + '/preview', 'POST', {
      ...props.policy, model: model.value, adjust_load: adjustLoad.value,
    });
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
        <p v-else class="hint">开启前预览并选择账户。{{ model ? '本次按 ' + model + ' 的账户分计算。' : '等待最近一小时内的调用。' }}</p>
      </div>
      <div v-if="!enabled" class="toolbar">
        <label class="checkrow"><input v-model="adjustLoad" type="checkbox" :disabled="busy" /> 同时调整负载因子</label>
        <Button variant="outline" size="sm" :disabled="busy || !state || !model" @click="showPreview">预览调度</Button>
      </div>
      <Button v-else variant="outline" size="sm" :disabled="busy" @click="run(load)">刷新状态</Button>
    </div>
    <Feedback v-if="!preview" :error="error" />
    <Button v-if="!state && error" variant="outline" size="sm" @click="run(load)">重试</Button>
    <p v-if="state?.status" role="status" class="hint">{{ state.status }}<template v-if="state.checked"> · 最近检查 {{ localTime(state.checked) }}</template></p>
    <template v-if="enabled">
      <p class="hint">每分钟按已保存的规则检查。页面筛选和权重调整不影响运行中的规则。关闭后停止写入，保留已应用的值。</p>
      <ul v-if="state?.checked" class="history">
        <li v-for="item in state.decisions" :key="item.id">
          {{ names.get(item.id) || '账户 #' + item.id }} · {{ item.score == null ? '暂未评分' : item.score + ' 分' }}
          · 优先级 {{ item.before }} → {{ item.priority }}<template v-if="state.policy.adjust_load"> · 负载 {{ item.load ?? '默认' }} → {{ item.next_load ?? '默认' }}</template> · {{ item.reason }}
        </li>
      </ul>
    </template>
  </Card>

  <PanelDialog v-if="preview" title="预览上游调度联动" wide :busy="busy" @close="close">
    <div class="form-stack">
      <p>{{ describe(preview.after.policy) }}</p>
      <p class="hint">仅调整勾选的本机上游账户。优先级对该账户的所有模型和分组生效。确认后每分钟重新评分，实际值随最新调用变化。</p>
      <p class="hint">优先级 = 101 − 综合分，数值越小越优先。至少 5 次有效调用，调整后冷却 5 分钟，分差不足 5 分保持不变。不会启用暂停的账户。</p>
      <p v-if="preview.after.policy.adjust_load" class="hint">负载因子按开启时的值乘以（50 + 分数）%，最高 10000。沿用并发数的账户保持默认。</p>
      <div v-if="options.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th>参与账户</th><th>有效样本</th><th>综合分</th><th>优先级</th><th v-if="preview.after.policy.adjust_load">负载因子</th><th>状态</th></tr></thead>
          <tbody><tr v-for="item in options" :key="item.id">
            <td><label class="checkrow"><input v-model="selected" :value="item.id" type="checkbox" :disabled="busy || !selectable(item)" />{{ names.get(item.id) || '账户 #' + item.id }}</label></td>
            <td>{{ item.samples }}</td><td>{{ item.score ?? '—' }}</td><td>{{ item.before }} → {{ item.priority }}</td>
            <td v-if="preview.after.policy.adjust_load">{{ item.load ?? '默认' }} → {{ item.next_load ?? '默认' }}</td>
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
</style>
