<script setup lang="ts">
import { computed, nextTick, shallowRef, watch } from 'vue';
import { Button, Card } from '@vben-core/shadcn-ui';
import { sumCosts, type Bill } from '../billing';
import { groupSamples, unitLabels, type Statement } from '../requestSamples';
import { accountName, groupName, rate, seconds } from '../reportDisplay';

const props = defineProps<{ statement: Statement<Bill> }>();
const model = shallowRef('');
const selected = shallowRef('');
const page = shallowRef(1);
const groupPage = shallowRef(1);
const detailHeading = shallowRef<HTMLElement>();
const groupHeading = shallowRef<HTMLElement>();
const models = computed(() => [...new Set(props.statement.rows.map(row => row.model).filter(Boolean))].sort());
const count = new Intl.NumberFormat('zh-CN');
const date = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
const filtered = computed(() => props.statement.rows.filter(row => !model.value || row.model === model.value));
const accounts = computed(() => [...groupSamples(filtered.value, 'account')].map(([key, rows]) => ({
  key, label: accountName(rows[0]!), count: rows.length,
  amounts: [...new Set(rows.map(row => row.unit))].map(unit => ({
    label: unitLabels[unit], cost: sumCosts(rows.filter(row => row.unit === unit)),
  })),
})));
const groups = computed(() => [...groupSamples(filtered.value)].map(([key, rows]) => ({
  key, label: accountName(rows[0]!), name: groupName(rows[0]!), first: rows[0]!, rows, cost: sumCosts(rows),
})));
const chosen = computed(() => groups.value.find(group => group.key === selected.value));
const details = computed(() => groups.value.filter(group => !selected.value || selected.value === group.key)
  .flatMap(group => group.rows.map(row => ({ row, group, time: Date.parse(row.created_at) })))
  .sort((a, b) => b.time - a.time));

const groupSize = 10;
const detailSize = 20;
const groupPages = computed(() => Math.ceil(groups.value.length / groupSize));
const pages = computed(() => Math.ceil(details.value.length / detailSize));

watch(model, () => { selected.value = ''; page.value = 1; groupPage.value = 1; });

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
        <h2>消费汇总</h2>
        <div class="toolbar">
          <label class="field">请求模型
            <select v-model="model"><option value="">全部模型</option><option v-for="name in models" :key="name">{{ name }}</option></select>
          </label>
        </div>
      </header>
      <div class="summaries">
        <section v-for="account in accounts" :key="account.key">
          <div class="account-line">
            <h3>{{ account.label }}</h3>
            <span class="tag">{{ count.format(account.count) }} 笔</span>
          </div>
          <div class="metrics">
            <div v-for="amount in account.amounts" :key="amount.label">
              <span class="hint">{{ amount.label }}{{ statement.error ? '已读小计' : '扣费' }}</span>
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
              <td class="mono">{{ group.cost }}<span class="subtext">{{ unitLabels[group.first.unit] }}{{ statement.error ? ' · 未读全' : '' }}</span></td>
              <td>{{ count.format(group.rows.length) }}</td>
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
            <th scope="col">北京时间</th><th scope="col">上游账户与分组</th><th scope="col">请求模型</th>
            <th scope="col">本地用户 / 密钥 ID</th><th scope="col">输入 / 输出</th><th scope="col">缓存读 / 写</th><th scope="col">首 Token / 总耗时</th>
            <th scope="col">倍率</th><th scope="col">消费金额</th>
          </tr></thead>
          <tbody>
            <tr v-for="{ row, group } in details.slice((page - 1) * detailSize, page * detailSize)" :key="group.key + row.id">
              <td class="nonwrap">{{ date.format(new Date(row.created_at)) }}</td>
              <td class="wide-cell">{{ group.label }}<span class="subtext">{{ group.name }}</span></td>
              <td class="small-break">{{ row.model || '未标注' }}<span v-if="row.response_model && row.response_model !== row.model" class="subtext">响应 {{ row.response_model }}</span></td>
              <td class="nonwrap mono">{{ row.user_id || '—' }} / {{ row.api_key_id || '—' }}</td>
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
.explanation, .pager { padding: 12px 16px; border-top: 1px solid var(--line); }
.explanation { background: #f9fbfc; margin-top: 0; }
.pager { justify-content: flex-end; font-size: 13px; }
.wide-cell { overflow-wrap: anywhere; }
h2[tabindex] { scroll-margin-top: 85px; }
</style>
