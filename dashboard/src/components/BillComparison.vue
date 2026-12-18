<script setup lang="ts">
import { computed, shallowRef, watch } from 'vue';
import { useRoute } from 'vue-router';
import { Button, Card } from '@vben-core/shadcn-ui';
import { isProbeBill, probeLabel } from '../billing';
import { readComparison, type ComparisonSelection } from '../billComparison';
import { loadBills } from '../loadBills';
import { accountName, groupName, seconds } from '../reportDisplay';
import { unitLabels } from '../requestSamples';
import Feedback from './Feedback.vue';

const props = defineProps<{ start: string; end: string }>();
const route = useRoute();
const requested = route.query.start === props.start && route.query.end === props.end && typeof route.query.bill === 'string'
  ? route.query.bill : '';
const selection = shallowRef<ComparisonSelection>({ model: '', bill: requested });
const comparison = shallowRef<Awaited<ReturnType<typeof readComparison>>>();
const error = shallowRef('');
const busy = shallowRef(false);
const base = computed(() => comparison.value?.base);
const results = computed(() => comparison.value?.results ?? []);
const priced = computed(() => results.value.filter(item => item.rank !== null).length);
const alternate = computed(() => base.value && isProbeBill(base.value) ? comparison.value?.latestBusiness : comparison.value?.latestProbe);

watch([() => props.start, () => props.end, selection], async ([start, end, choice], _, onCleanup) => {
  const controller = new AbortController();
  onCleanup(() => controller.abort());
  busy.value = true;
  error.value = '';
  comparison.value = undefined;
  try {
    const data = await readComparison(loadBills, start, end, choice, controller.signal);
    if (!controller.signal.aborted) comparison.value = data;
  } catch (failure) {
    if (!controller.signal.aborted) error.value = failure instanceof Error ? failure.message : '比价账单读取失败。';
  } finally {
    if (!controller.signal.aborted) busy.value = false;
  }
}, { immediate: true });

function choose(bill: string) {
  selection.value = { model: comparison.value?.model ?? selection.value.model, bill };
}
const time = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
});
const amount = new Intl.NumberFormat('zh-CN', { maximumSignificantDigits: 12, useGrouping: false });
function tokens(value: number | null) { return value?.toLocaleString('zh-CN') ?? '—'; }
</script>

<template>
  <Feedback :error="error" />
  <p v-if="busy" class="hint" role="status">正在读取基准账单和上游样本…</p>
  <Button v-if="error" variant="outline" @click="selection = { ...selection }">重试比价</Button>
  <Card v-if="comparison" class="section-card">
    <div class="section-heading">
      <h2>基准账单</h2>
      <span class="hint">可选最近 100 笔，其他记录可从本地账单点击「用此单比价」</span>
    </div>
    <p v-if="comparison.syncing" class="hint" role="status">历史账单同步中，当前比价仅包含已同步的样本。稍后可重新查询。</p>
    <div v-if="comparison.models.length" class="form-pair">
      <label class="field">请求模型
        <select aria-label="请求模型" :value="comparison.model" @change="selection = { model: ($event.target as HTMLSelectElement).value, bill: '' }">
          <option v-for="name in comparison.models" :key="name" :value="name">{{ name }}</option>
        </select>
      </label>
      <label class="field bill-select">基准请求（北京时间）
        <select aria-label="基准请求" :value="selection.bill" @change="choose(($event.target as HTMLSelectElement).value)">
          <option v-if="selection.bill && !base" :value="selection.bill">{{ comparison.syncing ? '等待读取所选账单' : '未找到所选账单' }}</option>
          <option value="">最新一笔</option>
          <option v-for="bill in comparison.choices" :key="bill.id" :value="bill.id">
            {{ isProbeBill(bill) ? '补测 · ' : '' }}{{ time.format(new Date(bill.created_at)) }} · {{ accountName(bill) }} · {{ bill.cost }} · #{{ bill.id }}
          </option>
        </select>
      </label>
      <Button v-if="alternate && base" variant="outline" @click="choose(alternate.id)">
        {{ isProbeBill(base) ? '用最新业务账单比价' : '用最新补测比价' }}
      </Button>
    </div>
    <template v-if="base">
      <p class="hint">账单 #{{ base.id }} · {{ time.format(new Date(base.created_at)) }} · {{ accountName(base) }} · {{ groupName(base) }} · {{ unitLabels[base.unit] }}
        <template v-if="isProbeBill(base)"> · {{ probeLabel(base) }}</template>
        <template v-if="base.response_model"> · 响应 {{ base.response_model }}</template>
      </p>
      <dl class="usage">
        <div><dt>输入 / 输出 Token</dt><dd>{{ tokens(base.input_tokens) }} / {{ tokens(base.output_tokens) }}</dd></div>
        <div><dt>缓存读 / 写 Token</dt><dd>{{ tokens(base.cache_read_tokens) }} / {{ tokens(base.cache_write_tokens) }}</dd></div>
        <div><dt>标准费用</dt><dd>{{ base.base_cost ?? '—' }}</dd></div>
        <div><dt>本地实际扣费</dt><dd>{{ base.cost }}</dd></div>
      </dl>
    </template>
    <p v-else-if="!comparison.syncing" class="empty">{{ selection.bill ? '所选日期内未找到指定账单。' : '所选日期内暂无可比价的账单。' }}</p>
  </Card>
  <Card v-if="base" class="table-card">
    <div class="section-heading">
      <h2>同用量比价 <span class="tag">{{ priced }} 个上游可比</span></h2>
      <span class="hint">按预估费用从低到高排列</span>
    </div>
    <div class="notes">
      <p v-if="isProbeBill(base)">仅比较已核账的补测。不同本机分组须有相同的分组倍率、请求模型、响应模型、计费模式和扣费来源。</p>
      <p v-else>仅比较同一本机分组、请求模型、响应模型和计费方式的业务账单，排除补测。</p>
      <p>每个上游只取查询期内的最新一笔。预估费用 = 基准账单标准费用 × 上游相对价。</p>
      <p>相对价来自本地账单的账号倍率和统计费用，缺少统计费用时使用账号倍率。结果仅供估算，实际采购价需另行核对。</p>
    </div>
    <p v-if="!base.base_cost || base.base_cost < 0" class="empty">基准账单缺少有效标准费用，请换一笔请求。</p>
    <p v-else-if="!results.length" class="empty">没有可识别上游和计费类型的同条件账单。</p>
    <template v-else>
      <p v-if="priced < 2" class="notes" role="status">可比上游不足两个，请扩大查询日期范围或更换基准请求。</p>
      <div class="table-scroll">
        <table class="data-table">
          <thead><tr>
            <th scope="col">排名</th><th scope="col">上游账户</th><th scope="col">预估费用</th>
            <th scope="col">上游相对价</th><th scope="col">样本首 Token / 总耗时</th><th scope="col">最新样本（北京时间）</th>
          </tr></thead>
          <tbody>
            <tr v-for="item in results" :key="item.row.id">
              <td>{{ item.rank ?? '—' }}</td>
              <td class="wide-cell">{{ accountName(item.row) }} <span v-if="base.account_id === item.row.account_id" class="tag">基准上游</span>
                <span v-if="isProbeBill(item.row)" class="subtext">{{ probeLabel(item.row) }}</span>
              </td>
              <td class="mono nonwrap"><strong :class="{ best: item.rank === 1 }">{{ item.amount === null ? '缺价' : amount.format(item.amount) }}</strong></td>
              <td class="nonwrap">{{ item.row.upstream_ratio == null ? '—' : amount.format(item.row.upstream_ratio) + '×' }}</td>
              <td class="nonwrap">{{ seconds(item.row.first_token_ms) }} / {{ seconds(item.row.duration_ms) }}</td>
              <td class="nonwrap">{{ time.format(new Date(item.row.created_at)) }}<span class="subtext">账单 #{{ item.row.id }}</span></td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
  </Card>
</template>

<style scoped>
.form-pair .field { min-width: min(100%, 220px); }
.form-pair .bill-select { flex-grow: 2; }
.field select { min-width: 0; width: 100%; }
.wide-cell, .hint { overflow-wrap: anywhere; }
.usage { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(185px, 100%), 1fr)); gap: 14px; margin-top: 16px; font-variant-numeric: tabular-nums; }
.usage dt, .notes { color: var(--ink-muted); font-size: 13px; }
.usage dd { margin-top: 4px; font-weight: 600; overflow-wrap: anywhere; }
.notes { padding: 10px 16px; line-height: 1.7; }
.best { color: var(--action); }
</style>
