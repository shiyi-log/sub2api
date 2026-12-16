<script setup lang="ts">
import { reactive, shallowRef, useTemplateRef } from 'vue';
import { VbenButton } from '@vben-core/shadcn-ui';
import { api, RequestError, segment } from '../api';
import { probeRouteError, probeRouteIds } from '../probeRoute';
import Feedback from './Feedback.vue';

const props = defineProps<{
  keyId: string;
  ready: boolean;
  configured: boolean;
  scheduled: boolean;
  busy: boolean;
}>();
const emit = defineEmits<{ updated: [configured: boolean] }>();
const saving = defineModel<boolean>('saving', { required: true });
const details = useTemplateRef<HTMLDetailsElement>('details');
const secret = useTemplateRef<HTMLInputElement>('secret');
const opened = shallowRef(false);
const removing = shallowRef(false);
const error = shallowRef('');
const ids = reactive({ account: '', group: '', key: '' });

function toggle() {
  opened.value = !!details.value?.open;
  if (!opened.value) {
    removing.value = false;
    error.value = '';
    ids.account = ids.group = ids.key = '';
  }
}

async function submit(remove: boolean) {
  if (props.busy || saving.value || props.scheduled || remove !== removing.value) return;
  if (remove && !props.configured) return;
  const numbers = probeRouteIds(ids.account, ids.group, ids.key);
  if (!remove && !numbers) {
    error.value = '三个编号都应为有效的正整数。';
    return;
  }
  // 凭据仅用于本次同源提交，不保存在响应式状态或事件参数中。
  const token = secret.value?.value ?? '';
  if (secret.value) secret.value.value = '';
  if (!remove && (!token || /[\s\0]/.test(token) || token.length > 4096)) {
    error.value = '请输入有效的本机补测密钥，不能包含空白字符。';
    return;
  }
  error.value = '';
  saving.value = true;
  try {
    const result = await api<{ probe_route_ready: boolean }>(
      '/keys/' + segment(props.keyId) + '/probe-route', remove ? 'DELETE' : 'PUT',
      remove ? undefined : { ...numbers, token },
    );
    if (result?.probe_route_ready !== !remove) {
      error.value = probeRouteError('');
      return;
    }
    if (details.value) details.value.open = false;
    emit('updated', !remove);
  } catch (failure) {
    error.value = probeRouteError(failure instanceof RequestError ? failure.code : '');
  } finally {
    saving.value = false;
  }
}
</script>

<template>
  <details ref="details" class="probe-route" @toggle="toggle">
    <summary>本机补测专用路由 · {{ ready ? '已配置' : configured ? '需重新配置' : '未配置' }}</summary>
    <p v-if="scheduled" class="hint">请先关闭定时测速，再修改或移除补测路由。</p>
    <template v-else-if="opened">
      <Feedback :error="error" />
      <div v-if="removing" class="form-stack">
        <p class="hint">仅移除管理台保存的路由。原站密钥和分组会保留，业务调度保持不变。</p>
        <div class="form-actions">
          <VbenButton variant="outline" :disabled="busy || saving" @click="removing = false">取消</VbenButton>
          <VbenButton variant="destructive" :disabled="busy || saving" @click="submit(true)">确认移除路由</VbenButton>
        </div>
      </div>
      <form v-else class="form-stack" autocomplete="off" @submit.prevent="submit(false)">
        <p class="hint">请先为当前密钥绑定唯一的本机上游。在本机原站创建专属标准分组，仅加入这个上游，倍率设为 1×，关闭所有兜底。组内只保留一把启用的补测密钥，每 24 小时限额须大于 0 且不超过 $0.05。</p>
        <div class="form-grid">
          <label>本机上游账户 ID<input v-model.trim="ids.account" inputmode="numeric" pattern="[1-9][0-9]*" required :disabled="busy || saving"></label>
          <label>本机专属分组 ID<input v-model.trim="ids.group" inputmode="numeric" pattern="[1-9][0-9]*" required :disabled="busy || saving"></label>
          <label class="full-width">本机补测密钥 ID<input v-model.trim="ids.key" inputmode="numeric" pattern="[1-9][0-9]*" required :disabled="busy || saving"></label>
          <label class="full-width">本机补测密钥<input ref="secret" type="password" required autocomplete="off" spellcheck="false" maxlength="4096" :disabled="busy || saving" placeholder="仅填写本机专用推理密钥"></label>
        </div>
        <p class="hint">密钥仅提交到当前管理台，加密保存。保存路由后仍需单独开启定时测速。</p>
        <div class="form-actions">
          <VbenButton v-if="configured" type="button" variant="outline" :disabled="busy || saving" @click="removing = true">移除路由</VbenButton>
          <VbenButton type="submit" :disabled="busy || saving">{{ configured ? '校验并更新路由' : '校验并保存路由' }}</VbenButton>
        </div>
      </form>
    </template>
  </details>
</template>

<style scoped>
.probe-route { margin-block: 8px 14px; padding: 10px 12px; border: 1px solid var(--line); border-radius: 7px; }
.probe-route summary { cursor: pointer; color: var(--action); font-weight: 600; font-size: 13px; }
.form-stack { margin-top: 8px; }
</style>
