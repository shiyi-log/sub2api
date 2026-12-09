<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, shallowRef, watch } from 'vue';
import { RouterLink, RouterView, useRoute } from 'vue-router';
import { useMediaQuery } from '@vueuse/core';
import { VbenAdminLayout } from '@vben-core/layout-ui';
import { Activity, ArrowRight, ChevronDown, CircleDollarSign, Cloud, KeyRound, Layers, LogOut, Menu, Network, ServerCog } from '@vben-core/icons';
import { api, RequestError, setSession, type Session } from './api';
import Feedback from './components/Feedback.vue';
import { useWork } from './workflow';

const nav = [
  { to: '/', title: '站点与账号', icon: Cloud },
  { to: '/groups', title: '分组与模型', icon: Layers },
  { to: '/keys', title: 'API Key', icon: KeyRound },
  { to: '/upstreams', title: '自有站与上游', icon: Network },
  { to: '/prices', title: '单次请求比价', icon: CircleDollarSign },
  { to: '/audit', title: '操作记录', icon: Activity },
];
const route = useRoute();
const realTitle = computed(() => nav.find(({ to }) => to === route.path)?.title ?? nav[0].title);
const isMobile = useMediaQuery('(max-width: 760px)');
const collapsed = shallowRef(isMobile.value);
const accountMenu = shallowRef(false);
watch(isMobile, (value) => { collapsed.value = value; });

const session = shallowRef<Session>();
const checking = shallowRef(true);
const credentials = reactive({ username: '', password: '' });
const { busy, error, run } = useWork();

function clearSession(): void {
  session.value = undefined;
  setSession(undefined);
  accountMenu.value = false;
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
        <label>管理员账号<input v-model.trim="credentials.username" autocomplete="username" required /></label>
        <label>密码<input v-model="credentials.password" type="password" autocomplete="current-password" required /></label>
        <button type="submit" class="button primary" :disabled="busy">{{ busy ? '正在登录…' : '登录' }} <ArrowRight :size="17" /></button>
      </form>
    </section>
  </main>

  <VbenAdminLayout
    v-else
    v-model:sidebar-collapse="collapsed"
    :sidebar-width="232" :header-height="64" :tabbar-enable="false"
    :sidebar-theme="'light'" :header-theme="'light'" :is-mobile="isMobile"
    :sidebar-draggable="false" :sidebar-fixed-button="false" :sidebar-collapsed-button="false"
    :header-toggle-sidebar-button="false"
  >
    <template #logo>
      <RouterLink to="/" class="brand" @click="isMobile && (collapsed = true)">
        <span class="brand-icon"><ServerCog :size="21" /></span>
        <span v-if="!collapsed || isMobile">Sub2API 管理台</span>
      </RouterLink>
    </template>
    <template #menu>
      <nav class="main-nav" aria-label="功能导航">
        <RouterLink v-for="item in nav" :key="item.to" :to="item.to" class="nav-item"
          :title="item.title" :aria-label="item.title" @click="isMobile && (collapsed = true)">
          <component :is="item.icon" :size="18" />
          <span v-if="!collapsed || isMobile">{{ item.title }}</span>
        </RouterLink>
      </nav>
    </template>
    <template #header>
      <div class="topbar">
        <div class="topbar-crumb">
          <button type="button" class="icon-button" aria-label="切换侧边栏" :aria-expanded="!collapsed" @click="collapsed = !collapsed"><Menu :size="20" /></button>
          <span class="crumb-home">管理台</span><span class="crumb-divider">/</span><span>{{ realTitle }}</span>
        </div>
        <div class="session-control">
          <button type="button" class="button account-button" :aria-expanded="accountMenu" @click="accountMenu = !accountMenu">
            <span class="avatar">{{ session.username.slice(0, 1).toUpperCase() }}</span>
            <span>{{ session.username }}</span><ChevronDown :size="14" />
          </button>
          <section v-if="accountMenu" class="session-popup">
            <Feedback :error="error" />
            <button type="button" class="button" :disabled="busy" @click="logout"><LogOut :size="15" /> 退出登录</button>
          </section>
        </div>
      </div>
    </template>
    <template #content><main class="workspace"><RouterView /></main></template>
  </VbenAdminLayout>
</template>
