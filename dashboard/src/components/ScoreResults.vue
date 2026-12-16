<script setup lang="ts">
import { computed, nextTick, shallowRef, watch } from 'vue';
import { Button, Card } from '@vben-core/shadcn-ui';
import { groupSamples, unitLabels, type RequestSample, type Statement } from '../requestSamples';
import { experience, minimumSamples, sortGroups, type Metric } from '../scoring';
import { accountName, groupName, rate, seconds } from '../reportDisplay';

const props = defineProps<{ statement: Statement<RequestSample> }>();
const model = shallowRef('');
const metric = shallowRef<Metric>('duration_ms');
const target = shallowRef(10);
const groupPage = shallowRef(1);
const groupHeading = shallowRef<HTMLElement>();
const models = computed(() => [...new Set(props.statement.rows.map(row => row.model).filter(Boolean))].sort());
const count = new Intl.NumberFormat('zh-CN');
const filtered = computed(() => props.statement.rows.filter(row => !model.value || row.model === model.value));
const accounts = computed(() => [...groupSamples(filtered.value, 'account')].map(([key, rows]) => ({
  key, label: accountName(rows[0]!), rows, stats: experience(rows, metric.value, target.value, !props.statement.error),
})));
const buckets = computed(() => [...groupSamples(filtered.value)].map(([key, rows]) => ({
  key, label: accountName(rows[0]!), name: groupName(rows[0]!), first: rows[0]!, rows,
})));
const groups = computed(() => sortGroups(buckets.value.map(group => ({
  ...group, stats: experience(group.rows, metric.value, target.value, !props.statement.error),
}))));

const groupSize = 10;
const groupPages = computed(() => Math.ceil(groups.value.length / groupSize));
watch([model, metric, target], () => { groupPage.value = 1; });
watch(metric, value => { target.value = value === 'duration_ms' ? 10 : 2; });

async function turnPage(number: number) {
  groupPage.value = number;
  await nextTick();
  groupHeading.value?.focus({ preventScroll: true });
  groupHeading.value?.scrollIntoView({ block: 'start' });
}
</script>

<template>
  <div class="score-results">
    <Card class="table-card">
      <header class="section-heading">
        <h2>响应体验</h2>
        <div class="toolbar">
          <label class="field">请求模型
            <select v-model="model"><option value="">全部模型</option><option v-for="name in models" :key="name">{{ name }}</option></select>
          </label>
          <label class="field">评分依据
            <select v-model="metric"><option value="duration_ms">总耗时</option><option value="first_token_ms">首 Token 耗时</option></select>
          </label>
          <label class="field">目标
            <select v-model="target"><option v-for="n in [1, 2, 3, 5, 10, 15, 20, 30, 60]" :key="n" :value="n">{{ n }} 秒</option></select>
          </label>
        </div>
      </header>
      <div class="summaries">
        <section v-for="account in accounts" :key="account.key">
          <div class="account-line">
            <h3>{{ account.label }}</h3>
            <span class="tag">{{ count.format(account.rows.length) }} 条</span>
          </div>
          <div class="metrics">
            <div>
              <div class="score-line">
                <strong>{{ account.stats.score ?? '—' }}</strong><span>/ 100</span>
              </div>
              <p class="hint">{{ account.stats.samples }} / {{ account.rows.length }} 条有耗时<span v-if="account.stats.samples < minimumSamples"> · 样本不足</span></p>
            </div>
            <div>
              <span class="hint">中位耗时 / P95</span>
              <b>{{ seconds(account.stats.median) }} / {{ seconds(account.stats.p95) }}</b>
            </div>
          </div>
        </section>
      </div>
      <div class="explanation hint">
        {{ target }} 秒内计 1 分，超过 {{ target }} 秒且不超过 {{ target * 4 }} 秒计半分，超出计 0 分。取平均后换算为百分制。少于 {{ minimumSamples }} 条有效耗时不评分。
        仅统计已出账的请求，无法据此推算可用率。
      </div>
    </Card>

    <Card v-if="groups.length" class="table-card">
      <header class="section-heading">
        <h2 ref="groupHeading" tabindex="-1">分组评分 <span class="tag">{{ groups.length }}</span></h2>
        <span class="hint">常用模型优先，同模型按体验分排序，历史倍率分开统计</span>
      </header>
      <div class="table-scroll">
        <table class="data-table">
          <thead><tr>
            <th scope="col">请求模型</th><th scope="col">上游账户与分组</th><th scope="col">倍率</th><th scope="col">计费类型</th>
            <th scope="col">体验分</th><th scope="col">有效 / 总数</th><th scope="col">达标 / 较慢 / 很慢</th>
            <th scope="col">中位 / P95</th>
          </tr></thead>
          <tbody>
            <tr v-for="group in groups.slice((groupPage - 1) * groupSize, groupPage * groupSize)" :key="group.key">
              <td class="small-break"><strong>{{ group.first.model || '未标注' }}</strong></td>
              <td class="wide-cell">{{ group.label }}<span class="subtext">{{ group.name }}</span></td>
              <td>{{ rate(group.first) }}</td>
              <td>{{ unitLabels[group.first.unit] }}</td>
              <td class="compact">
                <template v-if="group.stats.score !== null">
                  <b>{{ group.stats.score }}</b><div class="meter"><span :style="{ width: group.stats.score + '%' }"></span></div>
                </template>
                <span v-else class="hint">{{ statement.error ? '未读全' : '样本不足' }}</span>
              </td>
              <td class="nonwrap">{{ group.stats.samples }} / {{ group.rows.length }}</td>
              <td class="nonwrap">{{ group.stats.fast }} / {{ group.stats.fair }} / {{ group.stats.slow }}</td>
              <td class="nonwrap">{{ seconds(group.stats.median) }} / {{ seconds(group.stats.p95) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-if="groupPages > 1" class="pager">
        <Button variant="outline" size="sm" :disabled="groupPage <= 1" @click="turnPage(groupPage - 1)">上一页</Button>
        {{ groupPage }} / {{ groupPages }}
        <Button variant="outline" size="sm" :disabled="groupPage >= groupPages" @click="turnPage(groupPage + 1)">下一页</Button>
      </div>
    </Card>

  </div>
</template>

<style scoped>
.score-results { margin-top: 17px; font-variant-numeric: tabular-nums; }
.toolbar { gap: 12px; }
.toolbar .field { display: flex; align-items: center; white-space: nowrap; font-weight: 500; min-width: 0; }
.toolbar select { width: auto; max-width: 220px; }
.summaries { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 420px), 1fr)); gap: 1px; background: var(--line); }
.summaries section { padding: 16px 18px; background: white; min-width: 0; }
.account-line, .metrics, .pager { display: flex; align-items: center; flex-wrap: wrap; gap: 12px; justify-content: space-between; }
.account-line h3 { font-weight: 650; overflow-wrap: anywhere; }
.metrics { margin-top: 14px; }
.metrics b { line-height: 1.8; }
.score-line { color: var(--ink-muted); font-size: 12px; }
.score-line strong { font-size: 32px; color: var(--action); line-height: 1; margin-right: 5px; }
.explanation, .pager { padding: 12px 16px; border-top: 1px solid var(--line); }
.explanation { background: #f9fbfc; margin-top: 0; }
.meter { height: 4px; background: var(--line); border-radius: 3px; margin-top: 4px; }
.meter span { display: block; height: 100%; border-radius: inherit; background: var(--action); }
.pager { justify-content: flex-end; font-size: 13px; }
.wide-cell { overflow-wrap: anywhere; }
h2[tabindex] { scroll-margin-top: 85px; }
</style>
