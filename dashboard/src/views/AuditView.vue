<script setup lang="ts">
import { computed, onMounted, shallowRef } from 'vue';
import { RefreshCw } from '@vben-core/icons';
import { api } from '../api';
import { localTime, type Site } from '../domain';
import { useWork } from '../workflow';
import Feedback from '../components/Feedback.vue';
import StatusTag from '../components/StatusTag.vue';

type AuditEntry = { time: string; action: string; site_id?: string; resource?: string; status: string };
const rows = shallowRef<AuditEntry[]>([]);
const sites = shallowRef<Site[]>([]);
const filter = shallowRef('');
const { busy, error, run } = useWork();
const names = computed(() => new Map(sites.value.map(({ id, name }) => [id, name])));
const entries = computed(() => filter.value ? rows.value.filter(({ site_id }) => site_id === filter.value) : rows.value);

async function load(): Promise<void> {
  const [history, allSites] = await Promise.all([api<AuditEntry[]>('/audit'), api<Site[]>('/sites')]);
  rows.value = history ?? [];
  sites.value = allSites ?? [];
}

onMounted(() => void run(load));
</script>

<template>
  <section>
    <header class="page-heading">
      <div><h1>操作记录</h1><p>查看同步、远程改动和检查结果。</p></div>
      <button type="button" class="button" :disabled="busy" @click="run(load)"><RefreshCw :size="15" /> 刷新</button>
    </header>
    <Feedback :error="error" />
    <section class="table-card">
      <div class="section-heading">
        <h2>最近操作 <span class="tag">{{ entries.length }}</span></h2>
        <label class="field">站点<select v-model="filter">
          <option value="">全部站点</option>
          <option v-for="site in sites" :key="site.id" :value="site.id">{{ site.name }}</option>
        </select></label>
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
    </section>
  </section>
</template>
