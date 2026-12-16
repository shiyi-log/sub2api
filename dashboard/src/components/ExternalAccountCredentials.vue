<script setup lang="ts">
import { Input } from '@vben-core/shadcn-ui';

defineProps<{
  sub2api: boolean;
  legacy: boolean;
  required: boolean;
  editing?: boolean;
}>();

const email = defineModel<string>('email', { required: true });
const password = defineModel<string>('password', { required: true });
const token = defineModel<string>('token', { required: true });
const userId = defineModel<string>('userId', { required: true });
const turnstile = defineModel<string>('turnstile', { required: true });
</script>

<template>
  <template v-if="sub2api">
    <label>登录邮箱<Input v-model.trim="email" type="email" autocomplete="off" :required="required || !!password" /></label>
    <label>外站密码<Input v-model="password" type="password" autocomplete="new-password" :required="required" :placeholder="editing ? '填写密码以重新授权' : ''" /></label>
    <label v-if="!editing || password">Turnstile 验证令牌（选填）<Input v-model.trim="turnstile" type="password" autocomplete="off" /></label>
  </template>
  <template v-else>
    <label>{{ legacy ? '系统访问令牌' : '个人访问令牌' }}
      <Input v-model.trim="token" type="password" autocomplete="new-password" :required="required" :placeholder="editing ? '留空以保留现有令牌' : ''" />
    </label>
    <label v-if="legacy">用户 ID<Input v-model.trim="userId" inputmode="numeric" pattern="[1-9][0-9]*" :required="required || !!token" :readonly="editing" /></label>
    <p v-else class="hint">如需读取个人消费账单，请为该令牌授予 <code>usage:read</code> 权限。</p>
  </template>
</template>
