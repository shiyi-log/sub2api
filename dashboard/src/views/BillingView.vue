<script setup lang="ts">
import { computed, onMounted, onUnmounted, shallowRef, watch } from 'vue';
import { RouterLink, useRoute } from 'vue-router';
import { RefreshCw } from '@vben-core/icons';
import { Button, Card } from '@vben-core/shadcn-ui';
import { api, RequestError, segment } from '../api';
import { beijingDate, readStatement, type BillPage, type Statement } from '../billing';
import AdminPage from '../components/AdminPage.vue';
import BillingResults from '../components/BillingResults.vue';
import Feedback from '../components/Feedback.vue';
import type { Account, Site } from '../domain';
import { useWork } from '../workflow';

const route = useRoute();
const { busy, error, run } = useWork();
const accounts = shallowRef<Account[]>([]);
const sites = shallowRef<Site[]>([]);
const selected = shallowRef('');
const start = shallowRef(beijingDate());
const end = shallowRef(start.value);
const progress = shallowRef('');
const reports = shallowRef<{ account: Account; label: string; statement: Statement; readAt: string }[]>([]);
const active = shallowRef<AbortController>();
const clock = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', timeStyle: 'medium', hour12: false });
let disposed = false;

const bySite = computed(() => new Map(sites.value.map(site => [site.id, site])));
const targets = computed(() => accounts.value.filter(row => !selected.value || row.id === selected.value));
function label(account: Account) {
  return [bySite.value.get(account.site_id)?.name, account.name].join(' / ');
}

watch([selected, start, end], () => {
  reports.value = [];
  error.value = '';
}, { flush: 'sync' });

async function read() {
  if (!start.value || !end.value || end.value < start.value || end.value > beijingDate() ||
      Date.parse(end.value) - Date.parse(start.value) >= 31 * 86_400_000) {
    throw new Error('请选择有效的起止日期，最多查询 31 天，最晚可查到北京时间今天。');
  }
  reports.value = [];
  const params = new URLSearchParams({ start_date: start.value, end_date: end.value });
  active.value = new AbortController();
  const { signal } = active.value;
  for (const account of targets.value) {
    if (signal.aborted) break;
    const name = label(account);
    const site = bySite.value.get(account.site_id);
    const readAt = clock.format(new Date());
    progress.value = `正在读取 ${name}…`;
    const statement = await readStatement(
      async page => {
        try {
          return await api<BillPage>(`/external-accounts/${segment(account.id)}/billing?${params}&page=${page}`, 'GET', undefined, signal);
        } catch (e) {
          if (signal.aborted) throw new Error('已停止读取。');
          if (site?.kind === 'newapi' && !site.legacy && e instanceof RequestError && e.code === 'permission') {
            throw new Error('New API 拒绝读取个人消费记录，请检查令牌的 usage:read 权限。');
          }
          throw e;
        }
      },
      (count, total) => { progress.value = `${name} 已读取 ${count} / ${total} 条`; },
      site?.kind === 'newapi',
    );
    if (!disposed) reports.value = [...reports.value, { account, label: name, statement, readAt }];
  }
  active.value = undefined;
  progress.value = '';
}

function preset(days: number) {
  start.value = beijingDate(days - 1);
  end.value = beijingDate();
  void run(read);
}

async function init() {
  const [availableSites, availableAccounts] = await Promise.all([
    api<Site[]>('/external-sites'), api<Account[]>('/external-sites/accounts'),
  ]);
  sites.value = availableSites;
  accounts.value = availableAccounts.filter(account => {
    const kind = bySite.value.get(account.site_id)?.kind;
    return kind === 'sub2api' || kind === 'newapi';
  });
  const id = route.query.account;
  if (id) {
    if (!accounts.value.some(account => account.id === id)) throw new Error('此外部账号已移除或不可用，请另选账号。');
    selected.value = String(id);
  }
  if (!disposed && accounts.value.length) await read();
}

onMounted(() => void run(init));
onUnmounted(() => {
  disposed = true;
  active.value?.abort();
});
</script>

<template>
  <AdminPage title="外部账单与评分" description="按北京时间读取外站消费记录，查看各账号扣费与同模型的响应体验。">
    <Card class="section-card">
      <form class="filters" @submit.prevent="run(read)">
        <label class="field account">外部账号
          <select v-model="selected" :disabled="busy || !accounts.length">
            <option value="">全部已绑定账号</option>
            <option v-for="account in accounts" :key="account.id" :value="account.id">{{ label(account) }}</option>
          </select>
        </label>
        <label class="field">开始日期<input v-model="start" type="date" :max="beijingDate()" required :disabled="busy"></label>
        <label class="field">结束日期<input v-model="end" type="date" :max="beijingDate()" :min="start" required :disabled="busy"></label>
        <div class="button-group">
          <Button type="button" variant="outline" :disabled="busy || !targets.length" @click="preset(1)">今天</Button>
          <Button type="button" variant="outline" :disabled="busy || !targets.length" @click="preset(7)">近 7 天</Button>
          <Button v-if="active" type="button" variant="outline" @click="active.abort()">停止读取</Button>
          <Button v-else type="submit" class="gap-1.5" :disabled="busy || !targets.length">
            <RefreshCw :size="15" :class="{ 'animate-spin': busy }" />{{ busy ? '读取中' : '读取账单' }}
          </Button>
        </div>
      </form>
      <p v-if="busy" class="hint" role="status">{{ progress || '正在读取外部账号…' }}</p>
      <Feedback :error="error" />
      <Button v-if="error && !accounts.length" variant="outline" @click="run(init)">重试</Button>
      <p v-else-if="!busy && !accounts.length" class="empty">
        暂无可读取的账单。请先在 <RouterLink to="/external-sites">外部接入</RouterLink> 绑定 Sub2API 或 New API 账号。
      </p>
      <p v-else-if="!busy && !reports.length && !error" class="hint">条件已修改，请点击「读取账单」。</p>
    </Card>
    <BillingResults v-if="reports.length" :reports="reports" />
  </AdminPage>
</template>

<style scoped>
.filters { display: flex; align-items: flex-end; flex-wrap: wrap; gap: 12px; }
.account { flex: 1 1 220px; min-width: 0; }
.filters .field { min-width: 0; }
.filters .button-group { gap: 8px; }
.hint { margin-top: 12px; }
@media (max-width: 720px) {
  .filters .account { flex-basis: 100%; }
  .filters .field:not(.account) { flex: 1; }
}
</style>
