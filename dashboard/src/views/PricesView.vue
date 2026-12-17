<script setup lang="ts">
import { computed, reactive, shallowRef, watch } from 'vue';
import { Calculator, Plus, RefreshCw } from '@vben-core/icons';
import { api, segment } from '../api';
import { type Account, type Group, type Site, localTime, tokens } from '../domain';
import { useWork } from '../workflow';
import Feedback from '../components/Feedback.vue';
import { Badge, Card, Input, VbenButton } from '@vben-core/shadcn-ui';
import { loadBills } from '../loadBills';
import BillComparison from '../components/BillComparison.vue';
import ReportQuery from '../components/ReportQuery.vue';
import AdminPage from '../components/AdminPage.vue';
import PanelDialog from '../components/PanelDialog.vue';
import StatusTag from '../components/StatusTag.vue';

type BillingMode = 'token' | 'per_request';
type PriceBasis = 'currency' | 'nominal_quota' | 'reference';
type DisplayBasis = PriceBasis | 'unknown';
type CacheWriteTTL = 'default' | '1h' | '12h';
type Quote = {
  id: string;
  site_id: string;
  account_id?: string;
  group_id: string;
  model: string;
  aliases?: string[];
  currency: string;
  billing_mode: BillingMode;
  basis?: PriceBasis;
  source: string;
  observed_at?: string;
  input_price?: string | null;
  output_price?: string | null;
  cache_read_price?: string | null;
  cache_write_price?: string | null;
  cache_write_1h_price?: string | null;
  cache_write_12h_price?: string | null;
  per_request_price?: string | null;
};
type Estimate = {
  quote: Quote;
  total: string | null;
  reason?: string;
  rank?: number;
  charges?: Record<string, string> | Array<{ kind: string; amount: string }>;
};
type PriceSource = {
  site_id: string;
  account_id: string;
  status: string;
  checked_at?: string;
  observed_at?: string;
  stale: boolean;
  quote_count: number;
  estimable_count: number;
  reference_count: number;
  source?: string;
};
type EstimateGroup = {
  key: string;
  currency: string;
  basis: DisplayBasis;
  items: Estimate[];
};
const quotes = shallowRef<Quote[]>([]);
const sites = shallowRef<Site[]>([]);
const accounts = shallowRef<Account[]>([]);
const sources = shallowRef<PriceSource[]>([]);
const modelIDs = shallowRef<string[]>([]);
const estimates = shallowRef<Estimate[]>([]);
const estimated = shallowRef(false);
const estimatedModel = shallowRef('');
const workingQuote = shallowRef<Quote>();
const dialog = shallowRef<'quote' | 'remove'>();
const refreshingAccount = shallowRef('');
const search = reactive({
  model: '', input_tokens: 1_000, output_tokens: 500, cache_read_tokens: 0, cache_write_tokens: 0,
  cache_write_ttl: 'default' as CacheWriteTTL,
});
const draft = reactive({
  site_id: '', account_id: '', group_id: '', model: '', aliases: '', currency: 'USD', billing_mode: 'token' as BillingMode,
  input_price: '', output_price: '', cache_read_price: '', cache_write_price: '',
  cache_write_1h_price: '', cache_write_12h_price: '', per_request_price: '',
});
const { busy, error, notice, run } = useWork();
const names = computed(() => new Map(sites.value.map(({ id, name }) => [id, name])));
const accountNames = computed(() => new Map(accounts.value.map(({ id, name }) => [id, name])));
const accountOptions = computed(() => accounts.value.filter(({ site_id }) => site_id === draft.site_id));
const groupOptions = computed(() => {
  const unique = new Map<string, Group>();
  for (const account of accountOptions.value) {
    if (draft.account_id && account.id !== draft.account_id) {
      continue;
    }
    for (const group of account.groups ?? []) {
      unique.set(group.id, group);
    }
  }
  return [...unique.values()];
});
const sortedEstimates = computed(() => {
  const groups = new Map<string, EstimateGroup>();
  for (const item of estimates.value) {
    const { currency } = item.quote;
    const basis = quoteBasis(item.quote);
    const key = `${currency}:${basis}`;
    const group = groups.get(key) ?? { key, currency, basis, items: [] };
    group.items.push(item);
    groups.set(key, group);
  }
  return [...groups.values()].sort((a, b) =>
    a.currency.localeCompare(b.currency) || basisOrder[a.basis] - basisOrder[b.basis],
  );
});
const sortedSources = computed(() =>
  [...sources.value].sort((a, b) =>
    Number(sourceNeedsReview(b)) - Number(sourceNeedsReview(a))
    || siteLabel(a.site_id).localeCompare(siteLabel(b.site_id), 'zh-CN')
    || accountLabel(a.account_id).localeCompare(accountLabel(b.account_id), 'zh-CN'),
  ),
);
const sourceNames: Record<string, string> = {
  manual: '手工采购价',
  sub2api: 'Sub2API 模型广场',
  sub2api_channels: 'Sub2API 可用渠道',
  sub2api_reference: 'Sub2API 官方参考价',
  gateway_directory: '调用 Key 模型目录',
  newapi_nominal: 'New API 名义配额价',
  mixed: '多个报价来源',
};
const basisLabels: Record<DisplayBasis, string> = {
  currency: '货币报价', nominal_quota: '名义配额价', reference: '参考估算', unknown: '待核对口径',
};
const basisOrder: Record<DisplayBasis, number> = {
  currency: 0, nominal_quota: 1, reference: 2, unknown: 3,
};
const sourceStatusLabels: Record<string, string> = {
  ok: '已采集', partial: '部分可用', unchecked: '未采集', unsupported: '站点未开放报价',
  permission: '无报价读取权限', not_found: '站点未提供报价',
  authorization: '站点登录已失效', network: '站点连接失败', timeout: '采集超时',
  rate_limited: '站点限流', malformed: '站点报价格式无法识别', remote_rejected: '站点返回异常',
};
const chargeLabels: Record<string, string> = {
  input: '输入', input_tokens: '输入', output: '输出', output_tokens: '输出',
  cache_read: '缓存读', cache_write: '缓存写', request: '按次', per_request: '按次',
};
const cacheTTLLabels: Record<CacheWriteTTL, string> = {
  default: '默认时长', '1h': '1 小时', '12h': '12 小时',
};

async function load(): Promise<void> {
  const [manual, models, registered, allAccounts, priceSources] = await Promise.all([
    api<Quote[]>('/prices/manual'), api<string[]>('/prices/models'), api<Site[]>('/sites'), api<Account[]>('/accounts'),
    api<PriceSource[]>('/prices/sources'),
  ]);
  quotes.value = manual ?? [];
  modelIDs.value = models ?? [];
  sites.value = registered ?? [];
  accounts.value = allAccounts ?? [];
  sources.value = priceSources ?? [];
}

function estimate(): Promise<void> {
  return run(loadEstimate);
}

async function loadEstimate(): Promise<void> {
  const request = { ...search };
  const result = await api<{ items: Estimate[] }>('/prices/estimate', 'POST', {
    ...request, model: request.model.trim(),
  });
  if (Object.entries(request).some(([key, value]) => search[key as keyof typeof search] !== value)) {
    return;
  }
  estimates.value = result.items ?? [];
  estimatedModel.value = request.model.trim();
  estimated.value = true;
}

function refreshView(): Promise<void> {
  return run(async () => {
    await load();
    if (estimated.value) {
      await loadEstimate();
    }
  });
}

function refreshSource(source: PriceSource): Promise<void> {
  return run(async () => {
    refreshingAccount.value = source.account_id;
    try {
      const updated = await api<PriceSource>(`/prices/sources/${segment(source.account_id)}/refresh`, 'POST');
      sources.value = sources.value.map((row) => row.account_id === updated.account_id ? updated : row);
      const [models, allAccounts] = await Promise.all([api<string[]>('/prices/models'), api<Account[]>('/accounts')]);
      modelIDs.value = models;
      accounts.value = allAccounts;
      if (estimated.value) {
        await loadEstimate();
      }
    } finally {
      refreshingAccount.value = '';
    }
  });
}

function openQuote(quote?: Quote): void {
  error.value = '';
  notice.value = '';
  workingQuote.value = quote;
  Object.assign(draft, {
    site_id: quote?.site_id ?? '', account_id: quote?.account_id ?? '', group_id: quote?.group_id ?? '',
    model: quote?.model ?? '', aliases: (quote?.aliases ?? []).join(', '), currency: quote?.currency ?? 'USD',
    billing_mode: quote?.billing_mode ?? 'token', input_price: quote?.input_price ?? '',
    output_price: quote?.output_price ?? '', cache_read_price: quote?.cache_read_price ?? '',
    cache_write_price: quote?.cache_write_price ?? '', cache_write_1h_price: quote?.cache_write_1h_price ?? '',
    cache_write_12h_price: quote?.cache_write_12h_price ?? '', per_request_price: quote?.per_request_price ?? '',
  });
  dialog.value = 'quote';
}

function close(): void {
  dialog.value = undefined;
  workingQuote.value = undefined;
  error.value = '';
}

function save(): Promise<void> {
  return run(async () => {
    const endpoint = '/prices/manual' + (workingQuote.value ? '/' + segment(workingQuote.value.id) : '');
    const isToken = draft.billing_mode === 'token';
    await api(endpoint, workingQuote.value ? 'PUT' : 'POST', {
      site_id: draft.site_id, account_id: draft.account_id || undefined, group_id: draft.group_id,
      model: draft.model, aliases: tokens(draft.aliases), currency: draft.currency.toUpperCase(),
      billing_mode: draft.billing_mode,
      input_price: isToken && draft.input_price ? draft.input_price : null,
      output_price: isToken && draft.output_price ? draft.output_price : null,
      cache_read_price: isToken && draft.cache_read_price ? draft.cache_read_price : null,
      cache_write_price: isToken && draft.cache_write_price ? draft.cache_write_price : null,
      cache_write_1h_price: isToken && draft.cache_write_1h_price ? draft.cache_write_1h_price : null,
      cache_write_12h_price: isToken && draft.cache_write_12h_price ? draft.cache_write_12h_price : null,
      per_request_price: !isToken && draft.per_request_price ? draft.per_request_price : null,
    });
    close();
    await load();
    if (estimated.value) {
      await loadEstimate();
    }
  }, '采购价已保存。');
}

function openRemove(quote: Quote): void {
  workingQuote.value = quote;
  error.value = '';
  dialog.value = 'remove';
}

function remove(): Promise<void> {
  return run(async () => {
    if (!workingQuote.value) {
      return;
    }
    await api('/prices/manual/' + segment(workingQuote.value.id), 'DELETE');
    close();
    await load();
    if (estimated.value) {
      await loadEstimate();
    }
  }, '采购价已移除。');
}

function siteLabel(id: string): string {
  return names.value.get(id) ?? id;
}

function accountLabel(id?: string): string {
  return id ? accountNames.value.get(id) ?? id : '站点通用';
}

function sourceNeedsReview(source: PriceSource): boolean {
  return source.stale || source.status !== 'ok';
}

function quoteBasis(quote: Quote): DisplayBasis {
  if (quote.basis) {
    return Object.hasOwn(basisLabels, quote.basis) ? quote.basis : 'unknown';
  }
  if (quote.source === 'newapi_nominal') {
    return 'nominal_quota';
  }
  if (['sub2api_channels', 'sub2api_reference'].includes(quote.source)) {
    return 'reference';
  }
  return 'currency';
}

function groupLabel(quote: Quote): string {
  for (const account of accounts.value) {
    if (account.site_id !== quote.site_id || (quote.account_id && quote.account_id !== account.id)) {
      continue;
    }
    const group = account.groups?.find(({ id }) => id === quote.group_id);
    if (group) {
      return group.name;
    }
  }
  return quote.group_id || '默认';
}

function priceSummary(quote: Quote, ttl?: CacheWriteTTL): string {
  switch (quote.billing_mode) {
    case 'per_request':
      return `${quote.per_request_price ?? '—'} / 次`;
    case 'token': {
      const parts = [
        `输入 ${quote.input_price ?? '—'}`,
        `输出 ${quote.output_price ?? '—'}`,
        `缓存读 ${quote.cache_read_price ?? '—'}`,
      ];
      if (!ttl || ttl === 'default') {
        parts.push(`缓存写 ${quote.cache_write_price ?? '—'}`);
      }
      if (ttl === '1h' || (!ttl && quote.cache_write_1h_price != null)) {
        parts.push(`缓存写 1 小时 ${quote.cache_write_1h_price ?? '—'}`);
      }
      if (ttl === '12h' || (!ttl && quote.cache_write_12h_price != null)) {
        parts.push(`缓存写 12 小时 ${quote.cache_write_12h_price ?? '—'}`);
      }
      return parts.join(' / ');
    }
    default:
      return '—';
  }
}

function sourceLabel(source?: string): string {
  return source ? sourceNames[source] ?? source : '—';
}

const reasonLabels: Record<string, string> = {
  manual_override: '使用同站同组的手工采购价，这条报价仅供参考。',
  stale_price: '这条报价已过期，请在报价来源中重新采集。',
  missing_price: '站点未提供完整报价。',
  missing_input_price: '缺少输入单价。',
  missing_output_price: '缺少输出单价。',
  missing_cache_read_price: '缺少缓存读取单价。',
  missing_cache_write_price: '缺少缓存写入单价。',
  missing_per_request_price: '缺少按次单价。',
  tiered_pricing: '涉及多档价格，请录入适用档位的采购价。',
  time_dependent_pricing: '涉及分时价格，请录入当前时段的采购价。',
  dynamic_pricing: '涉及动态计费，请录入适用的采购价。',
  unverified_quota_conversion: '无法确认站点配额的换算口径，请录入采购价。',
  unsupported_pricing: '当前计费方式无法估算。',
  unsupported_price_basis: '当前报价口径无法计算。',
  usage_required: '填写至少一项 Token 用量后计算。',
  duplicate_quote: '已有相同范围的报价可参考。',
  ambiguous_quote: '这个模型匹配了多条报价，请核对模型 ID 和别名。',
};

function chargeText(item: Estimate): string {
  const values = Array.isArray(item.charges)
    ? item.charges.map(({ kind, amount }) => [kind, amount] as const)
    : Object.entries(item.charges ?? {});
  return values.map(([kind, amount]) => `${chargeLabels[kind] ?? kind} ${amount}`).join(' · ');
}

watch(search, () => { estimated.value = false; estimates.value = []; });
const local = shallowRef(true);
watch(local, value => {
  if (!value) void run(load);
});
</script>

<template>
  <AdminPage title="单次请求比价" :description="local ? '选一笔本地账单，按相同用量比较各上游的预估费用。' : '按外站报价和手工采购价估算费用，同币种、同口径的报价一起排名。'">
    <template #actions>
      <div class="button-group" role="group" aria-label="比价来源">
        <VbenButton :variant="local ? 'default' : 'outline'" :aria-pressed="local" @click="local = true">本地账单</VbenButton>
        <VbenButton :variant="local ? 'outline' : 'default'" :aria-pressed="!local" @click="local = false">报价估算</VbenButton>
      </div>
      <template v-if="!local">
      <VbenButton class="gap-1.5" type="button" variant="outline" :disabled="busy" @click="refreshView"><RefreshCw :size="15" /> 读取缓存</VbenButton>
      <VbenButton class="gap-1.5" type="button" :disabled="!sites.length" @click="openQuote()"><Plus :size="17" /> 录入采购价</VbenButton>
      </template>
    </template>
    <ReportQuery v-if="local" :load="loadBills" :initial-days="2" v-slot="{ statement, start, end }">
      <BillComparison v-if="!statement.error" :rows="statement.rows" :start="start" :end="end" />
    </ReportQuery>
    <template v-else>
    <Feedback v-if="!dialog" :error="error" :notice="notice" />
    <Card class="section-card">
      <div class="section-heading"><h2>请求用量</h2></div>
      <form class="form-stack" @submit.prevent="estimate">
        <div class="form-pair">
          <label class="field">模型 ID 或已配置别名<Input v-model.trim="search.model" list="price-models" placeholder="输入或选择模型 ID" required /></label>
          <datalist id="price-models"><option v-for="model in modelIDs" :key="model" :value="model" /></datalist>
          <label class="field">非缓存输入 Token<input v-model.number="search.input_tokens" type="number" min="0" max="1000000000" step="1" required /></label>
          <label class="field">输出 Token<input v-model.number="search.output_tokens" type="number" min="0" max="1000000000" step="1" required /></label>
        </div>
        <div class="form-pair">
          <label class="field">缓存读取 Token<input v-model.number="search.cache_read_tokens" type="number" min="0" max="1000000000" step="1" required /></label>
          <label class="field">缓存写入 Token<input v-model.number="search.cache_write_tokens" type="number" min="0" max="1000000000" step="1" required /></label>
          <label v-if="search.cache_write_tokens > 0" class="field">缓存写入时长<select v-model="search.cache_write_ttl">
            <option v-for="(label, ttl) in cacheTTLLabels" :key="ttl" :value="ttl">{{ label }}</option>
          </select></label>
          <VbenButton class="gap-1.5" type="submit" :disabled="busy"><Calculator :size="16" /> 计算费用</VbenButton>
        </div>
        <p class="hint">缓存读写用量单独填写。按次报价始终按一次请求计算。</p>
      </form>
    </Card>

    <Card v-if="estimated" class="table-card" aria-live="polite">
      <div class="section-heading"><h2>{{ estimatedModel }} 费用估算</h2><span class="hint">同币种、同计价口径内按费用比较</span></div>
      <p v-if="!sortedEstimates.length" class="empty">当前模型没有报价。可以录入对应站点的采购价。</p>
      <div v-else v-for="{ key, currency, basis, items } in sortedEstimates" :key="key" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">{{ currency }} / 次 <span class="subtext">{{ basisLabels[basis] }}</span></th><th scope="col">站点与分组</th><th scope="col">计费明细</th><th scope="col">来源及时间</th></tr></thead>
          <tbody>
            <tr v-for="(item, index) in items" :key="item.quote.id || index">
              <td>
                <template v-if="item.total != null">
                  <Badge v-if="item.rank && item.rank > 0" :variant="item.rank === 1 ? 'default' : 'secondary'">第 {{ item.rank }} 名</Badge>
                  <Badge v-else-if="basis === 'reference'" variant="secondary">仅参考</Badge>
                  <strong class="subtext mono quote-total">{{ item.total }}</strong>
                </template>
                <Badge v-else variant="outline">{{ item.reason === 'manual_override' ? '参考报价' : '不能估算' }}</Badge>
              </td>
              <td class="compact"><strong>{{ siteLabel(item.quote.site_id) }}</strong>
                <span class="subtext">{{ groupLabel(item.quote) }} / {{ accountLabel(item.quote.account_id) }}</span>
                <span v-if="item.quote.model !== estimatedModel" class="subtext mono">匹配 {{ item.quote.model }}</span>
              </td>
              <td class="wide-cell">
                <p>{{ priceSummary(item.quote, search.cache_write_tokens > 0 ? search.cache_write_ttl : undefined) }}</p>
                <p v-if="item.quote.billing_mode === 'token'" class="subtext">单价按百万 Token</p>
                <p v-if="item.reason" class="subtext">{{ reasonLabels[item.reason] ?? '该报价需要进一步核对。' }}</p>
                <p v-else-if="chargeText(item)" class="subtext">本次费用组成 {{ chargeText(item) }}</p>
              </td>
              <td class="nonwrap">{{ sourceLabel(item.quote.source) }}<span class="subtext">{{ localTime(item.quote.observed_at) }}</span></td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <Card class="table-card">
      <div class="section-heading"><h2>报价来源</h2></div>
      <p class="source-hint hint">账号同步或点击「重新采集」时向外站获取报价。采集失败会保留上次的快照，超过 24 小时的外站报价不参与排名。</p>
      <div v-if="sortedSources.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">站点与账号</th><th scope="col">采集状态</th><th scope="col">报价条数</th><th scope="col">时间</th><th scope="col">操作</th></tr></thead>
          <tbody>
            <tr v-for="source in sortedSources" :key="source.account_id">
              <td class="compact"><strong>{{ siteLabel(source.site_id) }}</strong><span class="subtext">{{ accountLabel(source.account_id) }}</span></td>
              <td>
                <Badge v-if="sourceStatusLabels[source.status]" variant="outline">{{ sourceStatusLabels[source.status] }}</Badge>
                <StatusTag v-else :value="source.status" />
                <StatusTag v-if="source.stale && source.status !== 'stale'" value="stale" />
                <span v-if="source.source" class="subtext">{{ sourceLabel(source.source) }}</span>
              </td>
              <td>
                <strong>{{ source.quote_count }}</strong>
                <span class="subtext">可参与比较 {{ source.estimable_count }}，仅参考 {{ source.reference_count }}</span>
              </td>
              <td class="nonwrap">
                <span class="subtext">检查 {{ localTime(source.checked_at) }}</span>
                <span class="subtext">采集 {{ localTime(source.observed_at) }}</span>
              </td>
              <td><VbenButton type="button" variant="outline" size="sm" :disabled="busy" @click="refreshSource(source)">
                {{ refreshingAccount === source.account_id ? '采集中…' : '重新采集' }}
              </VbenButton></td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="empty">{{ busy ? '正在读取报价来源…' : '绑定站点账号后可采集站点报价。' }}</p>
    </Card>

    <Card class="table-card">
      <div class="section-heading"><h2>手工采购价 <Badge variant="secondary">{{ quotes.length }}</Badge></h2></div>
      <div v-if="quotes.length" class="table-scroll">
        <table class="data-table">
          <thead><tr><th scope="col">模型</th><th scope="col">站点与分组</th><th scope="col">原始报价</th><th scope="col">更新时间</th><th scope="col">操作</th></tr></thead>
          <tbody><tr v-for="quote in quotes" :key="quote.id">
            <td class="small-break mono">{{ quote.model }}<span v-if="quote.aliases?.length" class="subtext">别名 {{ quote.aliases.join(', ') }}</span></td>
            <td>{{ siteLabel(quote.site_id) }} <span class="subtext">{{ groupLabel(quote) }} / {{ accountLabel(quote.account_id) }}</span></td>
            <td class="wide-cell">{{ quote.currency }} {{ priceSummary(quote) }}
              <span v-if="quote.billing_mode === 'token'" class="subtext">单价按百万 Token</span>
            </td><td class="nonwrap">{{ localTime(quote.observed_at) }}</td>
            <td><div class="button-group"><VbenButton type="button" variant="outline" size="sm" @click="openQuote(quote)">编辑</VbenButton><VbenButton type="button" variant="destructive" size="sm" @click="openRemove(quote)">移除</VbenButton></div></td>
          </tr></tbody>
        </table>
      </div>
      <p v-else class="empty">{{ sites.length ? '尚未录入采购价。站点报价会在估算结果中显示。' : '登记站点后即可录入采购价。' }}</p>
    </Card>

    <PanelDialog v-if="dialog === 'quote'" :title="workingQuote ? '编辑采购价' : '录入采购价'" :busy="busy" wide @close="close">
      <Feedback :error="error" />
      <form class="form-stack" @submit.prevent="save">
        <div class="form-grid">
          <label>站点<select v-model="draft.site_id" required @change="draft.account_id = ''; draft.group_id = ''">
            <option value="" disabled>选择站点</option><option v-for="site in sites" :key="site.id" :value="site.id">{{ site.name }}</option>
          </select></label>
          <label>适用账号<select v-model="draft.account_id" @change="draft.group_id = ''">
            <option value="">该站点通用</option><option v-for="account in accountOptions" :key="account.id" :value="account.id">{{ account.name }}</option>
          </select></label>
          <label>分组 ID<Input v-model.trim="draft.group_id" list="quote-groups" placeholder="选择或输入分组 ID" required /></label>
          <datalist id="quote-groups"><option v-for="group in groupOptions" :key="group.id" :value="group.id">{{ group.name }}</option></datalist>
          <label>模型 ID<Input v-model.trim="draft.model" list="price-models" required /></label>
          <label>币种<Input v-model.trim="draft.currency" pattern="[A-Za-z]{3,6}" maxlength="6" required /></label>
          <label>计费方式<select v-model="draft.billing_mode"><option value="token">按 Token</option><option value="per_request">按次</option></select></label>
          <label class="full-width">模型别名（选填）<Input v-model.trim="draft.aliases" placeholder="用逗号分隔完整模型 ID" /></label>
          <template v-if="draft.billing_mode === 'token'">
            <label>输入 / 百万 Token<Input v-model.trim="draft.input_price" required inputmode="decimal" pattern="[0-9]{1,18}(\.[0-9]{1,18})?" /></label>
            <label>输出 / 百万 Token<Input v-model.trim="draft.output_price" required inputmode="decimal" pattern="[0-9]{1,18}(\.[0-9]{1,18})?" /></label>
            <label>缓存读取 / 百万 Token<Input v-model.trim="draft.cache_read_price" inputmode="decimal" pattern="[0-9]{1,18}(\.[0-9]{1,18})?" /></label>
            <label>缓存写入默认时长 / 百万 Token<Input v-model.trim="draft.cache_write_price" inputmode="decimal" pattern="[0-9]{1,18}(\.[0-9]{1,18})?" /></label>
            <label>缓存写入 1 小时 / 百万 Token<Input v-model.trim="draft.cache_write_1h_price" inputmode="decimal" pattern="[0-9]{1,18}(\.[0-9]{1,18})?" /></label>
            <label>缓存写入 12 小时 / 百万 Token<Input v-model.trim="draft.cache_write_12h_price" inputmode="decimal" pattern="[0-9]{1,18}(\.[0-9]{1,18})?" /></label>
          </template>
          <label v-else>单次价格<Input v-model.trim="draft.per_request_price" inputmode="decimal" pattern="[0-9]{1,18}(\.[0-9]{1,18})?" required /></label>
        </div>
        <p v-if="draft.billing_mode === 'token'" class="hint">缓存单价可以留空。请求使用该类缓存时，缺少单价将无法估算。零价请输入 0。</p>
        <div class="form-actions"><VbenButton type="submit" :disabled="busy">保存采购价</VbenButton></div>
      </form>
    </PanelDialog>
    <PanelDialog v-if="dialog === 'remove'" title="移除手工采购价" :busy="busy" @close="close">
      <p>移除 {{ workingQuote?.model }} 的这条采购价？</p>
      <Feedback :error="error" />
      <div class="form-actions"><VbenButton type="button" variant="outline" @click="close">取消</VbenButton><VbenButton type="button" variant="destructive" :disabled="busy" @click="remove">移除</VbenButton></div>
    </PanelDialog>
    </template>
  </AdminPage>
</template>

<style scoped>
.data-table .quote-total { color: var(--ink); font-size: 14px; }
.source-hint { padding: 4px 16px 10px; }
</style>
