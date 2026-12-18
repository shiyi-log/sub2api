<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, shallowRef, watch } from 'vue';
import { RouterLink } from 'vue-router';
import { Button, Card } from '@vben-core/shadcn-ui';
import { billCount, readConsumption, sumCosts, totalsByUnit, type Consumption } from '../billing';
import { groupSamples, unitLabels, type SamplePage } from '../requestSamples';
import { accountName, groupName, rate } from '../reportDisplay';
import { loadSummary } from '../loadBills';
import { useWork } from '../workflow';
import Feedback from './Feedback.vue';

const props = defineProps<{ start: string; end: string }>();
const { busy, error, run } = useWork();
const request = new AbortController();
const result = shallowRef<SamplePage<Consumption>>();
const rows = computed(() => result.value?.items ?? []);
const partial = computed(() => result.value?.syncing);
onMounted(() => void run(async () => {
  result.value = await readConsumption(loadSummary, props.start, props.end, request.signal);
}));
onUnmounted(() => request.abort());
const model = shallowRef('');
const groupPage = shallowRef(1);
const groupHeading = shallowRef<HTMLElement>();
const models = computed(() => [...new Set(rows.value.map(row => row.model).filter(Boolean))].sort());
const count = new Intl.NumberFormat('zh-CN');
const filtered = computed(() => rows.value.filter(row => !model.value || row.model === model.value));
const totals = computed(() => totalsByUnit(filtered.value));
const accounts = computed(() => [...groupSamples(filtered.value, 'account')].map(([key, rows]) => ({
  key, label: accountName(rows[0]!), count: billCount(rows),
  amounts: totalsByUnit(rows),
})));
const groups = computed(() => [...groupSamples(filtered.value)].map(([key, rows]) => ({
  key, label: accountName(rows[0]!), name: groupName(rows[0]!), first: rows[0]!, count: billCount(rows), cost: sumCosts(rows),
})));
const groupSize = 10;
const groupPages = computed(() => Math.ceil(groups.value.length / groupSize));

watch(model, () => { groupPage.value = 1; });

async function turnPage(number: number) {
  groupPage.value = number;
  await nextTick();
  groupHeading.value?.focus({ preventScroll: true });
  groupHeading.value?.scrollIntoView({ block: 'start' });
}
</script>

<template>
  <div class="billing-results">
    <Feedback :error="error" />
    <p v-if="busy" class="hint" role="status">正在读取消费汇总…</p>
    <p v-if="partial" class="hint" role="status">正在分批同步历史账单，以下仅统计已同步记录。可重新查询获取更新。</p>
    <p v-else-if="result && !rows.length" class="empty">所选日期内没有消费记录。</p>
    <Card v-if="rows.length" class="table-card">
      <header class="section-heading">
        <h2>上游账户 <span class="tag">{{ accounts.length }} 个 · {{ count.format(billCount(filtered)) }} 笔</span></h2>
        <div class="toolbar">
          <label class="field">请求模型
            <select v-model="model"><option value="">全部模型</option><option v-for="name in models" :key="name">{{ name }}</option></select>
          </label>
        </div>
      </header>
      <div class="totals">
        <section v-for="amount in totals" :key="amount.label">
          <div class="hint">{{ amount.label }}{{ partial ? '已读小计' : '扣费合计' }} · {{ count.format(amount.count) }} 笔</div>
          <strong class="mono">{{ amount.cost }}</strong>
        </section>
      </div>
      <div class="summaries">
        <section v-for="account in accounts" :key="account.key">
          <div class="account-line">
            <h3>{{ account.label }}</h3>
            <span class="tag">{{ count.format(account.count) }} 笔</span>
          </div>
          <div class="metrics">
            <div v-for="amount in account.amounts" :key="amount.label">
              <span class="hint">{{ amount.label }}{{ partial ? '已读小计' : '扣费' }}</span>
              <b class="mono">{{ amount.cost }}</b>
            </div>
          </div>
        </section>
      </div>
      <div class="explanation hint">
        按上游账户分别统计余额和订阅扣费，未折算为采购成本。
      </div>
    </Card>

    <Card v-if="groups.length" class="table-card">
      <header class="section-heading">
        <h2 ref="groupHeading" tabindex="-1">分组小计 <span class="tag">{{ groups.length }}</span></h2>
        <span class="hint">按上游账户、模型、历史倍率和计费类型分别汇总</span>
      </header>
      <div class="table-scroll">
        <table class="data-table">
          <thead><tr>
            <th scope="col">请求模型</th><th scope="col">上游账户与分组</th><th scope="col">倍率</th><th scope="col">账单小计</th>
            <th scope="col">笔数</th><th scope="col">核对</th>
          </tr></thead>
          <tbody>
            <tr v-for="group in groups.slice((groupPage - 1) * groupSize, groupPage * groupSize)" :key="group.key">
              <td class="small-break"><strong>{{ group.first.model || '未标注' }}</strong></td>
              <td class="wide-cell">{{ group.label }}<span class="subtext">{{ group.name }}</span></td>
              <td>{{ rate(group.first) }}</td>
              <td class="mono">{{ group.cost }}<span class="subtext">{{ unitLabels[group.first.unit] }}{{ partial ? ' · 未读全' : '' }}</span></td>
              <td>{{ count.format(group.count) }}</td>
              <td><Button size="sm" variant="outline" as-child>
                <RouterLink :to="{ name: 'billing', query: { start, end, record: group.first.id } }">看明细</RouterLink>
              </Button></td>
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
.billing-results { margin-top: 17px; font-variant-numeric: tabular-nums; }
.toolbar { gap: 12px; }
.toolbar .field { display: flex; align-items: center; white-space: nowrap; font-weight: 500; min-width: 0; }
.toolbar select { width: auto; max-width: 220px; }
.totals { display: flex; flex-wrap: wrap; gap: 14px 40px; padding: 14px 18px; background: var(--action-fill); }
.totals strong { font-size: 22px; color: var(--action); overflow-wrap: anywhere; }
.totals section { min-width: 0; }
.summaries { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 420px), 1fr)); gap: 1px; background: var(--line); }
.summaries section { padding: 16px 18px; background: white; min-width: 0; }
.account-line, .metrics, .pager { display: flex; align-items: center; flex-wrap: wrap; gap: 12px; justify-content: space-between; }
.account-line h3 { font-weight: 650; overflow-wrap: anywhere; }
.metrics { margin-top: 14px; }
.metrics b { line-height: 1.8; }
.explanation, .pager { padding: 12px 16px; border-top: 1px solid var(--line); }
.explanation { background: #f9fbfc; margin-top: 0; }
.pager { justify-content: flex-end; font-size: 13px; }
.wide-cell { overflow-wrap: anywhere; }
h2[tabindex] { scroll-margin-top: 85px; }
</style>
