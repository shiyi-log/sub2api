<script setup lang="ts">
import { computed, onMounted, onUnmounted, shallowRef } from 'vue';
import { RouterLink } from 'vue-router';
import { Button, Card } from '@vben-core/shadcn-ui';
import { RefreshCw } from '@vben-core/icons';
import AdminPage from '../components/AdminPage.vue';
import Feedback from '../components/Feedback.vue';
import { api, segment } from '../api';
import { localTime, type Site } from '../domain';
import { useWork } from '../workflow';

type Catalog = {
  latest: { id: string; family: string; version: string; keys: number }[];
  checked: number; eligible: number; blocked: number; synced?: string;
};
type Key = { id: string; enabled: boolean; stored_secret: boolean; site_id?: string; expires_at?: string };
const catalog = shallowRef<Catalog>();
const { busy, error, run } = useWork();
const progress = shallowRef('');
const family = shallowRef('');
const families = computed(() => [...new Set(catalog.value?.latest.map(row => row.family) ?? [])]);
const visible = computed(() => catalog.value?.latest.filter(row => !family.value || row.family === family.value) ?? []);
let controller: AbortController | undefined;
let timer: number | undefined;

async function read() {
  catalog.value = await api<Catalog>('/model-updates');
}

async function sync() {
  const task = new AbortController();
  controller = task;
  progress.value = '正在读取密钥清单…';
  let done = 0;
  let updated = 0;
  try {
    const [keys, sites] = await Promise.all([
      api<Key[]>('/keys', 'GET', undefined, task.signal),
      api<Site[]>('/sites', 'GET', undefined, task.signal),
    ]);
    const enabled = new Set(sites.filter(site => site.poll).map(site => site.id));
    const targets = keys.filter(key => key.enabled && key.stored_secret && (!key.site_id || enabled.has(key.site_id))
      && (!key.expires_at || Date.parse(key.expires_at) > Date.now()));
    for (const key of targets) {
      if (task.signal.aborted) break;
      progress.value = `正在同步 ${done + 1} / ${targets.length} · 成功 ${updated}`;
      const result = await api<{ updated: boolean }>('/model-updates/' + segment(key.id) + '/refresh', 'POST', {}, task.signal);
      done++;
      if (result.updated) updated++;
    }
  } catch (e) {
    if (!task.signal.aborted) throw e;
  } finally {
    controller = undefined;
    progress.value = `${task.signal.aborted ? '已停止' : '本轮已处理'} ${done} 把 · 成功 ${updated} · 失败或跳过 ${done - updated}`;
    await read();
  }
}
onMounted(() => {
  void run(read);
  timer = window.setInterval(() => { if (!document.hidden && !busy.value) void run(read); }, 60_000);
});
onUnmounted(() => { window.clearInterval(timer); controller?.abort(); });
</script>

<template>
  <AdminPage title="模型更新" description="按各系列在上游目录中出现的最高数字版本筛选文本模型。后台每 15 分钟同步目录，更新目录不发起推理。">
    <template #actions>
      <div class="button-group">
        <Button variant="outline" as-child><RouterLink to="/keys">管理测速任务</RouterLink></Button>
        <Button v-if="busy && progress" variant="outline" @click="controller?.abort()">停止同步</Button>
        <Button v-else :disabled="busy" class="gap-1.5" @click="run(sync)"><RefreshCw :size="15" />立即同步目录</Button>
      </div>
    </template>
    <Feedback :error="error" />
    <p v-if="progress" class="hint" role="status">{{ progress }}</p>
    <Card v-if="catalog" class="table-card">
      <header class="section-heading">
        <div>
          <h2>最新测试模型 <span class="tag">{{ visible.length }} 个</span></h2>
          <p class="hint">最近同步 {{ localTime(catalog.synced) }} · 有效目录 {{ catalog.checked }} 把 · 支持最新版 {{ catalog.eligible }} 把 · 暂停测试 {{ catalog.blocked }} 项</p>
        </div>
        <div class="toolbar">
          <select v-model="family" aria-label="模型系列"><option value="">全部系列</option><option v-for="name in families" :key="name">{{ name }}</option></select>
        </div>
      </header>
      <div v-if="visible.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th>系列</th><th>最新版本</th><th>模型 ID</th><th>支持密钥</th></tr></thead>
          <tbody><tr v-for="row in visible" :key="row.id">
            <td>{{ row.family }}</td><td><span class="tag">{{ row.version }}</span></td>
            <td class="mono small-break">{{ row.id }}</td><td>{{ row.keys ? row.keys + ' 把' : '暂不可用' }}</td>
          </tr></tbody>
        </table>
      </div>
      <p v-else class="empty">未识别到可用版本，请先检查密钥和目录。</p>
      <p class="hint note">仅使用最近 24 小时同步成功的密钥测试。目录失败时保留已知版本，不回退到旧模型。未识别的别名、日期快照、预览版和图片模型不参与测速。此处版本以接入站点为准。</p>
    </Card>
  </AdminPage>
</template>

<style scoped>
.note { padding: 12px 16px; border-top: 1px solid var(--line); }
.hint[role="status"] { margin-bottom: 12px; }
</style>
