export class RequestError extends Error {
  constructor(
    public readonly status: number,
    public readonly code: string,
    message: string,
  ) {
    super(message);
  }
}

export type Session = { username: string; csrf_token: string };
let csrfToken = '';

export function setSession(session: Session | undefined): void {
  csrfToken = session?.csrf_token ?? '';
}

export async function api<T>(path: string, method = 'GET', data?: unknown, signal?: AbortSignal): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' };
  if (data !== undefined) {
    headers['Content-Type'] = 'application/json';
  }
  if (method !== 'GET' && csrfToken) {
    headers['X-CSRF-Token'] = csrfToken;
  }
  const response = await fetch('/api/v1' + path, {
    method,
    headers,
    credentials: 'same-origin',
    mode: 'same-origin',
    redirect: 'error',
    signal,
    cache: 'no-store',
    ...(data === undefined ? {} : { body: JSON.stringify(data) }),
  });
  if (response.status === 204) {
    return undefined as T;
  }
  const isJSON = response.headers.get('Content-Type')?.includes('application/json');
  const body = isJSON ? await response.json() : undefined;
  if (!response.ok) {
    if (response.status === 401 && body?.error?.code === 'unauthenticated' && !path.startsWith('/auth/')) {
      window.dispatchEvent(new Event('manager:unauthorized'));
    }
    throw new RequestError(
      response.status,
      typeof body?.error?.code === 'string' ? body.error.code : '',
      typeof body?.error?.message === 'string' ? body.error.message
        : typeof body?.error === 'string' ? body.error
          : `请求失败（${response.status}）`,
    );
  }
  if (!isJSON) {
    throw new RequestError(response.status, '', '管理服务返回了无法读取的数据。');
  }
  return body as T;
}

export function segment(value: string): string {
  return encodeURIComponent(value);
}
