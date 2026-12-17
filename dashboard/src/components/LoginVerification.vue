<script setup lang="ts">
import { Input } from '@vben-core/shadcn-ui';
import { shallowRef, watch } from 'vue';
import { RouterLink } from 'vue-router';
import { api, segment } from '../api';

const props = defineProps<{ siteId?: string }>();
const turnstile = defineModel<string>({ required: true });
const backendMode = shallowRef(false);
const verification = shallowRef<'checking' | 'required' | 'disabled' | 'unknown'>('unknown');

watch(() => props.siteId, async (id, previousId, onCleanup) => {
  backendMode.value = false;
  if (previousId !== undefined) turnstile.value = '';
  // 通用网关首次添加面板时还没有可查询的站点编号，保留手工输入。
  if (!id) {
    verification.value = 'unknown';
    return;
  }
  const controller = new AbortController();
  onCleanup(() => controller.abort());
  verification.value = 'checking';
  try {
    const result = await api<{ turnstile_enabled: boolean; backend_mode_enabled: boolean }>(
      '/external-sites/' + segment(id) + '/login-requirements', 'GET', undefined, controller.signal,
    );
    if (controller.signal.aborted) return;
    backendMode.value = result.backend_mode_enabled;
    verification.value = result.turnstile_enabled ? 'required' : 'disabled';
  } catch {
    if (!controller.signal.aborted) verification.value = 'unknown';
  }
}, { immediate: true });
</script>

<template>
  <p v-if="backendMode" class="hint" role="status">该站已启用后台模式，普通用户暂时无法登录或同步账号。</p>
  <template v-if="verification !== 'disabled'">
    <p v-if="verification === 'checking'" class="hint" role="status">正在检查外站登录要求…</p>
    <template v-else>
      <div v-if="verification === 'required'" class="rounded-md border p-3 text-sm" role="status">
        <p>该站已启用 Turnstile 人机验证。仅凭邮箱和密码无法绑定，管理台也无法直接使用外站的网页登录状态。</p>
        <p>若外站未提供第三方登录验证令牌，可先使用
          <RouterLink class="underline" :to="{ name: 'keys', query: { scope: 'external', site: siteId } }">上游密钥</RouterLink>。查看账号余额仍需单独授权。
        </p>
      </div>
      <label>Turnstile 验证令牌（{{ verification === 'required' ? '必填' : '按外站要求填写' }}）
        <Input v-model.trim="turnstile" type="password" autocomplete="off" :required="verification === 'required'" />
      </label>
    </template>
  </template>
</template>
