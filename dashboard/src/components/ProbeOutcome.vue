<script setup lang="ts">
import { computed } from 'vue';
import { RouterLink } from 'vue-router';
import { probeBillQuery, type ProbeBill } from '../idleProbes';
import StatusTag from './StatusTag.vue';

const props = defineProps<{ bill: ProbeBill; result?: string; manual?: boolean; compact?: boolean }>();
const query = computed(() => props.manual ? undefined : probeBillQuery(props.bill));
const status = computed(() => {
  if (props.manual || props.result !== 'ok') return props.result;
  return query.value ? 'billed' : 'billing_unverified';
});
</script>

<template>
  <RouterLink v-if="compact && query" :to="{ name: 'billing', query }" :title="'查看账单 #' + query.record">
    <StatusTag :value="status" />
  </RouterLink>
  <StatusTag v-else :value="status" />
  <span v-if="query && !compact" class="subtext">
    <RouterLink class="nonwrap" :to="{ name: 'billing', query }">账单 #{{ query.record }}</RouterLink>
    <span v-if="bill.probe_account_id" class="nonwrap"> · 上游 #{{ bill.probe_account_id }}</span>
    <span v-if="bill.probe_bill_cost != null" class="cost">扣费 {{ bill.probe_bill_cost }}</span>
  </span>
</template>

<style scoped>
.cost { display: block; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
</style>
