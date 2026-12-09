<script setup lang="ts">
import { Page } from '@vben-core/layout-ui';

defineProps<{
  title: string;
  description?: string;
}>();
</script>

<template>
  <section>
    <Page header-class="page-heading flex-wrap gap-4 rounded-xl border p-4 sm:px-5" content-class="p-0">
      <template #title>
        <h1>{{ title }}</h1>
      </template>
      <template v-if="description" #description>
        <p>{{ description }}</p>
      </template>
      <template v-if="$slots.actions" #extra>
        <slot name="actions" />
      </template>
      <slot />
    </Page>
  </section>
</template>
