<script setup lang="ts">
import AdminPage from '../components/AdminPage.vue';
import { api } from '../api';
import type { Consumption } from '../billing';
import type { PageLoader, SamplePage } from '../requestSamples';
import ReportQuery from '../components/ReportQuery.vue';
import ConsumptionResults from '../components/ConsumptionResults.vue';

const loadSummary: PageLoader<Consumption> = (query, signal) =>
  api<SamplePage<Consumption>>(`/local/consumption-summary?${query}`, 'GET', undefined, signal);
</script>

<template>
  <AdminPage title="消费汇总" description="按北京时间统计本机消费，分别核对上游账户和模型分组的扣费。">
    <ReportQuery :load="loadSummary" v-slot="{ statement, start, end }">
      <ConsumptionResults :statement="statement" :start="start" :end="end" />
    </ReportQuery>
  </AdminPage>
</template>
