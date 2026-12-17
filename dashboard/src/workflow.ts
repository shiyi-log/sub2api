import { shallowRef } from 'vue';

export function useWork() {
  const busy = shallowRef(false);
  const error = shallowRef('');
  const notice = shallowRef('');

  async function run(task: () => Promise<void | false>, message = ''): Promise<void> {
    if (busy.value) {
      return;
    }
    busy.value = true;
    error.value = '';
    notice.value = '';
    try {
      // 需要二次验证等后续步骤时，任务返回 false，不能提前显示成功。
      if (await task() !== false) notice.value = message;
      else notice.value = '';
    } catch (failure) {
      error.value = failure instanceof Error ? failure.message : '操作失败，请重试。';
    } finally {
      busy.value = false;
    }
  }

  return { busy, error, notice, run };
}
