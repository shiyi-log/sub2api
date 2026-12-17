<script setup lang="ts">
import { computed } from 'vue';

const { value } = defineProps<{ value?: string | number | boolean }>();
const labels: Record<string, [string, string]> = {
  active: ['启用', 'ok'], enabled: ['启用', 'ok'], true: ['启用', 'ok'], '1': ['启用', 'ok'],
  inactive: ['停用', 'neutral'], disabled: ['停用', 'neutral'], false: ['停用', 'neutral'], '2': ['停用', 'neutral'],
  ok: ['正常', 'ok'], healthy: ['正常', 'ok'], success: ['成功', 'ok'], succeeded: ['成功', 'ok'],
  connected: ['已连接', 'ok'], complete: ['已完成', 'ok'], available: ['可用', 'ok'], applied: ['已应用', 'ok'],
  stale: ['结果已过期', 'warn'], partial: ['部分成功', 'warn'], expired: ['已过期', 'warn'], '3': ['已过期', 'warn'],
  pending: ['待核对', 'warn'], uncertain: ['待核对', 'warn'], needs_reconcile: ['待核对', 'warn'], needs_reconciliation: ['待核对', 'warn'], needs_review: ['待确认', 'warn'],
  reviewed: ['已人工核对', 'neutral'], billed: ['已入账', 'ok'], billing_pending: ['待核账', 'warn'], billing_unverified: ['未关联账单', 'warn'],
  billing_mismatch: ['账单不符', 'bad'], inference_unconfirmed: ['响应未确认', 'warn'], billing_unavailable: ['账单不可读', 'warn'], route_unavailable: ['专用路由不可用', 'warn'],
  unknown: ['未知', 'neutral'], unchecked: ['未检查', 'neutral'], unsupported: ['暂不支持', 'neutral'],
  backend_mode: ['外站仅限管理员', 'warn'],
  unauthorized: ['授权失效', 'bad'], authorization: ['授权失效', 'bad'], auth: ['授权失效', 'bad'], auth_required: ['需要授权', 'bad'], forbidden: ['权限不足', 'bad'], permission: ['权限不足', 'bad'],
  failed: ['失败', 'bad'], error: ['异常', 'bad'], timeout: ['连接超时', 'bad'], network: ['网络错误', 'bad'],
  model_unavailable: ['模型不可用', 'bad'], upstream: ['上游异常', 'bad'], remote_rejected: ['远端拒绝', 'bad'],
  blocked_address: ['地址未放行', 'bad'], invalid_address: ['地址无效', 'bad'], invalid_input: ['参数无效', 'bad'],
  redirect: ['网关重定向', 'warn'], page_limit: ['目录分页超限', 'warn'],
  exhausted: ['额度耗尽', 'bad'], quota: ['额度不足', 'bad'], quota_exhausted: ['额度耗尽', 'bad'], '4': ['额度耗尽', 'bad'],
  rate_limited: ['已限流', 'warn'], malformed: ['响应格式无效', 'bad'], identity_mismatch: ['授权账号不符', 'bad'], not_found: ['未找到', 'warn'], advertised: ['站点公布', 'neutral'],
};
const badge = computed(() => {
  const key = String(value ?? '');
  return labels[key] ?? [key || '未检查', 'neutral'];
});
</script>

<template>
  <span class="status-tag" :class="'status-' + badge[1]"><i></i>{{ badge[0] }}</span>
</template>
