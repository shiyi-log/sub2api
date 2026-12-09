<script setup lang="ts">
import { computed } from 'vue';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@vben-core/shadcn-ui';

const model = defineModel<string>({ required: true });
const { options } = defineProps<{
  id: string;
  options: readonly { label: string; value: string }[];
  placeholder?: string;
  disabled?: boolean;
}>();
const emit = defineEmits<{ change: [] }>();
const selectedLabel = computed(() => options.find(({ value }) => value === model.value)?.label);

function update(value: unknown): void {
  if (typeof value === 'string') {
    model.value = value;
    emit('change');
  }
}
</script>

<template>
  <Select :model-value="model" :disabled="disabled" @update:model-value="update">
    <SelectTrigger :id="id" class="h-9 min-w-32 w-auto max-w-full gap-2 bg-background">
      <SelectValue :placeholder="placeholder">{{ selectedLabel ?? placeholder }}</SelectValue>
    </SelectTrigger>
    <SelectContent>
      <SelectItem v-for="option in options" :key="option.value" :value="option.value">
        {{ option.label }}
      </SelectItem>
    </SelectContent>
  </Select>
</template>
