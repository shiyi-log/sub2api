<script setup lang="ts">
import { computed, onMounted, reactive, shallowRef } from 'vue';
import { RotateCw } from '@vben-core/icons';
import { Badge, Button, Card, Input, Switch, Textarea } from '@vben-core/shadcn-ui';
import AdminPage from '../components/AdminPage.vue';
import AdminSelect from '../components/AdminSelect.vue';
import { api, RequestError, segment } from '../api';
import type { Account, Site } from '../domain';
import { localTime, siteKinds, tokens } from '../domain';
import { useWork } from '../workflow';
import Feedback from '../components/Feedback.vue';
import PanelDialog from '../components/PanelDialog.vue';
import PreviewDiff from '../components/PreviewDiff.vue';
import type { Preview } from '../components/PreviewDiff.vue';
import StatusTag from '../components/StatusTag.vue';

type Allowlist = { enabled: boolean; models?: string[] };
type AdminGroup = { id: string; name: string; platform?: string; status?: string; model_allowlist?: Allowlist };
type AdminChannel = { id: string; name: string; models?: string[]; groups?: string[]; status?: string | number };
type AdminRatio = { id: string; name: string; ratio: number };
type Edit =
  | { kind: 'group_allowlist'; resource_id: string; enabled: boolean; models: string[] }
  | { kind: 'channel_models'; resource_id: string; models: string[]; groups: string[] }
  | { kind: 'group_ratio'; resource_id: string; ratio: number };

const sites = shallowRef<Site[]>([]);
const accounts = shallowRef<Account[]>([]);
const accountId = shallowRef('');
const adminSiteId = shallowRef('');
const catalog = computed(() => accounts.value.find(({ id }) => id === accountId.value));
const adminSites = computed(() => sites.value.filter((site) => site.has_admin && site.kind !== 'gateway'));
const adminSite = computed(() => adminSites.value.find(({ id }) => id === adminSiteId.value));
const siteNames = computed(() => new Map(sites.value.map((site) => [site.id, site.name])));
const accountOptions = computed(() => accounts.value.map((account) => ({
  value: account.id,
  label: `${siteNames.value.get(account.site_id) || '未命名站点'} / ${account.name}`,
})));
const adminSiteOptions = computed(() => adminSites.value.map((site) => ({
  value: site.id,
  label: `${site.name} / ${siteKinds[site.kind]}`,
})));
const groups = shallowRef<AdminGroup[]>([]);
const channels = shallowRef<AdminChannel[]>([]);
const ratios = shallowRef<AdminRatio[]>([]);
const editor = reactive({ kind: '' as Edit['kind'] | '', resourceId: '', title: '', models: '', groups: '', enabled: false, ratio: '' });
const preview = shallowRef<Preview>();
const { busy, error, notice, run } = useWork();
const { busy: adminBusy, error: adminError, notice: adminNotice, run: runAdmin } = useWork();
const { busy: ratioBusy, error: ratioError, run: runRatio } = useWork();
const { busy: editBusy, error: editError, run: runEdit } = useWork();

function adminPath(suffix: string): string {
  return `/sites/${segment(adminSiteId.value)}/admin/${suffix}`;
}

async function loadDirectory(): Promise<void> {
  const [siteRows, accountRows] = await Promise.all([api<Site[]>('/sites'), api<Account[]>('/accounts')]);
  sites.value = siteRows ?? [];
  accounts.value = accountRows ?? [];
  if (!accounts.value.some(({ id }) => id === accountId.value)) {
    accountId.value = accounts.value[0]?.id ?? '';
  }
  if (!adminSites.value.some(({ id }) => id === adminSiteId.value)) {
    adminSiteId.value = adminSites.value[0]?.id ?? '';
  }
}

async function syncAccount(): Promise<void> {
  if (!accountId.value) {
    return;
  }
  const id = accountId.value;
  await run(async () => {
    const updated = await api<Account>(`/accounts/${segment(id)}/sync`, 'POST');
    accounts.value = accounts.value.map((account) => account.id === id ? updated : account);
    if (updated.check_error) {
      throw new Error(updated.check_error);
    }
  }, '目录已刷新。');
}

async function refreshAdmin(): Promise<void> {
  const selected = adminSite.value;
  groups.value = [];
  channels.value = [];
  ratios.value = [];
  adminError.value = '';
  ratioError.value = '';
  if (!selected) {
    return;
  }
  if (selected.kind === 'sub2api') {
    await runAdmin(async () => {
      try {
        groups.value = (await api<AdminGroup[]>(adminPath('groups'))) ?? [];
      } catch (failure) {
        if (failure instanceof RequestError && ['network', 'blocked_address'].includes(failure.code)
          && new URL(selected.base_url).hostname.endsWith('.orb.local')) {
          throw new Error('无法连接本地原站。请确认原站运行正常，并核对 OrbStack 当前地址、管理台的 extra_hosts 映射和 MANAGER_ALLOW_PRIVATE_CIDRS。');
        }
        throw failure;
      }
    });
    return;
  }
  await Promise.all([
    runAdmin(async () => { channels.value = (await api<AdminChannel[]>(adminPath('channels'))) ?? []; }),
    runRatio(async () => { ratios.value = (await api<AdminRatio[]>(adminPath('ratios'))) ?? []; }),
  ]);
}

function beginGroup(row: AdminGroup): void {
  resetEditor();
  Object.assign(editor, { kind: 'group_allowlist', resourceId: row.id, title: row.name,
    models: (row.model_allowlist?.models ?? []).join('\n'), enabled: row.model_allowlist?.enabled ?? false });
}

function beginChannel(row: AdminChannel): void {
  resetEditor();
  Object.assign(editor, { kind: 'channel_models', resourceId: row.id, title: row.name,
    models: (row.models ?? []).join('\n'), groups: (row.groups ?? []).join('\n') });
}

function beginRatio(row: AdminRatio): void {
  resetEditor();
  Object.assign(editor, { kind: 'group_ratio', resourceId: row.id, title: row.name, ratio: String(row.ratio) });
}

function resetEditor(): void {
  Object.assign(editor, { kind: '', resourceId: '', title: '', models: '', groups: '', enabled: false, ratio: '' });
  preview.value = undefined;
  editError.value = '';
}

function payload(): Edit {
  const resource_id = editor.resourceId;
  if (editor.kind === 'group_ratio') {
    const ratio = Number(editor.ratio);
    if (!editor.ratio.trim() || !Number.isFinite(ratio) || ratio < 0) {
      throw new Error('输入有效的非负分组倍率。');
    }
    return { kind: editor.kind, resource_id, ratio };
  }
  const models = tokens(editor.models);
  if (editor.kind === 'channel_models') {
    return { kind: editor.kind, resource_id, models, groups: tokens(editor.groups) };
  }
  return { kind: 'group_allowlist', resource_id, enabled: editor.enabled, models };
}

function previewEdit(): Promise<void> {
  return runEdit(async () => { preview.value = await api<Preview>(adminPath('preview'), 'POST', payload()); });
}

function applyEdit(): Promise<void> {
  const id = preview.value?.id;
  if (!id) {
    return Promise.resolve();
  }
  return runEdit(async () => {
    await api(adminPath('apply'), 'POST', { preview_id: id });
    resetEditor();
    await refreshAdmin();
    adminNotice.value = '修改已应用。';
  });
}

onMounted(() => {
  void run(loadDirectory).then(refreshAdmin);
});
</script>

<template>
  <AdminPage title="分组与模型" description="同步用户可用目录，管理已授权站点的模型准入、渠道和全站倍率。">

    <Feedback :error="error" :notice="notice" />
    <Card class="table-card">
      <header class="section-heading">
        <h2>用户可用目录</h2>
        <div class="toolbar">
          <label for="catalog-account">用户账号</label>
          <AdminSelect id="catalog-account" v-model="accountId" :options="accountOptions"
            placeholder="暂无账号" :disabled="busy || !accounts.length" />
          <Button type="button" variant="outline" class="gap-1.5" :disabled="busy || !accountId" @click="syncAccount"><RotateCw :size="15" /> 同步目录</Button>
        </div>
      </header>
      <p v-if="catalog" class="catalog-state">
        <StatusTag :value="catalog.check_status" />
        <span>最近检查 {{ localTime(catalog.checked_at) }}</span>
        <span v-if="catalog.check_error">{{ catalog.check_error }}</span>
      </p>
      <div v-if="catalog?.groups?.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">分组</th><th scope="col">状态</th><th scope="col">倍率</th><th scope="col">模型来源</th><th scope="col">模型</th></tr></thead>
          <tbody>
            <tr v-for="group in catalog.groups" :key="group.id">
              <td class="compact"><strong>{{ group.name }}</strong><span v-if="group.platform" class="subtext">{{ group.platform }}</span></td>
              <td><StatusTag :value="group.status" /></td>
              <td>{{ group.ratio ?? '—' }}</td>
              <td><StatusTag :value="group.model_status" /></td>
              <td class="wide-cell"><details v-if="group.models?.length">
                <summary>{{ group.models.length }} 个模型</summary>
                <div class="group-tags model-tags"><Badge v-for="model in group.models" :key="model" variant="secondary" class="whitespace-normal break-all">{{ model }}</Badge></div>
              </details><span v-else>—</span></td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="empty">{{ busy ? '正在读取目录…' : accountId ? '暂无分组，请同步该账号的目录。' : '在「外部接入」绑定账号后即可同步模型。' }}</p>
    </Card>

    <Card class="table-card">
      <header class="section-heading">
        <h2>站点管理配置 <span v-if="groups.length" class="tag">{{ groups.length }} 个分组</span></h2>
        <div class="toolbar">
          <label for="group-admin-site">站点</label>
          <AdminSelect id="group-admin-site" v-model="adminSiteId" :options="adminSiteOptions"
            placeholder="暂无已授权站点" :disabled="adminBusy || ratioBusy || !adminSites.length" @change="refreshAdmin" />
          <Button type="button" variant="outline" class="gap-1.5" :disabled="adminBusy || ratioBusy || !adminSiteId" @click="refreshAdmin"><RotateCw :size="15" /> 读取远端配置</Button>
        </div>
      </header>
      <div v-if="adminError || adminNotice" class="inner-feedback"><Feedback :error="adminError" :notice="adminNotice" /></div>
      <div v-if="groups.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">分组</th><th scope="col">协议</th><th scope="col">状态</th><th scope="col">模型白名单</th><th scope="col">操作</th></tr></thead>
          <tbody>
            <tr v-for="group in groups" :key="group.id">
              <td><strong>{{ group.name }}</strong><span class="subtext mono">{{ group.id }}</span></td>
              <td>{{ group.platform ?? '—' }}</td>
              <td><StatusTag :value="group.status" /></td>
              <td>{{ group.model_allowlist?.enabled ? `已启用 · ${group.model_allowlist.models?.length ?? 0} 个模型` : '未启用' }}</td>
              <td><Button type="button" variant="outline" size="sm" class="gap-1.5" @click="beginGroup(group)">编辑白名单</Button></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div v-else-if="channels.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">渠道</th><th scope="col">状态</th><th scope="col">分组</th><th scope="col">模型</th><th scope="col">操作</th></tr></thead>
          <tbody>
            <tr v-for="channel in channels" :key="channel.id">
              <td><strong>{{ channel.name }}</strong><span class="subtext mono">{{ channel.id }}</span></td>
              <td><StatusTag :value="channel.status" /></td>
              <td class="wide-cell"><div class="group-tags"><Badge v-for="group in channel.groups" :key="group" variant="secondary" class="whitespace-normal break-all">{{ group }}</Badge></div></td>
              <td>{{ channel.models?.length ?? 0 }} 个模型</td>
              <td><Button type="button" variant="outline" size="sm" class="gap-1.5" @click="beginChannel(channel)">编辑渠道</Button></td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else-if="!adminError" class="empty">{{ adminBusy ? '正在读取远端…' : adminSite ? '该站点暂无可管理的分组或渠道。' : '为站点配置管理员凭证后，可在此读取和更新远端配置。' }}</p>
    </Card>

    <Card v-if="adminSite?.kind === 'newapi'" class="table-card">
      <header class="section-heading"><h2>New API 全站分组倍率</h2></header>
      <div v-if="ratioError" class="inner-feedback"><Feedback :error="ratioError" /></div>
      <div v-if="ratios.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">分组</th><th scope="col">倍率</th><th scope="col">操作</th></tr></thead>
          <tbody><tr v-for="row in ratios" :key="row.id">
            <td>{{ row.name }}</td><td>{{ row.ratio }}</td><td><Button type="button" variant="outline" size="sm" class="gap-1.5" @click="beginRatio(row)">编辑倍率</Button></td>
          </tr></tbody>
        </table>
      </div>
      <p v-else-if="!ratioError" class="empty">{{ ratioBusy ? '正在读取倍率…' : '该站点暂无可编辑的倍率。' }}</p>
    </Card>

    <PanelDialog v-if="editor.kind" :title="editor.title" :wide="!!preview" :busy="editBusy" @close="resetEditor">
      <Feedback :error="editError" />
      <form v-if="!preview" class="form-stack" @submit.prevent="previewEdit">
        <template v-if="editor.kind === 'group_ratio'">
          <p class="hint">此倍率会影响该分组在整个站点的计费。</p>
          <label>分组倍率<Input v-model="editor.ratio" inputmode="decimal" required /></label>
        </template>
        <template v-else>
          <label v-if="editor.kind === 'group_allowlist'" class="checkrow">
            <Switch v-model="editor.enabled" /> 启用模型白名单
          </label>
          <label>模型 ID（每行一个）<Textarea v-model="editor.models" rows="7" :required="editor.kind === 'channel_models' || editor.enabled" /></label>
          <label v-if="editor.kind === 'channel_models'">渠道分组（每行一个）<Textarea v-model="editor.groups" rows="4" required /></label>
        </template>
        <div class="form-actions"><Button type="button" variant="outline" class="gap-1.5" :disabled="editBusy" @click="resetEditor">取消</Button><Button type="submit" variant="default" class="gap-1.5" :disabled="editBusy">预览修改</Button></div>
      </form>
      <template v-else>
        <PreviewDiff :preview="preview" />
        <div class="form-actions">
          <Button type="button" variant="outline" class="gap-1.5" :disabled="editBusy" @click="preview = undefined; editError = ''">返回修改</Button>
          <Button type="button" variant="default" class="gap-1.5" :disabled="editBusy" @click="applyEdit">应用修改</Button>
        </div>
      </template>
    </PanelDialog>
  </AdminPage>
</template>

<style scoped>
.catalog-state { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; border-bottom: 1px solid var(--line); padding: 8px 16px; color: var(--ink-muted); font-size: 12px; }
.inner-feedback { padding-inline: 14px; }
.model-tags { margin-top: 6px; }
</style>
