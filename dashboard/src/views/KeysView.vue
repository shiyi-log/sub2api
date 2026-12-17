<script setup lang="ts">
import { Download, Plus, RotateCw } from '@vben-core/icons';
import { useIntervalFn } from '@vueuse/core';
import { computed, onMounted, onUnmounted, reactive, shallowRef, watch } from 'vue';
import { RouterLink, useRoute, useRouter } from 'vue-router';
import { api, segment } from '../api';
import Feedback from '../components/Feedback.vue';
import { Card, Input, VbenButton } from '@vben-core/shadcn-ui';
import AdminPage from '../components/AdminPage.vue';
import PanelDialog from '../components/PanelDialog.vue';
import IdleProbeBatch from '../components/IdleProbeBatch.vue';
import { afterScheduleSave, eligibleIdleKey, idleLabels, type ProbeBill } from '../idleProbes';
import ProbeScheduleForm, { intervalLabel, type ProbeSchedule, type ProbeScheduleInput } from '../components/ProbeScheduleForm.vue';
import ProbeRouteForm from '../components/ProbeRouteForm.vue';
import ProbeOutcome from '../components/ProbeOutcome.vue';
import { manualProbeBlocked } from '../probeRoute';
import StatusTag from '../components/StatusTag.vue';
import { dateTimeField, localTime, protocolForPlatform, protocols, siteKinds, type Account, type Site } from '../domain';
import { useWork } from '../workflow';

type GatewayKey = ProbeBill & {
  probe_route_ready?: boolean;
  probe_route_configured?: boolean;
  id: string;
  account_id?: string;
  site_id?: string;
  remote_id?: string;
  name: string;
  group_id?: string;
  status: string;
  enabled: boolean;
  expires_at?: string;
  quota?: number;
  used_quota?: number;
  quota_unit?: string;
  unlimited: boolean;
  key_hint?: string;
  endpoint: string;
  protocol?: string;
  model?: string;
  app?: string;
  models?: string[];
  checked_at?: string;
  directory_synced_at?: string;
  directory_latency_ms?: number;
  probe_latency_ms?: number;
  probe_source?: 'manual' | 'scheduled' | 'idle';
  idle_status?: string;
  idle_next_at?: string;
  probed_protocol?: string;
  probe_started_at?: string;
  probe_attempt_id?: string;
  probe_schedule?: ProbeSchedule;
  stored_secret: boolean;
  probe_status?: string;
  probed_model?: string;
  probed_at?: string;
  directory_status?: string;
  metadata_status?: string;
  metadata_at?: string;
  available_secret: boolean;
};

type KeyOperation = {
  id: string;
  account_id: string;
  name: string;
  remote_name: string;
  state: string;
  reason?: string;
  updated_at: string;
};
type KeyMutation = {
  name?: string;
  group_id?: string;
  enabled?: boolean;
  expires_at?: string;
  clear_expiry?: boolean;
  quota?: number;
  unlimited?: boolean;
};
type DialogMode = 'create' | 'edit' | 'check' | 'probe' | 'schedule' | 'import' | 'export' | 'models' | 'remove';

const route = useRoute();
const router = useRouter();
const externalScope = route.query.scope === 'external';
const externalRoot = externalScope ? '/external-sites' : '';
const keyListPath = `${externalRoot}/keys`;
const siteFilter = computed(() => externalScope && typeof route.query.site === 'string' ? route.query.site : '');
const { busy, error, run } = useWork();
const notice = shallowRef('');

function perform(task: () => Promise<void>, message = ''): Promise<void> {
  notice.value = '';
  return run(async () => {
    await task();
    if (message) {
      notice.value = message;
    }
  });
}
const sites = shallowRef<Site[]>([]);
const accounts = shallowRef<Account[]>([]);
const keys = shallowRef<GatewayKey[]>([]);
const refreshFailed = shallowRef(false);
const operations = shallowRef<KeyOperation[]>([]);
const accountFilter = shallowRef('');
const nameFilter = shallowRef('');
const dialog = shallowRef<DialogMode>();
const editingKey = shallowRef<GatewayKey>();
const savingRoute = shallowRef(false);
const routeNotice = shallowRef('');
type ProbeCatalog = { choices: Record<string, string[]>; resolved: Record<string, string> };
const resolved = shallowRef<Record<string, string>>({});
function applyCatalog(catalog: ProbeCatalog) {
  resolved.value = catalog.resolved;
  latest.value = catalog.choices;
}
const latest = shallowRef<Record<string, string[]>>({});
const probeChoices = computed(() => latest.value[editingKey.value?.id ?? ''] ?? []);
const batchItems = shallowRef<(GatewayKey & { site: string; group: string })[]>();
function openIdleBatch() {
  cancelRefresh();
  const now = Date.now();
  batchItems.value = filteredKeys.value.filter(key => eligibleIdleKey(key, now) && !scheduleBlock(key)
    && protocols.some(p => p.value === key.protocol))
    .map(key => ({ ...key, models: latest.value[key.id] ?? [], site: displaySite(key), group: displayGroup(key) }));
}
const ccPreview = shallowRef<GatewayKey>();
const ccImport = reactive({ link: '', site_id: '' });

const keyDraft = reactive({
  accountId: '',
  name: '',
  group: '',
  enabled: true,
  expiry: '',
  quota: '',
  limit: 'unchanged',
});
const connection = reactive({ protocol: 'openai_chat', model: '', app: 'codex', websocket: false });
const desktopURL = shallowRef('');

const accountMap = computed(() => new Map(accounts.value.map((row) => [row.id, row])));
const siteMap = computed(() => new Map(sites.value.map((row) => [row.id, row])));
const sourceSite = computed(() => siteMap.value.get(siteFilter.value));
const accountChoices = computed(() => siteFilter.value
  ? accounts.value.filter(({ site_id }) => site_id === siteFilter.value)
  : accounts.value,
);
const pageDescription = computed(() => {
  if (siteFilter.value) {
    return sourceSite.value ? `管理「${sourceSite.value.name}」提供给自有站点的调用密钥。` : '查看所选外部站点的调用密钥。';
  }
  return externalScope ? '管理自有 Sub2API 可选用的上游调用密钥。' : '创建和更新调用密钥，查看模型目录和调用结果。';
});
const activeAccount = computed(() => accountMap.value.get(keyDraft.accountId));
const activeSite = computed(() => siteMap.value.get(activeAccount.value?.site_id ?? ''));
const groups = computed(() => activeAccount.value?.groups ?? []);
const selectGroups = computed(() => {
  const unknownGroup = editingKey.value?.group_id;
  if (!unknownGroup || groups.value.some((group) => group.id === unknownGroup)) {
    return groups.value;
  }
  return [...groups.value, { id: unknownGroup, name: `当前分组 ${unknownGroup}` }];
});
const modelChoices = computed(() => {
  const key = editingKey.value;
  const accountGroup = accountMap.value.get(key?.account_id ?? '')?.groups?.find((group) => group.id === key?.group_id);
  return [...new Set([...(key?.models ?? []), ...(accountGroup?.models ?? [])])];
});
const filteredKeys = computed(() => {
  const name = nameFilter.value.toLocaleLowerCase();
  return keys.value.filter((key) =>
    (!siteFilter.value || key.site_id === siteFilter.value)
    && (!accountFilter.value || (accountFilter.value === 'imported' ? !key.account_id : key.account_id === accountFilter.value))
    && (!name || [key.name, key.remote_id, key.endpoint].some((value) => value?.toLocaleLowerCase().includes(name))),
  );
});
const canClearGroup = computed(() => dialog.value !== 'edit' || activeSite.value?.kind !== 'sub2api' || !editingKey.value?.group_id);
const pending = computed(() => operations.value.filter((op) =>
  ['needs_reconciliation', 'pending'].includes(op.state)
  && (!externalScope || accountChoices.value.some(({ id }) => id === op.account_id))
  && (!accountFilter.value || op.account_id === accountFilter.value),
));
const exportProtocols = computed(() => protocols.filter((item) => {
  if (connection.app === 'codex') {
    return item.value === 'openai_responses';
  }
  if (connection.app === 'gemini') {
    return item.value === 'gemini_native';
  }
  return item.value !== 'gemini_native';
}));
const dialogTitle = computed(() => ({
  create: '创建 API Key', edit: '编辑 API Key', check: '检查密钥与模型目录',
  schedule: '定时测速', probe: '验证模型调用', import: '从 CC Switch 导入', export: '导入到 CC Switch', models: '模型目录', remove: '移除导入密钥',
}[dialog.value ?? 'create']));

watch(() => [ccImport.link, ccImport.site_id], () => { ccPreview.value = undefined; }, { flush: 'sync' });
watch(() => [connection.protocol, connection.model, connection.app, connection.websocket], () => {
  desktopURL.value = '';
}, { flush: 'sync' });

function displaySite(key: GatewayKey): string {
  return siteMap.value.get(key.site_id ?? '')?.name ?? (key.account_id ? '—' : '独立 CC Switch 供应商');
}

function displayQuota(key: GatewayKey): string {
  if (key.unlimited) {
    return '不限额';
  }
  if (key.quota === undefined || key.quota === null) {
    return '—';
  }
  if (key.quota_unit === 'quota') {
    return `剩余 ${key.quota} 配额`;
  }
  if (key.quota_unit === 'usd') {
    return `总计 ${key.quota} USD`;
  }
  return String(key.quota);
}

function displayGroup(key: GatewayKey): string {
  const group = accountMap.value.get(key.account_id ?? '')?.groups?.find((item) => item.id === key.group_id);
  return group?.name || key.group_id || '—';
}

function keyPath(key: GatewayKey): string {
  return '/keys/' + segment(key.id);
}

async function loadLists(): Promise<void> {
  const [siteRows, accountRows, keyRows, operationRows, catalog] = await Promise.all([
    api<Site[]>(externalRoot || '/sites'), api<Account[]>(`${externalRoot}/accounts`),
    api<GatewayKey[]>(keyListPath), api<KeyOperation[]>('/key-operations'), api<ProbeCatalog>('/model-updates'),
  ]);
  sites.value = siteRows ?? [];
  accounts.value = accountRows ?? [];
  keys.value = keyRows ?? [];
  applyCatalog(catalog);
  operations.value = operationRows ?? [];
  refreshFailed.value = false;
}

// 只读取管理台缓存。打开弹窗或手动写入时取消在途请求，避免旧列表覆盖刚保存的配置。
let refreshRequest: AbortController | undefined;
function cancelRefresh(): void {
  refreshRequest?.abort();
}
watch([busy, dialog], cancelRefresh, { flush: 'sync' });
onUnmounted(cancelRefresh);
useIntervalFn(async () => {
  if (document.hidden || busy.value || dialog.value || batchItems.value || refreshRequest) return;
  const controller = new AbortController();
  refreshRequest = controller;
  try {
    const [rows, siteRows, catalog] = await Promise.all([
      api<GatewayKey[]>(keyListPath, 'GET', undefined, controller.signal),
      api<Site[]>(externalRoot || '/sites', 'GET', undefined, controller.signal),
      api<ProbeCatalog>('/model-updates', 'GET', undefined, controller.signal),
    ]);
    if (!controller.signal.aborted) {
      keys.value = rows ?? [];
      applyCatalog(catalog);
      sites.value = siteRows ?? [];
      refreshFailed.value = false;
    }
  } catch {
    if (!controller.signal.aborted) refreshFailed.value = true;
  } finally {
    refreshRequest = undefined;
  }
}, 60_000);

async function syncAccount(): Promise<void> {
  const accountId = accountFilter.value;
  if (!accountMap.value.has(accountId)) {
    return;
  }
  await perform(async () => {
    const rows = await api<GatewayKey[]>('/accounts/' + segment(accountId) + '/keys');
    keys.value = externalScope
      ? await api<GatewayKey[]>(keyListPath) ?? []
      : [...keys.value.filter((key) => key.account_id !== accountId), ...(rows ?? [])];
  }, '已从站点同步密钥。');
}

function replaceKey(row: GatewayKey): void {
  const previous = keys.value.find(({ id }) => id === row.id);
  // 路由标记由列表接口提供。仅在绑定信息没有变化时沿用它。
  if (previous && row.probe_route_ready == null && previous.group_id === row.group_id &&
    previous.site_id === row.site_id && previous.account_id === row.account_id && previous.endpoint === row.endpoint) {
    row = { ...row, probe_route_ready: previous.probe_route_ready, probe_route_configured: previous.probe_route_configured };
  }
  keys.value = previous ? keys.value.map((key) => key.id === row.id ? row : key) : [row, ...keys.value];
}

function closeDialog(): void {
  dialog.value = undefined;
  editingKey.value = undefined;
  routeNotice.value = '';
  desktopURL.value = '';
  ccImport.link = '';
  ccImport.site_id = '';
  ccPreview.value = undefined;
  error.value = '';
}

function openKeyForm(mode: 'create' | 'edit', key?: GatewayKey): void {
  error.value = '';
  notice.value = '';
  editingKey.value = key;
  const accountId = accountChoices.value.find(({ id }) => id === accountFilter.value)?.id ?? accountChoices.value[0]?.id;
  Object.assign(keyDraft, {
    accountId: key?.account_id ?? (mode === 'create' ? accountId ?? '' : ''),
    name: key?.name ?? '',
    group: key?.group_id ?? '',
    enabled: key?.enabled ?? true,
    expiry: dateTimeField(key?.expires_at),
    quota: key?.quota?.toString() ?? '',
    limit: mode === 'edit' ? 'unchanged' : 'default',
  });
  dialog.value = mode;
}

function expiresAtOrClear(draft: string, key?: GatewayKey): Pick<KeyMutation, 'expires_at' | 'clear_expiry'> {
  if (draft === dateTimeField(key?.expires_at)) {
    return {};
  }
  if (!draft) {
    return { clear_expiry: true };
  }
  return { expires_at: new Date(draft).toISOString() };
}

function quotaFields(): Pick<KeyMutation, 'quota' | 'unlimited'> {
  if (keyDraft.limit === 'limited') {
    const quota = Number(keyDraft.quota);
    if (!keyDraft.quota || !Number.isFinite(quota) || quota <= 0 || (activeSite.value?.kind === 'newapi' && !Number.isSafeInteger(quota))) {
      throw new Error(activeSite.value?.kind === 'newapi' ? '请输入大于零的整数配额。' : '请输入大于零的额度。');
    }
    return { quota, ...(activeSite.value?.kind === 'newapi' ? { unlimited: false } : {}) };
  }
  if (keyDraft.limit === 'unlimited') {
    return activeSite.value?.kind === 'newapi' ? { unlimited: true } : { quota: 0 };
  }
  return {};
}

function buildMutation(key?: GatewayKey): KeyMutation {
  const changedName = keyDraft.name !== key?.name ? { name: keyDraft.name } : {};
  const maxNameBytes = key && !key.account_id ? 120 : activeSite.value?.kind === 'newapi' && key ? 30 : 50;
  if (changedName.name !== undefined && new TextEncoder().encode(changedName.name).length > maxNameBytes) {
    throw new Error(`密钥名称最长 ${maxNameBytes} 字节，请缩短名称。`);
  }
  if (!key && keyDraft.expiry && Date.parse(keyDraft.expiry) <= Date.now()) {
    throw new Error('新密钥的有效期必须晚于当前时间。');
  }
  if (key && !key.account_id) {
    return changedName;
  }
  return {
    ...changedName,
    ...(keyDraft.group !== (key?.group_id ?? '') ? { group_id: keyDraft.group } : {}),
    ...(key && keyDraft.enabled !== key.enabled ? { enabled: keyDraft.enabled } : {}),
    ...expiresAtOrClear(keyDraft.expiry, key),
    ...quotaFields(),
  };
}

function operationResult(result: GatewayKey | KeyOperation): result is KeyOperation {
  return 'state' in result;
}

async function saveKey(): Promise<void> {
  const existing = editingKey.value;
  await perform(async () => {
    const input = buildMutation(existing);
    if (existing && Object.keys(input).length === 0) {
      closeDialog();
      return;
    }
    const result = existing
      ? await api<GatewayKey>(keyPath(existing), 'PUT', input)
      : await api<GatewayKey | KeyOperation>('/accounts/' + segment(keyDraft.accountId) + '/keys', 'POST', input);
    if (operationResult(result)) {
      operations.value = [result, ...operations.value];
      closeDialog();
      notice.value = '站点创建结果待核对。请先核对远端结果。';
    } else {
      if (externalScope && !existing) {
        keys.value = await api<GatewayKey[]>(keyListPath) ?? [];
      } else {
        replaceKey(result);
      }
      closeDialog();
      notice.value = existing ? '已更新密钥。' : '已创建密钥。';
    }
  });
}

function openConnection(mode: 'check' | 'probe' | 'schedule' | 'export' | 'models', key: GatewayKey): void {
  error.value = '';
  editingKey.value = key;
  const group = accountMap.value.get(key.account_id ?? '')?.groups?.find((item) => item.id === key.group_id);
  const protocol = key.protocol || protocolForPlatform(group?.platform);
  const app = key.app || (protocol === 'gemini_native' ? 'gemini' : protocol === 'anthropic' ? 'claude' : 'codex');
  Object.assign(connection, { protocol, app, websocket: false, model: key.model || key.models?.[0] || '' });
  if (mode === 'probe' || mode === 'schedule') connection.model = probeChoices.value[0] ?? '';
  if (mode === 'export') {
    selectExportApp();
  }
  dialog.value = mode;
}

function scheduleBlock(key: GatewayKey): string {
  if (manualProbeBlocked(key)) return '本轮账单尚待核对，系统不会重复调用。关闭任务后仍会查账。';
  if (!key.enabled || key.status === 'not_found') return '密钥未启用，已暂停测速。';
  if (key.expires_at && Date.parse(key.expires_at) <= Date.now()) return '密钥已过期，已暂停测速。';
  if (key.site_id && !siteMap.value.get(key.site_id)?.poll) return '所属站点未开启巡检，已暂停测速。';
  if (!key.stored_secret) return '请先点击「检查」，将调用凭证加密保存在本机。';
  if (!key.probe_route_ready) return '请先展开上方的「本机补测专用路由」，核对绑定并保存路由。';
  return '';
}

async function routeUpdated(configured: boolean) {
  const key = editingKey.value;
  if (!key) return;
  editingKey.value = { ...key, probe_route_ready: configured, probe_route_configured: configured };
  replaceKey(editingKey.value);
  routeNotice.value = configured ? '已保存路由，可继续设置定时测速。' : '管理台路由已移除，原站密钥仍保留。';
  await perform(async () => {
    keys.value = await api<GatewayKey[]>(keyListPath) ?? [];
    const refreshed = keys.value.find(item => item.id === key.id);
    if (refreshed) editingKey.value = refreshed;
    else closeDialog();
  });
}

async function reviewAttempt(key: GatewayKey) {
  if (key.probe_schedule || !key.probe_attempt_id || busy.value || savingRoute.value) return;
  if (!window.confirm('已在本机原站核实这次调用及扣费情况？确认后停止追查该笔账单，任务保持关闭。重新开启可能产生新费用。')) return;
  await perform(async () => {
    const saved = await api<GatewayKey>(keyPath(key) + '/probe-schedule', 'PUT', { enabled: false, reviewed_attempt: key.probe_attempt_id });
    replaceKey(saved);
    closeDialog();
    notice.value = '已记录人工核对结果。定时测速仍关闭。';
  });
}

async function saveSchedule(input: ProbeScheduleInput) {
  const key = editingKey.value;
  if (!key || savingRoute.value) return;
  await perform(async () => {
    const saved = await api<GatewayKey>(keyPath(key) + '/probe-schedule', 'PUT', input);
    replaceKey(saved);
    closeDialog();
    resolved.value = { ...resolved.value, [key.id]: saved.probe_schedule?.model ?? '' };
    const message = input.enabled ? input.idle_only ? '已保存空闲补测设置。' : '已保存定时测速设置。' : '已关闭定时测速。';
    notice.value = message;
    notice.value = await afterScheduleSave(message, async () => {
      applyCatalog(await api<ProbeCatalog>('/model-updates'));
    });
  });
}

function selectExportApp(): void {
  if (!exportProtocols.value.some(({ value }) => value === connection.protocol)) {
    connection.protocol = exportProtocols.value[0].value;
  }
  if (connection.app !== 'codex') {
    connection.websocket = false;
  }
}

async function runConnection(): Promise<void> {
  const key = editingKey.value;
  const mode = dialog.value;
  if (!key || (mode !== 'check' && mode !== 'probe') || (mode === 'probe' && manualProbeBlocked(key))) {
    return;
  }
  await perform(async () => {
    const row = await api<GatewayKey>(keyPath(key) + '/' + mode, 'POST',
      { protocol: connection.protocol, ...(mode === 'probe' ? { model: connection.model } : {}) });
    replaceKey(row);
    closeDialog();
    if (mode === 'check') applyCatalog(await api<ProbeCatalog>('/model-updates'));
    notice.value = mode === 'probe' ? '已返回模型调用结果。' : '已更新密钥检查结果。';
  });
}

async function reconcile(op: KeyOperation): Promise<void> {
  await perform(async () => {
    const result = await api<KeyOperation>('/key-operations/' + segment(op.id) + '/reconcile', 'POST');
    operations.value = operations.value.map((item) => item.id === op.id ? result : item);
    if (result.state === 'complete') {
      keys.value = await api<GatewayKey[]>(keyListPath) ?? [];
      notice.value = '已找到远端密钥并纳入管理。';
    } else {
      notice.value = '结果仍待核对。请查看站点后重试核对。';
    }
  });
}

function openRemove(key: GatewayKey): void {
  error.value = '';
  editingKey.value = key;
  dialog.value = 'remove';
}

async function removeImported(): Promise<void> {
  const key = editingKey.value;
  if (!key || key.account_id) {
    return;
  }
  await perform(async () => {
    await api(keyPath(key), 'DELETE');
    keys.value = keys.value.filter(({ id }) => id !== key.id);
    closeDialog();
  }, '已移除导入密钥。');
}

function openImport(): void {
  error.value = '';
  ccPreview.value = undefined;
  ccImport.site_id = sourceSite.value?.id ?? '';
  dialog.value = 'import';
}

async function importProvider(): Promise<void> {
  const preview = !ccPreview.value;
  const initialSite = siteFilter.value;
  await perform(async () => {
    const row = await api<GatewayKey>(`${externalRoot}/cc-switch/${preview ? 'preview' : 'import'}`, 'POST', ccImport);
    if (preview) {
      if (dialog.value === 'import') {
        ccPreview.value = row;
      }
    } else {
      closeDialog();
      if (route.name === 'keys' && initialSite && siteFilter.value === initialSite && row.site_id !== initialSite) {
        await router.replace({ query: { scope: 'external', site: row.site_id } });
      }
      accountFilter.value = 'imported';
      nameFilter.value = '';
      replaceKey(row);
      notice.value = '已登记 CC Switch 密钥。';
    }
  });
}

async function prepareDesktopLink(): Promise<void> {
  const key = editingKey.value;
  if (!key) {
    return;
  }
  await perform(async () => {
    const { url } = await api<{ url: string }>(keyPath(key) + '/cc-switch', 'POST', connection);
    const parsed = new URL(url);
    if (parsed.protocol !== 'ccswitch:' || parsed.host !== 'v1' || parsed.pathname !== '/import'
      || parsed.username || parsed.password || parsed.searchParams.get('resource') !== 'provider') {
      throw new Error('管理服务返回了无效的 CC Switch 链接。');
    }
    desktopURL.value = url;
  });
}

function launchCCSwitch(): void {
  const path = desktopURL.value;
  if (path) {
    desktopURL.value = '';
    window.location.assign(path);
  }
}

onMounted(() => { void perform(loadLists); });

watch(siteFilter, () => {
  accountFilter.value = '';
  nameFilter.value = '';
  notice.value = '';
  closeDialog();
});
</script>

<template>
  <AdminPage :title="externalScope ? '上游调用密钥' : 'API Key'" :description="pageDescription">
    <template #actions>
      <VbenButton v-if="externalScope" variant="outline" as-child><RouterLink to="/external-sites">返回外部接入</RouterLink></VbenButton>
      <VbenButton v-else variant="outline" as-child><RouterLink to="/keys?scope=external">上游调用密钥</RouterLink></VbenButton>
      <VbenButton class="gap-1.5" variant="outline" type="button" :disabled="busy" @click="openImport"><Download :size="16" /> 从 CC Switch 导入</VbenButton>
      <VbenButton class="gap-1.5" type="button" :disabled="busy || accountChoices.length === 0" @click="openKeyForm('create')"><Plus :size="16" /> 创建 API Key</VbenButton>
    </template>
    <IdleProbeBatch v-if="batchItems" :items="batchItems" @close="batchItems = undefined" @saved="perform(loadLists)" />
    <Feedback v-if="!dialog" :error="error" :notice="notice" />

    <div class="filter-card toolbar">
      <VbenButton v-if="siteFilter" variant="outline" as-child><RouterLink to="/keys?scope=external">全部上游密钥</RouterLink></VbenButton>
      <label class="key-filter">
        <span>账号</span>
        <select v-model="accountFilter" :disabled="busy">
          <option value="">全部账号</option>
          <option value="imported">仅 CC Switch 导入</option>
          <option v-for="account in accountChoices" :key="account.id" :value="account.id">{{ siteMap.get(account.site_id)?.name }} / {{ account.name }}</option>
        </select>
      </label>
      <label class="key-filter">
        <span>搜索</span><Input v-model.trim="nameFilter" type="search" placeholder="密钥名称、地址或远端 ID" />
      </label>
      <VbenButton class="gap-1.5" variant="outline" type="button" :disabled="busy || !accountMap.has(accountFilter)" @click="syncAccount"><RotateCw :size="15" /> 同步选中账号</VbenButton>
      <VbenButton variant="outline" as-child><RouterLink to="/model-updates">模型更新</RouterLink></VbenButton>
      <VbenButton variant="outline" type="button" :disabled="busy" @click="openIdleBatch">批量空闲补测</VbenButton>
      <VbenButton class="gap-1.5" variant="outline" type="button" :disabled="busy" @click="perform(loadLists)"><RotateCw :size="15" /> 刷新</VbenButton>
    </div>

    <Card v-if="pending.length" class="table-card">
      <div class="section-heading"><h2>待核对的创建操作</h2></div>
      <div class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">密钥</th><th scope="col">账号</th><th scope="col">远端名称</th><th scope="col">最近更新</th><th scope="col">操作</th></tr></thead>
          <tbody>
            <tr v-for="op in pending" :key="op.id">
              <td>{{ op.name }}</td><td>{{ accountMap.get(op.account_id)?.name ?? op.account_id }}</td>
              <td class="mono">{{ op.remote_name || '—' }}</td><td class="nonwrap">{{ localTime(op.updated_at) }}</td>
              <td><VbenButton variant="outline" size="sm" type="button" :disabled="busy || !op.remote_name" @click="reconcile(op)">核对远端</VbenButton></td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <Card class="table-card">
      <div class="section-heading">
        <h2>密钥列表 <span class="hint key-count">{{ filteredKeys.length }} 条</span></h2>
        <span v-if="refreshFailed" class="status-warn" role="status">刷新失败，当前显示上次读取的结果。</span>
        <span v-else class="hint">可在「定时测速」中设置空闲 2 小时再补测。模型目录每 15 分钟同步。</span>
      </div>
      <p v-if="filteredKeys.length === 0" class="empty">
        {{ busy ? '正在载入…' : accountChoices.length ? '暂无符合条件的密钥。可选中账号后同步，或创建一条新密钥。' : '可从 CC Switch 导入供应商，或在外部接入页绑定站点账号。' }}
      </p>
      <div v-else class="table-scroll">
        <table class="data-table">
          <thead>
            <tr><th scope="col">密钥</th><th scope="col">站点 / 分组</th><th scope="col">密钥状态</th><th scope="col">额度 / 有效期</th><th scope="col">模型目录</th><th scope="col">模型调用</th><th scope="col">操作</th></tr>
          </thead>
          <tbody>
            <tr v-for="row in filteredKeys" :key="row.id">
              <td class="wide-cell"><strong>{{ row.name }}</strong><span v-if="row.key_hint" class="subtext mono">{{ row.key_hint }}</span><span class="subtext mono">{{ row.endpoint }}</span></td>
              <td class="compact">{{ displaySite(row) }}<span class="subtext">{{ displayGroup(row) }}</span></td>
              <td>
                <StatusTag :value="row.status === 'imported' ? 'enabled' : row.status || row.enabled" />
                <span v-if="row.metadata_status && row.metadata_status !== 'ok'" class="subtext"><StatusTag :value="row.metadata_status" /></span>
              </td>
              <td class="nonwrap">{{ displayQuota(row) }}
                <span v-if="row.used_quota !== undefined && row.used_quota !== null" class="subtext">已用 {{ row.used_quota }}</span>
                <span class="subtext">{{ row.expires_at ? localTime(row.expires_at) : '无已知到期时间' }}</span>
              </td>
              <td class="compact">
                <StatusTag :value="row.directory_status" />
                <span v-if="row.directory_latency_ms != null" class="subtext">{{ row.directory_status === 'ok' ? '目录耗时' : '失败耗时' }} {{ row.directory_latency_ms }} ms</span>
                <span v-if="row.checked_at" class="subtext">{{ localTime(row.checked_at) }}</span>
                <span v-if="!row.enabled || (row.site_id && !siteMap.get(row.site_id)?.poll)" class="subtext">自动同步已暂停</span>
                <span v-else-if="!row.stored_secret" class="subtext">请先检查密钥</span>
                <VbenButton v-if="row.models?.length" variant="outline" size="sm" class="key-models" type="button" :disabled="busy" @click="openConnection('models', row)">{{ row.directory_status === 'ok' ? '' : '上次同步 · ' }}{{ row.models.length }} 个模型</VbenButton>
                <span v-else-if="row.directory_status === 'ok'" class="subtext">0 个模型</span>
              </td>
              <td class="compact">
                <ProbeOutcome :bill="row" :result="row.probe_status" :manual="row.probe_source === 'manual'" />
                <span v-if="row.probe_source" class="subtext">
                  {{ row.probe_source === 'idle' ? '空闲补测' : row.probe_source === 'scheduled' ? '定时补测' : '手动直连' }}
                  <template v-if="row.probe_latency_ms != null"> · 耗时 {{ row.probe_latency_ms }} ms</template>
                </span>
                <span v-if="row.probed_model" class="subtext mono" :title="row.probed_protocol">{{ row.probed_model }}</span>
                <span v-if="row.probed_at" class="subtext">{{ localTime(row.probed_at) }}</span>
                <span v-if="row.probe_schedule" class="subtext" :title="scheduleBlock(row)">
                  {{ scheduleBlock(row) || !resolved[row.id] ? '测速已暂停' : (row.probe_schedule.idle_only ? '空闲补测 · ' : '每 ') + intervalLabel(row.probe_schedule.interval_minutes) }} · {{ resolved[row.id] || row.probe_schedule.model }}
                </span>
                <span v-if="row.probe_schedule?.idle_only && resolved[row.id] && !scheduleBlock(row)" class="subtext">
                  {{ idleLabels[row.idle_status ?? ''] || '空闲检查' }}
                  <template v-if="!manualProbeBlocked(row)"> · 下次检查 {{ localTime(row.idle_next_at) }}</template>
                </span>
              </td>
              <td class="action-cell">
                <div class="button-group key-row-actions">
                  <VbenButton type="button" variant="outline" size="sm" :disabled="busy || row.status === 'not_found'" @click="openKeyForm('edit', row)">编辑</VbenButton>
                  <VbenButton type="button" variant="outline" size="sm" :disabled="busy || !row.available_secret" @click="openConnection('check', row)">检查</VbenButton>
                  <VbenButton type="button" variant="outline" size="sm" :disabled="busy || !row.available_secret || manualProbeBlocked(row)" @click="openConnection('probe', row)">验证调用</VbenButton>
                  <VbenButton type="button" variant="outline" size="sm" :disabled="busy" @click="openConnection('schedule', row)">定时测速</VbenButton>
                  <VbenButton type="button" variant="outline" size="sm" :disabled="busy || !row.available_secret" @click="openConnection('export', row)">导入到 CC Switch</VbenButton>
                  <VbenButton v-if="!row.account_id" type="button" variant="destructive" size="sm" :disabled="busy" @click="openRemove(row)">移除</VbenButton>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <PanelDialog v-if="dialog" :title="dialogTitle" :busy="busy || savingRoute" @close="closeDialog">
      <Feedback :error="error" />
      <form v-if="dialog === 'create' || dialog === 'edit'" class="form-stack" @submit.prevent="saveKey">
        <label v-if="dialog === 'create'">账号
          <select v-model="keyDraft.accountId" required @change="keyDraft.group = ''; keyDraft.quota = ''; keyDraft.limit = 'default'">
            <option v-for="acct in accountChoices" :key="acct.id" :value="acct.id">{{ siteMap.get(acct.site_id)?.name }} / {{ acct.name }}</option>
          </select>
          <span v-if="activeSite" class="hint">{{ siteKinds[activeSite.kind] }}</span>
        </label>
        <label>密钥名称<Input v-model.trim="keyDraft.name" required maxlength="120" /></label>
        <template v-if="keyDraft.accountId">
          <label>分组<select v-model="keyDraft.group"><option value="" :disabled="!canClearGroup">站点默认</option><option v-for="group in selectGroups" :key="group.id" :value="group.id">{{ group.name }}</option></select>
            <span v-if="!groups.length" class="hint">可先检查站点账号，同步可用分组。</span>
          </label>
          <label>有效期<Input v-model="keyDraft.expiry" type="datetime-local" /><span class="hint">按本地时间填写，留空时不设到期时间。</span></label>
          <label>额度
            <select v-model="keyDraft.limit">
              <option v-if="dialog === 'edit'" value="unchanged">保留当前额度</option>
              <option v-else value="default">站点默认</option>
              <option value="limited">设置额度</option>
              <option value="unlimited">不限额</option>
            </select>
          </label>
          <label v-if="keyDraft.limit === 'limited'">限制值（{{ activeSite?.kind === 'newapi' ? '剩余配额' : '总额度 USD' }}）
            <input v-model="keyDraft.quota" :inputmode="activeSite?.kind === 'newapi' ? 'numeric' : 'decimal'" required />
          </label>
          <label v-if="dialog === 'edit'" class="checkrow"><input v-model="keyDraft.enabled" type="checkbox" /> 启用</label>
        </template>
        <div class="form-actions"><VbenButton type="submit" :disabled="busy">{{ dialog === 'create' ? '创建密钥' : '保存更改' }}</VbenButton></div>
      </form>

      <template v-else-if="dialog === 'schedule' && editingKey">
        <p class="hint route-context">{{ displaySite(editingKey) }} · {{ displayGroup(editingKey) }} · {{ editingKey.name }}</p>
        <ProbeRouteForm
          :key-id="editingKey.id" :configured="!!(editingKey.probe_route_configured || editingKey.probe_route_ready)"
          :ready="!!editingKey.probe_route_ready" :scheduled="!!editingKey.probe_schedule"
          :busy="busy" v-model:saving="savingRoute" @updated="routeUpdated"
        />
        <Feedback :notice="routeNotice" />
        <div v-if="!editingKey.probe_schedule && manualProbeBlocked(editingKey) && editingKey.probe_attempt_id" class="form-stack">
          <p>请在本机原站核对 {{ localTime(editingKey.probe_started_at) }} 发出的请求。若已确认结果，可在发出满 5 分钟后结束核账。</p>
          <VbenButton type="button" variant="outline" :disabled="busy || savingRoute" @click="reviewAttempt(editingKey)">已人工核对，结束查账</VbenButton>
        </div>
        <ProbeScheduleForm
          :schedule="editingKey.probe_schedule" :started-at="editingKey.probe_started_at"
          :default-protocol="editingKey.probed_protocol || connection.protocol"
          :resolved-model="resolved[editingKey.id]"
          :models="probeChoices" :busy="busy || savingRoute" :blocked-reason="scheduleBlock(editingKey)"
          @save="saveSchedule"
        />
      </template>

      <form v-else-if="dialog === 'check' || dialog === 'probe'" class="form-stack" @submit.prevent="runConnection">
        <p v-if="dialog === 'probe'" class="hint">手动验证会直连这把密钥的调用地址，可能消耗额度。如需本地补测账单，请使用「定时测速」。</p>
        <p v-else class="hint">检查远端密钥状态并读取模型列表。</p>
        <label>调用协议<select v-model="connection.protocol"><option v-for="item in protocols" :key="item.value" :value="item.value">{{ item.label }}</option></select></label>
        <label v-if="dialog === 'probe'">模型 ID
          <select v-model="connection.model" required>
            <option value="" disabled>暂无最新模型，请先检查密钥目录</option>
            <option v-for="model in probeChoices" :key="model">{{ model }}</option>
          </select>
        </label>
        <div class="form-actions">
          <VbenButton type="submit" :disabled="busy || !editingKey || (dialog === 'probe' && (!probeChoices.includes(connection.model) || manualProbeBlocked(editingKey)))">
            {{ dialog === 'probe' ? '验证调用' : '检查密钥' }}
          </VbenButton>
        </div>
      </form>

      <form v-else-if="dialog === 'import'" class="form-stack" @submit.prevent="importProvider">
        <label>供应商链接<Input v-model.trim="ccImport.link" type="password" autocomplete="off" spellcheck="false" placeholder="ccswitch://v1/import?…" maxlength="65536" required /></label>
        <label>供应商来源<select v-model="ccImport.site_id"><option value="">独立外部供应商</option><option v-for="site in sites" :key="site.id" :value="site.id">{{ site.name }}</option></select></label>
        <dl v-if="ccPreview" class="provider-summary">
          <dt>供应商</dt><dd>{{ ccPreview.name }}</dd>
          <dt>端点</dt><dd class="mono">{{ ccPreview.endpoint }}</dd>
          <dt>协议</dt><dd>{{ ccPreview.protocol }}</dd>
          <dt>模型</dt><dd class="mono">{{ ccPreview.model || '—' }}</dd>
          <dt>密钥</dt><dd class="mono">{{ ccPreview.key_hint }}</dd>
        </dl>
        <div class="form-actions"><VbenButton type="submit" :disabled="busy">{{ ccPreview ? '登记密钥' : '预览供应商' }}</VbenButton></div>
      </form>

      <form v-else-if="dialog === 'export'" class="form-stack" @submit.prevent="prepareDesktopLink">
        <label>客户端
          <select v-model="connection.app" @change="selectExportApp"><option value="codex">Codex</option><option value="claude">Claude Code</option><option value="gemini">Gemini</option></select>
        </label>
        <label>调用协议<select v-model="connection.protocol"><option v-for="item in exportProtocols" :key="item.value" :value="item.value">{{ item.label }}</option></select></label>
        <label>模型 ID<Input v-model.trim="connection.model" list="export-model-choices" maxlength="256" />
          <datalist id="export-model-choices"><option v-for="model in modelChoices" :key="model" :value="model" /></datalist>
        </label>
        <label v-if="connection.app === 'codex'" class="checkrow"><input v-model="connection.websocket" type="checkbox" /> 支持 WebSocket</label>
        <p class="hint">在安装了 CC Switch 的设备上打开链接，并在客户端确认导入。</p>
        <div class="form-actions">
          <VbenButton v-if="desktopURL" type="button" :disabled="busy" @click="launchCCSwitch">打开 CC Switch</VbenButton>
          <VbenButton v-else type="submit" :disabled="busy">生成导入链接</VbenButton>
        </div>
      </form>

      <form v-else-if="dialog === 'remove' && editingKey" class="form-stack" @submit.prevent="removeImported">
        <p>确定移除管理台中的「{{ editingKey.name }}」？</p>
        <div class="form-actions">
          <VbenButton variant="outline" type="button" :disabled="busy" @click="closeDialog">取消</VbenButton>
          <VbenButton variant="destructive" type="submit" :disabled="busy">移除密钥</VbenButton>
        </div>
      </form>

      <div v-else-if="dialog === 'models' && editingKey">
        <p v-if="editingKey.directory_status !== 'ok'" class="feedback status-warn">最近检查失败，以下是上次成功同步的模型。</p>
        <p v-if="editingKey.directory_synced_at || editingKey.directory_status === 'ok'" class="hint">同步时间 {{ localTime(editingKey.directory_synced_at || editingKey.checked_at) }}</p>
        <div class="group-tags key-model-directory">
          <span v-for="model in editingKey.models" :key="model" class="tag mono">{{ model }}</span>
        </div>
      </div>
    </PanelDialog>
  </AdminPage>
</template>

<style scoped>
.route-context { overflow-wrap: anywhere; }
.key-filter { display: inline-flex; align-items: center; gap: 7px; white-space: nowrap; }
.key-count { display: inline-block; font-weight: 450; margin: 0 0 0 5px; }
.key-models { margin-top: 4px; }
.key-model-directory { margin-top: 10px; max-height: 52vh; overflow-y: auto; }
.key-row-actions { max-width: 190px; min-width: 145px; }
.provider-summary { margin: 0; display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: 6px 12px; }
.provider-summary dt { color: var(--ink-muted); }
.provider-summary dd { margin: 0; overflow-wrap: anywhere; }

@media (max-width: 700px) {
  .key-filter { display: grid; width: 100%; gap: 4px; }
}
</style>
