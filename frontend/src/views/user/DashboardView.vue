<template>
  <AppLayout>
    <div class="space-y-7">
      <header>
        <h1 class="text-2xl font-semibold text-[#18181b]">仪表盘</h1>
        <p class="mt-1.5 text-sm text-[#77777e]">查看账户余额、API 用量和线路信息</p>
      </header>

      <div v-if="loadFailed" class="rounded-md border border-[#e6d3aa] bg-[#fffaf0] px-4 py-3 text-sm text-[#775b24]">
        部分实时数据暂时无法加载，未获取到的数据将显示为 0 或空状态。
      </div>

      <section class="overflow-hidden rounded-lg border border-[#e5e5e8] bg-white">
        <div class="flex flex-col gap-5 p-6 sm:flex-row sm:items-start sm:justify-between">
          <div>
            <p class="text-sm text-[#77777e]">账户余额</p>
            <div class="mt-3 flex items-end gap-2">
              <span class="text-4xl font-semibold leading-none">${{ balance }}</span>
              <span class="pb-1 text-sm text-[#88888f]">USD</span>
            </div>
          </div>
          <div class="flex flex-wrap gap-2">
          <router-link to="/purchase" class="inline-flex h-10 items-center justify-center gap-2 rounded-md bg-[#bd6746] px-4 text-sm font-medium text-white transition hover:bg-[#a95638]">
            <Icon name="creditCard" size="sm" />立即充值
          </router-link>
          <router-link to="/orders" class="inline-flex h-10 items-center rounded-md border border-[#ddd6ce] bg-white px-4 text-sm text-[#5f5954] hover:bg-[#faf8f3]">充值记录</router-link>
          <router-link to="/usage" class="inline-flex h-10 items-center rounded-md border border-[#ddd6ce] bg-white px-4 text-sm text-[#5f5954] hover:bg-[#faf8f3]">消费明细</router-link>
          </div>
        </div>
      </section>

      <section class="grid overflow-hidden rounded-lg border border-[#e1dcd5] bg-white md:grid-cols-3">
        <article class="p-5 md:border-r md:border-[#e7e1da]">
          <div class="flex items-center justify-between"><p class="text-sm text-[#77777e]">今日用量</p><Icon name="bolt" size="sm" class="text-[#99999f]" /></div>
          <p class="mt-5 text-2xl font-semibold">${{ money(stats?.today_actual_cost) }}</p>
          <p class="mt-2 text-xs text-[#929298]">{{ integer(stats?.today_requests) }} 次调用</p>
        </article>
        <article class="border-t border-[#e7e1da] p-5 md:border-r md:border-t-0">
          <div class="flex items-center justify-between"><p class="text-sm text-[#77777e]">累计消费</p><Icon name="chart" size="sm" class="text-[#99999f]" /></div>
          <p class="mt-5 text-2xl font-semibold">${{ money(stats?.total_actual_cost) }}</p>
          <p class="mt-2 text-xs text-[#929298]">{{ integer(stats?.total_requests) }} 次调用</p>
        </article>
        <article class="border-t border-[#e7e1da] p-5 md:border-t-0">
          <div class="flex items-center justify-between"><p class="text-sm text-[#77777e]">推荐模型</p><Icon name="sparkles" size="sm" class="text-[#99999f]" /></div>
          <p class="mt-5 truncate text-lg font-semibold">{{ recommendedModel }}</p>
          <p class="mt-2 text-xs text-[#929298]">{{ modelStats.length ? '基于近期实际调用' : '暂无模型用量' }}</p>
        </article>
      </section>

      <section>
        <div class="mb-3 flex items-center justify-between">
          <h2 class="text-base font-semibold">API 接口线路</h2>
          <a href="https://docs.codexzh.com/claude-code/config" target="_blank" rel="noreferrer" class="flex items-center gap-1.5 text-sm text-[#66666d] hover:text-[#18181b]">配置教程<Icon name="externalLink" size="xs" /></a>
        </div>
        <div class="grid overflow-hidden rounded-lg border border-[#e1dcd5] bg-white md:grid-cols-2">
          <div v-for="(line, index) in apiLines" :key="line.url" class="flex flex-col gap-3 px-5 py-4" :class="index ? 'border-t border-[#e7e1da] md:border-l md:border-t-0' : ''">
            <div class="flex min-w-0 flex-1 items-center gap-3">
              <span class="flex h-9 w-9 shrink-0 items-center justify-center rounded-md bg-[#f1f1f3] text-xs font-semibold">{{ line.code }}</span>
              <div><p class="text-sm font-medium">{{ line.name }}</p><p class="mt-0.5 text-xs text-[#8b8b92]">{{ line.description }}</p></div>
            </div>
            <button type="button" class="flex min-w-0 items-center gap-2 text-left font-mono text-xs text-[#77716b] hover:text-[#bd6746]" @click="copy(line.url)">
              <span class="truncate">{{ line.url }}</span><Icon name="copy" size="xs" class="shrink-0" />
            </button>
          </div>
        </div>
      </section>

      <div class="grid gap-5 lg:grid-cols-[minmax(0,2fr)_minmax(280px,1fr)]">
      <section id="announcements" class="min-w-0">
        <div class="mb-3 flex items-center justify-between"><h2 class="text-base font-semibold">最新公告</h2><span class="text-xs text-[#929298]">共 {{ announcements.length }} 条</span></div>
        <div class="rounded-lg border border-[#e5e5e8] bg-white">
          <div v-if="announcementStore.loading" class="flex h-40 items-center justify-center"><LoadingSpinner /></div>
          <div v-else-if="announcements.length" class="divide-y divide-[#eeeeef]">
            <article v-for="announcement in announcements.slice(0, 3)" :key="announcement.id" class="px-5 py-4">
              <div class="flex items-start justify-between gap-4"><p class="text-sm font-medium">{{ announcement.title }}</p><time class="shrink-0 text-xs text-[#99999f]">{{ formatDate(announcement.created_at) }}</time></div>
              <p class="mt-2 line-clamp-2 text-sm leading-6 text-[#74747b]">{{ announcement.content }}</p>
            </article>
          </div>
          <div v-else class="flex h-44 flex-col items-center justify-center text-center"><Icon name="bell" size="lg" class="text-[#b5b5ba]" /><p class="mt-3 text-sm font-medium">暂无公告</p><p class="mt-1 text-xs text-[#99999f]">最新动态和维护通知会显示在这里</p></div>
        </div>
      </section>

      <section class="min-w-0">
        <h2 class="mb-3 text-base font-semibold">需要帮助？</h2>
        <div class="overflow-hidden rounded-lg border border-[#e5e5e8] bg-white">
          <a href="https://wpa.qq.com/msgrd?v=3&uin=119181841&site=qq&menu=yes" target="_blank" rel="noreferrer" class="flex items-center gap-4 p-5 hover:bg-[#fafafa]">
            <span class="flex h-10 w-10 items-center justify-center rounded-md bg-[#f1f1f3]"><Icon name="chat" /></span><span><span class="block text-sm font-medium">QQ 客服</span><span class="mt-1 block text-xs text-[#88888f]">QQ：119181841</span></span>
          </a>
          <a href="https://qm.qq.com/" target="_blank" rel="noreferrer" class="flex items-center gap-4 border-t border-[#eeeeef] p-5 hover:bg-[#fafafa]">
            <span class="flex h-10 w-10 items-center justify-center rounded-md bg-[#f1f1f3]"><Icon name="users" /></span><span><span class="block text-sm font-medium">社群交流</span><span class="mt-1 block text-xs text-[#88888f]">QQ群：1061077209</span></span>
          </a>
        </div>
      </section>
      </div>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import { usageAPI, type UserDashboardStats } from '@/api/usage'
import { useAnnouncementStore, useAuthStore } from '@/stores'
import type { ModelStat } from '@/types'

const authStore = useAuthStore()
const announcementStore = useAnnouncementStore()
const stats = ref<UserDashboardStats | null>(null)
const modelStats = ref<ModelStat[]>([])
const loadFailed = ref(false)
const announcements = computed(() => announcementStore.announcements)
const balance = computed(() => (authStore.user?.balance ?? 0).toFixed(2))
const recommendedModel = computed(() => modelStats.value[0]?.model || '暂无数据')
const apiLines = [
  { code: 'CF', name: 'CF 路线', description: 'Cloudflare 全球加速', url: 'https://us-api.ccodezh.com' },
  { code: 'CN2', name: 'CN2 优化', description: '国内直连优化', url: 'https://api.ccodezh.com' },
]

const money = (value?: number) => Number(value ?? 0).toFixed(2)
const integer = (value?: number) => Number(value ?? 0).toLocaleString('zh-CN')
const formatDate = (value: string) => new Intl.DateTimeFormat('zh-CN', { month: '2-digit', day: '2-digit' }).format(new Date(value))

async function copy(value: string) {
  try { await navigator.clipboard.writeText(value) } catch (error) { console.error('Copy failed:', error) }
}

async function loadDashboard() {
  loadFailed.value = false
  const results = await Promise.allSettled([
    authStore.refreshUser(),
    usageAPI.getDashboardStats(),
    usageAPI.getDashboardModels(),
    announcementStore.fetchAnnouncements(true),
  ])
  if (results[1].status === 'fulfilled') stats.value = results[1].value
  if (results[2].status === 'fulfilled') modelStats.value = results[2].value.models || []
  loadFailed.value = results.some((result) => result.status === 'rejected')
}

onMounted(loadDashboard)
</script>
