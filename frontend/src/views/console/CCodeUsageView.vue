<template>
  <div class="ccode-shell">
    <aside class="ccode-sidebar">
      <div class="ccode-brand">
        <div class="ccode-logo">CC</div>
        <div class="ccode-brand-copy">
          <span class="ccode-brand-name">ccodezh</span>
          <span class="ccode-brand-sub">控制台</span>
        </div>
      </div>

      <nav class="ccode-nav">
        <RouterLink v-for="item in navItems" :key="item.label" :to="item.to" class="ccode-nav-item" :class="{ active: item.active }">
          <Icon :name="item.icon" size="sm" :stroke-width="2" />
          <span>{{ item.label }}</span>
        </RouterLink>
        <div class="ccode-divider"></div>
        <RouterLink v-for="item in docItems" :key="item.label" :to="item.to" class="ccode-nav-item">
          <Icon :name="item.icon" size="sm" :stroke-width="2" />
          <span>{{ item.label }}</span>
        </RouterLink>
        <a v-for="item in externalItems" :key="item.label" :href="item.href" class="ccode-nav-item">
          <Icon :name="item.icon" size="sm" :stroke-width="2" />
          <span>{{ item.label }}</span>
          <Icon name="externalLink" size="xs" class="ccode-external" />
        </a>
      </nav>

      <div class="ccode-user">
        <div class="ccode-avatar">{{ userInitial }}</div>
        <div class="ccode-user-copy">
          <span>{{ userName }}</span>
          <small>{{ authStore.user?.email || '' }}</small>
        </div>
        <button class="ccode-icon-button danger" type="button" title="退出登录" @click="handleLogout">
          <Icon name="login" size="sm" :stroke-width="2" />
        </button>
      </div>
    </aside>

    <main class="ccode-main">
      <section class="ccode-content">
        <h1>使用统计</h1>

        <div class="ccode-stats-grid">
          <article v-for="stat in compactStats" :key="stat.label" class="ccode-stat-card">
            <div class="ccode-stat-label">
              {{ stat.label }}
              <span v-if="stat.hint" class="ccode-help" :aria-label="`提示：${stat.hint}`" tabindex="0">?</span>
            </div>
            <div class="ccode-stat-value" :class="{ accent: stat.accent }">{{ stat.value }}</div>
          </article>
        </div>

        <div class="ccode-tabs" role="tablist" aria-label="使用统计视图">
          <button type="button" :class="{ active: activeTab === 'logs' }" @click="activeTab = 'logs'">使用日志</button>
          <button type="button" :class="{ active: activeTab === 'charts' }" @click="activeTab = 'charts'">图表分析</button>
        </div>

        <section v-if="activeTab === 'logs'" class="ccode-panel">
          <div class="ccode-filters">
            <input v-model="filters.startDate" type="date" />
            <span>至</span>
            <input v-model="filters.endDate" type="date" />
            <select v-model="filters.model">
              <option value="">全部模型</option>
              <option v-for="model in modelOptions" :key="model" :value="model">{{ model }}</option>
            </select>
            <select v-model="filters.apiKeyId">
              <option value="">全部密钥</option>
              <option v-for="key in apiKeys" :key="key.id" :value="String(key.id)">{{ key.name }}</option>
            </select>
            <button type="button" @click="loadUsage">查询</button>
          </div>

          <div class="ccode-table-wrap">
            <table>
              <thead>
                <tr>
                  <th>请求时间</th>
                  <th>模型</th>
                  <th>密钥名称</th>
                  <th class="hide-sm">分组名称</th>
                  <th>用时/首字</th>
                  <th class="hide-sm center">创建缓存</th>
                  <th class="hide-sm center">读取缓存</th>
                  <th class="hide-md right">输入</th>
                  <th class="hide-md right">输出</th>
                  <th class="right">总计</th>
                  <th class="right sticky-cost">费用</th>
                </tr>
              </thead>
              <tbody>
                <tr v-if="loading">
                  <td colspan="11" class="ccode-empty">加载中...</td>
                </tr>
                <tr v-else-if="usageRows.length === 0">
                  <td colspan="11" class="ccode-empty">暂无记录</td>
                </tr>
                <tr v-for="row in usageRows" v-else :key="row.id">
                  <td>{{ formatDateTime(row.created_at) }}</td>
                  <td>{{ row.model || '-' }}</td>
                  <td>{{ row.api_key?.name || keyNameMap.get(row.api_key_id) || '-' }}</td>
                  <td class="hide-sm">{{ row.group?.name || '-' }}</td>
                  <td>{{ formatLatency(row.duration_ms, row.first_token_ms) }}</td>
                  <td class="hide-sm center">{{ formatNumber(row.cache_creation_tokens || 0) }}</td>
                  <td class="hide-sm center">{{ formatNumber(row.cache_read_tokens || 0) }}</td>
                  <td class="hide-md right">{{ formatNumber(row.input_tokens || 0) }}</td>
                  <td class="hide-md right">{{ formatNumber((row.output_tokens || 0) + (row.image_output_tokens || 0)) }}</td>
                  <td class="right">{{ formatNumber(totalTokens(row)) }}</td>
                  <td class="right sticky-cost">${{ formatMoney(row.actual_cost ?? row.total_cost ?? 0) }}</td>
                </tr>
              </tbody>
            </table>
          </div>

          <div class="ccode-pagination">
            <span>暂无记录</span>
            <div class="ccode-page-buttons">
              <button type="button" :disabled="page <= 1" @click="goPage(page - 1)">
                <Icon name="chevronLeft" size="xs" />
              </button>
              <button type="button" class="active">{{ page }}</button>
              <button type="button" :disabled="usageRows.length < pageSize" @click="goPage(page + 1)">
                <Icon name="chevronRight" size="xs" />
              </button>
            </div>
          </div>
        </section>

        <section v-else class="ccode-panel ccode-chart-panel">
          <div class="ccode-chart-card">
            <div>
              <h2>调用趋势</h2>
              <p>按当前筛选区间展示调用走势</p>
            </div>
            <div class="ccode-chart-placeholder">
              <span v-for="bar in chartBars" :key="bar.id" :style="{ height: `${bar.height}%` }"></span>
            </div>
          </div>
        </section>
      </section>
    </main>

    <nav class="ccode-mobile-nav">
      <RouterLink v-for="item in mobileItems" :key="item.label" :to="item.to" :class="{ active: item.active }">
        <Icon :name="item.icon" size="sm" :stroke-width="2" />
        <span>{{ item.label }}</span>
      </RouterLink>
    </nav>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import Icon from '@/components/icons/Icon.vue'
import { keysAPI, usageAPI } from '@/api'
import { useAuthStore } from '@/stores/auth'
import type { ApiKey, UsageLog } from '@/types'
import type { UserDashboardStats } from '@/api/usage'

type IconName = InstanceType<typeof Icon>['$props']['name']

const authStore = useAuthStore()
const router = useRouter()
const activeTab = ref<'logs' | 'charts'>('logs')
const loading = ref(false)
const stats = ref<UserDashboardStats | null>(null)
const usageRows = ref<UsageLog[]>([])
const apiKeys = ref<ApiKey[]>([])
const page = ref(1)
const pageSize = 10

const today = new Date().toISOString().slice(0, 10)
const filters = reactive({
  startDate: today,
  endDate: today,
  model: '',
  apiKeyId: ''
})

const navItems: Array<{ label: string; to: string; icon: IconName; active?: boolean }> = [
  { label: '仪表盘', to: '/dashboard', icon: 'grid' },
  { label: 'API 密钥', to: '/keys', icon: 'key' },
  { label: '使用统计', to: '/console/usage', icon: 'chart', active: true },
  { label: '开票管理', to: '/orders', icon: 'document' },
  { label: '系统公告', to: '/home', icon: 'bell' },
  { label: '回到首页', to: '/console/home', icon: 'home' }
]

const docItems: Array<{ label: string; to: string; icon: IconName }> = [
  { label: '配置文档', to: '/console/docs', icon: 'book' }
]

const externalItems: Array<{ label: string; href: string; icon: IconName }> = [
  { label: '模型列表', href: '#', icon: 'cube' },
  { label: '服务状态', href: '#', icon: 'server' }
]

const mobileItems = computed(() => [
  { label: '控制台', to: '/dashboard', icon: 'grid' as IconName },
  { label: '密钥', to: '/keys', icon: 'key' as IconName },
  { label: '统计', to: '/console/usage', icon: 'chart' as IconName, active: true },
  { label: '开票', to: '/orders', icon: 'document' as IconName },
  { label: '公告', to: '/home', icon: 'bell' as IconName },
  { label: '首页', to: '/console/home', icon: 'home' as IconName }
])

const userName = computed(() => authStore.user?.username || authStore.user?.email || '用户')
const userInitial = computed(() => userName.value.trim().slice(0, 1).toUpperCase() || 'U')
const keyNameMap = computed(() => new Map(apiKeys.value.map((key) => [key.id, key.name])))
const modelOptions = computed(() => Array.from(new Set(usageRows.value.map((row) => row.model).filter(Boolean))).sort())

const compactStats = computed(() => {
  const s = stats.value
  return [
    { label: '余额', value: `$${formatMoney(authStore.user?.balance || 0)}`, accent: true },
    { label: '今日调用', value: formatNumber(s?.today_requests || 0) },
    { label: '今日消费', value: `$${formatMoney(s?.today_actual_cost || 0)}`, accent: true },
    { label: '总调用', value: formatNumber(s?.total_requests || 0) },
    { label: '总消费', value: `$${formatMoney(s?.total_actual_cost || 0)}`, accent: true },
    { label: 'Token', value: formatNumber(s?.total_tokens || 0), hint: '剩余可用 Token 额度' },
    { label: 'RPM', value: formatNumber(s?.rpm || 0), hint: '每分钟请求数 (Requests Per Minute)' },
    { label: 'TPM', value: formatNumber(s?.tpm || 0), hint: '每分钟 Token 数 (Tokens Per Minute)' }
  ]
})

const chartBars = computed(() => {
  const base = usageRows.value.length ? usageRows.value : Array.from({ length: 12 }, (_, index) => ({ id: index }))
  return base.slice(0, 12).map((row, index) => ({
    id: 'id' in row ? row.id : index,
    height: usageRows.value.length ? Math.max(12, Math.min(100, totalTokens(row as UsageLog) / 120)) : 8 + (index % 5) * 10
  }))
})

function formatMoney(value: number): string {
  return Number(value || 0).toFixed(2)
}

function formatNumber(value: number): string {
  return new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 0 }).format(Number(value || 0))
}

function formatDateTime(value: string): string {
  return new Date(value).toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit'
  })
}

function formatLatency(duration: number | null, firstToken: number | null): string {
  const durationText = duration == null ? '-' : `${duration}ms`
  const firstTokenText = firstToken == null ? '-' : `${firstToken}ms`
  return `${durationText} / ${firstTokenText}`
}

function totalTokens(row: UsageLog): number {
  return (row.input_tokens || 0)
    + (row.output_tokens || 0)
    + (row.cache_creation_tokens || 0)
    + (row.cache_read_tokens || 0)
    + (row.image_output_tokens || 0)
}

async function loadStats(): Promise<void> {
  try {
    stats.value = await usageAPI.getDashboardStats()
  } catch (error) {
    console.error('Failed to load ccode usage stats:', error)
  }
}

async function loadKeys(): Promise<void> {
  try {
    const data = await keysAPI.list(1, 100)
    apiKeys.value = data.items || []
  } catch (error) {
    console.error('Failed to load ccode api keys:', error)
    apiKeys.value = []
  }
}

async function loadUsage(): Promise<void> {
  loading.value = true
  try {
    const data = await usageAPI.query({
      page: page.value,
      page_size: pageSize,
      start_date: filters.startDate,
      end_date: filters.endDate,
      api_key_id: filters.apiKeyId ? Number(filters.apiKeyId) : undefined,
      model: filters.model || undefined,
      sort_by: 'created_at',
      sort_order: 'desc'
    })
    usageRows.value = data.items || []
  } catch (error) {
    console.error('Failed to load ccode usage rows:', error)
    usageRows.value = []
  } finally {
    loading.value = false
  }
}

function goPage(nextPage: number): void {
  page.value = Math.max(1, nextPage)
  loadUsage()
}

async function handleLogout(): Promise<void> {
  try {
    await authStore.logout()
  } finally {
    router.push('/console/login')
  }
}

onMounted(() => {
  loadStats()
  loadKeys()
  loadUsage()
})
</script>

<style scoped>
.ccode-shell {
  min-height: 100vh;
  background: radial-gradient(circle at top left, #432d1f 0, #14130f 42%), #14130f;
  color: #e8e6df;
  font-family: Inter, "Noto Sans SC", ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
  letter-spacing: 0;
}

.ccode-sidebar {
  position: fixed;
  inset: 0 auto 0 0;
  z-index: 40;
  display: none;
  width: 13rem;
  flex-direction: column;
  border-right: 1px solid #3b3933;
  background: #1b1915;
}

.ccode-brand {
  display: flex;
  height: 3.5rem;
  align-items: center;
  justify-content: space-between;
  gap: .625rem;
  border-bottom: 1px solid #3b3933;
  padding: 0 1rem;
}

.ccode-logo {
  display: grid;
  width: 2rem;
  height: 2rem;
  flex: 0 0 auto;
  place-items: center;
  border-radius: 6px;
  background: #c96542;
  color: #fff;
  font-size: 12px;
  font-weight: 600;
}

.ccode-brand-copy {
  display: flex;
  min-width: 0;
  flex: 1;
  flex-direction: column;
  line-height: 1;
}

.ccode-brand-name {
  color: #e8e6df;
  font-size: 14px;
  font-weight: 600;
}

.ccode-brand-sub {
  margin-top: .25rem;
  color: #aba9a1;
  font-size: 11px;
}

.ccode-nav {
  flex: 1;
  overflow-y: auto;
  padding: .75rem;
}

.ccode-nav-item {
  position: relative;
  display: flex;
  align-items: center;
  gap: .625rem;
  border-radius: 6px;
  padding: .5rem .75rem;
  color: #aba9a1;
  font-size: 13px;
  text-decoration: none;
  transition: background-color .15s ease, color .15s ease;
}

.ccode-nav-item:hover {
  background: rgba(56, 48, 40, .6);
  color: #e8e6df;
}

.ccode-nav-item.active {
  background: rgba(56, 48, 40, .7);
  color: #e8e6df;
  font-weight: 500;
}

.ccode-nav-item.active::before {
  position: absolute;
  left: 0;
  top: 50%;
  width: 2px;
  height: 1rem;
  border-radius: 999px;
  background: #c96542;
  content: "";
  transform: translateY(-50%);
}

.ccode-nav-item.active svg {
  color: #c96542;
}

.ccode-divider {
  margin: .5rem .75rem;
  border-top: 1px solid rgba(59, 57, 51, .7);
}

.ccode-external {
  margin-left: auto;
  opacity: .4;
}

.ccode-user {
  display: flex;
  align-items: center;
  gap: .625rem;
  border-top: 1px solid #3b3933;
  padding: .75rem;
}

.ccode-avatar {
  display: grid;
  width: 2rem;
  height: 2rem;
  flex: 0 0 auto;
  place-items: center;
  border-radius: 999px;
  background: #2c2a25;
  color: rgba(232, 230, 223, .8);
  font-size: 13px;
  font-weight: 500;
}

.ccode-user-copy {
  display: flex;
  min-width: 0;
  flex: 1;
  flex-direction: column;
  line-height: 1.25;
}

.ccode-user-copy span {
  overflow: hidden;
  color: #e8e6df;
  font-size: 13px;
  font-weight: 500;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.ccode-user-copy small {
  overflow: hidden;
  margin-top: .125rem;
  color: #aba9a1;
  font-size: 11px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.ccode-icon-button {
  display: grid;
  width: 1.75rem;
  height: 1.75rem;
  flex: 0 0 auto;
  place-items: center;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: #aba9a1;
  cursor: pointer;
}

.ccode-icon-button:hover {
  background: rgba(239, 68, 68, .1);
  color: #ef4444;
}

.ccode-main {
  padding: 1rem 1rem 5rem;
}

.ccode-content {
  width: 100%;
  max-width: 64rem;
  margin: 0 auto;
}

.ccode-content h1 {
  margin: 0 0 1.5rem;
  color: #e8e6df;
  font-size: 20px;
  font-weight: 600;
}

.ccode-stats-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: .5rem;
}

.ccode-stat-card,
.ccode-panel {
  border: 1px solid #3b3933;
  background: #1f1e19;
}

.ccode-stat-card {
  min-height: 4.25rem;
  border-radius: 6px;
  padding: .625rem .75rem;
  transition: border-color .15s ease;
}

.ccode-stat-card:hover {
  border-color: rgba(232, 230, 223, .15);
}

.ccode-stat-label {
  display: flex;
  align-items: center;
  gap: .25rem;
  color: #aba9a1;
  font-size: 10px;
  line-height: 1;
}

.ccode-help {
  display: inline-grid;
  width: .75rem;
  height: .75rem;
  place-items: center;
  border: 1px solid rgba(171, 169, 161, .5);
  border-radius: 999px;
  color: rgba(171, 169, 161, .7);
  cursor: help;
  font-size: 9px;
  line-height: 1;
}

.ccode-stat-value {
  margin-top: .25rem;
  color: #e8e6df;
  font-size: 20px;
  font-weight: 600;
  line-height: 1.15;
  font-variant-numeric: tabular-nums;
}

.ccode-stat-value.accent {
  color: #c96542;
}

.ccode-tabs {
  display: inline-flex;
  gap: .25rem;
  margin-top: 1.5rem;
  border: 1px solid #3b3933;
  border-radius: 8px;
  background: #1f1e19;
  padding: .25rem;
}

.ccode-tabs button {
  height: 2rem;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: #aba9a1;
  cursor: pointer;
  font-size: 14px;
  font-weight: 500;
  padding: 0 1rem;
}

.ccode-tabs button:hover {
  background: #2c2a25;
  color: #e8e6df;
}

.ccode-tabs button.active {
  background: #c96542;
  color: #fff;
  box-shadow: 0 1px 2px rgba(0, 0, 0, .25);
}

.ccode-panel {
  margin-top: 1.5rem;
  overflow: hidden;
  border-radius: 8px;
}

.ccode-filters {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: .5rem;
  border-bottom: 1px solid #3b3933;
  padding: .75rem 1rem;
}

.ccode-filters span {
  color: #aba9a1;
  font-size: 12px;
}

.ccode-filters input,
.ccode-filters select {
  width: 7.5rem;
  height: 2rem;
  border: 1px solid #34332d;
  border-radius: 6px;
  background: rgba(52, 51, 45, .3);
  color: #e8e6df;
  font-size: 12px;
  outline: none;
  padding: 0 .75rem;
}

.ccode-filters select {
  width: 8.75rem;
}

.ccode-filters input:focus,
.ccode-filters select:focus {
  border-color: #c96542;
  box-shadow: 0 0 0 3px rgba(201, 101, 66, .25);
}

.ccode-filters button {
  height: 2rem;
  border: 0;
  border-radius: 6px;
  background: #c96542;
  color: #fff;
  cursor: pointer;
  font-size: 12px;
  font-weight: 500;
  padding: 0 1rem;
}

.ccode-filters button:hover {
  background: rgba(201, 101, 66, .9);
}

.ccode-table-wrap {
  overflow-x: auto;
}

.ccode-table-wrap table {
  width: 100%;
  min-width: 58rem;
  border-collapse: collapse;
}

.ccode-table-wrap th {
  background: rgba(44, 42, 37, .5);
  color: #aba9a1;
  font-size: 12px;
  font-weight: 600;
  text-align: left;
  text-transform: uppercase;
  white-space: nowrap;
}

.ccode-table-wrap th,
.ccode-table-wrap td {
  border-bottom: 1px solid rgba(59, 57, 51, .5);
  padding: .75rem 1rem;
}

.ccode-table-wrap td {
  color: #e8e6df;
  font-size: 13px;
  white-space: nowrap;
}

.ccode-table-wrap .center {
  text-align: center;
}

.ccode-table-wrap .right {
  text-align: right;
}

.ccode-table-wrap .sticky-cost {
  position: sticky;
  right: 0;
  z-index: 1;
  border-left: 1px solid #3b3933;
  background: #2c2a25;
}

.ccode-empty {
  height: 5rem;
  color: #aba9a1 !important;
  font-size: 13px !important;
  text-align: center !important;
}

.ccode-pagination {
  display: flex;
  flex-direction: column;
  gap: .5rem;
  justify-content: space-between;
  border-top: 1px solid #3b3933;
  padding: .75rem 1rem;
  color: #aba9a1;
  font-size: 12px;
}

.ccode-page-buttons {
  display: flex;
  gap: .25rem;
}

.ccode-page-buttons button {
  display: grid;
  width: 2rem;
  height: 2rem;
  place-items: center;
  border: 1px solid #3b3933;
  border-radius: 6px;
  background: #1f1e19;
  color: #aba9a1;
}

.ccode-page-buttons button.active {
  border-color: #c96542;
  background: #c96542;
  color: #fff;
  font-size: 12px;
  font-weight: 500;
}

.ccode-page-buttons button:disabled {
  opacity: .5;
}

.ccode-chart-panel {
  padding: 1rem;
}

.ccode-chart-card {
  border: 1px solid rgba(59, 57, 51, .5);
  border-radius: 6px;
  background: #1b1915;
  padding: 1rem;
}

.ccode-chart-card h2 {
  margin: 0;
  color: #e8e6df;
  font-size: 14px;
}

.ccode-chart-card p {
  margin: .25rem 0 0;
  color: #aba9a1;
  font-size: 12px;
}

.ccode-chart-placeholder {
  display: flex;
  height: 14rem;
  align-items: end;
  gap: .5rem;
  margin-top: 1rem;
  border-bottom: 1px solid #3b3933;
  padding: 1rem .25rem 0;
}

.ccode-chart-placeholder span {
  flex: 1;
  min-width: .65rem;
  border-radius: 4px 4px 0 0;
  background: linear-gradient(180deg, #c96542, #6d3b2d);
}

.ccode-mobile-nav {
  position: fixed;
  inset: auto 0 0;
  z-index: 50;
  display: grid;
  grid-template-columns: repeat(6, minmax(0, 1fr));
  border-top: 1px solid #3b3933;
  background: rgba(27, 25, 21, .95);
  backdrop-filter: blur(8px);
  padding-bottom: env(safe-area-inset-bottom);
}

.ccode-mobile-nav a {
  position: relative;
  display: flex;
  min-height: 3.5rem;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: .25rem;
  color: #aba9a1;
  font-size: 10px;
  text-decoration: none;
}

.ccode-mobile-nav a.active {
  color: #c96542;
}

.ccode-mobile-nav a.active::before {
  position: absolute;
  top: 0;
  width: 1.75rem;
  height: 2px;
  border-radius: 999px;
  background: #c96542;
  content: "";
}

@media (max-width: 639px) {
  .ccode-table-wrap .hide-sm {
    display: none;
  }
}

@media (max-width: 767px) {
  .ccode-table-wrap .hide-md {
    display: none;
  }
}

@media (min-width: 640px) {
  .ccode-stats-grid {
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }

  .ccode-pagination {
    flex-direction: row;
    align-items: center;
  }
}

@media (min-width: 768px) {
  .ccode-sidebar {
    display: flex;
    width: 4rem;
  }

  .ccode-brand {
    justify-content: center;
    padding: 0;
  }

  .ccode-brand-copy,
  .ccode-nav-item span,
  .ccode-user-copy,
  .ccode-external {
    display: none;
  }

  .ccode-nav {
    padding: .75rem .5rem;
  }

  .ccode-nav-item {
    justify-content: center;
    padding: .5rem;
  }

  .ccode-user {
    justify-content: center;
    padding: .75rem .5rem;
  }

  .ccode-icon-button {
    display: none;
  }

  .ccode-main {
    margin-left: 4rem;
    padding: 1rem 1rem 2rem;
  }

  .ccode-mobile-nav {
    display: none;
  }
}

@media (min-width: 1024px) {
  .ccode-sidebar {
    width: 13rem;
  }

  .ccode-brand {
    justify-content: space-between;
    padding: 0 1rem;
  }

  .ccode-brand-copy,
  .ccode-nav-item span,
  .ccode-user-copy {
    display: flex;
  }

  .ccode-external {
    display: block;
  }

  .ccode-nav {
    padding: .75rem;
  }

  .ccode-nav-item {
    justify-content: flex-start;
    padding: .5rem .75rem;
  }

  .ccode-user {
    justify-content: flex-start;
    padding: .75rem;
  }

  .ccode-icon-button {
    display: grid;
  }

  .ccode-main {
    margin-left: 13rem;
    padding: 2rem 2rem 2rem;
  }

  .ccode-stats-grid {
    grid-template-columns: repeat(8, minmax(0, 1fr));
    gap: .75rem;
  }
}
</style>
