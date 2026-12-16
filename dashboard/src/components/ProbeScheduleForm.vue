<script lang="ts">
export type ProbeSchedule = {
  model: string;
  protocol: string;
  interval_minutes: number;
  idle_only?: boolean;
  follow_latest?: boolean;
};

export type ProbeScheduleInput = { enabled: false } | ({ enabled: true } & ProbeSchedule);

export function intervalLabel(minutes: number): string {
  return minutes < 60 ? `${minutes} 分钟` : `${minutes / 60} 小时`;
}
</script>

<script setup lang="ts">
import { computed, reactive, watch } from 'vue';
import { Switch, VbenButton } from '@vben-core/shadcn-ui';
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

const draft = reactive({
  protocol: props.schedule?.protocol ?? props.defaultProtocol,
  model: props.schedule && props.models.includes(props.schedule.model) ? props.schedule.model : props.schedule && !props.schedule.follow_latest ? '' : props.defaultModel,
  follow_latest: props.schedule?.follow_latest ?? true,
  idle_only: props.schedule ? !!props.schedule.idle_only : true,
  interval_minutes: props.schedule?.interval_minutes ?? 120,
});
const intervals = computed(() => draft.idle_only ? [120, 360, 1440] : [15, 30, 60, 120, 360, 1440]);
watch(() => draft.idle_only, idle => {
  if (idle && draft.interval_minutes < 120) draft.interval_minutes = 120;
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
    <label class="checkrow">
      <Switch v-model="draft.idle_only" aria-label="仅空闲时补测" :disabled="busy || !!blockedReason" /> 仅空闲时补测
    </label>
    <p class="hint" v-if="draft.idle_only">按这把密钥的累计用量变化、上次测速和已绑定本机账户的最近调用判断。目录刷新不计入。未绑定的密钥无法识别管理台以外的所有调用。</p>
    <label>调用协议
      <select v-model="draft.protocol" required :disabled="busy || !!blockedReason">
        <option v-for="item in protocols" :key="item.value" :value="item.value">{{ item.label }}</option>
      </select>
    </label>
    <p v-if="schedule && !models.includes(schedule.model)" class="hint">原模型 {{ schedule.model }} 已不在最新列表，请核对跟随型号或重新选择。</p>
    <label>最新文本模型
      <select v-model="draft.model" required :disabled="busy || !!blockedReason || !models.length">
        <option value="" disabled>{{ models.length ? '请选择最新模型' : '暂无最新模型，请先检查密钥目录' }}</option>
        <option v-for="model in models" :key="model">{{ model }}</option>
      </select>
    </label>
    <label class="checkrow"><Switch v-model="draft.follow_latest" aria-label="同型号跟随新版" :disabled="busy || !!blockedReason" /> 同型号跟随新版</label>
    <p class="hint">跟随新版可能改变费用。关闭后，原模型不再是最新版时暂停测速。不会自动切换到其他型号。</p>
    <label>{{ draft.idle_only ? '空闲时长' : '测速间隔' }}
      <select v-model="draft.interval_minutes" :disabled="busy || !!blockedReason">
        <option v-for="minutes in intervals" :key="minutes" :value="minutes">{{ draft.idle_only ? '空闲' : '每' }} {{ intervalLabel(minutes) }}</option>
      </select>
    </label>
    <p v-if="startedAt" class="hint">上次定时尝试于 {{ localTime(startedAt) }}</p>
    <p v-if="!blockedReason && draft.idle_only" class="hint">每分钟检查。已空闲满 {{ intervalLabel(draft.interval_minutes) }} 的密钥可能在下一轮发出一次请求。失败后也会等待完整间隔。</p>
    <p v-else-if="!blockedReason" class="hint">
      管理台每分钟检查一次到期任务。
      {{ nextDue ? '按所选间隔，下次到期时间为 ' + nextDue + '，已到期的任务将在下一轮执行。' : '首次开启后将在下一轮执行。' }}
    </p>
    <p v-if="!blockedReason" class="feedback status-warn">
      每次测速会向模型发送一次真实请求，可能产生费用。按当前间隔，每天最多定时调用 {{ 1440 / draft.interval_minutes }} 次。
    </p>
    <div class="form-actions">
      <VbenButton v-if="schedule" type="button" variant="outline" :disabled="busy" @click="emit('save', { enabled: false })">关闭定时测速</VbenButton>
      <VbenButton v-if="!blockedReason" type="submit" :disabled="busy || !draft.model.trim()">{{ schedule ? '保存更改' : draft.idle_only ? '确认开启空闲补测' : '确认开启定时测速' }}</VbenButton>
    </div>
  </form>
</template>
