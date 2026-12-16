<script setup lang="ts">
import { computed, nextTick, shallowRef, watch } from 'vue';
import { Button, Card } from '@vben-core/shadcn-ui';
import { billGroups, experience, minimumSamples, sortGroups, sumCosts, unitLabels, type Bill, type Metric, type Statement } from '../billing';
import type { Account } from '../domain';

const props = defineProps<{ reports: { account: Account; label: string; statement: Statement; readAt: string }[] }>();
const model = shallowRef('');
const metric = shallowRef<Metric>('duration_ms');
const target = shallowRef(10);
const selected = shallowRef('');
const page = shallowRef(1);
const groupPage = shallowRef(1);
const detailHeading = shallowRef<HTMLElement>();
const groupHeading = shallowRef<HTMLElement>();
const models = computed(() => [...new Set(props.reports.flatMap(report => report.statement.rows.map(row => row.model)).filter(Boolean))].sort());
const count = new Intl.NumberFormat('zh-CN');
const date = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
function seconds(ms: number | null) {
  return ms && ms > 0 ? (ms / 1000).toLocaleString('zh-CN', { maximumFractionDigits: 3 }) + ' s' : '—';
}
function groupName(account: Account, id: string) {
  const name = account.groups?.find(group => group.id === id)?.name;
  if (name && name !== id) return `${name} (#${id})`;
  return id || '未标注分组';
}
function rate(row: Bill) {
  return row.rate_multiplier === null ? '—' : row.rate_multiplier + '×';
}
const filtered = computed(() => props.reports.map(report => {
  const { statement } = report;
  const rows = statement.rows.filter(row => !model.value || row.model === model.value);
  const amounts = [...new Set(rows.map(row => row.unit))].map(unit => ({
    label: unitLabels[unit], cost: sumCosts(rows.filter(row => row.unit === unit)),
  }));
  return { ...report, rows, amounts };
}));
const reports = computed(() => filtered.value.map(report => ({
  ...report, stats: experience(report.rows, metric.value, target.value, !report.statement.error),
})));

const buckets = computed(() => filtered.value.flatMap(report =>
  [...billGroups(report.rows)].map(([key, rows]) => ({
    key: JSON.stringify([report.account.id, key]), label: report.label,
    name: groupName(report.account, rows[0]!.group_id), first: rows[0]!, rows,
    cost: sumCosts(rows), complete: !report.statement.error,
  })),
));
const groups = computed(() => sortGroups(buckets.value.map(group => ({
  ...group, stats: experience(group.rows, metric.value, target.value, group.complete),
}))));

const chosen = computed(() => buckets.value.find(group => group.key === selected.value));
const details = computed(() => buckets.value.filter(group => !selected.value || selected.value === group.key)
  .flatMap(group => group.rows.map(row => ({ row, group, time: Date.parse(row.created_at) })))
  .sort((a, b) => b.time - a.time));

const groupSize = 10;
const detailSize = 20;
const groupPages = computed(() => Math.ceil(groups.value.length / groupSize));
const pages = computed(() => Math.ceil(details.value.length / detailSize));

watch(model, () => { selected.value = ''; page.value = 1; });
watch([model, metric, target], () => { groupPage.value = 1; });
watch(metric, value => { target.value = value === 'duration_ms' ? 10 : 2; });

async function turnPage(section: 'group' | 'detail', number: number) {
  const group = section === 'group';
  if (group) groupPage.value = number;
  else page.value = number;
  await nextTick();
  const heading = group ? groupHeading.value : detailHeading.value;
  heading?.focus({ preventScroll: true });
  heading?.scrollIntoView({ block: 'start' });
}

function viewGroup(key: string) {
  selected.value = key;
  void turnPage('detail', 1);
}
</script>

<template>
  <div class="billing-results">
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
        <section v-for="report in reports" :key="report.account.id">
          <div class="account-line">
            <h3>{{ report.label }}</h3>
            <span class="tag" :class="report.statement.error ? 'status-warn' : 'status-ok'">
              {{ report.readAt }} · {{ report.statement.error ? '未读全' : '已读取' }}
              {{ count.format(report.statement.rows.length) }}<template v-if="report.statement.error && report.statement.total !== undefined"> / {{ count.format(report.statement.total) }}</template> 条
            </span>
          </div>
          <p v-if="report.statement.error" class="feedback feedback-error" role="alert">{{ report.statement.error }} 本账号暂不评分。</p>
          <div v-if="report.rows.length" class="metrics">
            <div>
              <div class="score-line">
                <strong>{{ report.stats.score ?? '—' }}</strong><span>/ 100</span>
              </div>
              <p class="hint">{{ report.stats.samples }} / {{ report.rows.length }} 条有耗时<span v-if="report.stats.samples < minimumSamples"> · 样本不足</span></p>
            </div>
            <div>
              <span class="hint">中位耗时 / P95</span>
              <b>{{ seconds(report.stats.median) }} / {{ seconds(report.stats.p95) }}</b>
            </div>
            <div>
              <div v-for="amount in report.amounts" :key="amount.label">
                <span class="hint">{{ amount.label }}{{ report.statement.error ? '已读小计' : '扣费' }}</span>
                <b class="mono">{{ amount.cost }}</b>
              </div>
            </div>
          </div>
          <p v-else-if="!report.statement.error" class="hint">{{ model ? '此模型没有消费记录。' : '所选日期内没有消费记录。' }}</p>
        </section>
      </div>
      <div class="explanation hint">
        {{ target }} 秒内计 1 分，超过 {{ target }} 秒且不超过 {{ target * 4 }} 秒计半分，超出计 0 分。取平均后换算为百分制。少于 {{ minimumSamples }} 条有效耗时不评分。
        仅统计已出账的请求，无法据此推算可用率。余额、订阅和额度分别统计，均未折算成现金。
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
            <th scope="col">请求模型</th><th scope="col">站点与分组</th><th scope="col">倍率</th><th scope="col">账单小计</th>
            <th scope="col">体验分</th><th scope="col">有效 / 总数</th><th scope="col">达标 / 较慢 / 很慢</th>
            <th scope="col">中位 / P95</th><th scope="col">核对</th>
          </tr></thead>
          <tbody>
            <tr v-for="group in groups.slice((groupPage - 1) * groupSize, groupPage * groupSize)" :key="group.key">
              <td class="small-break"><strong>{{ group.first.model || '未标注' }}</strong></td>
              <td class="wide-cell">{{ group.name }}<span class="subtext">{{ group.label }}</span></td>
              <td>{{ rate(group.first) }}</td>
              <td class="mono">{{ group.cost }}<span class="subtext">{{ unitLabels[group.first.unit] }}{{ group.complete ? '' : ' · 未读全' }}</span></td>
              <td class="compact">
                <template v-if="group.stats.score !== null">
                  <b>{{ group.stats.score }}</b><div class="meter"><span :style="{ width: group.stats.score + '%' }"></span></div>
                </template>
                <span v-else class="hint">{{ group.complete ? '样本不足' : '未读全' }}</span>
              </td>
              <td class="nonwrap">{{ group.stats.samples }} / {{ group.rows.length }}</td>
              <td class="nonwrap">{{ group.stats.fast }} / {{ group.stats.fair }} / {{ group.stats.slow }}</td>
              <td class="nonwrap">{{ seconds(group.stats.median) }} / {{ seconds(group.stats.p95) }}</td>
              <td><Button type="button" size="sm" variant="outline" @click="viewGroup(group.key)">看明细</Button></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-if="groupPages > 1" class="pager">
        <Button variant="outline" size="sm" :disabled="groupPage <= 1" @click="turnPage('group', groupPage - 1)">上一页</Button>
        {{ groupPage }} / {{ groupPages }}
        <Button variant="outline" size="sm" :disabled="groupPage >= groupPages" @click="turnPage('group', groupPage + 1)">下一页</Button>
      </div>
    </Card>

    <Card v-if="groups.length" class="table-card">
      <header class="section-heading">
        <div>
          <h2 ref="detailHeading" tabindex="-1">账单明细 <span class="tag">{{ count.format(details.length) }} 条</span></h2>
          <p v-if="chosen" class="hint">{{ chosen.label }} · {{ chosen.name }} · {{ chosen.first.model }} · {{ unitLabels[chosen.first.unit] }} · {{ rate(chosen.first) }}</p>
        </div>
        <Button v-if="chosen" variant="outline" size="sm" @click="viewGroup('')">显示所有分组</Button>
      </header>
      <div class="table-scroll">
        <table class="data-table">
          <thead><tr>
            <th scope="col">北京时间</th><th scope="col">站点与分组</th><th scope="col">请求模型</th>
            <th scope="col">输入 / 输出</th><th scope="col">缓存读 / 写</th><th scope="col">首 Token / 总耗时</th>
            <th scope="col">倍率</th><th scope="col">消费金额或额度</th>
          </tr></thead>
          <tbody>
            <tr v-for="{ row, group } in details.slice((page - 1) * detailSize, page * detailSize)" :key="group.key + row.id">
              <td class="nonwrap">{{ date.format(new Date(row.created_at)) }}</td>
              <td class="wide-cell">{{ group.name }}<span class="subtext">{{ group.label }}</span></td>
              <td class="small-break">{{ row.model || '未标注' }}<span v-if="row.response_model && row.response_model !== row.model" class="subtext">响应 {{ row.response_model }}</span></td>
              <td class="nonwrap">{{ count.format(row.input_tokens) }} / {{ count.format(row.output_tokens) }}</td>
              <td class="nonwrap">{{ row.cache_read_tokens?.toLocaleString('zh-CN') ?? '—' }} / {{ row.cache_write_tokens?.toLocaleString('zh-CN') ?? '—' }}</td>
              <td class="nonwrap">{{ seconds(row.first_token_ms) }} / {{ seconds(row.duration_ms) }}</td>
              <td>{{ rate(row) }}</td>
              <td class="mono">{{ row.cost }}<span class="subtext">{{ unitLabels[row.unit] }}</span></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-if="pages > 1" class="pager">
        <Button variant="outline" size="sm" :disabled="page <= 1" @click="turnPage('detail', page - 1)">上一页</Button>
        {{ page }} / {{ pages }}
        <Button variant="outline" size="sm" :disabled="page >= pages" @click="turnPage('detail', page + 1)">下一页</Button>
      </div>
    </Card>
  </div>
</template>

<style scoped>
.billing-results { margin-top: 17px; font-variant-numeric: tabular-nums; }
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
