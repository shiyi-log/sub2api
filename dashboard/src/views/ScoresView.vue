<script setup lang="ts">
import AdminPage from '../components/AdminPage.vue';
import { api } from '../api';
import type { PageLoader, RequestSample, SamplePage } from '../requestSamples';
import ReportQuery from '../components/ReportQuery.vue';
import ScoreResults from '../components/ScoreResults.vue';

const loadSamples: PageLoader<RequestSample> = (query, signal) =>
  api<SamplePage<RequestSample>>(`/local/score-samples?${query}`, 'GET', undefined, signal);
</script>

<template>
  <AdminPage title="响应评分" description="按北京时间查询本地 Sub2API 的耗时样本，比较上游账户的响应速度。切换模型、评分依据和目标时间时在本页重新计算。">
    <ReportQuery :load="loadSamples" v-slot="{ statement }">
      <ScoreResults :statement="statement" />
    </ReportQuery>
  </AdminPage>
</template>
