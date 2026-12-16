<script lang="ts">
export type ProbeSchedule = {
  model: string;
  protocol: string;
  interval_minutes: number;
};

export type ProbeScheduleInput = { enabled: false } | ({ enabled: true } & ProbeSchedule);

export function intervalLabel(minutes: number): string {
  return minutes < 60 ? `${minutes} 分钟` : `${minutes / 60} 小时`;
}
</script>

<script setup lang="ts">
import { computed, reactive } from 'vue';
import { Input, VbenButton } from '@vben-core/shadcn-ui';
import { localTime, protocols } from '../domain';

const props = defineProps<{
  schedule?: ProbeSchedule;
  startedAt?: string;
  defaultProtocol: string;
  defaultModel: string;
  models: string[];
  blockedReason: string;
  busy: boolean;
}>();
const emit = defineEmits<{ save: [input: ProbeScheduleInput] }>();
const intervals = [15, 30, 60, 360, 1440];
const draft = reactive({
  protocol: props.schedule?.protocol ?? props.defaultProtocol,
  model: props.schedule?.model ?? props.defaultModel,
  interval_minutes: props.schedule?.interval_minutes ?? 60,
});
const nextDue = computed(() => {
  if (!props.startedAt) return '';
  const due = Date.parse(props.startedAt) + draft.interval_minutes * 60_000;
  return Number.isFinite(due) ? localTime(new Date(due).toISOString()) : '';
});

function save(): void {
  if (!props.busy && !props.blockedReason && draft.model.trim()) {
    emit('save', { enabled: true, ...draft, model: draft.model.trim() });
  }
}
</script>

<template>
  <form class="form-stack" @submit.prevent="save">
    <p v-if="blockedReason" class="feedback status-warn">{{ blockedReason }}</p>
    <label>调用协议
      <select v-model="draft.protocol" required :disabled="busy || !!blockedReason">
        <option v-for="item in protocols" :key="item.value" :value="item.value">{{ item.label }}</option>
      </select>
    </label>
    <label>模型 ID
      <Input v-model.trim="draft.model" list="schedule-models" required maxlength="256" placeholder="选择或输入要测速的模型" :disabled="busy || !!blockedReason" />
      <datalist id="schedule-models"><option v-for="model in models" :key="model" :value="model" /></datalist>
    </label>
    <label>测速间隔
      <select v-model="draft.interval_minutes" :disabled="busy || !!blockedReason">
        <option v-for="minutes in intervals" :key="minutes" :value="minutes">每 {{ intervalLabel(minutes) }}</option>
      </select>
    </label>
    <p v-if="startedAt" class="hint">上次定时尝试于 {{ localTime(startedAt) }}</p>
    <p v-if="!blockedReason" class="hint">
      管理台每分钟检查一次到期任务。
      {{ nextDue ? '按所选间隔，下次到期时间为 ' + nextDue + '，已到期的任务将在下一轮执行。' : '首次开启后将在下一轮执行。' }}
    </p>
    <p v-if="!blockedReason" class="feedback status-warn">
      每次测速会向模型发送一次真实请求，可能产生费用。按当前间隔，每天最多定时调用 {{ 1440 / draft.interval_minutes }} 次。
    </p>
    <div class="form-actions">
      <VbenButton v-if="schedule" type="button" variant="outline" :disabled="busy" @click="emit('save', { enabled: false })">关闭定时测速</VbenButton>
      <VbenButton v-if="!blockedReason" type="submit" :disabled="busy || !draft.model.trim()">{{ schedule ? '保存更改' : '确认开启定时测速' }}</VbenButton>
    </div>
  </form>
</template>
