<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef } from 'vue';
import { RouterLink } from 'vue-router';
import { Card, Input, VbenButton } from '@vben-core/shadcn-ui';
import { api, segment } from '../api';
import { localTime, type Account } from '../domain';
import { useWork } from '../workflow';
import Feedback from './Feedback.vue';
import PanelDialog from './PanelDialog.vue';
import StatusTag from './StatusTag.vue';

const { siteId } = defineProps<{ siteId: string }>();
const accounts = shallowRef<Account[]>([]);
const selected = shallowRef<Account>();
const dialog = shallowRef<'edit' | 'totp' | 'remove'>();
const challenge = shallowRef('');
const form = reactive({ name: '', email: '', password: '', turnstileToken: '', totp: '' });
const { busy, error, notice, run } = useWork();
const dialogTitle = computed(() => {
  if (dialog.value === 'edit') return '编辑历史用户账号';
  if (dialog.value === 'totp') return '用户账号双重验证';
  return '移除历史用户账号';
});

function accountPath(id: string): string {
  return `/accounts/${segment(id)}`;
}

async function load(): Promise<void> {
  accounts.value = (await api<Account[]>(`/sites/${segment(siteId)}/accounts`)) ?? [];
}

function check(id: string): Promise<void> {
  return run(async () => {
    const updated = await api<Account>(accountPath(id) + '/sync', 'POST');
    accounts.value = accounts.value.map((account) => account.id === id ? updated : account);
  });
}

function open(mode: 'edit' | 'remove', account: Account): void {
  error.value = '';
  notice.value = '';
  selected.value = account;
  dialog.value = mode;
  form.name = account.name;
  form.email = typeof account.profile?.email === 'string' ? account.profile.email : '';
}

function close(): void {
  error.value = '';
  selected.value = undefined;
  dialog.value = undefined;
  challenge.value = '';
  Object.assign(form, { name: '', email: '', password: '', turnstileToken: '', totp: '' });
}

function save(id: string): Promise<void> {
  return run(async () => {
    const updated = await api<Account | { challenge_id: string; requires_2fa: true }>(
      accountPath(id), 'PUT', {
        name: form.name,
        email: form.password ? form.email : undefined,
        password: form.password || undefined,
        turnstile_token: form.password ? form.turnstileToken || undefined : undefined,
      },
    );
    form.password = '';
    form.turnstileToken = '';
    if ('requires_2fa' in updated) {
      challenge.value = updated.challenge_id;
      dialog.value = 'totp';
      return;
    }
    accounts.value = accounts.value.map((account) => account.id === id ? updated : account);
    close();
  }, '已保存用户账号。');
}

function completeTOTP(id: string): Promise<void> {
  return run(async () => {
    const updated = await api<Account>(`/sites/${segment(siteId)}/accounts/totp`, 'POST', {
      challenge_id: challenge.value, totp_code: form.totp,
    });
    accounts.value = accounts.value.map((account) => account.id === id ? updated : account);
    close();
  }, '已重新授权用户账号。');
}

function remove(id: string): Promise<void> {
  return run(async () => {
    await api(accountPath(id), 'DELETE');
    accounts.value = accounts.value.filter((account) => account.id !== id);
    close();
  }, '已移除用户账号。');
}

onMounted(() => void run(load));
</script>

<template>
  <Card v-if="accounts.length || error" class="table-card">
    <div class="section-heading flex-wrap">
      <h2>历史用户账号</h2>
      <div class="button-group">
        <VbenButton as-child variant="outline" size="sm">
          <RouterLink :to="{ name: 'keys' }">管理已有密钥</RouterLink>
        </VbenButton>
        <VbenButton type="button" variant="outline" size="sm" :disabled="busy" @click="run(load)">刷新账号</VbenButton>
      </div>
    </div>
    <Feedback v-if="!selected" :error="error" :notice="notice" />
    <div v-if="accounts.length" class="table-scroll">
      <table class="data-table">
        <thead><tr><th scope="col">账号</th><th scope="col">最近检查</th><th scope="col">操作</th></tr></thead>
        <tbody>
          <tr v-for="account in accounts" :key="account.id">
            <td><strong>{{ account.name }}</strong></td>
            <td>
              <StatusTag :value="account.check_status" />
              <span class="subtext">{{ localTime(account.checked_at) }}</span>
              <span v-if="account.check_error" class="subtext">{{ account.check_error }}</span>
            </td>
            <td><div class="button-group">
              <VbenButton type="button" variant="outline" size="sm" :disabled="busy" @click="check(account.id)">立即检查</VbenButton>
              <VbenButton type="button" variant="outline" size="sm" :disabled="busy" @click="open('edit', account)">编辑</VbenButton>
              <VbenButton type="button" variant="destructive" size="sm" :disabled="busy" @click="open('remove', account)">移除用户账号</VbenButton>
            </div></td>
          </tr>
        </tbody>
      </table>
    </div>
  </Card>

  <PanelDialog v-if="selected && dialog" :title="dialogTitle" :busy="busy" @close="close">
    <Feedback :error="error" />
    <form v-if="dialog === 'edit'" class="form-stack" @submit.prevent="save(selected.id)">
      <label>显示名称<Input v-model.trim="form.name" maxlength="120" required /></label>
      <label>登录密码<Input v-model="form.password" type="password" autocomplete="new-password" placeholder="填写密码以重新授权" /></label>
      <label v-if="form.password">登录邮箱<Input v-model.trim="form.email" type="email" autocomplete="off" required /></label>
      <label v-if="form.password">Turnstile 验证令牌（选填）<Input v-model.trim="form.turnstileToken" type="password" autocomplete="off" /></label>
      <div class="form-actions"><VbenButton type="submit" :disabled="busy">保存账号</VbenButton></div>
    </form>
    <form v-else-if="dialog === 'totp'" class="form-stack" @submit.prevent="completeTOTP(selected.id)">
      <label>6 位验证码<Input v-model.trim="form.totp" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" maxlength="6" required /></label>
      <div class="form-actions"><VbenButton type="submit" :disabled="busy">验证并保存</VbenButton></div>
    </form>
    <template v-else>
      <p>从管理台移除「{{ selected.name }}」及关联的本地密钥和报价记录，远端账号继续保留。</p>
      <div class="form-actions">
        <VbenButton type="button" variant="outline" :disabled="busy" @click="close">取消</VbenButton>
        <VbenButton type="button" variant="destructive" :disabled="busy" @click="remove(selected.id)">确认移除</VbenButton>
      </div>
    </template>
  </PanelDialog>
</template>
