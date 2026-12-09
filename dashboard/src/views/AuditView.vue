<script setup lang="ts">
import { computed, onMounted, shallowRef } from 'vue';
import { RefreshCw } from '@vben-core/icons';
import { Badge, Button, Card } from '@vben-core/shadcn-ui';
import AdminPage from '../components/AdminPage.vue';
import AdminSelect from '../components/AdminSelect.vue';
import { api } from '../api';
import { localTime, type Site } from '../domain';
import { useWork } from '../workflow';
import Feedback from '../components/Feedback.vue';
import StatusTag from '../components/StatusTag.vue';

type AuditEntry = { time: string; action: string; site_id?: string; resource?: string; status: string };
const rows = shallowRef<AuditEntry[]>([]);
const sites = shallowRef<Site[]>([]);
const allSites = 'all-sites';
const filter = shallowRef(allSites);
const { busy, error, run } = useWork();
const names = computed(() => new Map(sites.value.map(({ id, name }) => [id, name])));
const siteOptions = computed(() => [
  { value: allSites, label: '全部站点' },
  ...sites.value.map(({ id, name }) => ({ value: id, label: name })),
]);
const entries = computed(() => filter.value === allSites ? rows.value : rows.value.filter(({ site_id }) => site_id === filter.value));

async function load(): Promise<void> {
  const [history, availableSites] = await Promise.all([api<AuditEntry[]>('/audit'), api<Site[]>('/sites')]);
  rows.value = history ?? [];
  sites.value = availableSites ?? [];
  if (filter.value !== allSites && !sites.value.some(({ id }) => id === filter.value)) {
    filter.value = allSites;
  }
}

onMounted(() => void run(load));
</script>

<template>
  <AdminPage title="操作记录" description="查看同步、远程改动和检查结果。">
    <template #actions>
      <Button type="button" variant="outline" class="gap-1.5" :disabled="busy" @click="run(load)"><RefreshCw :size="15" /> 刷新</Button>
    </template>
    <Feedback :error="error" />
    <Card class="table-card">
      <div class="section-heading">
        <h2>最近操作 <Badge variant="secondary">{{ entries.length }}</Badge></h2>
        <div class="toolbar">
          <label for="audit-site">站点</label>
          <AdminSelect id="audit-site" v-model="filter" :options="siteOptions" />
        </div>
      </div>
      <div v-if="entries.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">时间</th><th scope="col">操作</th><th scope="col">站点</th><th scope="col">资源</th><th scope="col">结果</th></tr></thead>
          <tbody><tr v-for="(row, index) in entries" :key="row.time + index">
            <td class="nonwrap">{{ localTime(row.time) }}</td>
            <td>{{ row.action }}</td>
            <td>{{ names.get(row.site_id || '') || row.site_id || '—' }}</td>
            <td class="mono small-break">{{ row.resource || '—' }}</td><td><StatusTag :value="row.status" /></td>
          </tr></tbody>
        </table>
      </div>
      <p v-else class="empty">{{ busy ? '正在读取操作记录…' : '当前没有操作记录。' }}</p>
    </Card>
  </AdminPage>
</template>
