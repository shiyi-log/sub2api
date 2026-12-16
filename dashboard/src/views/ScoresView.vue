<script setup lang="ts">
import { computed, onMounted, onUnmounted, shallowRef } from 'vue';
import { RouterLink } from 'vue-router';
import { RefreshCw } from '@vben-core/icons';
import { Button } from '@vben-core/shadcn-ui';
import AdminPage from '../components/AdminPage.vue';
import Feedback from '../components/Feedback.vue';
import ScoreResults from '../components/ScoreResults.vue';
import { api } from '../api';
import { recentSamples, type LivePage, type ScoreGroup } from '../scoring';

const result = shallowRef<LivePage>();
const directory = shallowRef<ScoreGroup[]>();
const directoryFailure = shallowRef('');
const failure = shallowRef('');
const busy = shallowRef(false);
const tick = shallowRef(0);
const clock = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', timeStyle: 'medium', hour12: false });
const rows = computed(() => result.value
  ? recentSamples(result.value.items, Date.parse(result.value.read_at) + tick.value) : []);
let received = 0;
let active: AbortController | undefined;
let timer: number | undefined;

async function loadSamples(request: AbortController) {
  try {
    const page = await api<LivePage>('/local/score-samples?recent=1', 'GET', undefined, request.signal);
    if (active !== request) return;
    if (!Array.isArray(page.items) || !Number.isFinite(Date.parse(page.read_at))) throw new Error('评分数据格式异常。');
    received = Date.now();
    tick.value = 0;
    result.value = page;
    failure.value = '';
  } catch (error) {
    if (active !== request) return;
    failure.value = request.signal.aborted ? '读取超时' : error instanceof Error ? error.message : '读取失败';
    result.value = undefined;
  }
}

async function loadDirectory(request: AbortController) {
  try {
    const groups = await api<ScoreGroup[]>('/local/score-groups', 'GET', undefined, request.signal);
    if (active !== request) return;
    if (!Array.isArray(groups) || groups.some(group => typeof group?.id !== 'string' || !group.id || typeof group.name !== 'string')) {
      throw new Error('分组目录格式异常。');
    }
    directory.value = groups;
    directoryFailure.value = '';
  } catch (error) {
    if (active !== request) return;
    directory.value = undefined;
    const detail = request.signal.aborted ? '读取超时' : error instanceof Error ? error.message : '读取失败';
    directoryFailure.value = `暂时只显示有调用记录的分组。分组目录读取失败（${detail}）`;
  }
}

async function refresh() {
  if (busy.value || document.hidden) return;
  busy.value = true;
  const request = new AbortController();
  active = request;
  const timeout = window.setTimeout(() => request.abort(), 25_000);
  try {
    await Promise.all([loadSamples(request), loadDirectory(request)]);
  } finally {
    window.clearTimeout(timeout);
    if (active === request) {
      active = undefined;
      busy.value = false;
    }
  }
}

function visibilityChanged() {
  if (document.hidden) {
    active?.abort();
    active = undefined;
    busy.value = false;
  } else {
    tick.value = Math.max(0, Date.now() - received);
    void refresh();
  }
}

onMounted(() => {
  void refresh();
  document.addEventListener('visibilitychange', visibilityChanged);
  timer = window.setInterval(() => {
    if (!document.hidden) {
      tick.value = Math.max(0, Date.now() - received);
      void refresh();
    }
  }, 30_000);
});
onUnmounted(() => {
  window.clearInterval(timer);
  document.removeEventListener('visibilitychange', visibilityChanged);
  active?.abort();
  active = undefined;
});
</script>

<template>
  <AdminPage title="响应评分" description="按模型比较上游速度和价格。仅使用最近 1 小时内的本地调用，每项最多取最新 20 次。">
    <template #actions>
      <div class="button-group">
        <Button variant="outline" as-child><RouterLink to="/billing">本地账单</RouterLink></Button>
        <Button :disabled="busy" class="gap-1.5" @click="refresh"><RefreshCw :size="15" :class="{ 'animate-spin': busy }" />{{ busy ? '刷新中' : '立即刷新' }}</Button>
      </div>
    </template>
    <div class="live-status" role="status">
      <span><i :class="{ paused: failure }"></i>{{ failure ? '暂停评分，等待重试' : '每 30 秒自动刷新' }}</span>
      <span v-if="result">北京时间 {{ clock.format(new Date(result.read_at)) }} 更新 · {{ rows.length }} 次近期调用</span>
    </div>
    <Feedback :error="failure" />
    <p v-if="result?.truncated" class="hint">已达到本轮读取上限或分页不完整，仅展示已读取的最新样本，部分线路可能缺失。</p>
    <ScoreResults :rows="rows" :ready="!!result" :directory="directory" :directory-failure="directoryFailure" />
  </AdminPage>
</template>

<style scoped>
.live-status { display: flex; flex-wrap: wrap; gap: 4px 18px; align-items: center; margin-bottom: 12px; font-size: 13px; color: var(--ink-muted); }
.live-status i { display: inline-block; margin-right: 8px; width: 7px; height: 7px; background: var(--action); border-radius: 50%; }
.live-status i.paused { background: #b45309; }
</style>
