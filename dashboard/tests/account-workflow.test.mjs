import { strict as assert } from 'node:assert';
import test from 'node:test';
import { useWork } from '../src/workflow.ts';

for (const message of ['账号已绑定。', '账号已保存。']) {
  test(`外站要求二次验证时，取消或验证失败都不显示“${message}”`, async () => {
    const { run, notice, error } = useWork();
    await run(async () => {
      notice.value = '面板地址已保存，正在验证账号。';
      return false;
    }, message);
    assert.equal(notice.value, '');
    await run(async () => { throw new Error('验证码无效'); }, message);
    assert.equal(error.value, '验证码无效');
    assert.equal(notice.value, '');
    await run(async () => {}, message);
    assert.equal(notice.value, message);
  });
}
