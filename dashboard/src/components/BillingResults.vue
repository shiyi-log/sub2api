<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, shallowRef, watch } from 'vue';
import { Button, Card } from '@vben-core/shadcn-ui';
import { RouterLink, useRoute } from 'vue-router';
import { RequestError } from '../api';
import { billPageSize, isProbeBill, probeLabel, readBillPage, type Bill, type BillSource } from '../billing';
import { loadBills } from '../loadBills';
import { unitLabels, type SamplePage } from '../requestSamples';
import { accountName, groupName, rate, seconds } from '../reportDisplay';
import { useWork } from '../workflow';
import Feedback from './Feedback.vue';

const props = defineProps<{ start: string; end: string }>();
const model = shallowRef('');
const route = useRoute();
const source = shallowRef<BillSource>(route.query.probe === '1' ? 'probes' : 'all');
const selected = shallowRef(route.query.start === props.start && route.query.end === props.end && typeof route.query.record === 'string' ? route.query.record : '');
const result = shallowRef<SamplePage<Bill>>();
const detailHeading = shallowRef<HTMLElement>();
const { busy, error, run } = useWork();
const request = new AbortController();
const restarted = shallowRef(false);
const models = computed(() => [...new Set([...(result.value?.models ?? []), model.value, ...details.value.map(row => row.model)].filter(Boolean))].sort());
const count = new Intl.NumberFormat('zh-CN');
const date = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
const details = computed(() => result.value?.items ?? []);
const chosen = computed(() => selected.value ? details.value[0] : undefined);
const page = computed(() => result.value?.page ?? 1);
const pages = computed(() => Math.ceil((result.value?.total ?? 0) / billPageSize));

function read(number = 1, snapshot = '') {
  return run(async () => {
    const filters = { start: props.start, end: props.end, model: model.value, source: source.value, record: selected.value };
    restarted.value = false;
    try {
      result.value = await readBillPage(loadBills, filters, request.signal, number, snapshot);
    } catch (e) {
      if (!snapshot || !(e instanceof RequestError) || e.status !== 409) throw e;
      result.value = undefined;
      result.value = await readBillPage(loadBills, filters, request.signal);
      restarted.value = true;
    }
  });
}

onMounted(() => void read());
onUnmounted(() => request.abort());
watch([source, model], showAll);

async function turnPage(number: number) {
  await read(number, result.value?.snapshot);
  await nextTick();
  detailHeading.value?.focus({ preventScroll: true });
  detailHeading.value?.scrollIntoView({ block: 'start' });
}

function showAll() {
  selected.value = '';
  result.value = undefined;
  void read();
}
</script>

<template>
  <div class="billing-results">
    <Card class="table-card">
      <header class="section-heading">
        <div>
          <h2 ref="detailHeading" tabindex="-1">账单明细 <span v-if="result" class="tag">{{ count.format(result.total) }} 条</span></h2>
          <p v-if="chosen" class="hint">{{ accountName(chosen) }} · {{ groupName(chosen) }} · {{ chosen.model }} · {{ unitLabels[chosen.unit] }} · {{ rate(chosen) }}</p>
          <p v-else-if="selected && result && !result.syncing" class="hint">{{ source === 'probes' ? '未在已读取的账单中找到这笔补测。' : '未在已读取的账单中找到该分组对应的记录。' }}</p>
        </div>
        <div class="toolbar">
          <Button v-if="selected" :disabled="busy" variant="outline" size="sm" @click="showAll">{{ source === 'probes' ? '显示全部补测' : '显示所有分组' }}</Button>
          <label class="field">请求来源
            <select v-model="source" :disabled="busy">
              <option value="all">全部来源</option>
              <option value="probes">仅补测</option>
              <option value="other">排除补测</option>
            </select>
          </label>
          <label class="field">请求模型
            <select v-model="model" :disabled="busy"><option value="">全部模型</option><option v-for="name in models" :key="name">{{ name }}</option></select>
          </label>
        </div>
      </header>
      <Feedback :error="error" />
      <p v-if="busy" class="message hint" role="status">正在读取账单…</p>
      <p v-else-if="restarted" class="message hint" role="status">账单已变化，已返回第一页。</p>
      <p v-if="result?.syncing" class="message hint" role="status">正在分批同步历史账单。筛选结果仅包含已同步记录，可重新查询获取更新。</p>
      <p v-if="result && !result.syncing && !details.length && !selected" class="empty">没有符合当前筛选条件的账单。</p>
      <div v-if="details.length" class="table-scroll">
        <table class="data-table">
          <thead><tr>
            <th scope="col">北京时间 / 账单号</th><th scope="col">上游账户与分组</th><th scope="col">请求模型</th>
            <th scope="col">本地用户 / 密钥 ID</th><th scope="col">输入 / 输出</th><th scope="col">缓存读 / 写</th><th scope="col">首 Token / 总耗时</th>
            <th scope="col">倍率</th><th scope="col">消费金额</th><th scope="col">操作</th>
          </tr></thead>
          <tbody>
            <tr v-for="row in details" :key="row.id">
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
        <Button variant="outline" size="sm" :disabled="busy || page <= 1" @click="turnPage(page - 1)">上一页</Button>
        {{ page }} / {{ pages }}
        <Button variant="outline" size="sm" :disabled="busy || page >= pages" @click="turnPage(page + 1)">下一页</Button>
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
.message { margin: 8px 16px 12px; }
.wide-cell { overflow-wrap: anywhere; }
.probe { display: block; width: fit-content; margin-bottom: 4px; color: #155a82; background: #e7f3ff; }
.section-heading .hint { overflow-wrap: anywhere; }
@media (max-width: 640px) {
  .toolbar, .toolbar .field { width: 100%; }
  .toolbar select { flex: 1; max-width: none; }
}
h2[tabindex] { scroll-margin-top: 85px; }
</style>
