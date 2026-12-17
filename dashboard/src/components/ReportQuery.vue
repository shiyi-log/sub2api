<script setup lang="ts" generic="Row extends SampleIdentity">
import { onMounted, onUnmounted, shallowRef, watch } from 'vue';
import { RouterLink, useRoute } from 'vue-router';
import { RefreshCw } from '@vben-core/icons';
import { Button, Card } from '@vben-core/shadcn-ui';
import {
  beijingDate,
  readStatement,
  reusableStatement,
  sampleQuery,
  type CompletedStatement,
  type PageLoader,
  type SampleIdentity,
  type Statement,
} from '../requestSamples';
import { useWork } from '../workflow';
import Feedback from './Feedback.vue';

const props = defineProps<{ load: PageLoader<Row>; initialDays?: number }>();
defineSlots<{ default(props: { statement: Statement<Row>; start: string; end: string }): unknown }>();
const route = useRoute();
const { busy, error, run } = useWork();
const start = shallowRef(typeof route.query.start === 'string' ? route.query.start : beijingDate((props.initialDays ?? 1) - 1));
const end = shallowRef(typeof route.query.end === 'string' ? route.query.end : typeof route.query.start === 'string' ? start.value : beijingDate());
const progress = shallowRef('');
const statement = shallowRef<Statement<Row>>();
const completed = shallowRef<CompletedStatement<Row>>();
const readAt = shallowRef('');
const active = shallowRef<AbortController>();
const clock = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', dateStyle: 'short', timeStyle: 'medium', hour12: false });

watch([start, end, () => props.load], () => {
  active.value?.abort();
  statement.value = undefined;
  completed.value = undefined;
  error.value = '';
}, { flush: 'sync' });

async function read() {
  const first = start.value;
  const last = end.value;
  const days = (Date.parse(last) - Date.parse(first)) / 86_400_000;
  if (!Number.isInteger(days) || days < 0 || days >= 31 || last > beijingDate()) {
    throw new Error('请选择有效的起止日期，最多查询 31 天，最晚可查到北京时间今天。');
  }
  statement.value = undefined;
  readAt.value = '';
  const load = props.load;
  const previous = reusableStatement(completed.value, first, last, load);
  completed.value = undefined;
  active.value = new AbortController();
  const { signal } = active.value;
  try {
    const result = await readStatement(
      async (page, snapshot) => {
        const data = await load(sampleQuery(first, last, page, snapshot), signal);
        if (page === 1) readAt.value = clock.format(new Date(data.read_at));
        return data;
      },
      (count, total, reused = 0) => {
        progress.value = `已读取 ${count} / ${total} 条${reused ? ` · 复用 ${reused} 条` : ''}`;
      },
      previous,
    );
    if (signal.aborted) {
      error.value = '已停止读取。';
      return;
    }
    if (start.value !== first || end.value !== last || props.load !== load) return;
    statement.value = result;
    if (!result.error) completed.value = { statement: result, start: first, end: last, load };
  } finally {
    active.value = undefined;
    progress.value = '';
  }
}

function preset(days: number) {
  start.value = beijingDate(days - 1);
  end.value = beijingDate();
  void run(read);
}

onMounted(() => void run(read));
onUnmounted(() => active.value?.abort());
</script>

<template>
  <div>
    <Card class="section-card">
      <form class="filters" @submit.prevent="run(read)">
        <label class="field">开始日期<input v-model="start" type="date" :max="beijingDate()" required :disabled="busy"></label>
        <label class="field">结束日期<input v-model="end" type="date" :max="beijingDate()" :min="start" required :disabled="busy"></label>
        <div class="button-group">
          <Button type="button" variant="outline" :disabled="busy" @click="preset(1)">今天</Button>
          <Button type="button" variant="outline" :disabled="busy" @click="preset(7)">近 7 天</Button>
          <Button v-if="active" type="button" variant="outline" @click="active.abort()">停止读取</Button>
          <template v-else>
            <Button type="submit" class="gap-1.5" :disabled="busy">
              <RefreshCw :size="15" />{{ statement ? '重新查询' : '查询' }}
            </Button>
            <Button as-child variant="outline">
              <RouterLink v-if="route.name === 'billing'" :to="{ name: 'consumption-summary', query: { start, end } }">查看消费汇总</RouterLink>
              <RouterLink v-else :to="{ name: 'billing', query: { start, end } }">查看本地账单</RouterLink>
            </Button>
          </template>
        </div>
      </form>
      <p v-if="busy" class="hint" role="status">{{ progress || '正在读取本地消费记录…' }}</p>
      <Feedback :error="error || statement?.error" />
      <p v-if="statement && readAt" class="hint" role="status">
        北京时间 {{ readAt }} · 已读取 {{ statement.rows.length }}<template v-if="statement.error && statement.total !== undefined"> / {{ statement.total }}</template> 条
        <template v-if="statement.error">，{{ route.name === 'prices' ? '账单不完整，暂停比价' : route.name === 'billing' ? '仅显示已读明细' : '仅显示已读小计' }}。</template>
      </p>
      <p v-if="statement && !statement.error && !statement.rows.length" class="empty">所选日期内没有消费记录。</p>
      <p v-else-if="!busy && !statement && !error" class="hint">条件已修改，请点击「查询」。</p>
    </Card>
    <slot v-if="statement?.rows.length" :statement="statement" :start="start" :end="end" />
  </div>
</template>

<style scoped>
.filters { display: flex; align-items: flex-end; flex-wrap: wrap; gap: 12px; }
.filters .field { min-width: 0; }
.filters .button-group { gap: 8px; }
.hint { margin-top: 12px; }
@media (max-width: 720px) {
  .filters { align-items: stretch; }
  .filters .field { flex: 1; }
}
</style>
