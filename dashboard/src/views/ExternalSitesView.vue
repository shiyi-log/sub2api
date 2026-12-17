<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef } from 'vue';
import { KeyRound, Plus, RefreshCw, ServerCog } from '@vben-core/icons';
import { RouterLink } from 'vue-router';
import { api, segment } from '../api';
import { type Site, type SiteKind, type Account, localTime, siteKinds } from '../domain';
import { useWork } from '../workflow';
import Feedback from '../components/Feedback.vue';
import { Card, Input, Switch, VbenButton } from '@vben-core/shadcn-ui';
import AdminPage from '../components/AdminPage.vue';
import ExternalAccountCredentials from '../components/ExternalAccountCredentials.vue';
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
const returnToSite = shallowRef(false);
const inlineLogin = shallowRef(false);
const siteEditor = shallowRef<HTMLFormElement>();
const challenge = shallowRef('');
const { busy, error, notice, run } = useWork();
const siteForm = reactive({ name: '', kind: 'sub2api' as SiteKind, base_url: '', gateway_url: '', poll: true, legacy: false });
const form = reactive({
  name: '', email: '', password: '', token: '', user_id: '', totp_code: '', turnstile_token: '',
});

const siteNames = computed(() => new Map(sites.value.map(({ id, name }) => [id, name])));
const filteredAccounts = computed(() => accounts.value.filter(({ site_id }) =>
  !siteFilter.value || siteFilter.value === site_id,
));
const siteAccounts = computed(() => accounts.value.filter(({ site_id }) => site_id === selectedSite.value?.id));
const importedGateway = computed(() => selectedSite.value?.kind === 'gateway');
const configuringPanel = computed(() => importedGateway.value && siteForm.kind !== 'gateway');
const showInlineLogin = computed(() => configuringPanel.value || inlineLogin.value);
const hasSub2API = computed(() => selectedSite.value?.kind === 'sub2api');

async function load(): Promise<void> {
  const [nextSites, nextAccounts] = await Promise.all([api<Site[]>('/external-sites'), api<Account[]>('/external-sites/accounts')]);
  sites.value = nextSites ?? [];
  accounts.value = nextAccounts ?? [];
  if (siteFilter.value && !siteNames.value.has(siteFilter.value)) {
    siteFilter.value = '';
  }
}

function open(view: Dialog, site?: Site, account?: Account, fromSite = false): void {
  error.value = '';
  notice.value = '';
  selectedSite.value = site;
  selectedAccount.value = account;
  returnToSite.value = fromSite;
  inlineLogin.value = false;
  challenge.value = '';
  if (view === 'site') {
    Object.assign(siteForm, {
      name: site?.name ?? '', kind: site?.kind ?? 'sub2api', base_url: site?.base_url ?? '',
      gateway_url: site?.gateway_url ?? '', poll: site?.poll ?? true, legacy: site?.legacy ?? false,
    });
  }
  Object.assign(form, {
    name: account?.name ?? '',
    email: typeof account?.profile?.email === 'string' ? account.profile.email : '',
    password: '', token: '', user_id: account && site?.legacy ? account.remote_id ?? '' : '', totp_code: '', turnstile_token: '',
  });
  dialog.value = view;
}

function close(): void {
  Object.assign(form, { email: '', password: '', token: '', user_id: '', totp_code: '', turnstile_token: '' });
  challenge.value = '';
  error.value = '';
  if (returnToSite.value && selectedSite.value) {
    returnToSite.value = false;
    selectedAccount.value = undefined;
    inlineLogin.value = false;
    dialog.value = 'site';
    return;
  }
  dialog.value = undefined;
}

function changePanelKind(): void {
  Object.assign(form, { email: '', password: '', token: '', user_id: '', turnstile_token: '' });
  const site = selectedSite.value;
  if (!site || site.kind !== 'gateway') return;
  siteForm.base_url = siteForm.kind === 'gateway' ? site.base_url : '';
  siteForm.gateway_url = siteForm.kind === 'gateway' ? site.gateway_url : (site.gateway_url || site.base_url);
  siteForm.legacy = false;
}

async function writeSite(): Promise<Site> {
  const site = selectedSite.value;
  const path = site ? '/external-sites/' + segment(site.id) : '/external-sites';
  return api<Site>(path, site ? 'PUT' : 'POST', {
    name: siteForm.name, kind: siteForm.kind, base_url: siteForm.base_url, gateway_url: siteForm.gateway_url,
    poll: siteForm.poll, legacy: siteForm.kind === 'newapi' && siteForm.legacy,
  });
}

function openSiteLogin(site: Site): void {
  if (site.kind !== 'gateway') {
    open('account', site);
    return;
  }
  open('site', site);
  siteForm.kind = 'sub2api';
  changePanelKind();
}

function saveSite(event: SubmitEvent): Promise<void> {
  const intent = event.submitter?.getAttribute('value');
  return run(async () => {
    const saved = await writeSite();
    if (intent === 'add-account' && saved.kind !== 'gateway') {
      open('site', saved);
      editSiteAccount();
    } else if (configuringPanel.value) {
      open('site', saved);
    } else {
      close();
    }
    await load();
  }, '站点已保存。');
}

function editSiteAccount(account?: Account): void {
  const site = selectedSite.value;
  if (site && site.kind !== 'gateway') {
    open('account', site, account, true);
  }
}

async function submitAccount(site: Site, account?: Account): Promise<boolean> {
  const numberID = site.legacy && form.token ? Number(form.user_id) : undefined;
  if (numberID !== undefined && (!Number.isSafeInteger(numberID) || numberID < 1)) {
    throw new Error('请填写有效的旧版 New API 用户 ID。');
  }
  const data = site.kind === 'sub2api'
    ? { name: form.name, email: !account || form.password ? form.email : undefined, password: form.password || undefined,
        turnstile_token: form.password ? form.turnstile_token || undefined : undefined }
    : { name: form.name, token: form.token || undefined, user_id: numberID };
  const path = account ? '/external-accounts/' + segment(account.id) : '/external-sites/' + segment(site.id) + '/accounts';
  // 人机验证令牌只能使用一次，失败后也不得自动重用。
  form.turnstile_token = '';
  const result = await api<AccountCreated>(path, account ? 'PUT' : 'POST', data);
  form.password = '';
  form.token = '';
  if ('requires_2fa' in result) {
    challenge.value = result.challenge_id;
    dialog.value = 'totp';
    return false;
  }
  return true;
}

async function saveInlineAccount(): Promise<void> {
  if (!siteEditor.value?.reportValidity()) return;
  await run(async () => {
    const current = selectedSite.value;
    if (!current || siteForm.kind === 'gateway') return;
    if (siteForm.kind === 'sub2api' ? !form.email || !form.password : !form.token || (siteForm.legacy && !form.user_id)) {
      throw new Error(siteForm.kind === 'sub2api' ? '请填写登录邮箱和密码。' : '请填写访问令牌及所需的用户 ID。');
    }
    form.name ||= siteForm.kind === 'sub2api' ? form.email : '站点账号';
    if (new TextEncoder().encode(form.name).length > 120) throw new Error('请填写较短的账号显示名称。');
    const addPanel = configuringPanel.value;
    let site = current;
    if (addPanel || siteForm.name !== current.name || siteForm.poll !== current.poll) {
      const saved = await writeSite();
      site = saved;
      selectedSite.value = site;
      sites.value = sites.value.map((row) => row.id === current.id ? saved : row);
      if (addPanel) {
        inlineLogin.value = true;
        notice.value = '面板地址已保存，正在验证账号。';
      }
    }
    try {
      const completed = await submitAccount(site);
      returnToSite.value = true;
      if (!completed) return false as const;
    } catch (failure) {
      if (addPanel) notice.value = '面板地址已保存，账号尚未绑定。';
      throw failure;
    }
    close();
    await load();
  }, '账号已绑定。');
}

function saveAccount(): Promise<void> {
  return run(async () => {
    const site = selectedSite.value;
    const account = selectedAccount.value;
    if (!site) {
      return;
    }
    if (!await submitAccount(site, account)) return false as const;
    close();
    await load();
  }, selectedAccount.value ? '账号已保存。' : '账号已绑定。');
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
  }, selectedAccount.value ? '账号已重新授权。' : '账号已绑定。');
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
                <VbenButton type="button" variant="outline" size="sm" :disabled="busy" @click="openSiteLogin(site)">添加账号登录</VbenButton>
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
                <VbenButton type="button" variant="outline" size="sm" @click="openAccount('account', account)">编辑账号</VbenButton>
                <VbenButton type="button" variant="outline" size="sm" @click="openAccount('profile', account)">详情</VbenButton>
                <VbenButton type="button" variant="destructive" size="sm" @click="openAccount('remove-account', account)">移除</VbenButton>
              </div></td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="empty">{{ busy ? '正在读取账号…' : '当前没有外部账号。可从站点行添加账号登录。' }}</p>
    </Card>

    <PanelDialog v-if="dialog === 'site'" :title="selectedSite ? '编辑外部站点' : '添加外部站点'" :busy="busy" @close="close">
      <Feedback :error="error" :notice="notice" />
      <form id="external-site-editor" ref="siteEditor" class="form-stack" @submit.prevent="saveSite">
        <div class="form-grid">
          <label>站点名称<Input v-model.trim="siteForm.name" required maxlength="120" /></label>
          <div>
            <label for="external-site-kind">{{ importedGateway ? '账号登录方式' : '平台' }}</label>
            <select id="external-site-kind" v-model="siteForm.kind" :disabled="busy || (Boolean(selectedSite) && !importedGateway)" @change="changePanelKind">
              <option v-for="(name, value) in siteKinds" :key="value" :value="value">{{ importedGateway && value === 'gateway' ? '仅调用 Key' : name }}</option>
            </select>
          </div>
          <label class="full-width">{{ siteForm.kind === 'gateway' ? '网关地址' : '面板地址' }}<Input v-model.trim="siteForm.base_url" :disabled="busy || (Boolean(selectedSite) && !configuringPanel)" type="url" placeholder="https://relay.example" required /></label>
          <label v-if="siteForm.kind !== 'gateway' || siteForm.gateway_url" class="full-width">模型调用地址<Input v-model.trim="siteForm.gateway_url" :disabled="Boolean(selectedSite)" type="url" placeholder="留空时沿用面板地址" /></label>
          <p v-if="importedGateway" class="full-width hint">填写供应商的实际面板地址。验证并绑定时先保存面板，再验证账号。原调用地址和已导入的 Key 会保留。</p>
          <p v-else-if="siteForm.kind === 'gateway'" class="full-width hint">登记后，可在「上游密钥」中导入此网关的 CC Switch 供应商。</p>
          <label v-if="siteForm.kind === 'newapi'" class="checkrow"><Switch v-model="siteForm.legacy" aria-label="使用旧版 New API 授权" :disabled="busy || (Boolean(selectedSite) && !configuringPanel)" /> 使用旧版 New API 授权</label>
          <label class="checkrow"><Switch v-model="siteForm.poll" aria-label="启用定期巡检" /> 启用定期巡检</label>
        </div>
      </form>
      <form v-if="showInlineLogin" id="external-site-login" class="form-stack mt-3" @submit.prevent="saveInlineAccount">
        <fieldset :disabled="busy" class="form-stack rounded-md border p-3">
          <legend class="px-1 font-semibold">外部账号登录</legend>
          <label>显示名称（选填）<Input v-model.trim="form.name" maxlength="120" /></label>
          <ExternalAccountCredentials
            v-model:email="form.email" v-model:password="form.password" v-model:token="form.token"
            v-model:user-id="form.user_id" v-model:turnstile="form.turnstile_token"
            :site-id="configuringPanel ? undefined : selectedSite?.id"
            :sub2api="siteForm.kind === 'sub2api'" :legacy="siteForm.legacy" required
          />
        </fieldset>
      </form>
      <div class="form-actions">
        <VbenButton type="submit" form="external-site-editor" :disabled="busy">保存站点</VbenButton>
        <VbenButton v-if="showInlineLogin" type="submit" form="external-site-login" :disabled="busy">验证并绑定</VbenButton>
        <VbenButton v-if="!selectedSite && siteForm.kind !== 'gateway'" type="submit" form="external-site-editor" value="add-account" variant="outline" :disabled="busy">保存并添加账号登录</VbenButton>
      </div>
      <section v-if="selectedSite && !importedGateway" class="space-y-3 border-t pt-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h3 class="font-semibold">外部账号</h3>
          <VbenButton type="button" size="sm" variant="outline" :disabled="busy" @click="editSiteAccount()">添加账号登录</VbenButton>
        </div>
        <ul v-if="siteAccounts.length" class="space-y-2">
          <li v-for="account in siteAccounts" :key="account.id" class="flex items-center justify-between gap-2">
            <span class="min-w-0 break-all">{{ account.name }} <StatusTag :value="account.check_status" /></span>
            <VbenButton type="button" size="sm" variant="outline" :disabled="busy" @click="editSiteAccount(account)">编辑账号</VbenButton>
          </li>
        </ul>
        <p v-else class="hint">此站点尚未绑定账号。</p>
      </section>
    </PanelDialog>

    <PanelDialog v-if="dialog === 'account'" :title="selectedAccount ? '编辑外部账号' : '添加外部账号'" :busy="busy" @close="close">
      <p class="hint">{{ selectedSite?.name }} <span class="mono break-all">{{ selectedSite?.base_url }}</span></p>
      <Feedback :error="error" />
      <form class="form-stack" @submit.prevent="saveAccount">
        <label>显示名称<Input v-model.trim="form.name" maxlength="120" required /></label>
        <ExternalAccountCredentials
          v-model:email="form.email" v-model:password="form.password" v-model:token="form.token"
          v-model:user-id="form.user_id" v-model:turnstile="form.turnstile_token"
          :site-id="selectedSite?.id" :sub2api="hasSub2API" :legacy="Boolean(selectedSite?.legacy)" :required="!selectedAccount" :editing="Boolean(selectedAccount)"
        />
        <div class="form-actions">
          <VbenButton v-if="returnToSite" type="button" variant="outline" :disabled="busy" @click="close">返回站点编辑</VbenButton>
          <VbenButton type="submit" :disabled="busy">{{ selectedAccount ? '保存账号' : '验证并绑定' }}</VbenButton>
        </div>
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
