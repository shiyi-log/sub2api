import { createApp } from 'vue';
import { createRouter, createWebHashHistory } from 'vue-router';

import '@vben-core/design';
import './style.css';

import App from './App.vue';

export const routes = [
  { path: '/', redirect: { name: 'external-sites' } },
  { path: '/external-sites', name: 'external-sites', component: () => import('./views/ExternalSitesView.vue') },
  { path: '/owned-sites', name: 'owned-sites', component: () => import('./views/UpstreamsView.vue') },
  { path: '/groups', name: 'groups', component: () => import('./views/GroupsView.vue') },
  { path: '/model-updates', name: 'model-updates', component: () => import('./views/ModelUpdatesView.vue') },
  { path: '/keys', name: 'keys', component: () => import('./views/KeysView.vue') },
  { path: '/consumption-summary', name: 'consumption-summary', component: () => import('./views/ConsumptionSummaryView.vue') },
  { path: '/billing', name: 'billing', component: () => import('./views/BillingView.vue') },
  { path: '/scores', name: 'scores', component: () => import('./views/ScoresView.vue') },
  { path: '/upstreams', redirect: { name: 'owned-sites' } },
  { path: '/prices', name: 'prices', component: () => import('./views/PricesView.vue') },
  { path: '/audit', name: 'audit', component: () => import('./views/AuditView.vue') },
];

const router = createRouter({
  history: createWebHashHistory(),
  routes: [...routes, { path: '/:pathMatch(.*)*', redirect: '/' }],
});

createApp(App).use(router).mount('#app');
