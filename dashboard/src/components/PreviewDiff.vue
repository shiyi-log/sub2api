<script lang="ts">
export type Preview = {
  id: string;
  kind: string;
  before: unknown;
  after: unknown;
  expires_at: string;
};
</script>

<script setup lang="ts">
import { localTime } from '../domain';
defineProps<{ preview: Preview }>();
</script>

<template>
  <div class="preview-diff">
    <div><h3>修改前</h3><pre>{{ JSON.stringify(preview.before, undefined, 2) ?? '—' }}</pre></div>
    <div><h3>修改后</h3><pre>{{ JSON.stringify(preview.after, undefined, 2) ?? '—' }}</pre></div>
  </div>
  <p class="hint">预览有效至 {{ localTime(preview.expires_at) }}。确认后会写入所选站点。</p>
</template>
