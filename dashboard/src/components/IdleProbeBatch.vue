<script setup lang="ts">
import { computed, shallowRef, watch } from 'vue';
import { Button } from '@vben-core/shadcn-ui';
import { api, RequestError, segment } from '../api';
import { protocols } from '../domain';
import { recommendIdleKeys, type IdleKey } from '../idleProbes';
import PanelDialog from './PanelDialog.vue';

const props = defineProps<{ items: (IdleKey & { site: string; group: string })[] }>();
const emit = defineEmits<{ close: []; saved: [] }>();
const models = computed(() => [...new Set(props.items.flatMap(item => item.models ?? []))].sort());
const model = shallowRef('');
const follow = shallowRef(true);
const minutes = shallowRef(120);
const selected = shallowRef<string[]>([]);
const busy = shallowRef(false);
const result = shallowRef('');
const choices = computed(() => props.items.filter(item => item.models?.includes(model.value)));
const picked = computed(() => choices.value.filter(item => selected.value.includes(item.id)));
watch(model, value => { selected.value = recommendIdleKeys(choices.value, value); }, { flush: 'sync' });

async function save() {
  if (busy.value || !picked.value.length || result.value) return;
  busy.value = true;
  const failed: string[] = [];
  const targets = picked.value;
  for (const key of targets) {
    try {
      await api('/keys/' + segment(key.id) + '/probe-schedule', 'PUT', {
        enabled: true, idle_only: true, follow_latest: follow.value, interval_minutes: minutes.value,
        protocol: key.protocol, model: model.value, only_if_unset: true,
        expected_site: key.site_id ?? '', expected_group: key.group_id ?? '',
      });
    } catch (error) {
      const reason = error instanceof RequestError ? error.message : '请刷新核对';
      failed.push(key.site + ' / ' + key.name + '（' + reason + '）');
    }
  }
  result.value = '已保存 ' + (targets.length - failed.length) + ' 把。' +
    (failed.length ? '以下密钥未确认。' + failed.join('、') : '');
  busy.value = false;
  emit('saved');
}
</script>

<template>
  <PanelDialog title="批量配置空闲补测" wide :busy="busy" @close="emit('close')">
    <div class="form-stack">
      <p v-if="result" role="status">{{ result }}</p>
      <template v-else>
        <p class="hint">仅显示已配置本机补测路由、已开启巡检、已保存凭证、近 24 小时目录正常且没有测速计划的密钥。选定模型后每个站点账号的每个分组预选一把。</p>
        <div class="form-grid">
          <label>最新文本模型<select v-model="model" :disabled="busy">
            <option value="">请选择模型</option><option v-for="name in models" :key="name">{{ name }}</option>
          </select></label>
          <label>空闲时长<select v-model="minutes" :disabled="busy">
            <option v-for="n in [120,360,1440]" :key="n" :value="n">{{ n / 60 }} 小时</option>
          </select></label>
        </div>
        <p v-if="!models.length" class="hint">暂无可批量配置的密钥，请检查本机补测路由、巡检开关、密钥及模型目录。</p>
        <label class="checkrow"><input type="checkbox" v-model="follow" :disabled="busy" /> 同型号跟随新版，费用可能变化。关闭后旧模型暂停补测。</label>
        <div v-if="choices.length" class="table-scroll">
          <table class="data-table">
            <thead><tr><th>参与密钥</th><th>站点 / 分组</th><th>调用协议</th></tr></thead>
            <tbody><tr v-for="item in choices" :key="item.id">
              <td><label class="checkrow"><input type="checkbox" :value="item.id" v-model="selected" :disabled="busy" />{{ item.name }}</label></td>
              <td>{{ item.site }} · {{ item.group }}</td>
              <td>{{ protocols.find(p => p.value === item.protocol)?.label }}</td>
            </tr></tbody>
          </table>
        </div>
        <p class="feedback status-warn">已选 {{ picked.length }} 把，每天最多 {{ picked.length * 1440 / minutes }} 次真实模型请求，可能产生费用。已空闲的密钥可能在下一轮立即补测。每次请求都会核对本地账单，待核账时不重发。</p>
      </template>
      <div class="form-actions">
        <Button variant="outline" :disabled="busy" @click="emit('close')">{{ result ? '完成' : '取消' }}</Button>
        <Button v-if="!result" :disabled="busy || !picked.length" @click="save">确认开启空闲补测</Button>
      </div>
    </div>
  </PanelDialog>
</template>
