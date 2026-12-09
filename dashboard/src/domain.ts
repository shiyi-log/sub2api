export type SiteKind = 'sub2api' | 'newapi' | 'gateway';
export type Site = {
  id: string;
  name: string;
  kind: SiteKind;
  base_url: string;
  gateway_url: string;
  owned: boolean;
  poll: boolean;
  legacy: boolean;
  has_admin: boolean;
};

export type Group = {
  id: string;
  name: string;
  platform?: string;
  status?: string;
  ratio?: string | number;
  models?: string[];
  model_status?: string;
  site_id?: string;
  account_id?: string;
};

export type Account = {
  id: string;
  site_id: string;
  name: string;
  remote_id?: string;
  profile?: Record<string, unknown>;
  groups?: Group[];
  check_status?: string;
  checked_at?: string;
  check_error?: string;
  price_status?: string;
  keys_status?: string;
};

export const protocols = [
  { value: 'openai_chat', label: 'OpenAI Chat Completions' },
  { value: 'openai_responses', label: 'OpenAI Responses' },
  { value: 'anthropic', label: 'Anthropic Messages' },
  { value: 'gemini_native', label: 'Gemini 原生' },
] as const;

export function localTime(value?: string): string {
  if (!value || value.startsWith('0001-')) {
    return '—';
  }
  const when = new Date(value);
  return Number.isNaN(when.getTime()) ? '—' : when.toLocaleString('zh-CN', { hour12: false });
}

export function dateTimeField(value?: string): string {
  if (!value || value.startsWith('0001-')) {
    return '';
  }
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    return '';
  }
  const local = new Date(date.getTime() - date.getTimezoneOffset() * 60_000);
  return local.toISOString().slice(0, 16);
}

export function tokens(input: string): string[] {
  return [...new Set(input.split(/[,，\n]/).map((part) => part.trim()).filter(Boolean))];
}

export function protocolForPlatform(platform?: string): string {
  if (platform === 'anthropic' || platform === 'claude') {
    return 'anthropic';
  }
  if (platform === 'gemini' || platform === 'antigravity') {
    return 'gemini_native';
  }
  return 'openai_chat';
}

export const siteKinds: Record<SiteKind, string> = {
  sub2api: 'Sub2API', newapi: 'New API', gateway: '已有调用 Key',
};
