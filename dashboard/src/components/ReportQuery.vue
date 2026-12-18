<script setup lang="ts">
import { onMounted, shallowRef, watch } from 'vue';
import { RouterLink, useRoute } from 'vue-router';
import { RefreshCw } from '@vben-core/icons';
import { Button, Card } from '@vben-core/shadcn-ui';
import { beijingDate } from '../requestSamples';
import Feedback from './Feedback.vue';

const props = defineProps<{ initialDays?: number }>();
defineSlots<{ default(props: { start: string; end: string }): unknown }>();
const route = useRoute();
const start = shallowRef(typeof route.query.start === 'string' ? route.query.start : beijingDate((props.initialDays ?? 1) - 1));
const end = shallowRef(typeof route.query.end === 'string' ? route.query.end : typeof route.query.start === 'string' ? start.value : beijingDate());
const error = shallowRef('');
const revision = shallowRef(0);

watch([start, end], () => {
  revision.value = 0;
  error.value = '';
}, { flush: 'sync' });

// 每次提交都重新创建结果区，由各报表自行读取所需的一页或汇总数据。
function read() {
  const days = (Date.parse(end.value) - Date.parse(start.value)) / 86_400_000;
  if (!Number.isInteger(days) || days < 0 || days >= 31 || end.value > beijingDate()) {
    error.value = '请选择有效的起止日期，最多查询 31 天，最晚可查到北京时间今天。';
    revision.value = 0;
    return;
  }
  error.value = '';
  revision.value++;
}

function preset(days: number) {
  start.value = beijingDate(days - 1);
  end.value = beijingDate();
  read();
}

onMounted(read);
</script>

<template>
  <div>
    <Card class="section-card">
      <form class="filters" @submit.prevent="read">
        <label class="field">开始日期<input v-model="start" type="date" :max="beijingDate()" required></label>
        <label class="field">结束日期<input v-model="end" type="date" :max="beijingDate()" :min="start" required></label>
        <div class="button-group">
          <Button type="button" variant="outline" @click="preset(1)">今天</Button>
          <Button type="button" variant="outline" @click="preset(7)">近 7 天</Button>
          <Button type="submit" class="gap-1.5">
            <RefreshCw :size="15" />{{ revision ? '重新查询' : '查询' }}
          </Button>
          <Button as-child variant="outline">
            <RouterLink v-if="route.name === 'billing'" :to="{ name: 'consumption-summary', query: { start, end } }">查看消费汇总</RouterLink>
            <RouterLink v-else :to="{ name: 'billing', query: { start, end } }">查看本地账单</RouterLink>
          </Button>
        </div>
      </form>
      <Feedback :error="error" />
      <p v-if="!revision && !error" class="hint">条件已修改，请点击「查询」。</p>
    </Card>
    <div v-if="revision" :key="[start, end, revision].join('/')">
      <slot :start="start" :end="end" />
    </div>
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
