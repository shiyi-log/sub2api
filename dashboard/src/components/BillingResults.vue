<script setup lang="ts">
import { computed, nextTick, shallowRef, watch } from 'vue';
import { Button, Card } from '@vben-core/shadcn-ui';
import { useRoute } from 'vue-router';
import type { Bill } from '../billing';
import { groupSamples, unitLabels, type Statement } from '../requestSamples';
import { accountName, groupName, rate, seconds } from '../reportDisplay';

const props = defineProps<{ statement: Statement<Bill>; start: string; end: string }>();
const model = shallowRef('');
const route = useRoute();
const selected = shallowRef(route.query.start === props.start && route.query.end === props.end && typeof route.query.record === 'string' ? route.query.record : '');
const page = shallowRef(1);
const detailHeading = shallowRef<HTMLElement>();
const models = computed(() => [...new Set(props.statement.rows.map(row => row.model).filter(Boolean))].sort());
const count = new Intl.NumberFormat('zh-CN');
const date = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
const filtered = computed(() => props.statement.rows.filter(row => !model.value || row.model === model.value));

const chosen = computed(() => {
  if (!selected.value) return undefined;
  return [...groupSamples(filtered.value).values()].find(rows => rows.some(row => row.id === selected.value));
});
const details = computed(() => [...(selected.value ? chosen.value ?? [] : filtered.value)]
  .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at)));
const detailSize = 20;
const pages = computed(() => Math.ceil(details.value.length / detailSize));

watch(model, () => { selected.value = ''; page.value = 1; });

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
          <p v-if="chosen?.length" class="hint">{{ accountName(chosen[0]!) }} · {{ groupName(chosen[0]!) }} · {{ chosen[0]!.model }} · {{ unitLabels[chosen[0]!.unit] }} · {{ rate(chosen[0]!) }}</p>
          <p v-else-if="selected" class="hint">未在已读取的账单中找到该分组对应的记录。</p>
        </div>
        <div class="toolbar">
          <Button v-if="selected" variant="outline" size="sm" @click="showAll">显示所有分组</Button>
          <label class="field">请求模型
            <select v-model="model"><option value="">全部模型</option><option v-for="name in models" :key="name">{{ name }}</option></select>
          </label>
        </div>
      </header>
      <div class="table-scroll">
        <table class="data-table">
          <thead><tr>
            <th scope="col">北京时间</th><th scope="col">上游账户与分组</th><th scope="col">请求模型</th>
            <th scope="col">本地用户 / 密钥 ID</th><th scope="col">输入 / 输出</th><th scope="col">缓存读 / 写</th><th scope="col">首 Token / 总耗时</th>
            <th scope="col">倍率</th><th scope="col">消费金额</th>
          </tr></thead>
          <tbody>
            <tr v-for="row in details.slice((page - 1) * detailSize, page * detailSize)" :key="row.id">
              <td class="nonwrap">{{ date.format(new Date(row.created_at)) }}</td>
              <td class="wide-cell">{{ accountName(row) }}<span class="subtext">{{ groupName(row) }}</span></td>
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
        <Button variant="outline" size="sm" :disabled="page <= 1" @click="turnPage(page - 1)">上一页</Button>
        {{ page }} / {{ pages }}
        <Button variant="outline" size="sm" :disabled="page >= pages" @click="turnPage(page + 1)">下一页</Button>
      </div>
    </Card>
  </div>
</template>

<style scoped>
.billing-results { margin-top: 17px; font-variant-numeric: tabular-nums; }
.toolbar { gap: 12px; }
.toolbar .field { display: flex; align-items: center; white-space: nowrap; font-weight: 500; min-width: 0; }
.toolbar select { width: auto; max-width: 220px; }
.pager { display: flex; align-items: center; justify-content: flex-end; gap: 12px; padding: 12px 16px; border-top: 1px solid var(--line); font-size: 13px; }
.wide-cell { overflow-wrap: anywhere; }
h2[tabindex] { scroll-margin-top: 85px; }
</style>
