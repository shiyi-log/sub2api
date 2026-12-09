import { createApp } from 'vue';
import { createRouter, createWebHashHistory } from 'vue-router';

import '@vben-core/design';
import './style.css';

import App from './App.vue';

export const routes = [
  { path: '/', name: 'sites', component: () => import('./views/SitesView.vue') },
  { path: '/groups', name: 'groups', component: () => import('./views/GroupsView.vue') },
  { path: '/keys', name: 'keys', component: () => import('./views/KeysView.vue') },
  { path: '/upstreams', name: 'upstreams', component: () => import('./views/UpstreamsView.vue') },
  { path: '/prices', name: 'prices', component: () => import('./views/PricesView.vue') },
  { path: '/audit', name: 'audit', component: () => import('./views/AuditView.vue') },
];

const router = createRouter({
  history: createWebHashHistory(),
  routes: [...routes, { path: '/:pathMatch(.*)*', redirect: '/' }],
});

createApp(App).use(router).mount('#app');
