<template>
  <div class="min-h-screen bg-[#faf8f3] text-[#282421]">
    <aside class="fixed inset-y-0 left-0 z-40 hidden w-60 border-r border-[#e7e7ea] bg-white lg:flex lg:flex-col">
      <div class="flex h-20 items-center gap-3 border-b border-[#eeeeef] px-6">
        <span class="flex h-9 w-9 items-center justify-center rounded-lg bg-[#bd6746] text-xs font-bold text-white">CC</span>
        <div>
          <p class="text-sm font-semibold">ccodezh</p>
          <p class="mt-0.5 text-xs text-[#8a8a91]">控制台</p>
        </div>
      </div>

      <nav class="flex-1 overflow-y-auto px-3 py-5">
        <div class="space-y-1">
          <component
            :is="item.external ? 'a' : 'router-link'"
            v-for="item in primaryItems"
            :key="item.label"
            v-bind="item.external ? { href: item.path, target: '_blank', rel: 'noreferrer' } : { to: item.path }"
            class="flex h-10 items-center gap-3 rounded-md px-3 text-sm transition-colors"
            :class="!item.external && isActive(item.path) ? 'border-l-2 border-[#bd6746] bg-[#f3eee8] font-medium text-[#282421]' : 'text-[#706b66] hover:bg-[#f7f3ee] hover:text-[#282421]'"
          >
            <Icon :name="item.icon" size="sm" />
            <span>{{ item.label }}</span>
            <Icon v-if="item.external" name="externalLink" size="xs" class="ml-auto text-[#a1a1a7]" />
          </component>
        </div>

        <div class="my-5 border-t border-[#eeeeef]" />

        <div class="space-y-1">
          <component
            :is="item.external ? 'a' : 'router-link'"
            v-for="item in supportItems"
            :key="item.label"
            v-bind="item.external ? { href: item.path, target: '_blank', rel: 'noreferrer' } : { to: item.path }"
            class="flex h-10 items-center gap-3 rounded-md px-3 text-sm text-[#66666d] transition-colors hover:bg-[#f6f6f7] hover:text-[#171717]"
          >
            <Icon :name="item.icon" size="sm" />
            <span>{{ item.label }}</span>
            <Icon v-if="item.external" name="externalLink" size="xs" class="ml-auto text-[#a1a1a7]" />
          </component>
        </div>
      </nav>

      <div class="border-t border-[#eeeeef] p-3">
        <router-link to="/profile" class="flex items-center gap-3 rounded-md px-3 py-2.5 hover:bg-[#f6f6f7]">
          <span class="flex h-8 w-8 items-center justify-center rounded-full bg-[#ececef] text-xs font-semibold">{{ userInitial }}</span>
          <span class="min-w-0 flex-1">
            <span class="block truncate text-sm font-medium">{{ displayName }}</span>
            <span class="block truncate text-xs text-[#929298]">{{ user?.email }}</span>
          </span>
        </router-link>
        <button type="button" class="mt-1 flex h-10 w-full items-center gap-3 rounded-md px-3 text-sm text-[#66666d] hover:bg-[#f6f6f7] hover:text-[#171717]" @click="handleLogout">
          <Icon name="login" size="sm" class="rotate-180" />
          退出登录
        </button>
      </div>
    </aside>

    <header class="sticky top-0 z-30 flex h-16 items-center justify-between border-b border-[#e7e7ea] bg-white px-4 lg:hidden">
      <router-link to="/dashboard" class="flex items-center gap-2.5">
        <span class="flex h-8 w-8 items-center justify-center rounded-md bg-[#bd6746] text-[11px] font-bold text-white">CC</span>
        <span class="text-sm font-semibold">ccodezh 控制台</span>
      </router-link>
      <button type="button" class="flex h-9 w-9 items-center justify-center rounded-md border border-[#dedee1]" aria-label="打开菜单" @click="mobileOpen = true">
        <Icon name="menu" size="md" />
      </button>
    </header>

    <div v-if="mobileOpen" class="fixed inset-0 z-50 lg:hidden">
      <button class="absolute inset-0 bg-black/30" aria-label="关闭菜单" @click="mobileOpen = false" />
      <aside class="absolute inset-y-0 left-0 flex w-[min(19rem,86vw)] flex-col bg-white shadow-xl">
        <div class="flex h-16 items-center justify-between border-b border-[#eeeeef] px-5">
          <span class="text-sm font-semibold">ccodezh 控制台</span>
          <button type="button" class="flex h-9 w-9 items-center justify-center" aria-label="关闭菜单" @click="mobileOpen = false"><Icon name="x" /></button>
        </div>
        <nav class="flex-1 space-y-1 overflow-y-auto p-3">
          <router-link v-for="item in localMobileItems" :key="item.path" :to="item.path" class="flex h-11 items-center gap-3 rounded-md px-3 text-sm text-[#55555b]" :class="isActive(item.path) ? 'bg-[#f0f0f2] font-medium text-[#171717]' : ''" @click="mobileOpen = false">
            <Icon :name="item.icon" size="sm" />{{ item.label }}
          </router-link>
        </nav>
        <button type="button" class="m-3 flex h-11 items-center gap-3 rounded-md border-t px-3 text-sm text-[#55555b]" @click="handleLogout"><Icon name="login" size="sm" class="rotate-180" />退出登录</button>
      </aside>
    </div>

    <main class="min-h-screen lg:ml-60">
      <div class="mx-auto max-w-[1180px] px-4 py-6 sm:px-6 sm:py-8 lg:px-10 lg:py-10">
        <slot />
      </div>
    </main>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import Icon from '@/components/icons/Icon.vue'
import { useAuthStore } from '@/stores/auth'

type IconName = InstanceType<typeof Icon>['$props']['name']
type NavItem = { path: string; label: string; icon: IconName; external?: boolean }

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const mobileOpen = ref(false)
const user = computed(() => authStore.user)
const displayName = computed(() => user.value?.username || user.value?.email?.split('@')[0] || '用户')
const userInitial = computed(() => displayName.value.slice(0, 1).toUpperCase())

const primaryItems: NavItem[] = [
  { path: '/dashboard', label: '仪表盘', icon: 'grid' },
  { path: '/keys', label: 'API 密钥', icon: 'key' },
  { path: '/usage', label: '使用统计', icon: 'chart' },
  { path: '/purchase', label: '开票管理', icon: 'creditCard' },
  { path: '/dashboard#announcements', label: '系统公告', icon: 'bell' },
]

const supportItems: NavItem[] = [
  { path: '/', label: '回到首页', icon: 'home' },
  { path: '/models', label: '模型列表', icon: 'cube' },
  { path: 'https://docs.codexzh.com/claude-code/config', label: '配置文档', icon: 'book', external: true },
  { path: 'https://status.codexzh.com', label: '服务状态', icon: 'server', external: true },
]

const localMobileItems = computed(() => [...primaryItems, ...supportItems].filter((item) => !item.external))

function isActive(path: string) {
  if (path.includes('#')) return `${route.path}${route.hash}` === path
  const cleanPath = path.split('#')[0]
  return cleanPath === '/dashboard' ? route.path === cleanPath : route.path === cleanPath || route.path.startsWith(`${cleanPath}/`)
}

async function handleLogout() {
  mobileOpen.value = false
  try { await authStore.logout() } catch (error) { console.error('Logout error:', error) }
  await router.push('/login')
}
</script>
