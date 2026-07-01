<template>
  <div class="ccode-public">
    <header class="ccode-header">
      <div class="ccode-container ccode-header-inner">
        <RouterLink class="ccode-brand" to="/console/home">
          <span class="ccode-logo">CC</span>
          <span>ccodezh</span>
        </RouterLink>
        <nav class="ccode-nav">
          <RouterLink class="active" to="/console/home">首页</RouterLink>
          <RouterLink to="/console/docs">教程</RouterLink>
          <a href="#pricing">定价</a>
          <a href="#models">模型</a>
          <a href="#compliance">合规说明</a>
        </nav>
        <RouterLink class="ccode-login" :to="authStore.isAuthenticated ? '/console/usage' : '/console/login'">
          {{ authStore.isAuthenticated ? '控制台' : '登录' }}
        </RouterLink>
      </div>
    </header>

    <main>
      <section class="ccode-container hero">
        <div class="hero-copy">
          <div class="eyebrow"><span></span>面向开发团队的 AI 模型接入网关</div>
          <h1>团队与企业用户的 <span>AI 模型</span><br />接入网关</h1>
          <p>为开发团队和企业客户提供统一 API 接入、模型路由、调用审计、费用统计、权限管理和安全控制能力。用户通过 API Key 所属分组使用已公开的模型通道。</p>
          <div class="hero-actions">
            <RouterLink class="primary" :to="authStore.isAuthenticated ? '/console/usage' : '/console/login'">
              免费注册 / 登录
              <Icon name="arrowRight" size="sm" :stroke-width="2" />
            </RouterLink>
          </div>
          <div class="hero-checks">
            <span><Icon name="check" size="xs" :stroke-width="2" />统一 API 接入</span>
            <span><Icon name="check" size="xs" :stroke-width="2" />模型路由与费用统计</span>
            <span><Icon name="check" size="xs" :stroke-width="2" />必要日志与安全审计</span>
          </div>
        </div>

        <div class="hero-terminal" aria-label="API 调用示例">
          <div class="terminal-top">
            <div><i></i><i></i><i></i></div>
            <span>relay-request.json</span>
          </div>
          <div class="terminal-body">
            <pre><code>{
  "model": "claude-sonnet-4-6",
  "route": "team/default",
  "usage": {
    "request_id": "req_9x7k",
    "latency_ms": 842,
    "cost": "$0.028"
  },
  "status": "audited"
}</code></pre>
          </div>
          <div class="terminal-foot">
            <span>200 OK</span>
            <span>API Key · 模型权限 · 用量统计</span>
          </div>
        </div>
      </section>

      <section id="features" class="ccode-container feature-grid">
        <article v-for="(item, index) in features" :key="item.title">
          <div class="feature-index">0{{ index + 1 }}</div>
          <h2>{{ item.title }}</h2>
          <p>{{ item.copy }}</p>
          <small>{{ item.meta }}</small>
        </article>
      </section>

      <section id="compliance" class="ccode-container compliance">
        <div>
          <h2>合规与安全边界</h2>
          <p>平台保留必要调用元数据，用于费用统计、故障排查、安全审计和异常核查；不出售、出租、倒卖客户数据。</p>
        </div>
        <div class="compliance-list">
          <span v-for="item in complianceItems" :key="item"><Icon name="check" size="sm" :stroke-width="2" />{{ item }}</span>
        </div>
      </section>

      <section id="pricing" class="ccode-container notice">
        <h2>高风险数据提示</h2>
        <p>请勿通过平台提交国家秘密、未授权个人信息、医疗金融账户信息、账号密码、API Key、私钥或未脱敏客户名单。</p>
      </section>
    </main>

    <footer class="ccode-footer">
      <div class="ccode-container footer-inner">
        <span>© 2026 ccodezh Relay · AI 模型接入网关</span>
        <div>
          <a href="#terms">用户协议</a>
          <a href="#privacy">隐私政策</a>
          <a href="#security">数据安全说明</a>
          <a href="mailto:support@ccodezh.com">投诉举报邮箱：support@ccodezh.com</a>
        </div>
      </div>
    </footer>
  </div>
</template>

<script setup lang="ts">
import { RouterLink } from 'vue-router'
import Icon from '@/components/icons/Icon.vue'
import { useAuthStore } from '@/stores/auth'

const authStore = useAuthStore()

const features = [
  {
    title: '统一接入',
    copy: '用一套 API Key 管理 Claude、Codex / GPT 等模型通道，按项目拆分额度与模型权限。',
    meta: 'API Key · 模型权限'
  },
  {
    title: '调用审计',
    copy: '保留必要调用元数据，支持费用统计、故障排查、安全审计和异常核查。',
    meta: 'request_id · 用量统计'
  },
  {
    title: '安全控制',
    copy: '支持额度限制、模型白名单、IP 白名单和高风险数据提示，降低密钥滥用风险。',
    meta: '额度限制 · 安全审计'
  }
]

const complianceItems = [
  '不出售、出租、倒卖客户数据',
  '不主动将客户数据用于广告营销或客户画像',
  '按控制台展示的模型、通道和分组规则进行路由',
  '提供必要调用日志、费用统计和异常核查能力'
]
</script>

<style scoped>
.ccode-public {
  min-height: 100vh;
  overflow-x: hidden;
  background: radial-gradient(circle at top right, rgba(67, 45, 31, .9) 0, rgba(20, 19, 15, 0) 34rem), #14130f;
  color: #e8e6df;
  font-family: Inter, "Noto Sans SC", ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
}

.ccode-container {
  width: min(100% - 2rem, 1200px);
  margin: 0 auto;
}

.ccode-header {
  position: fixed;
  inset: 0 0 auto;
  z-index: 30;
  border-bottom: 1px solid rgba(59, 57, 51, .5);
  background: rgba(20, 19, 15, .8);
  backdrop-filter: blur(14px);
}

.ccode-header-inner {
  display: flex;
  height: 4rem;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
}

.ccode-brand,
.ccode-nav,
.ccode-login,
.hero-actions a,
.hero-actions .primary {
  text-decoration: none;
}

.ccode-brand {
  display: inline-flex;
  align-items: center;
  gap: .625rem;
  color: #e8e6df;
  font-size: 17px;
  font-weight: 600;
}

.ccode-logo {
  display: grid;
  width: 2rem;
  height: 2rem;
  place-items: center;
  border-radius: 6px;
  background: #c96542;
  color: #fff;
  font-size: 12px;
  font-weight: 600;
}

.ccode-nav {
  display: none;
  align-items: center;
  gap: .25rem;
}

.ccode-nav a {
  position: relative;
  border-radius: 6px;
  color: #aba9a1;
  font-size: 14px;
  padding: .375rem .75rem;
  text-decoration: none;
}

.ccode-nav a:hover,
.ccode-nav a.active {
  background: rgba(56, 48, 40, .6);
  color: #e8e6df;
}

.ccode-nav a.active::after {
  position: absolute;
  left: 50%;
  bottom: -.125rem;
  width: 1rem;
  height: 2px;
  border-radius: 999px;
  background: #c96542;
  content: "";
  transform: translateX(-50%);
}

.ccode-login {
  display: inline-flex;
  height: 2.25rem;
  align-items: center;
  border-radius: 6px;
  background: #c96542;
  color: #fff;
  font-size: 14px;
  font-weight: 500;
  padding: 0 1rem;
}

.hero {
  display: grid;
  min-height: 42rem;
  align-items: center;
  gap: 3rem;
  padding: 8rem 0 4rem;
}

.hero-copy {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 1.5rem;
  text-align: left;
}

.eyebrow {
  display: inline-flex;
  align-items: center;
  gap: .5rem;
  color: #aba9a1;
  font-size: 13px;
}

.eyebrow span {
  width: .375rem;
  height: .375rem;
  border-radius: 999px;
  background: #c96542;
}

.hero h1 {
  margin: 0;
  color: #e8e6df;
  font-size: clamp(2.5rem, 6vw, 3.4rem);
  font-weight: 600;
  line-height: 1.08;
}

.hero h1 span {
  color: #c96542;
}

.hero p {
  max-width: 30rem;
  margin: 0;
  color: #aba9a1;
  font-size: 17px;
  line-height: 1.75;
}

.hero-actions {
  display: flex;
  flex-wrap: wrap;
  gap: .75rem;
}

.hero-actions a,
.hero-actions .primary {
  display: inline-flex;
  height: 2.5rem;
  align-items: center;
  justify-content: center;
  gap: .375rem;
  border-radius: 6px;
  cursor: pointer;
  font-size: 14px;
  font-weight: 500;
  padding: 0 1.25rem;
}

.hero-actions .primary {
  background: #c96542;
  color: #fff;
}

.hero-checks {
  display: flex;
  flex-wrap: wrap;
  gap: .5rem 1.25rem;
  color: #aba9a1;
  font-size: 13px;
}

.hero-checks span {
  display: inline-flex;
  align-items: center;
  gap: .375rem;
}

.hero-checks svg {
  color: #c96542;
}

.hero-terminal {
  overflow: hidden;
  border: 1px solid #3b3933;
  border-radius: 8px;
  background: #1f1e19;
  box-shadow: 0 24px 80px rgba(0, 0, 0, .25);
}

.terminal-top,
.terminal-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
  border-bottom: 1px solid #3b3933;
  padding: .625rem 1rem;
  color: #aba9a1;
  font-size: 12px;
}

.terminal-top div {
  display: flex;
  gap: .375rem;
}

.terminal-top i {
  width: .625rem;
  height: .625rem;
  border-radius: 999px;
  background: #3b3933;
}

.terminal-top i:first-child {
  background: #c96542;
}

.terminal-body {
  padding: 1.25rem;
}

.terminal-body pre {
  margin: 0;
  overflow-x: auto;
  color: #e8e6df;
  font: 13px/1.8 "JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace;
}

.terminal-foot {
  border-top: 1px solid #3b3933;
  border-bottom: 0;
}

.terminal-foot span:first-child {
  color: #c96542;
}

.feature-grid {
  display: grid;
  overflow: hidden;
  border: 1px solid #3b3933;
  border-radius: 8px;
  background: #1f1e19;
}

.feature-grid article {
  padding: 1.75rem 1.5rem;
  border-bottom: 1px solid #3b3933;
}

.feature-grid article:last-child {
  border-bottom: 0;
}

.feature-index,
.feature-grid small {
  color: rgba(171, 169, 161, .75);
  font-size: 12px;
}

.feature-grid h2,
.compliance h2,
.notice h2 {
  margin: .75rem 0 .5rem;
  color: #e8e6df;
  font-size: 20px;
  font-weight: 600;
}

.feature-grid p,
.compliance p,
.notice p {
  margin: 0;
  color: #aba9a1;
  font-size: 13px;
  line-height: 1.8;
}

.feature-grid small {
  display: block;
  margin-top: 1rem;
  padding-top: .75rem;
  border-top: 1px solid rgba(59, 57, 51, .6);
}

.compliance,
.notice {
  margin-top: 2rem;
  border: 1px solid #3b3933;
  border-radius: 8px;
  background: #1f1e19;
  padding: 1.5rem;
}

.compliance-list {
  display: grid;
  gap: .75rem;
  margin-top: 1.25rem;
}

.compliance-list span {
  display: flex;
  gap: .625rem;
  color: #aba9a1;
  font-size: 13px;
  line-height: 1.6;
}

.compliance-list svg {
  flex: 0 0 auto;
  color: #c96542;
}

.notice {
  border-color: rgba(217, 119, 6, .5);
  background: rgba(69, 26, 3, .2);
}

.ccode-footer {
  margin-top: 2rem;
  border-top: 1px solid #3b3933;
}

.footer-inner {
  display: flex;
  flex-direction: column;
  gap: 1rem;
  padding: 1.5rem 0;
  color: #aba9a1;
  font-size: 13px;
}

.footer-inner div {
  display: flex;
  flex-wrap: wrap;
  gap: .75rem 1rem;
}

.footer-inner a {
  color: #aba9a1;
  text-decoration: none;
}

.footer-inner a:hover {
  color: #c96542;
}

@media (min-width: 768px) {
  .ccode-nav {
    display: flex;
  }

  .hero {
    grid-template-columns: minmax(0, 1fr) minmax(22rem, .9fr);
  }

  .feature-grid {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .feature-grid article {
    border-right: 1px solid #3b3933;
    border-bottom: 0;
  }

  .feature-grid article:last-child {
    border-right: 0;
  }

  .compliance {
    display: grid;
    grid-template-columns: .85fr 1.15fr;
    gap: 2rem;
  }

  .footer-inner {
    flex-direction: row;
    justify-content: space-between;
  }
}
</style>
