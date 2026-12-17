<script setup lang="ts">
import AdminPage from '../components/AdminPage.vue';
import { loadBills } from '../loadBills';
import ReportQuery from '../components/ReportQuery.vue';
import BillingResults from '../components/BillingResults.vue';
</script>

<template>
  <AdminPage title="本地账单" description="按北京时间查询本地 Sub2API 的消费明细，按上游账户核对用量、扣费和请求耗时。">
    <ReportQuery :load="loadBills" v-slot="{ statement, start, end }">
      <BillingResults :statement="statement" :start="start" :end="end" />
    </ReportQuery>
  </AdminPage>
</template>
