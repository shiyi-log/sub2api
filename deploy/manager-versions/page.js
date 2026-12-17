const find = (id) => document.getElementById(id);
const login = find('login');
const statusCard = find('status-card');
const versions = find('versions');
const error = find('error');
const dialog = find('confirm');
const list = find('list');
const labels = {
  idle: '就绪', preparing: '准备中', switching: '切换中', recovering: '恢复中',
  succeeded: '切换成功', failed: '切换未开始', rolled_back: '已恢复', blocked: '需要运维处理',
};
const pending = new Set(['preparing', 'switching', 'recovering']);
let state;
let refreshing = false;
let submitting = false;
let waiting = false;
let selected;

function compare(a, b) {
  const left = a.split('.').map(Number);
  const right = b.split('.').map(Number);
  return left.map((value, i) => value - right[i]).find((value) => value !== 0) ?? 0;
}

async function request(path, options) {
  const response = await fetch(path, {
    credentials: 'same-origin', mode: 'same-origin', redirect: 'error', cache: 'no-store',
    signal: AbortSignal.timeout(8000), ...options,
  });
  if (response.status === 401) return null;
  if (!response.ok) {
    const body = await response.json().catch(() => ({}));
    throw new Error(body.message ?? `请求未完成（${response.status}）。`);
  }
  return response.json();
}

function action(target) {
  return compare(target, state.current) > 0 ? '更新' : '降级';
}

function show() {
  statusCard.hidden = false;
  versions.hidden = false;
  login.hidden = true;
  find('current').textContent = 'v' + state.current;
  find('status').textContent = selected?.job && selected.job !== state.job
    ? '已提交，等待服务器确认。'
    : (labels[state.phase] ?? '状态未知') + ' · ' + state.detail;
  find('time').textContent = state.updated ? '最近更新 ' + new Date(state.updated).toLocaleString('zh-CN') : '';
  const locked = submitting || waiting || pending.has(state.phase) || state.phase === 'blocked';
  const existing = [...list.children];
  if (existing.map((row) => row.dataset.version).join(',') !== state.versions.map((item) => item.version).join(',')) {
    list.replaceChildren(...state.versions.map(({ version, sha256 }) => {
      const row = document.createElement('li');
      row.dataset.version = version;
      const details = document.createElement('div');
      const name = document.createElement('strong');
      name.textContent = 'v' + version;
      const hash = document.createElement('code');
      hash.textContent = 'SHA256 ' + sha256;
      details.append(name, hash);
      const button = document.createElement('button');
      button.type = 'button';
      button.addEventListener('click', () => {
        selected = { target: version, current: state.current };
        find('confirm-title').textContent = `确认${action(version)}到 v${version}`;
        find('confirm-detail').textContent =
          `当前运行 v${state.current}。管理台会备份数据库并短暂重启，现有数据将原样保留。`;
        dialog.returnValue = '';
        dialog.showModal();
      });
      row.append(details, button);
      return row;
    }));
  }
  for (const row of list.children) {
    const version = row.dataset.version;
    const button = row.querySelector('button');
    button.textContent = version === state.current ? '当前版本' : action(version);
    button.disabled = locked || version === state.current;
  }
}

async function refresh() {
  if (refreshing) return;
  refreshing = true;
  try {
    const next = await request('/versions/api');
    if (!next) {
      login.hidden = false;
      statusCard.hidden = true;
      versions.hidden = true;
      error.textContent = '';
      waiting = false;
      return;
    }
    state = next;
    if (selected?.job && selected.job === state.job) selected = undefined;
    waiting = Boolean(selected?.job) || pending.has(state.phase);
    show();
    if (!submitting) error.textContent = '';
  } catch (err) {
    error.textContent = waiting || pending.has(state?.phase)
      ? '管理台正在切换或暂时不可达。本页会自动重试。'
      : err.message;
  } finally {
    refreshing = false;
  }
}

dialog.addEventListener('close', async () => {
  if (dialog.returnValue !== 'apply' || submitting || waiting) return;
  submitting = true;
  error.textContent = '';
  show();
  try {
    const session = await request('/api/v1/auth/session');
    if (!session) throw new Error('登录已过期，请返回管理台重新登录。');
    const task = await request('/versions/api', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': session.csrf_token },
      body: JSON.stringify(selected),
    });
    if (!task) throw new Error('登录已过期，请返回管理台重新登录。');
    selected.job = task.job;
    waiting = true;
  } catch (err) {
    selected = undefined;
    error.textContent = err.message;
  } finally {
    submitting = false;
    show();
    if (waiting) await refresh();
  }
});

find('refresh').addEventListener('click', refresh);
refresh();
setInterval(() => { if (!dialog.open && !submitting) refresh(); }, 4000);
