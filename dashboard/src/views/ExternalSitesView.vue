<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef } from 'vue';
import { KeyRound, Plus, RefreshCw, ServerCog } from '@vben-core/icons';
import { RouterLink } from 'vue-router';
import { api, segment } from '../api';
import { type Site, type SiteKind, type Account, localTime, siteKinds } from '../domain';
import { useWork } from '../workflow';
import LoginVerification from '../components/LoginVerification.vue';
import Feedback from '../components/Feedback.vue';
import { Card, Input, Switch, VbenButton } from '@vben-core/shadcn-ui';
import AdminPage from '../components/AdminPage.vue';
import PanelDialog from '../components/PanelDialog.vue';
import StatusTag from '../components/StatusTag.vue';

type Dialog = 'site' | 'account' | 'admin' | 'totp' | 'remove-site' | 'remove-account' | 'remove-admin' | 'profile';
type AccountCreated = Account | { requires_2fa: true; challenge_id: string };
const sites = shallowRef<Site[]>([]);
const accounts = shallowRef<Account[]>([]);
const siteFilter = shallowRef('');
const selectedSite = shallowRef<Site>();
const selectedAccount = shallowRef<Account>();
const dialog = shallowRef<Dialog>();
const challenge = shallowRef('');
const { busy, error, notice, run } = useWork();
const form = reactive({
  name: '', kind: 'sub2api' as SiteKind, base_url: '', gateway_url: '', poll: true, legacy: false,
  email: '', password: '', token: '', user_id: '', totp_code: '', turnstile_token: '',
});

const siteNames = computed(() => new Map(sites.value.map(({ id, name }) => [id, name])));
const filteredAccounts = computed(() => accounts.value.filter(({ site_id }) =>
  !siteFilter.value || siteFilter.value === site_id,
));
const hasSub2API = computed(() => selectedSite.value?.kind === 'sub2api');

async function load(): Promise<void> {
  const [nextSites, nextAccounts] = await Promise.all([api<Site[]>('/external-sites'), api<Account[]>('/external-sites/accounts')]);
  sites.value = nextSites ?? [];
  accounts.value = nextAccounts ?? [];
  if (siteFilter.value && !siteNames.value.has(siteFilter.value)) {
    siteFilter.value = '';
  }
}

function open(view: Dialog, site?: Site, account?: Account): void {
  error.value = '';
  notice.value = '';
  selectedSite.value = site;
  selectedAccount.value = account;
  Object.assign(form, {
    name: view === 'site' ? site?.name ?? '' : account?.name ?? '',
    kind: site?.kind ?? 'sub2api', base_url: site?.base_url ?? '', gateway_url: site?.gateway_url ?? '',
    poll: site?.poll ?? true, legacy: site?.legacy ?? false,
    email: typeof account?.profile?.email === 'string' ? account.profile.email : '',
    password: '', token: '', user_id: '', totp_code: '', turnstile_token: '',
  });
  dialog.value = view;
}

function close(): void {
  Object.assign(form, { email: '', password: '', token: '', user_id: '', totp_code: '', turnstile_token: '' });
  challenge.value = '';
  error.value = '';
  dialog.value = undefined;
}

function saveSite(): Promise<void> {
  return run(async () => {
    const site = selectedSite.value;
    const path = site ? '/external-sites/' + segment(site.id) : '/external-sites';
    await api(path, site ? 'PUT' : 'POST', {
      name: form.name, kind: form.kind, base_url: form.base_url, gateway_url: form.gateway_url,
      poll: form.poll, legacy: form.kind === 'newapi' && form.legacy,
    });
    close();
    await load();
  }, '站点已保存。');
}

function saveAccount(): Promise<void> {
  return run(async () => {
    const site = selectedSite.value;
    const account = selectedAccount.value;
    if (!site) {
      return;
    }
    const numberID = form.user_id ? Number(form.user_id) : undefined;
    const data = site.kind === 'sub2api'
      ? { name: form.name, email: !account || form.password ? form.email : undefined, password: form.password || undefined,
          turnstile_token: form.password ? form.turnstile_token || undefined : undefined }
      : { name: form.name, token: form.token || undefined, user_id: numberID };
    const path = account ? '/external-accounts/' + segment(account.id) : '/external-sites/' + segment(site.id) + '/accounts';
    // 一次性验证令牌提交后可能已被外站消费，重试时需重新验证。
    form.turnstile_token = '';
    const result = await api<AccountCreated>(path, account ? 'PUT' : 'POST', data);
    form.password = '';
    if ('requires_2fa' in result) {
      challenge.value = result.challenge_id;
      dialog.value = 'totp';
      return;
    }
    close();
    await load();
  });
}

function confirmTOTP(): Promise<void> {
  return run(async () => {
    if (!selectedSite.value) {
      return;
    }
    await api('/external-sites/' + segment(selectedSite.value.id) + '/accounts/totp', 'POST', {
      challenge_id: challenge.value, totp_code: form.totp_code,
    });
    close();
    await load();
  }, '账号已绑定。');
}

function saveAdmin(): Promise<void> {
  return run(async () => {
    const site = selectedSite.value;
    if (!site) {
      return;
    }
    await api('/external-sites/' + segment(site.id) + '/admin-credential', 'PUT',
      site.kind === 'sub2api'
        ? { token: form.token, admin_key: true }
        : { token: form.token, ...(form.user_id && { user_id: Number(form.user_id) }) });
    close();
    await load();
  }, '管理员凭证已保存。');
}

function remove(): Promise<void> {
  return run(async () => {
    const account = selectedAccount.value;
    const site = selectedSite.value;
    if (dialog.value === 'remove-account' && account) {
      await api('/external-accounts/' + segment(account.id), 'DELETE');
    } else if (site) {
      await api('/external-sites/' + segment(site.id) + (dialog.value === 'remove-admin' ? '/admin-credential' : ''), 'DELETE');
    }
    close();
    await load();
  }, '管理台记录已移除。');
}

function sync(account: Account): Promise<void> {
  return run(async () => {
    try {
      await api('/external-accounts/' + segment(account.id) + '/sync', 'POST');
    } catch (failure) {
      await load();
      throw failure;
    }
    await load();
  }, '账号已完成检查。');
}

function openAccount(view: Dialog, account: Account): void {
  const site = sites.value.find(({ id }) => id === account.site_id);
  if (site) {
    open(view, site, account);
  }
}

function balance(account: Account): string {
  const p = account.profile;
  const kind = sites.value.find(({ id }) => id === account.site_id)?.kind;
  const value = p?.balance ?? p?.quota ?? p?.remaining_quota;
  if (typeof value !== 'number' && typeof value !== 'string') {
    return '—';
  }
  return kind === 'newapi' ? value + ' 配额' : value + ' USD';
}

onMounted(() => void run(load));
</script>

<template>
  <AdminPage title="外部接入" description="管理为自有 Sub2API 提供模型调用的外部站点、账号和调用密钥。">
    <template #actions>
      <VbenButton as-child variant="outline" class="gap-1.5">
        <RouterLink :to="{ name: 'keys', query: { scope: 'external' } }"><KeyRound :size="15" /> 上游密钥</RouterLink>
      </VbenButton>
      <VbenButton class="gap-1.5" type="button" variant="outline" :disabled="busy" @click="run(load)"><RefreshCw :size="15" /> 刷新</VbenButton>
    </template>
    <Feedback v-if="!dialog" :error="error" :notice="notice" />
    <Card class="table-card">
      <div class="section-heading">
        <h2>外部站点</h2>
        <VbenButton class="gap-1.5" type="button" :disabled="busy" @click="open('site')"><Plus :size="17" /> 添加外部站点</VbenButton>
      </div>
      <div v-if="sites.length" class="table-scroll">
        <table class="data-table"><thead><tr><th scope="col">站点</th><th scope="col">平台</th><th scope="col">自动巡检</th><th scope="col">管理员凭证</th><th scope="col">操作</th></tr></thead>
          <tbody>
            <tr v-for="site in sites" :key="site.id">
              <td class="wide-cell"><strong>{{ site.name }}</strong><span class="subtext mono">{{ site.base_url || site.gateway_url }}</span></td>
              <td class="nonwrap">{{ siteKinds[site.kind] }} <span v-if="site.legacy" class="subtext">旧版授权</span></td>
              <td><StatusTag :value="site.poll" /></td>
              <td><StatusTag v-if="site.kind !== 'gateway'" :value="site.has_admin ? 'connected' : 'unknown'" /><span v-else>—</span></td>
              <td><div class="button-group">
                <VbenButton v-if="site.kind !== 'gateway'" type="button" variant="outline" size="sm" @click="open('account', site)">绑定账号</VbenButton>
                <VbenButton class="gap-1.5" v-if="site.kind !== 'gateway'" type="button" variant="outline" size="sm" @click="open('admin', site)"><ServerCog :size="13" /> 管理凭证</VbenButton>
                <VbenButton as-child variant="outline" size="sm">
                  <RouterLink :to="{ name: 'keys', query: { scope: 'external', site: site.id } }">上游密钥</RouterLink>
                </VbenButton>
                <VbenButton type="button" variant="outline" size="sm" @click="open('site', site)">编辑</VbenButton>
                <VbenButton type="button" variant="destructive" size="sm" @click="open('remove-site', site)">移除</VbenButton>
              </div></td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="empty">{{ busy ? '正在读取站点…' : '可登记 Sub2API、New API 或通用网关，也可在「上游密钥」中直接导入 CC Switch 供应商。' }}</p>
    </Card>

    <Card class="table-card">
      <div class="section-heading">
        <h2>外部账号 <span class="tag">{{ filteredAccounts.length }}</span></h2>
        <label class="field">站点
          <select v-model="siteFilter" :disabled="!sites.length"><option value="">全部外部站点</option><option v-for="site in sites" :key="site.id" :value="site.id">{{ site.name }}</option></select>
        </label>
      </div>
      <div v-if="filteredAccounts.length" class="table-scroll">
        <table class="data-table"><thead><tr><th scope="col">账号</th><th scope="col">余额或额度</th><th scope="col">分组</th><th scope="col">最近检查</th><th scope="col">密钥</th><th scope="col">报价</th><th scope="col">操作</th></tr></thead>
          <tbody>
            <tr v-for="account in filteredAccounts" :key="account.id">
              <td><strong>{{ account.name }}</strong><span class="subtext">{{ siteNames.get(account.site_id) || account.site_id }}</span></td>
              <td class="nonwrap mono">{{ balance(account) }}</td>
              <td>{{ account.groups?.length ?? 0 }}</td>
              <td class="compact"><StatusTag :value="account.check_status" /><span class="subtext">{{ localTime(account.checked_at) }}</span><span v-if="account.check_error" class="subtext">{{ account.check_error }}</span></td>
              <td><StatusTag :value="account.keys_status" /></td><td><StatusTag :value="account.price_status" /></td>
              <td><div class="button-group">
                <VbenButton type="button" variant="outline" size="sm" :disabled="busy" @click="sync(account)">立即检查</VbenButton>
                <VbenButton type="button" variant="outline" size="sm" @click="openAccount('account', account)">编辑</VbenButton>
                <VbenButton type="button" variant="outline" size="sm" @click="openAccount('profile', account)">详情</VbenButton>
                <VbenButton type="button" variant="destructive" size="sm" @click="openAccount('remove-account', account)">移除</VbenButton>
              </div></td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="empty">{{ busy ? '正在读取账号…' : '当前没有用户账号。可在站点行内绑定账号。' }}</p>
    </Card>

    <PanelDialog v-if="dialog === 'site'" :title="selectedSite ? '编辑外部站点' : '添加外部站点'" :busy="busy" @close="close">
      <Feedback :error="error" />
      <form class="form-stack" @submit.prevent="saveSite">
        <div class="form-grid">
          <label>站点名称<Input v-model.trim="form.name" required maxlength="120" /></label>
          <label>平台<select v-model="form.kind" :disabled="Boolean(selectedSite)"><option v-for="(name, value) in siteKinds" :key="value" :value="value">{{ name }}</option></select></label>
          <label class="full-width">{{ form.kind === 'gateway' ? '网关地址' : '面板地址' }}<Input v-model.trim="form.base_url" :disabled="Boolean(selectedSite)" type="url" placeholder="https://relay.example" required /></label>
          <label v-if="form.kind !== 'gateway' || form.gateway_url" class="full-width">模型调用地址<Input v-model.trim="form.gateway_url" :disabled="Boolean(selectedSite)" type="url" placeholder="留空时沿用面板地址" /></label>
          <p v-if="form.kind === 'gateway' && !selectedSite" class="full-width hint">登记后，可在「上游密钥」中导入此网关的 CC Switch 供应商。</p>
          <label v-if="form.kind === 'newapi'" class="checkrow"><Switch v-model="form.legacy" aria-label="使用旧版 New API 授权" :disabled="Boolean(selectedSite)" /> 使用旧版 New API 授权</label>
          <label class="checkrow"><Switch v-model="form.poll" aria-label="启用定期巡检" /> 启用定期巡检</label>
        </div>
        <div class="form-actions"><VbenButton type="submit" :disabled="busy">保存站点</VbenButton></div>
      </form>
    </PanelDialog>

    <PanelDialog v-if="dialog === 'account'" :title="selectedAccount ? '编辑账号' : '绑定账号'" :busy="busy" @close="close">
      <p class="hint">{{ selectedSite?.name }}</p>
      <Feedback :error="error" />
      <form class="form-stack" @submit.prevent="saveAccount">
        <label>显示名称<Input v-model.trim="form.name" maxlength="120" required /></label>
        <template v-if="hasSub2API">
          <label>登录邮箱<Input v-model.trim="form.email" type="email" autocomplete="off" :required="!selectedAccount || !!form.password" /></label>
          <label>外站密码<Input v-model="form.password" type="password" autocomplete="new-password" :required="!selectedAccount" :placeholder="selectedAccount ? '填写密码以重新授权' : ''" /></label>
          <LoginVerification v-if="selectedSite && (!selectedAccount || form.password)"
            v-model="form.turnstile_token" :site-id="selectedSite.id" />
        </template>
        <template v-if="!hasSub2API">
          <label>{{ selectedSite?.legacy ? '系统访问令牌' : '个人访问令牌' }}
            <Input v-model.trim="form.token" type="password" autocomplete="new-password" :required="!selectedAccount" :placeholder="selectedAccount ? '留空以保留现有令牌' : ''" />
          </label>
          <label v-if="selectedSite?.legacy">用户 ID<Input v-model.trim="form.user_id" inputmode="numeric" pattern="[1-9][0-9]*" :required="!selectedAccount" /></label>
        </template>
        <div class="form-actions"><VbenButton type="submit" :disabled="busy">{{ selectedAccount ? '保存账号' : '验证并绑定' }}</VbenButton></div>
      </form>
    </PanelDialog>

    <PanelDialog v-if="dialog === 'totp'" title="外站双重验证" :busy="busy" @close="close">
      <Feedback :error="error" />
      <form class="form-stack" @submit.prevent="confirmTOTP">
        <label>6 位验证码<Input v-model.trim="form.totp_code" inputmode="numeric" autocomplete="one-time-code" pattern="[0-9]{6}" maxlength="6" required /></label>
        <div class="form-actions"><VbenButton type="submit" :disabled="busy">验证并绑定</VbenButton></div>
      </form>
    </PanelDialog>

    <PanelDialog v-if="dialog === 'admin'" title="绑定管理凭证" :busy="busy" @close="close">
      <p class="hint">{{ selectedSite?.name }}<template v-if="selectedSite?.kind === 'newapi'">。全站分组倍率需要 Root 权限。</template></p>
      <Feedback :error="error" />
      <form class="form-stack" @submit.prevent="saveAdmin">
        <label>{{ hasSub2API ? '受限管理员 API Key' : '有管理权限的访问令牌' }}<Input v-model.trim="form.token" type="password" autocomplete="new-password" required /></label>
        <label v-if="selectedSite?.legacy">用户 ID<Input v-model.trim="form.user_id" inputmode="numeric" pattern="[1-9][0-9]*" required /></label>
        <div class="form-actions">
          <VbenButton v-if="selectedSite?.has_admin" type="button" variant="destructive" @click="open('remove-admin', selectedSite)">移除凭证</VbenButton>
          <VbenButton type="submit" :disabled="busy">保存管理凭证</VbenButton>
        </div>
      </form>
    </PanelDialog>

    <PanelDialog v-if="dialog?.startsWith('remove-')" title="确认移除" :busy="busy" @close="close">
      <p>{{ selectedAccount?.name || selectedSite?.name }}将从管理台移除{{ dialog === 'remove-admin' ? '管理员凭证' : '记录' }}。</p>
      <Feedback :error="error" />
      <div class="form-actions"><VbenButton type="button" variant="outline" @click="close">取消</VbenButton><VbenButton type="button" variant="destructive" :disabled="busy" @click="remove">移除</VbenButton></div>
    </PanelDialog>

    <PanelDialog v-if="dialog === 'profile'" :title="selectedAccount?.name || '账号详情'" @close="close">
      <dl class="form-stack">
        <div><dt class="hint">用户 ID</dt><dd>{{ selectedAccount?.remote_id || '—' }}</dd></div>
        <div><dt class="hint">最近检查</dt><dd>{{ localTime(selectedAccount?.checked_at) }}</dd></div>
        <div v-if="selectedAccount"><dt class="hint">余额或额度</dt><dd>{{ balance(selectedAccount) }}</dd></div>
        <div><dt class="hint">授权状态</dt><dd><StatusTag :value="selectedAccount?.check_status" /></dd></div>
      </dl>
    </PanelDialog>
  </AdminPage>
</template>
