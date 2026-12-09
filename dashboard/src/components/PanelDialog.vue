<script setup lang="ts">
import { onMounted, useId, useTemplateRef } from 'vue';
import { X } from '@vben-core/icons';

defineProps<{ title: string; wide?: boolean; busy?: boolean }>();
const emit = defineEmits<{ close: [] }>();
const dialog = useTemplateRef('dialog');
const titleId = useId();
onMounted(() => dialog.value?.showModal());
</script>

<template>
  <dialog ref="dialog" class="panel-dialog" :class="{ 'panel-dialog-wide': wide }" :aria-labelledby="titleId"
    @cancel.prevent="!busy && emit('close')" @click.self="!busy && emit('close')">
    <div class="dialog-body">
      <header class="dialog-header">
        <h2 :id="titleId">{{ title }}</h2>
        <button type="button" class="icon-button" aria-label="关闭" :disabled="busy" @click="emit('close')"><X :size="19"/></button>
      </header>
      <slot />
    </div>
  </dialog>
</template>
