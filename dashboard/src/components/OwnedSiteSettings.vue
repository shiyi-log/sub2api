<script setup lang="ts">
import { computed, reactive, shallowRef } from 'vue';
import { KeyRound, Plus } from '@vben-core/icons';
import { Button, Input, Switch } from '@vben-core/shadcn-ui';
import { api, segment } from '../api';
import type { Site } from '../domain';
import { useWork } from '../workflow';
import Feedback from './Feedback.vue';
import PanelDialog from './PanelDialog.vue';

const { site, disabled } = defineProps<{ site?: Site; disabled?: boolean }>();
const emit = defineEmits<{ changed: [siteId: string, notice: string] }>();
type Editor = 'create' | 'edit' | 'credential' | 'remove-credential' | 'remove';

const editor = shallowRef<Editor>();
const selected = shallowRef<Site>();
const form = reactive({ name: '', base_url: '', gateway_url: '', poll: true, token: '' });
const { busy, error, run } = useWork();
const title = computed(() => ({
  create: '添加自有站点', edit: '编辑自有站点', credential: '绑定管理员 Key',
  'remove-credential': '解除管理员连接', remove: '移除自有站点',
}[editor.value ?? 'create']));

function open(mode: Editor): void {
  const current = mode === 'create' ? undefined : site;
  selected.value = current;
  Object.assign(form, {
    name: current?.name ?? '', base_url: current?.base_url ?? '', gateway_url: current?.gateway_url ?? '',
    poll: current?.poll ?? true, token: '',
  });
  error.value = '';
  editor.value = mode;
}

function close(): void {
  form.token = '';
  selected.value = undefined;
  editor.value = undefined;
}

function saveSite(): Promise<void> {
  return run(async () => {
    const current = selected.value;
    const path = current ? `/owned-sites/${segment(current.id)}` : '/owned-sites';
    const saved = await api<Site>(path, current ? 'PUT' : 'POST', {
      name: form.name, base_url: form.base_url, gateway_url: form.gateway_url, poll: form.poll,
    });
    close();
    emit('changed', saved.id, '自有站点已保存。');
  });
}

function saveCredential(): Promise<void> {
  return run(async () => {
    const current = selected.value;
    if (!current) return;
    await api(`/owned-sites/${segment(current.id)}/admin-credential`, 'PUT', { token: form.token, admin_key: true });
    close();
    emit('changed', current.id, '管理员 Key 已验证并绑定。');
  });
}

function remove(): Promise<void> {
  return run(async () => {
    const current = selected.value;
    if (!current) return;
    const credentialOnly = editor.value === 'remove-credential';
    const path = `/owned-sites/${segment(current.id)}`;
    await api(credentialOnly ? `${path}/admin-credential` : path, 'DELETE');
    close();
    emit('changed', credentialOnly ? current.id : '', credentialOnly ? '已解除管理员连接。' : '已移除自有站点。');
  });
}
</script>

<template>
  <div class="button-group">
    <Button type="button" class="gap-1.5" :disabled="disabled" @click="open('create')"><Plus :size="15" /> 添加自有站点</Button>
    <template v-if="site">
      <Button type="button" variant="outline" :disabled="disabled" @click="open('edit')">编辑站点</Button>
      <Button type="button" variant="outline" class="gap-1.5" :disabled="disabled" @click="open('credential')">
        <KeyRound :size="15" /> {{ site.has_admin ? '更换管理员 Key' : '绑定管理员 Key' }}
      </Button>
      <Button v-if="site.has_admin" type="button" variant="outline" :disabled="disabled" @click="open('remove-credential')">解除管理员连接</Button>
      <Button type="button" variant="outline" :disabled="disabled" @click="open('remove')">移除站点</Button>
    </template>
  </div>

  <PanelDialog v-if="editor" :title="title" :busy="busy" @close="close">
    <Feedback :error="error" />
    <form v-if="editor === 'create' || editor === 'edit'" class="form-stack" @submit.prevent="saveSite">
      <label>站点名称<Input v-model.trim="form.name" required maxlength="120" /></label>
      <label>Sub2API 面板地址<Input v-model.trim="form.base_url" type="url" required :disabled="editor === 'edit'" /></label>
      <label>模型调用地址<Input v-model.trim="form.gateway_url" type="url" :disabled="editor === 'edit'" placeholder="留空时沿用面板地址" /></label>
      <label class="checkrow"><Switch v-model="form.poll" aria-label="启用定期巡检" /> 启用定期巡检</label>
      <div class="form-actions">
        <Button type="button" variant="outline" :disabled="busy" @click="close">取消</Button>
        <Button type="submit" :disabled="busy">保存站点</Button>
      </div>
    </form>
    <form v-else-if="editor === 'credential'" class="form-stack" @submit.prevent="saveCredential">
      <p class="hint">在 {{ selected?.name }} 的 Sub2API 后台生成管理员 Key，并按需要授予分组读取、上游和调度权限。</p>
      <label>管理员 Key<Input v-model.trim="form.token" type="password" autocomplete="off" required /></label>
      <div class="form-actions">
        <Button type="button" variant="outline" :disabled="busy" @click="close">取消</Button>
        <Button type="submit" :disabled="busy">验证并保存</Button>
      </div>
    </form>
    <template v-else>
      <p class="hint" v-if="editor === 'remove-credential'">解除 {{ selected?.name }} 的管理员连接后，管理台将无法读取远端配置或应用调度修改。远端上游会继续运行。</p>
      <p class="hint" v-else>从管理台移除 {{ selected?.name }}。已有上游绑定、历史账号或导入密钥时，请先移除相应管理记录。远端上游会继续运行。</p>
      <div class="form-actions">
        <Button type="button" variant="outline" :disabled="busy" @click="close">取消</Button>
        <Button type="button" variant="destructive" :disabled="busy" @click="remove">{{ editor === 'remove-credential' ? '解除连接' : '移除站点' }}</Button>
      </div>
    </template>
  </PanelDialog>
</template>
