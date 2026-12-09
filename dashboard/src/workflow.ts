import { shallowRef } from 'vue';

export function useWork() {
  const busy = shallowRef(false);
  const error = shallowRef('');
  const notice = shallowRef('');

  async function run(task: () => Promise<void>, message = ''): Promise<void> {
    if (busy.value) {
      return;
    }
    busy.value = true;
    error.value = '';
    notice.value = '';
    try {
      await task();
      notice.value = message;
    } catch (failure) {
      error.value = failure instanceof Error ? failure.message : '操作失败，请重试。';
    } finally {
      busy.value = false;
    }
  }

  return { busy, error, notice, run };
}
