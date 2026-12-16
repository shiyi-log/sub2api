<script setup lang="ts">
import { computed, nextTick, shallowRef, watch } from 'vue';
import { Button, Card } from '@vben-core/shadcn-ui';
import { RouterLink, useRoute } from 'vue-router';
import { billDetails, isProbeBill, probeLabel, type Bill, type BillSource } from '../billing';
import { unitLabels, type Statement } from '../requestSamples';
import { accountName, groupName, rate, seconds } from '../reportDisplay';

const props = defineProps<{ statement: Statement<Bill>; start: string; end: string }>();
const model = shallowRef('');
const route = useRoute();
const source = shallowRef<BillSource>(route.query.probe === '1' ? 'probes' : 'all');
const selected = shallowRef(route.query.start === props.start && route.query.end === props.end && typeof route.query.record === 'string' ? route.query.record : '');
const page = shallowRef(1);
const detailHeading = shallowRef<HTMLElement>();
const models = computed(() => [...new Set(props.statement.rows.map(row => row.model).filter(Boolean))].sort());
const count = new Intl.NumberFormat('zh-CN');
const date = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
const details = computed(() => billDetails(props.statement.rows, model.value, source.value, selected.value)
  .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at)));
const chosen = computed(() => selected.value ? details.value[0] : undefined);
const detailSize = 20;
const pages = computed(() => Math.ceil(details.value.length / detailSize));

watch([source, model], showAll);

async function turnPage(number: number) {
  page.value = number;
  await nextTick();
  detailHeading.value?.focus({ preventScroll: true });
  detailHeading.value?.scrollIntoView({ block: 'start' });
}

function showAll() {
  selected.value = '';
  page.value = 1;
}
</script>

<template>
  <div class="billing-results">
    <Card class="table-card">
      <header class="section-heading">
        <div>
          <h2 ref="detailHeading" tabindex="-1">账单明细 <span class="tag">{{ count.format(details.length) }} 条</span></h2>
          <p v-if="chosen" class="hint">{{ accountName(chosen) }} · {{ groupName(chosen) }} · {{ chosen.model }} · {{ unitLabels[chosen.unit] }} · {{ rate(chosen) }}</p>
          <p v-else-if="selected" class="hint">{{ source === 'probes' ? '未在已读取的账单中找到这笔补测。' : '未在已读取的账单中找到该分组对应的记录。' }}</p>
        </div>
        <div class="toolbar">
          <Button v-if="selected" variant="outline" size="sm" @click="showAll">{{ source === 'probes' ? '显示全部补测' : '显示所有分组' }}</Button>
          <label class="field">请求来源
            <select v-model="source">
              <option value="all">全部来源</option>
              <option value="probes">仅补测</option>
              <option value="other">排除补测</option>
            </select>
          </label>
          <label class="field">请求模型
            <select v-model="model"><option value="">全部模型</option><option v-for="name in models" :key="name">{{ name }}</option></select>
          </label>
        </div>
      </header>
      <p v-if="!details.length && !selected" class="empty">没有符合当前筛选条件的账单。</p>
      <div v-if="details.length" class="table-scroll">
        <table class="data-table">
          <thead><tr>
            <th scope="col">北京时间 / 账单号</th><th scope="col">上游账户与分组</th><th scope="col">请求模型</th>
            <th scope="col">本地用户 / 密钥 ID</th><th scope="col">输入 / 输出</th><th scope="col">缓存读 / 写</th><th scope="col">首 Token / 总耗时</th>
            <th scope="col">倍率</th><th scope="col">消费金额</th><th scope="col">操作</th>
          </tr></thead>
          <tbody>
            <tr v-for="row in details.slice((page - 1) * detailSize, page * detailSize)" :key="row.id">
              <td class="nonwrap">{{ date.format(new Date(row.created_at)) }}<span class="subtext mono">#{{ row.id }}</span></td>
              <td class="wide-cell">
                <span v-if="isProbeBill(row)" class="tag probe">{{ probeLabel(row) }}</span>
                {{ accountName(row) }}<span class="subtext">{{ groupName(row) }}</span>
              </td>
              <td class="small-break">{{ row.model || '未标注' }}<span v-if="row.response_model && row.response_model !== row.model" class="subtext">响应 {{ row.response_model }}</span></td>
              <td class="nonwrap mono">{{ row.user_id || '—' }} / {{ row.api_key_id || '—' }}</td>
              <td class="nonwrap">{{ count.format(row.input_tokens) }} / {{ count.format(row.output_tokens) }}</td>
              <td class="nonwrap">{{ row.cache_read_tokens?.toLocaleString('zh-CN') ?? '—' }} / {{ row.cache_write_tokens?.toLocaleString('zh-CN') ?? '—' }}</td>
              <td class="nonwrap">{{ seconds(row.first_token_ms) }} / {{ seconds(row.duration_ms) }}</td>
              <td>{{ rate(row) }}</td>
              <td class="mono">{{ row.cost }}<span class="subtext">{{ unitLabels[row.unit] }}</span></td>
              <td><RouterLink class="nonwrap" :to="{ name: 'prices', query: { start, end, bill: row.id } }">用此单比价</RouterLink></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-if="pages > 1" class="pager">
        <Button variant="outline" size="sm" :disabled="page <= 1" @click="turnPage(page - 1)">上一页</Button>
        {{ page }} / {{ pages }}
        <Button variant="outline" size="sm" :disabled="page >= pages" @click="turnPage(page + 1)">下一页</Button>
      </div>
    </Card>
  </div>
</template>

<style scoped>
.billing-results { margin-top: 17px; font-variant-numeric: tabular-nums; }
.toolbar { gap: 12px; max-width: 100%; }
.toolbar .field { display: flex; align-items: center; white-space: nowrap; font-weight: 500; min-width: 0; }
.toolbar select { width: auto; max-width: 220px; }
.pager { display: flex; align-items: center; justify-content: flex-end; gap: 12px; padding: 12px 16px; border-top: 1px solid var(--line); font-size: 13px; }
.wide-cell { overflow-wrap: anywhere; }
.probe { display: block; width: fit-content; margin-bottom: 4px; color: #155a82; background: #e7f3ff; }
.section-heading .hint { overflow-wrap: anywhere; }
@media (max-width: 640px) {
  .toolbar, .toolbar .field { width: 100%; }
  .toolbar select { flex: 1; max-width: none; }
}
h2[tabindex] { scroll-margin-top: 85px; }
</style>
