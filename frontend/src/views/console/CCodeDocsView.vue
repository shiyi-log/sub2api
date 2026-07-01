<template>
  <div class="docs-shell">
    <aside class="docs-sidebar">
      <RouterLink class="docs-brand" to="/console/home">
        <span>CC</span>
        <strong>ccodezh</strong>
      </RouterLink>
      <nav>
        <a v-for="section in sections" :key="section.id" :href="`#${section.id}`">{{ section.title }}</a>
      </nav>
      <RouterLink class="console-link" :to="authStore.isAuthenticated ? '/console/usage' : '/console/login'">
        {{ authStore.isAuthenticated ? '进入控制台' : '登录控制台' }}
      </RouterLink>
    </aside>

    <main class="docs-main">
      <div class="docs-content">
        <header class="docs-hero">
          <p><span></span>我们自己的接入教材</p>
          <h1>ccodezh Relay 使用教程</h1>
          <div>从创建 API Key、配置客户端到查看用量审计，这里放的是当前项目自己的使用说明。</div>
        </header>

        <section v-for="section in sections" :id="section.id" :key="section.id" class="docs-section">
          <div class="section-kicker">{{ section.kicker }}</div>
          <h2>{{ section.title }}</h2>
          <p>{{ section.copy }}</p>
          <ol v-if="section.steps">
            <li v-for="step in section.steps" :key="step">{{ step }}</li>
          </ol>
          <pre v-if="section.code"><code>{{ section.code }}</code></pre>
          <div v-if="section.note" class="note">{{ section.note }}</div>
        </section>
      </div>
    </main>
  </div>
</template>

<script setup lang="ts">
import { RouterLink } from 'vue-router'
import { useAuthStore } from '@/stores/auth'

const authStore = useAuthStore()

const sections = [
  {
    id: 'quick-start',
    kicker: '01',
    title: '快速开始',
    copy: '登录控制台后先创建 API Key，再把客户端的 Base URL 指向本服务的 OpenAI 兼容接口。',
    steps: [
      '进入控制台，打开 API 密钥页面。',
      '创建一个用于当前项目的 API Key，并按团队或用途命名。',
      '在客户端中配置 Base URL 和 Authorization Bearer Token。',
      '发起一次测试请求，然后回到使用统计页面确认日志和费用。'
    ]
  },
  {
    id: 'base-url',
    kicker: '02',
    title: '接口地址',
    copy: '本服务提供 OpenAI 兼容风格的接口入口。实际域名以你的部署地址为准，本地开发环境可使用 127.0.0.1。',
    code: `BASE_URL=http://127.0.0.1:8080/v1
AUTHORIZATION=Bearer sk-your-api-key`
  },
  {
    id: 'curl',
    kicker: '03',
    title: '请求示例',
    copy: '下面是最小化的请求示例，用于验证 API Key、模型路由和计费统计是否正常。',
    code: `curl "$BASE_URL/chat/completions" \\
  -H "Authorization: $AUTHORIZATION" \\
  -H "Content-Type: application/json" \\
  -d '{
    "model": "claude-sonnet-4-6",
    "messages": [
      { "role": "user", "content": "你好，做一次连通性测试" }
    ]
  }'`
  },
  {
    id: 'usage',
    kicker: '04',
    title: '用量与审计',
    copy: '使用统计页会展示请求时间、模型、密钥名称、分组、首字延迟、Token、缓存和费用。排查问题时优先按日期、模型和密钥筛选。',
    note: '如果没有看到记录，先确认请求使用的是当前控制台创建的 API Key，并检查后端服务日志。'
  },
  {
    id: 'security',
    kicker: '05',
    title: '安全建议',
    copy: '不要把账号密码、私钥、未脱敏客户数据或其他高风险数据直接提交给模型。团队使用时建议按项目拆分密钥，并定期轮换。',
    steps: [
      '每个项目单独创建 API Key。',
      '离职、泄漏或项目结束后立即禁用旧 Key。',
      '按分组控制模型权限和额度。',
      '通过使用统计定期检查异常调用。'
    ]
  }
]
</script>

<style scoped>
.docs-shell {
  min-height: 100vh;
  background: radial-gradient(circle at top right, rgba(67, 45, 31, .9) 0, rgba(20, 19, 15, 0) 34rem), #14130f;
  color: #e8e6df;
  font-family: Inter, "Noto Sans SC", ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
}

.docs-sidebar {
  position: fixed;
  inset: 0 auto 0 0;
  display: none;
  width: 15rem;
  flex-direction: column;
  border-right: 1px solid #3b3933;
  background: #1b1915;
  padding: 1rem;
}

.docs-brand {
  display: flex;
  align-items: center;
  gap: .625rem;
  color: #e8e6df;
  text-decoration: none;
}

.docs-brand span {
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

.docs-brand strong {
  font-size: 15px;
  font-weight: 600;
}

.docs-sidebar nav {
  display: grid;
  gap: .25rem;
  margin-top: 2rem;
}

.docs-sidebar nav a,
.console-link {
  border-radius: 6px;
  color: #aba9a1;
  font-size: 13px;
  padding: .55rem .75rem;
  text-decoration: none;
}

.docs-sidebar nav a:hover,
.console-link:hover {
  background: rgba(56, 48, 40, .6);
  color: #e8e6df;
}

.console-link {
  margin-top: auto;
  background: #c96542;
  color: #fff;
  text-align: center;
}

.docs-main {
  padding: 1rem;
}

.docs-content {
  width: min(100%, 860px);
  margin: 0 auto;
  padding: 3rem 0;
}

.docs-hero {
  margin-bottom: 1.5rem;
  border: 1px solid #3b3933;
  border-radius: 8px;
  background: #1f1e19;
  padding: 1.5rem;
}

.docs-hero p {
  display: inline-flex;
  align-items: center;
  gap: .5rem;
  margin: 0;
  color: #aba9a1;
  font-size: 13px;
}

.docs-hero p span {
  width: .375rem;
  height: .375rem;
  border-radius: 999px;
  background: #c96542;
}

.docs-hero h1 {
  margin: 1rem 0;
  color: #e8e6df;
  font-size: clamp(2rem, 5vw, 3rem);
  font-weight: 600;
  line-height: 1.08;
}

.docs-hero div,
.docs-section p,
.docs-section li,
.note {
  color: #aba9a1;
  font-size: 14px;
  line-height: 1.8;
}

.docs-section {
  scroll-margin-top: 1rem;
  margin-top: 1rem;
  border: 1px solid #3b3933;
  border-radius: 8px;
  background: #1f1e19;
  padding: 1.5rem;
}

.section-kicker {
  color: rgba(171, 169, 161, .75);
  font-family: "JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 12px;
}

.docs-section h2 {
  margin: .75rem 0 .5rem;
  color: #e8e6df;
  font-size: 22px;
  font-weight: 600;
}

.docs-section p {
  margin: 0;
}

.docs-section ol {
  margin: 1rem 0 0;
  padding-left: 1.25rem;
}

.docs-section li + li {
  margin-top: .375rem;
}

.docs-section pre {
  overflow-x: auto;
  margin: 1rem 0 0;
  border: 1px solid #3b3933;
  border-radius: 8px;
  background: #14130f;
  padding: 1rem;
}

.docs-section code {
  color: #e8e6df;
  font: 13px/1.8 "JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace;
}

.note {
  margin-top: 1rem;
  border: 1px solid rgba(201, 101, 66, .35);
  border-radius: 6px;
  background: rgba(201, 101, 66, .08);
  padding: .75rem 1rem;
}

@media (min-width: 900px) {
  .docs-sidebar {
    display: flex;
  }

  .docs-main {
    margin-left: 15rem;
    padding: 2rem;
  }
}
</style>
