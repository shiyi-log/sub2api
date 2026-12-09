<script setup lang="ts">
defineProps<{ error?: string; notice?: string }>();
</script>

<template>
  <p v-if="error" class="feedback feedback-error" role="alert">{{ error }}</p>
  <p v-if="notice" class="feedback feedback-notice" role="status">{{ notice }}</p>
</template>
