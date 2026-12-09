<script setup lang="ts">
import { nextTick, onMounted, onUnmounted } from 'vue';
import { useVbenModal } from '@vben-core/popup-ui';

const props = defineProps<{ title: string; wide?: boolean; busy?: boolean }>();
const emit = defineEmits<{ close: [] }>();
let trigger: HTMLElement | undefined;

const [Modal, modalApi] = useVbenModal({
  onBeforeClose: () => !props.busy,
  onOpenChange: (open) => {
    if (!open) emit('close');
  },
});

onMounted(() => {
  if (document.activeElement instanceof HTMLElement) trigger = document.activeElement;
  modalApi.open();
});

onUnmounted(() => {
  void nextTick(() => {
    if (trigger?.isConnected && document.activeElement === document.body) trigger.focus();
  });
});
</script>

<template>
  <Modal
    :title="title"
    :class="['manager-modal', { 'manager-modal-wide': wide }]"
    content-class="manager-modal-body"
    :footer="false"
    closable
    :fullscreen-button="false"
    :close-on-click-modal="false"
    :submitting="busy"
    open-auto-focus
  >
    <slot />
  </Modal>
</template>
