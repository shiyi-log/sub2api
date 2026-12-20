<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef } from 'vue';
import { Plus, RotateCw } from '@vben-core/icons';
import { Badge, Button, Card, Checkbox, Input, Switch } from '@vben-core/shadcn-ui';
import AdminPage from '../components/AdminPage.vue';
import AdminSelect from '../components/AdminSelect.vue';
import { api, segment } from '../api';
import type { Site } from '../domain';
import { protocolForPlatform, protocols } from '../domain';
import { useWork } from '../workflow';
import Feedback from '../components/Feedback.vue';
import OwnedLegacyAccounts from '../components/OwnedLegacyAccounts.vue';
import OwnedSiteSettings from '../components/OwnedSiteSettings.vue';
import PanelDialog from '../components/PanelDialog.vue';
import PreviewDiff from '../components/PreviewDiff.vue';
import type { Preview } from '../components/PreviewDiff.vue';
import StatusTag from '../components/StatusTag.vue';

type Protocol = typeof protocols[number]['value'];
type GatewayKey = {
  id: string;
  name: string;
  site_id?: string;
  endpoint?: string;
  key_hint?: string;
  available_secret: boolean;
  protocol?: string;
  status?: string;
  enabled?: boolean;
};
type TargetGroup = { id: string; name: string; platform?: string; status?: string };
type TargetAccount = {
  score_excluded?: boolean;
  id: string;
  name: string;
  platform?: string;
  type?: string;
  priority?: number;
  load_factor?: number | null;
  load_factor_available?: boolean;
  schedulable?: boolean;
  status?: string;
  group_ids?: string[];
};
type Binding = {
  id: string;
  site_id: string;
  key_id: string;
  account_id: string;
  group_ids: string[];
  protocol: Protocol;
  name: string;
  source_site_id?: string;
  source_url?: string;
  status?: string;
  operation_id?: string;
};
type Editor = 'binding' | 'scheduler';

const sites = shallowRef<Site[]>([]);
const externalSites = shallowRef<Site[]>([]);
const keys = shallowRef<GatewayKey[]>([]);
const bindings = shallowRef<Binding[]>([]);
const upstreams = shallowRef<TargetAccount[]>([]);
const groups = shallowRef<TargetGroup[]>([]);
const siteId = shallowRef('');
const selectedSite = computed(() => sites.value.find((site) => site.id === siteId.value));
const siteOptions = computed(() => sites.value.map(({ id, name }) => ({ value: id, label: name })));
const siteNames = computed(() => new Map(externalSites.value.map((site) => [site.id, site.name])));
const keyNames = computed(() => new Map(keys.value.map((key) => [key.id, key.name])));
const groupNames = computed(() => new Map(groups.value.map((group) => [group.id, group.name])));
const siteBindings = computed(() => bindings.value.filter((binding) => binding.site_id === siteId.value));
const availableKeys = computed(() => keys.value.filter((key) => key.available_secret));
const editor = shallowRef<Editor>();
const disconnect = shallowRef<Binding>();
const preview = shallowRef<Preview>();
const draft = reactive({
  name: '',
  bindingId: '',
  accountId: '',
  keyId: '',
  groupIds: [] as string[],
  protocol: 'openai_chat' as Protocol,
  priority: '',
  originalPriority: '',
  loadFactor: '',
  originalLoadFactor: '',
  hasLoadFactor: true,
  schedulable: false,
  originalSchedulable: false,
});
const targetPlatform = computed(() => platformOf(draft.protocol));
const selectedAccountPlatform = computed(() => upstreams.value.find(({ id }) => id === draft.accountId)?.platform || targetPlatform.value);
const eligibleAccounts = computed(() => upstreams.value.filter(
  (account) => account.type === 'apikey' && (account.platform === targetPlatform.value
    || targetPlatform.value === 'openai' && ['deepseek', 'grok'].includes(account.platform ?? ''))
    && !siteBindings.value.some((binding) => binding.account_id === account.id),
));
const eligibleGroups = computed(() => groups.value.filter(
  (group) => group.platform === selectedAccountPlatform.value || group.platform === 'composite',
));
const keyOptions = computed(() => {
  const options = availableKeys.value.map((key) => ({
    value: key.id,
    label: [siteNames.value.get(key.site_id ?? '') || key.endpoint || '外部接入', key.name, key.key_hint].filter(Boolean).join(' / '),
  }));
  const existing = siteBindings.value.find(({ id }) => id === draft.bindingId);
  if (existing && !options.some(({ value }) => value === existing.key_id)) {
    options.unshift({ value: existing.key_id, label: '保留当前来源' });
  }
  return options;
});
const createAccount = 'new-upstream-account';
const targetAccountChoice = computed({
  get: () => draft.accountId || createAccount,
  set: (value: string) => { draft.accountId = value === createAccount ? '' : value; },
});
const targetAccountOptions = computed(() => [
  { value: createAccount, label: '新建上游账户' },
  ...eligibleAccounts.value.map(({ id, name }) => ({ value: id, label: name })),
]);
const protocolChoice = computed({
  get: () => draft.protocol,
  set: (value: string) => { draft.protocol = protocolValue(value); },
});
const { busy, error, notice, run } = useWork();
const { busy: sourceBusy, error: sourceError, run: runSources } = useWork();
const { busy: remoteBusy, error: remoteError, notice: remoteNotice, run: runRemote } = useWork();
const { busy: groupBusy, error: groupError, run: runGroups } = useWork();
const { busy: editBusy, error: editError, run: runEdit } = useWork();

function adminPath(suffix: string): string {
  return `/sites/${segment(siteId.value)}/admin/${suffix}`;
}

async function loadSites(preferredSiteId = siteId.value): Promise<void> {
  sites.value = (await api<Site[]>('/owned-sites')) ?? [];
  siteId.value = sites.value.some(({ id }) => id === preferredSiteId) ? preferredSiteId : sites.value[0]?.id ?? '';
}

async function loadSources(): Promise<void> {
  const [siteRows, keyRows] = await Promise.all([api<Site[]>('/external-sites'), api<GatewayKey[]>('/external-sites/keys')]);
  externalSites.value = siteRows ?? [];
  keys.value = keyRows ?? [];
}

async function loadBindings(): Promise<void> {
  bindings.value = (await api<Binding[]>('/bindings')) ?? [];
}

async function refreshPage(): Promise<void> {
  await Promise.all([
    run(async () => {
      await loadSites();
      await Promise.all([loadBindings(), refreshRemote()]);
    }),
    runSources(loadSources),
  ]);
}

function siteChanged(id: string, message: string): Promise<void> {
  return run(async () => {
    await loadSites(id);
    await refreshRemote();
  }, message);
}

async function refreshRemote(): Promise<void> {
  upstreams.value = [];
  groups.value = [];
  remoteError.value = '';
  remoteNotice.value = '';
  groupError.value = '';
  if (!selectedSite.value?.has_admin) {
    return;
  }
  await Promise.all([
    runRemote(async () => { upstreams.value = (await api<TargetAccount[]>(adminPath('accounts'))) ?? []; }),
    runGroups(async () => { groups.value = (await api<TargetGroup[]>(adminPath('groups'))) ?? []; }),
  ]);
}

function platformOf(protocol: Protocol): string {
  if (protocol === 'anthropic') {
    return 'anthropic';
  }
  if (protocol === 'gemini_native') {
    return 'gemini';
  }
  return 'openai';
}

function filterGroups(): void {
  const valid = new Set(eligibleGroups.value.map((group) => group.id));
  draft.groupIds = draft.groupIds.filter((id) => valid.has(id));
}

function changeGroup(groupId: string, checked: boolean | 'indeterminate'): void {
  if (checked === true && !draft.groupIds.includes(groupId)) {
    draft.groupIds = [...draft.groupIds, groupId];
  } else if (checked === false) {
    draft.groupIds = draft.groupIds.filter((id) => id !== groupId);
  }
}

function selectProtocol(): void {
  if (!draft.bindingId && draft.accountId && !eligibleAccounts.value.some((row) => row.id === draft.accountId)) {
    draft.accountId = '';
  }
  filterGroups();
}

function protocolValue(value?: string): Protocol {
  return protocols.find((protocol) => protocol.value === value)?.value ?? 'openai_chat';
}

function openBinding(existing?: Binding): void {
  resetEditor();
  editor.value = 'binding';
  if (existing) {
    Object.assign(draft, { name: existing.name, bindingId: existing.id, accountId: existing.account_id, keyId: existing.key_id,
      groupIds: [...(existing.group_ids ?? [])], protocol: protocolValue(existing.protocol),
      hasLoadFactor: upstreams.value.find((account) => account.id === existing.account_id)?.load_factor_available !== false });
  }
}

function selectSource(): void {
  const source = availableKeys.value.find((key) => key.id === draft.keyId);
  if (source?.protocol) {
    draft.protocol = protocolValue(source.protocol);
    selectProtocol();
  }
}

function selectTargetAccount(): void {
  const selected = eligibleAccounts.value.find((account) => account.id === draft.accountId);
  draft.hasLoadFactor = selected?.load_factor_available !== false;
  if (selected) {
    draft.groupIds = (selected.group_ids ?? []).filter((id) => groupNames.value.has(id));
    if (!draft.keyId) {
      draft.protocol = protocolValue(protocolForPlatform(selected.platform));
    }
    filterGroups();
  }
}

function toggleScoreExclusion(account: TargetAccount) {
  const site = siteId.value;
  const excluded = !account.score_excluded;
  return runRemote(async () => {
    await api('/owned-sites/' + segment(site) + '/accounts/' + segment(account.id) + '/score-exclusion', 'POST', { excluded });
    if (siteId.value === site) upstreams.value = upstreams.value.map(row => row.id === account.id ? { ...row, score_excluded: excluded } : row);
  }, excluded ? '已排除自动调度，原生调度保持不变。' : '已允许参与自动调度，原生调度保持不变。');
}

function openScheduler(account: TargetAccount): void {
  resetEditor();
  editor.value = 'scheduler';
  const priority = account.priority === undefined ? '' : String(account.priority);
  const loadFactor = account.load_factor == null ? '' : String(account.load_factor);
  Object.assign(draft, { name: account.name, accountId: account.id,
    priority, originalPriority: priority, loadFactor, originalLoadFactor: loadFactor,
    hasLoadFactor: account.load_factor_available !== false,
    schedulable: Boolean(account.schedulable),
    originalSchedulable: Boolean(account.schedulable) });
}

function resetEditor(): void {
  editor.value = undefined;
  Object.assign(draft, { name: '', bindingId: '', accountId: '', keyId: '', groupIds: [], protocol: 'openai_chat',
    priority: '', originalPriority: '', loadFactor: '', originalLoadFactor: '', hasLoadFactor: true, schedulable: false, originalSchedulable: false });
  preview.value = undefined;
  editError.value = '';
}

function numberField(raw: string, label: string): number | undefined {
  if (!raw.trim()) {
    return undefined;
  }
  const number = Number(raw);
  if (!Number.isSafeInteger(number) || number < 0) {
    throw new Error(`${label}须为非负整数。`);
  }
  return number;
}

function previewEdit(): Promise<void> {
  return runEdit(async () => {
    const priority = numberField(draft.priority, '优先级');
    const load_factor = draft.hasLoadFactor ? numberField(draft.loadFactor, '负载因子') : undefined;
    if (editor.value === 'scheduler') {
      const schedulable = draft.schedulable === draft.originalSchedulable ? undefined : draft.schedulable;
      const changes = {
        priority: draft.priority === draft.originalPriority ? undefined : priority,
        load_factor: draft.loadFactor === draft.originalLoadFactor ? undefined : load_factor,
        schedulable,
      };
      if (Object.values(changes).every((value) => value === undefined)) {
        throw new Error('修改至少一项调度设置。');
      }
      preview.value = await api<Preview>(adminPath('preview'), 'POST', {
        kind: 'scheduler', resource_id: draft.accountId, ...changes,
      });
      return;
    }
    if (!draft.keyId || !draft.groupIds.length) {
      throw new Error('选择外部接入 Key 和至少一个目标分组。');
    }
    preview.value = await api<Preview>('/bindings/preview', 'POST', {
      site_id: siteId.value, key_id: draft.keyId, group_ids: draft.groupIds, protocol: draft.protocol,
      binding_id: draft.bindingId || undefined, account_id: draft.accountId || undefined,
      name: draft.name.trim() || undefined, priority, load_factor,
    });
  });
}

function applyEdit(): Promise<void> {
  const id = preview.value?.id;
  if (!id) {
    return Promise.resolve();
  }
  return runEdit(async () => {
    const path = editor.value === 'scheduler' ? adminPath('apply') : '/bindings/apply';
    try {
      await api(path, 'POST', { preview_id: id });
    } catch (failure) {
      if (editor.value === 'binding') {
        // A timed-out native create can leave a pending record to reconcile.
        await run(loadBindings);
      }
      throw failure;
    }
    resetEditor();
    await Promise.all([run(loadBindings), refreshRemote()]);
    remoteNotice.value = '修改已应用。';
  });
}

function reconcileBinding(binding: Binding): Promise<void> {
  const id = binding.operation_id;
  if (!id || binding.account_id) {
    return Promise.resolve();
  }
  return run(async () => {
    await api('/bindings/apply', 'POST', { preview_id: id });
    await Promise.all([loadBindings(), refreshRemote()]);
  }, '创建结果已核对。');
}

function beginDisconnect(binding: Binding): void {
  editError.value = '';
  disconnect.value = binding;
}

function disconnectBinding(): Promise<void> {
  const binding = disconnect.value;
  if (!binding) {
    return Promise.resolve();
  }
  return runEdit(async () => {
    await api(`/bindings/${segment(binding.id)}`, 'DELETE');
    bindings.value = bindings.value.filter(({ id }) => id !== binding.id);
    disconnect.value = undefined;
    remoteNotice.value = '已移除管理关联。';
  });
}

onMounted(() => { void refreshPage(); });
</script>

<template>
  <AdminPage title="自有站点" description="连接自有 Sub2API 实例，将外部接入绑定为上游，并管理原生调度。">
    <template #actions>
      <Button type="button" variant="outline" class="gap-1.5" :disabled="busy || sourceBusy || remoteBusy || groupBusy || editBusy" @click="refreshPage"><RotateCw :size="15" /> 刷新</Button>
    </template>
    <Feedback :error="error" :notice="notice" />
    <Card class="section-card">
      <div class="form-pair">
        <div class="field">
          <label for="upstream-site">自有 Sub2API 实例</label>
          <AdminSelect id="upstream-site" v-model="siteId" :options="siteOptions" placeholder="暂无自有站点"
            :disabled="busy || remoteBusy || groupBusy || editBusy || !sites.length" @change="refreshRemote" />
        </div>
        <OwnedSiteSettings :site="selectedSite" :disabled="busy || remoteBusy || groupBusy || editBusy" @changed="siteChanged" />
      </div>
      <template v-if="selectedSite">
        <div class="site-connection">
          <span class="mono">{{ selectedSite.base_url }}</span>
          <StatusTag :value="selectedSite.has_admin ? '已绑定管理员 Key' : '待绑定管理员 Key'" />
        </div>
        <p v-if="!selectedSite.has_admin" class="hint">绑定管理员 Key 后即可读取远端分组、配置上游及调整原生调度。</p>
      </template>
      <p v-else-if="!busy && !error" class="hint">添加自有 Sub2API 实例来配置上游。</p>
      <Feedback :error="groupError" />
    </Card>

    <Card v-if="selectedSite" class="table-card">
      <header class="section-heading">
        <h2>上游绑定</h2>
        <Button type="button" variant="default" class="gap-1.5"
          :disabled="busy || sourceBusy || !selectedSite.has_admin || !availableKeys.length || !groups.length || remoteBusy || groupBusy"
          @click="openBinding()"><Plus :size="16" /> 绑定外部上游</Button>
      </header>
      <div v-if="sourceError" class="inner-feedback"><Feedback :error="sourceError" /></div>
      <div v-if="siteBindings.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">原生账户</th><th scope="col">上游来源</th><th scope="col">目标分组</th><th scope="col">协议</th><th scope="col">绑定状态</th><th scope="col">操作</th></tr></thead>
          <tbody><tr v-for="binding in siteBindings" :key="binding.id">
            <td class="compact"><strong>{{ binding.name || binding.account_id }}</strong><span class="subtext mono">{{ binding.account_id }}</span></td>
            <td class="wide-cell">
              <strong>{{ siteNames.get(binding.source_site_id ?? '') || keyNames.get(binding.key_id) || '历史来源' }}</strong>
              <span v-if="binding.source_site_id && siteNames.has(binding.source_site_id) && keyNames.has(binding.key_id)" class="subtext">{{ keyNames.get(binding.key_id) }}</span>
              <span v-if="binding.source_url" class="subtext mono">{{ binding.source_url }}</span>
            </td>
            <td><div class="group-tags"><Badge v-for="group in binding.group_ids" :key="group" variant="secondary" class="whitespace-normal break-all">{{ groupNames.get(group) ?? group }}</Badge></div></td>
            <td class="compact">{{ protocols.find(({ value }) => value === binding.protocol)?.label ?? binding.protocol }}</td>
            <td><StatusTag :value="binding.status === 'bound' || !binding.status ? '已绑定' : binding.status" /></td>
            <td>
              <Button v-if="binding.status === 'pending' && binding.operation_id && !binding.account_id" type="button" variant="outline" size="sm" class="gap-1.5" :disabled="busy || !selectedSite.has_admin" @click="reconcileBinding(binding)">核对创建结果</Button>
              <div v-else-if="binding.status === 'bound' || !binding.status" class="button-group">
                <Button type="button" variant="outline" size="sm" class="gap-1.5" :disabled="busy || sourceBusy || !selectedSite.has_admin || !groups.length" @click="openBinding(binding)">编辑上游</Button>
                <Button type="button" variant="outline" size="sm" class="gap-1.5" @click="beginDisconnect(binding)">移除关联</Button>
              </div>
              <span v-else class="hint">请核对远端账户</span>
            </td>
          </tr></tbody>
        </table>
      </div>
      <p v-else-if="!busy" class="empty">暂无上游绑定。</p>
      <p v-if="selectedSite.has_admin && !sourceBusy && !sourceError && !availableKeys.length" class="empty source-empty">
        还没有可用的上游 Key。<RouterLink class="underline" to="/keys?scope=external">创建或导入外部 Key</RouterLink>
      </p>
      <p v-if="selectedSite.has_admin && !groupBusy && !groupError && !groups.length" class="empty source-empty">请先在目标站配置至少一个可用分组。</p>
    </Card>

    <Card v-if="selectedSite?.has_admin" class="table-card">
      <header class="section-heading"><h2>原生调度</h2></header>
      <p class="empty scheduler-note">优先级数字越小越优先。负载因子留空时不修改，填 0 可清除并沿用并发数。负载因子不代表流量百分比。</p>
      <div v-if="remoteError || remoteNotice" class="inner-feedback"><Feedback :error="remoteError" :notice="remoteNotice" /></div>
      <div v-if="upstreams.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">原生账户</th><th scope="col">协议</th><th scope="col">状态</th><th scope="col">可调度</th><th scope="col">优先级</th><th scope="col">负载因子</th><th scope="col">评分联动</th><th scope="col">操作</th></tr></thead>
          <tbody><tr v-for="account in upstreams" :key="account.id">
            <td class="compact"><strong>{{ account.name }}</strong><span class="subtext mono">{{ account.id }}</span></td>
            <td>{{ account.platform ?? '—' }}</td>
            <td><StatusTag :value="account.status" /></td><td><StatusTag :value="account.schedulable" /></td>
            <td>{{ account.priority ?? '—' }}</td><td>{{ account.load_factor_available === false ? '不可读取' : account.load_factor || '沿用并发数' }}</td>
            <td><Button type="button" variant="outline" size="sm" :disabled="remoteBusy || editBusy" @click="toggleScoreExclusion(account)">{{ account.score_excluded ? '已排除 · 解除' : '排除联动' }}</Button></td>
            <td><Button type="button" variant="outline" size="sm" class="gap-1.5" :disabled="remoteBusy" @click="openScheduler(account)">编辑调度</Button></td>
          </tr></tbody>
        </table>
      </div>
      <p v-else-if="!remoteError" class="empty">{{ remoteBusy ? '正在读取远端账户…' : '暂无可读取的原生账户。' }}</p>
    </Card>

    <OwnedLegacyAccounts v-if="selectedSite" :key="selectedSite.id" :site-id="selectedSite.id" />

    <PanelDialog v-if="editor" :title="editor === 'scheduler' ? '编辑调度 · ' + draft.name : draft.bindingId ? '编辑上游' : '绑定外部上游'" :wide="!!preview" :busy="editBusy" @close="resetEditor">
      <Feedback :error="editError" />
      <form v-if="!preview" class="form-stack" @submit.prevent="previewEdit">
        <template v-if="editor === 'binding'">
          <div class="field">
            <label for="binding-source">外部接入 Key</label>
            <AdminSelect id="binding-source" v-model="draft.keyId" :options="keyOptions"
              placeholder="选择上游调用 Key" @change="selectSource" />
          </div>
          <div class="field">
            <label for="binding-protocol">调用协议</label>
            <AdminSelect id="binding-protocol" v-model="protocolChoice" :options="protocols" @change="selectProtocol" />
          </div>
          <div v-if="!draft.bindingId" class="field">
            <label for="binding-account">目标原生账户</label>
            <AdminSelect id="binding-account" v-model="targetAccountChoice" :options="targetAccountOptions" @change="selectTargetAccount" />
          </div>
          <fieldset v-if="eligibleGroups.length" class="target-groups">
            <legend>目标分组（可多选）</legend>
            <label v-for="group in eligibleGroups" :key="group.id" class="checkrow">
              <Checkbox :model-value="draft.groupIds.includes(group.id)" @update:model-value="changeGroup(group.id, $event)" />
              {{ group.name }}<span v-if="group.platform" class="text-muted-foreground">{{ group.platform }}</span>
            </label>
          </fieldset>
          <p v-if="!eligibleGroups.length" class="hint">当前协议没有匹配的目标分组。</p>
          <label v-if="!draft.bindingId && !draft.accountId">新建账户名称（选填）<Input v-model="draft.name" maxlength="80" /></label>
        </template>
        <div class="form-grid">
          <label>优先级<Input v-model="draft.priority" inputmode="numeric" placeholder="沿用远端默认值" /></label>
          <label v-if="draft.hasLoadFactor">负载因子<Input v-model="draft.loadFactor" inputmode="numeric" placeholder="0 可清除" /></label>
        </div>
        <label v-if="editor === 'scheduler'" class="checkrow"><Switch v-model="draft.schedulable" /> 可调度</label>
        <p v-if="editor === 'scheduler' && !draft.hasLoadFactor" class="hint">该版本或凭证无法读取负载因子。升级目标站后可修改。</p>
        <div class="form-actions">
          <Button type="button" variant="outline" class="gap-1.5" :disabled="editBusy" @click="resetEditor">取消</Button>
          <Button type="submit" variant="default" class="gap-1.5" :disabled="editBusy">预览修改</Button>
        </div>
      </form>
      <template v-else>
        <PreviewDiff :preview="preview" />
        <div class="form-actions">
          <Button type="button" variant="outline" class="gap-1.5" :disabled="editBusy" @click="preview = undefined; editError = ''">返回修改</Button>
          <Button type="button" variant="default" class="gap-1.5" :disabled="editBusy" @click="applyEdit">应用修改</Button>
        </div>
      </template>
    </PanelDialog>
    <PanelDialog v-if="disconnect" title="移除管理关联" :busy="editBusy" @close="disconnect = undefined">
      <Feedback :error="editError" />
      <p class="hint">移除 {{ disconnect.name || disconnect.account_id }} 在本站的关联，远端账户与调用 Key 会继续生效。</p>
      <div class="form-actions">
        <Button type="button" variant="outline" class="gap-1.5" :disabled="editBusy" @click="disconnect = undefined">取消</Button>
        <Button type="button" variant="destructive" class="gap-1.5" :disabled="editBusy" @click="disconnectBinding">移除关联</Button>
      </div>
    </PanelDialog>
  </AdminPage>
</template>

<style scoped>
.inner-feedback { padding-inline: 14px; }
.site-connection { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; margin-top: 12px; }
.source-empty { padding-block: 10px; }
.scheduler-note { border-bottom: 1px solid var(--line); padding-block: 10px; }
.target-groups { display: grid; max-height: 125px; overflow: auto; border: 1px solid var(--line); border-radius: 6px; padding: 4px 10px 8px; }
.target-groups legend { font-size: 13px; font-weight: 650; padding-inline: 4px; }
</style>
