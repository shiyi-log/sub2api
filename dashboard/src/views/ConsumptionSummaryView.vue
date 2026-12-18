<script setup lang="ts">
import AdminPage from '../components/AdminPage.vue';
import ReportQuery from '../components/ReportQuery.vue';
import ConsumptionResults from '../components/ConsumptionResults.vue';
</script>

<template>
  <AdminPage title="消费汇总" description="按北京时间统计本机消费，分别核对上游账户和模型分组的扣费。">
    <ReportQuery v-slot="{ start, end }">
      <ConsumptionResults :start="start" :end="end" />
    </ReportQuery>
  </AdminPage>
</template>
