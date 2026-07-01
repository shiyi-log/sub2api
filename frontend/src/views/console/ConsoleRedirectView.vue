<template>
  <div class="min-h-screen bg-[#171611]"></div>
</template>

<script setup lang="ts">
import { onMounted } from 'vue'
import { useRouter } from 'vue-router'

const router = useRouter()

onMounted(() => {
  router.replace('/console/usage')
})
</script>
