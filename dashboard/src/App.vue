<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, shallowRef, watch } from 'vue';
import { RouterLink, RouterView, useRoute, useRouter } from 'vue-router';
import { useMediaQuery } from '@vueuse/core';
import { VbenAdminLayout } from '@vben-core/layout-ui';
import { Menu as VbenMenu } from '@vben-core/menu-ui';
import {
  Avatar, AvatarFallback, Breadcrumb, BreadcrumbItem, BreadcrumbLink,
  BreadcrumbList, BreadcrumbPage, BreadcrumbSeparator, DropdownMenu,
  DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger, Input, VbenButton,
} from '@vben-core/shadcn-ui';
import { Activity, ArrowRight, BookOpenText, Calculator, ChevronDown, CircleDollarSign, Cloud, KeyRound, Layers, ListOrdered, LogOut, Network, RefreshCw, ServerCog } from '@vben-core/icons';
import { api, RequestError, setSession, type Session } from './api';
import Feedback from './components/Feedback.vue';
import { useWork } from './workflow';

const menus = [
  { path: '/external-sites', name: '外部接入', icon: Cloud },
  { path: '/owned-sites', name: '自有站点', icon: Network },
  { path: '/groups', name: '分组与模型', icon: Layers },
  { path: '/model-updates', name: '模型更新', icon: RefreshCw },
  { path: '/keys', name: 'API Key', icon: KeyRound },
  { path: '/consumption-summary', name: '消费汇总', icon: Calculator },
  { path: '/billing', name: '本地账单', icon: BookOpenText },
  { path: '/scores', name: '响应评分', icon: ListOrdered },
  { path: '/prices', name: '单次请求比价', icon: CircleDollarSign },
  { path: '/audit', name: '操作记录', icon: Activity },
];
const route = useRoute();
const router = useRouter();
const isExternalKeys = computed(() => route.name === 'keys' && route.query.scope === 'external');
const title = computed(() => isExternalKeys.value ? '上游密钥' : menus.find(({ path }) => path === route.path)?.name ?? '管理台');
const activeMenu = computed(() => isExternalKeys.value ? '/external-sites' : route.path);
const pageKey = computed(() => {
  if (isExternalKeys.value) return 'external-keys';
  return route.name === 'consumption-summary' || route.name === 'billing' || route.name === 'scores' || route.name === 'prices'
    ? route.fullPath : route.path;
});
const isMobile = useMediaQuery('(max-width: 760px)');
const collapsed = shallowRef(isMobile.value);
watch(isMobile, (value) => { collapsed.value = value; });

const session = shallowRef<Session>();
const checking = shallowRef(true);
const credentials = reactive({ username: '', password: '' });
const { busy, error, run } = useWork();

function clearSession(): void {
  session.value = undefined;
  setSession(undefined);
}

function closeMobileMenu(): void {
  if (isMobile.value) {
    collapsed.value = true;
  }
}

async function selectMenu(path: string): Promise<void> {
  await router.push(path);
  closeMobileMenu();
}

function authenticate(value: Session): void {
  session.value = value;
  setSession(value);
}

async function loadSession(): Promise<void> {
  checking.value = true;
  await run(async () => {
    try {
      authenticate(await api<Session>('/auth/session'));
    } catch (failure) {
      if (!(failure instanceof RequestError) || failure.status !== 401) {
        throw failure;
      }
    }
  });
  checking.value = false;
}

async function login(): Promise<void> {
  await run(async () => {
    try {
      authenticate(await api<Session>('/auth/login', 'POST', credentials));
    } finally {
      credentials.password = '';
    }
  });
}

async function logout(): Promise<void> {
  await run(async () => {
    try {
      await api('/auth/logout', 'POST');
    } catch (failure) {
      if (!(failure instanceof RequestError) || failure.status !== 401) {
        throw failure;
      }
    }
    clearSession();
  });
}

onMounted(() => {
  window.addEventListener('manager:unauthorized', clearSession);
  void loadSession();
});
onUnmounted(() => window.removeEventListener('manager:unauthorized', clearSession));
</script>

<template>
  <div v-if="checking" class="login-shell">
    <p role="status">正在检查登录状态…</p>
  </div>

  <main v-else-if="!session" class="login-shell">
    <section class="login-panel">
      <div class="login-symbol"><ServerCog :size="27" /></div>
      <h1>Sub2API 管理台</h1>
      <p>登录后管理中转站点、密钥和模型分组。</p>
      <Feedback :error="error" />
      <form class="form-stack" @submit.prevent="login">
        <label>管理员账号<Input v-model.trim="credentials.username" autocomplete="username" required /></label>
        <label>密码<Input v-model="credentials.password" type="password" autocomplete="current-password" required /></label>
        <VbenButton type="submit" :loading="busy" class="login-button">
          {{ busy ? '正在登录…' : '登录' }}
          <ArrowRight v-if="!busy" :size="17" />
        </VbenButton>
      </form>
    </section>
  </main>

  <VbenAdminLayout
    v-else
    v-model:sidebar-collapse="collapsed"
    :sidebar-width="232" :header-height="64" :tabbar-enable="false"
    sidebar-theme="light" header-theme="light" :is-mobile="isMobile"
    :sidebar-draggable="false" :sidebar-fixed-button="false" :sidebar-collapsed-button="false"
    :sidebar-expand-on-hover="true"
    @toggle-sidebar="collapsed = !collapsed"
  >
    <template #logo>
      <RouterLink to="/" class="brand" aria-label="Sub2API 管理台" @click="closeMobileMenu">
        <span class="brand-icon"><ServerCog :size="21" /></span>
        <span v-if="!collapsed || isMobile" class="brand-name">Sub2API 管理台</span>
      </RouterLink>
    </template>
    <template #menu>
      <nav class="main-nav" aria-label="功能导航" :aria-hidden="isMobile && collapsed || undefined"
        :inert="isMobile && collapsed">
        <VbenMenu :menus="menus" :default-active="activeMenu" :collapse="collapsed && !isMobile"
          theme="light" @select="selectMenu" />
      </nav>
    </template>
    <template #header>
      <div class="topbar">
        <Breadcrumb aria-label="当前位置">
          <BreadcrumbList class="topbar-crumb">
            <BreadcrumbItem v-if="route.name !== 'external-sites' && !isMobile">
              <BreadcrumbLink as-child><RouterLink to="/">管理台</RouterLink></BreadcrumbLink>
            </BreadcrumbItem>
            <BreadcrumbSeparator v-if="route.name !== 'external-sites' && !isMobile" />
            <BreadcrumbItem><BreadcrumbPage>{{ title }}</BreadcrumbPage></BreadcrumbItem>
          </BreadcrumbList>
        </Breadcrumb>
        <DropdownMenu>
          <DropdownMenuTrigger as-child>
            <VbenButton type="button" variant="ghost" class="account-button" :aria-label="`${session.username}，账号菜单`">
              <Avatar class="size-7">
                <AvatarFallback class="account-avatar">{{ session.username.slice(0, 1).toUpperCase() }}</AvatarFallback>
              </Avatar>
              <span class="account-name">{{ session.username }}</span>
              <ChevronDown :size="14" />
            </VbenButton>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" :side-offset="8">
            <DropdownMenuItem :disabled="busy" @select="logout">
              <LogOut class="mr-2 size-4" /> 退出登录
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    </template>
    <template #content>
      <main class="workspace">
        <Feedback :error="error" />
        <RouterView :key="pageKey" />
      </main>
    </template>
  </VbenAdminLayout>
</template>

<style scoped>
.brand {
  display: flex;
  align-items: center;
  gap: 11px;
  height: 64px;
  padding: 0 14px;
  color: var(--ink);
  font-size: 16px;
  font-weight: 740;
  white-space: nowrap;
  text-decoration: none;
}

.brand-icon {
  display: inline-grid;
  flex: 0 0 auto;
  width: 33px;
  height: 33px;
  place-items: center;
  border-radius: 8px;
  background: #123b42;
  color: #c1f6e8;
}

.main-nav {
  padding: 12px 8px;
}

.main-nav :deep(.vben-menu-item:focus-visible) {
  outline: 2px solid hsl(var(--ring));
  outline-offset: -2px;
}

.topbar {
  display: flex;
  flex: 1;
  min-width: 0;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-inline: 8px 14px;
}

.topbar-crumb {
  white-space: nowrap;
}

.account-button {
  flex-shrink: 0;
  gap: 6px;
}

.account-avatar {
  background: hsl(var(--accent));
  color: hsl(var(--accent-foreground));
  font-size: 12px;
  font-weight: 650;
}

.account-name {
  max-width: 10rem;
  overflow: hidden;
  text-overflow: ellipsis;
}

.login-button {
  justify-content: space-between;
}

@media (max-width: 760px) {
  header .brand {
    padding-inline: 5px;
  }

  header .brand-name,
  .account-name {
    display: none;
  }

  .topbar {
    padding-inline: 4px 8px;
  }
}
</style>
