<script lang="ts">
import type { ProbeBill } from '../idleProbes';
import type { ProbeSchedule } from './ProbeScheduleForm.vue';

export type GatewayKey = ProbeBill & {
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
  probe_route_ready?: boolean;
  probe_route_configured?: boolean;
  stored_secret: boolean;
  probe_status?: string;
  probed_model?: string;
  probed_at?: string;
  directory_status?: string;
  metadata_status?: string;
  metadata_at?: string;
  available_secret: boolean;
};
</script>

<script setup lang="ts">
import { computed, shallowRef } from 'vue';
import { ChevronDown, CircleAlert } from '@vben-core/icons';
import { useMediaQuery } from '@vueuse/core';
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger, VbenButton,
} from '@vben-core/shadcn-ui';
import { localTime } from '../domain';
import { idleLabels } from '../idleProbes';
import { manualProbeBlocked } from '../probeRoute';
import PanelDialog from './PanelDialog.vue';
import ProbeOutcome from './ProbeOutcome.vue';
import { intervalLabel } from './ProbeScheduleForm.vue';
import StatusTag from './StatusTag.vue';

type KeyRow = {
  key: GatewayKey;
  site: string;
  group: string;
  syncPaused: boolean;
  scheduledModel?: string;
  scheduleBlock: string;
};

const props = defineProps<{ rows: KeyRow[]; busy: boolean }>();
const emit = defineEmits<{
  edit: [key: GatewayKey];
  connect: [mode: 'check' | 'probe' | 'schedule' | 'export' | 'models', key: GatewayKey];
  remove: [key: GatewayKey];
}>();

const narrow = useMediaQuery('(max-width: 850px)');
const detailId = shallowRef<string>();
const detail = computed(() => props.rows.find(row => row.key.id === detailId.value));
const sources = { idle: '空闲补测', scheduled: '定时补测', manual: '手动直连' };

function focusMenuTrigger(event: MouseEvent) {
  // 菜单关闭后菜单项会卸载，弹窗需要记住当前行的按钮才能恢复焦点。
  if (!(event.target instanceof Element) || !event.target.closest('[role="menuitem"]:not([aria-disabled="true"])')) return;
  const triggerId = event.target.closest('[role="menu"]')?.getAttribute('aria-labelledby');
  if (triggerId) document.getElementById(triggerId)?.focus({ preventScroll: true });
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

function latency(ms?: number): string {
  return ms == null ? '—' : ms + ' ms';
}

function scheduleLabel(row: KeyRow): string {
  const schedule = row.key.probe_schedule;
  if (!schedule) return '—';
  if (row.scheduleBlock || !row.scheduledModel) return '测速已暂停';
  return (schedule.idle_only ? '空闲补测 · ' : '每 ') + intervalLabel(schedule.interval_minutes);
}

function syncHint(row: KeyRow): string {
  if (row.syncPaused) return '自动同步已暂停';
  return row.key.stored_secret ? '' : '请先检查密钥';
}
</script>

<template>
  <div class="table-scroll key-scroll" tabindex="0" role="region" aria-label="密钥列表，可横向滚动查看更多字段">
    <table class="data-table key-table" aria-label="密钥列表">
      <thead>
        <tr>
          <th scope="col" class="key-name">密钥名称</th>
          <th scope="col">站点</th>
          <th scope="col">分组</th>
          <th scope="col">密钥状态</th>
          <th scope="col">目录状态</th>
          <th scope="col" class="number">模型数</th>
          <th scope="col" class="number">目录耗时</th>
          <th scope="col">调用状态</th>
          <th scope="col" class="number">调用耗时</th>
          <th scope="col">调用模型</th>
          <th scope="col" class="number">额度</th>
          <th scope="col" class="number">已用额度</th>
          <th scope="col">到期时间</th>
          <th scope="col">调用来源</th>
          <th scope="col">最近调用</th>
          <th scope="col">目录检查时间</th>
          <th scope="col">密钥掩码</th>
          <th scope="col">调用地址</th>
          <th scope="col">测速计划</th>
          <th scope="col" class="key-actions">操作</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="row in rows" :key="row.key.id">
          <th scope="row" class="key-name">
            <button type="button" class="truncate-cell name-link" :title="row.key.name + ' · 查看详情'" @click="detailId = row.key.id">
              {{ row.key.name }}
            </button>
          </th>
          <td><span class="truncate-cell site" :title="row.site">{{ row.site }}</span></td>
          <td><span class="truncate-cell group-name" :title="row.group">{{ row.group }}</span></td>
          <td>
            <StatusTag :value="row.key.status === 'imported' ? 'enabled' : row.key.status || row.key.enabled" />
            <button v-if="row.key.metadata_status && row.key.metadata_status !== 'ok'" type="button"
              class="warning" title="密钥信息异常，查看详情" aria-label="密钥信息异常，查看详情" @click="detailId = row.key.id">
              <CircleAlert :size="15" />
            </button>
          </td>
          <td>
            <StatusTag :value="row.key.directory_status" />
            <button v-if="syncHint(row)" type="button" class="warning" :title="syncHint(row)" :aria-label="syncHint(row)" @click="detailId = row.key.id">
              <CircleAlert :size="15" />
            </button>
          </td>
          <td class="number">
            <button
              v-if="row.key.models?.length" class="models-link" type="button" :disabled="busy"
              :aria-label="(row.key.directory_status === 'ok' ? '' : '上次同步 · ') + row.key.models.length + ' 个模型'"
              :title="row.key.directory_status === 'ok' ? '查看模型目录' : '查看上次同步的模型目录'"
              @click="emit('connect', 'models', row.key)"
            >{{ row.key.directory_status === 'ok' ? '' : '上次 ' }}{{ row.key.models.length }}</button>
            <template v-else>{{ row.key.directory_status === 'ok' ? 0 : '—' }}</template>
          </td>
          <td class="number">{{ latency(row.key.directory_latency_ms) }}</td>
          <td>
            <ProbeOutcome compact :bill="row.key" :result="row.key.probe_status" :manual="row.key.probe_source === 'manual'" />
          </td>
          <td class="number">{{ latency(row.key.probe_latency_ms) }}</td>
          <td><span class="truncate-cell mono" :title="row.key.probed_model">{{ row.key.probed_model || '—' }}</span></td>
          <td class="number">{{ displayQuota(row.key) }}</td>
          <td class="number">{{ row.key.used_quota ?? '—' }}</td>
          <td>{{ row.key.expires_at ? localTime(row.key.expires_at) : '无已知到期时间' }}</td>
          <td>{{ row.key.probe_source ? sources[row.key.probe_source] : '—' }}</td>
          <td>{{ localTime(row.key.probed_at) }}</td>
          <td>{{ localTime(row.key.checked_at) }}</td>
          <td class="mono">{{ row.key.key_hint || '—' }}</td>
          <td><span class="truncate-cell mono endpoint" :title="row.key.endpoint">{{ row.key.endpoint }}</span></td>
          <td :title="row.scheduleBlock">{{ scheduleLabel(row) }}</td>
          <td class="key-actions">
            <div class="actions">
              <template v-if="!narrow">
                <VbenButton variant="link" size="sm" type="button" :disabled="busy || row.key.status === 'not_found'" @click="emit('edit', row.key)">编辑</VbenButton>
                <VbenButton variant="link" size="sm" type="button" :disabled="busy || !row.key.available_secret" @click="emit('connect', 'check', row.key)">检查</VbenButton>
              </template>
              <DropdownMenu>
                <DropdownMenuTrigger as-child>
                  <VbenButton variant="link" size="sm" type="button" :disabled="busy" class="gap-0.5">更多<ChevronDown :size="13" /></VbenButton>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <div @click.capture="focusMenuTrigger">
                    <DropdownMenuItem @select="detailId = row.key.id">密钥详情</DropdownMenuItem>
                    <template v-if="narrow">
                      <DropdownMenuItem :disabled="busy || row.key.status === 'not_found'" @select="emit('edit', row.key)">编辑</DropdownMenuItem>
                      <DropdownMenuItem :disabled="busy || !row.key.available_secret" @select="emit('connect', 'check', row.key)">检查</DropdownMenuItem>
                    </template>
                    <DropdownMenuItem :disabled="busy || !row.key.available_secret || manualProbeBlocked(row.key)" @select="emit('connect', 'probe', row.key)">验证调用</DropdownMenuItem>
                    <DropdownMenuItem :disabled="busy" @select="emit('connect', 'schedule', row.key)">定时测速</DropdownMenuItem>
                    <DropdownMenuItem :disabled="busy || !row.key.available_secret" @select="emit('connect', 'export', row.key)">导入到 CC Switch</DropdownMenuItem>
                    <template v-if="!row.key.account_id">
                      <DropdownMenuSeparator />
                      <DropdownMenuItem class="text-destructive" :disabled="busy" @select="emit('remove', row.key)">移除</DropdownMenuItem>
                    </template>
                  </div>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          </td>
        </tr>
      </tbody>
    </table>
  </div>

  <PanelDialog v-if="detail" title="密钥详情" @close="detailId = undefined">
    <dl class="key-details">
      <dt>密钥名称</dt><dd>{{ detail.key.name }}</dd>
      <dt>密钥掩码</dt><dd class="mono">{{ detail.key.key_hint || '—' }}</dd>
      <dt>调用地址</dt><dd class="mono">{{ detail.key.endpoint }}</dd>
      <dt>站点</dt><dd>{{ detail.site }}</dd>
      <dt>分组</dt><dd>{{ detail.group }}</dd>
      <dt>密钥状态</dt>
      <dd>
        <StatusTag :value="detail.key.status === 'imported' ? 'enabled' : detail.key.status || detail.key.enabled" />
        <StatusTag v-if="detail.key.metadata_status && detail.key.metadata_status !== 'ok'" :value="detail.key.metadata_status" />
      </dd>
      <dt>额度</dt><dd>{{ displayQuota(detail.key) }}<template v-if="detail.key.used_quota != null"> · 已用 {{ detail.key.used_quota }}</template></dd>
      <dt>到期时间</dt><dd>{{ detail.key.expires_at ? localTime(detail.key.expires_at) : '无已知到期时间' }}</dd>
      <dt>模型目录</dt>
      <dd>
        <StatusTag :value="detail.key.directory_status" />
        {{ latency(detail.key.directory_latency_ms) }} {{ syncHint(detail) }}
      </dd>
      <dt>最近检查</dt><dd>{{ localTime(detail.key.checked_at) }}</dd>
      <dt>模型调用</dt>
      <dd>
        <ProbeOutcome :bill="detail.key" :result="detail.key.probe_status" :manual="detail.key.probe_source === 'manual'" />
        <div v-if="detail.key.probe_source">{{ sources[detail.key.probe_source] }} · {{ latency(detail.key.probe_latency_ms) }}</div>
      </dd>
      <dt>调用模型</dt><dd class="mono">{{ detail.key.probed_model || '—' }}</dd>
      <dt>调用协议</dt><dd>{{ detail.key.probed_protocol || '—' }}</dd>
      <dt>最近调用</dt><dd>{{ localTime(detail.key.probed_at) }}</dd>
      <template v-if="detail.key.probe_schedule">
        <dt>测速计划</dt>
        <dd>
          {{ scheduleLabel(detail) }} · {{ detail.scheduledModel || detail.key.probe_schedule.model }}
          <p v-if="detail.scheduleBlock">{{ detail.scheduleBlock }}</p>
          <p v-if="manualProbeBlocked(detail.key)" class="status-warn">
            {{ detail.key.probe_status === 'billing_pending' ? '只核账，不重发' : '请核对账单和上游' }}，暂停手动验证
          </p>
          <p v-else-if="detail.key.probe_schedule.idle_only && detail.scheduledModel && !detail.scheduleBlock">
            {{ idleLabels[detail.key.idle_status || ''] || '空闲检查' }}
            <template v-if="detail.key.idle_next_at"> · 下次检查 {{ localTime(detail.key.idle_next_at) }}</template>
          </p>
        </dd>
      </template>
    </dl>
  </PanelDialog>
</template>

<style scoped>
.key-scroll {
  --name-width: clamp(160px, 13vw, 208px);
  --actions-width: 152px;
  max-height: clamp(320px, 66dvh, 800px);
  scroll-padding: 40px var(--actions-width) 0 calc(var(--name-width) + 20px);
  border-radius: 0 0 10px 10px;
}
.key-table {
  border-collapse: separate;
  border-spacing: 0;
  white-space: nowrap;
  font-size: 13px;
  font-variant-numeric: tabular-nums;
}
.key-table th, .key-table td { padding: 6px 10px; }
.key-table thead th {
  position: sticky;
  top: 0;
  z-index: 2;
  height: 38px;
  background: #f5f8fa;
  border-color: var(--line);
}
.key-table tbody tr { --row-bg: white; }
.key-table tbody tr:nth-child(even) { --row-bg: #fafcfd; }
.key-table tbody tr:is(:hover, :focus-within) { --row-bg: #eff8f6; }
.key-table tbody :is(th, td) { background: var(--row-bg); }
.key-table tbody tr:last-child th { border-bottom: 0; }
.key-table .number { text-align: right; }
.key-table :is(.key-name, .key-actions) { position: sticky; z-index: 1; }
.key-table thead :is(.key-name, .key-actions) { z-index: 3; }
.key-name { left: 0; box-shadow: 1px 0 var(--line), 4px 0 6px -5px #15284238; }
.key-actions { right: 0; box-shadow: -1px 0 var(--line), -4px 0 6px -5px #15284238; text-align: center; }
.truncate-cell { display: block; max-width: 164px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.site { max-width: 94px; }
.group-name { max-width: 148px; }
.endpoint { max-width: 240px; }
.name-link { max-width: var(--name-width); color: var(--ink); font-size: 13px; font-weight: 600; }
.name-link:hover, .models-link { color: var(--action); text-decoration: underline; text-underline-offset: 3px; }
.models-link { min-width: 26px; min-height: 26px; font-weight: 600; }
.warning { display: inline-grid; vertical-align: middle; place-items: center; width: 23px; height: 26px; color: #99600c; }
.actions { display: flex; justify-content: center; }
.actions button { padding-inline: 6px; font-size: 13px; }
.key-details { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 10px 20px; margin: 0; }
.key-details dt { color: var(--ink-muted); }
.key-details dd { margin: 0; overflow-wrap: anywhere; }
.key-details :deep(.subtext) { display: block; margin-block: 4px; font-size: 13px; }
@media (min-width: 851px) and (max-width: 1536px) {
  .key-table th, .key-table td { padding-inline: 7px; }
  .site { max-width: 84px; }
  .group-name { max-width: 136px; }
}
@media (max-width: 850px) {
  .key-scroll { --name-width: clamp(92px, 33vw, 154px); --actions-width: 66px; }
  .key-table th, .key-table td { padding-inline: 8px; }
}
</style>
