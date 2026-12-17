<script setup lang="ts">
import { computed, onMounted, onUnmounted, shallowRef } from 'vue';
import { RouterLink } from 'vue-router';
import { Button, Card } from '@vben-core/shadcn-ui';
import { api } from '../api';
import { localTime } from '../domain';
import { idleCandidates, idleLabels, type IdleProbe } from '../idleProbes';
import Feedback from './Feedback.vue';
import ProbeOutcome from './ProbeOutcome.vue';
import { useWork } from '../workflow';

const props = defineProps<{ model: string; target: number; priceTarget: number; speedWeight: number }>();
const rows = shallowRef<IdleProbe[]>([]);
const { busy, error, run } = useWork();
const candidates = computed(() => idleCandidates(rows.value, props.model, props.target, props.priceTarget, props.speedWeight));
const controller = new AbortController();
let timer: number | undefined;

async function refresh() {
  rows.value = await api<IdleProbe[]>('/idle-probes', 'GET', undefined, controller.signal);
}
onMounted(() => {
  void run(refresh);
  timer = window.setInterval(() => { if (!document.hidden) void run(refresh); }, 30_000);
});
onUnmounted(() => {
  controller.abort();
  window.clearInterval(timer);
});
</script>

<template>
  <Card class="table-card">
    <header class="section-heading">
      <div>
        <h2>空闲密钥补测 <span class="tag">{{ candidates.length }} 把</span></h2>
        <p class="hint">仅给已核对本地账单的补测打参考分。已核对的补测账单与普通账单一样参与评分和调度，参考分本身不触发调度。</p>
      </div>
      <div class="button-group">
        <Button size="sm" variant="outline" as-child><RouterLink :to="{ name: 'billing', query: { probe: '1' } }">今日补测账单</RouterLink></Button>
        <Button size="sm" variant="outline" :disabled="busy" @click="run(refresh)">刷新结果</Button>
        <Button size="sm" as-child><RouterLink to="/keys">配置密钥测速</RouterLink></Button>
      </div>
    </header>
    <Feedback :error="error" />
    <div v-if="candidates.length && !error" class="table-scroll">
      <table class="data-table">
        <thead><tr><th>模型 / 密钥</th><th>站点 / 分组</th><th>最近补测 / 本地账单</th><th>参考分</th><th>完整响应</th><th>分组倍率</th><th>下次检查</th></tr></thead>
        <tbody>
          <tr v-for="row in candidates" :key="row.id">
            <td class="small-break">{{ row.model }}<span class="subtext">{{ row.name }}</span></td>
            <td class="small-break">{{ row.site }}<span class="subtext">{{ row.group || '未指定分组' }}</span></td>
            <td><ProbeOutcome :bill="row" :result="row.result" /><span class="subtext">{{ localTime(row.at) }}</span></td>
            <td><strong>{{ row.score ?? '—' }}</strong></td>
            <td class="nonwrap">{{ row.latency != null ? row.latency + ' ms' : '—' }}</td>
            <td>{{ row.ratio == null ? '缺价' : row.ratio + '×' }}</td>
            <td class="compact">{{ idleLabels[row.status] || '等待下轮' }}<span v-if="row.next && row.status !== 'billing_pending'" class="subtext">{{ localTime(row.next) }}</span></td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-else-if="!error" class="empty">{{ busy ? '正在读取补测结果…' : rows.length ? '当前模型没有补测任务。' : '暂无任务。在「API Key → 定时测速」开启「仅空闲时补测」，默认空闲 2 小时后请求一次。' }}</p>
    <p v-if="candidates.length && !error" class="hint note">使用短请求的总耗时（目标 {{ target }} 秒）和外站分组倍率（目标 {{ priceTarget }}×），沿用上方速度与价格权重。倍率仅供参考，缺价、失败或结果过期时不打分。</p>
  </Card>
</template>

<style scoped>
.note { padding: 12px 16px; border-top: 1px solid var(--line); }
strong { color: var(--action); font-size: 18px; }
</style>
