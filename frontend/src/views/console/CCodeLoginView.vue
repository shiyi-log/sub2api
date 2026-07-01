<template>
  <div class="ccode-auth">
    <header class="ccode-header">
      <RouterLink class="ccode-brand" to="/console/home">
        <span class="ccode-logo">CC</span>
        <span>ccodezh</span>
      </RouterLink>
      <RouterLink class="ccode-back" to="/console/home">首页</RouterLink>
    </header>

    <main class="auth-main">
      <section class="auth-copy">
        <div class="eyebrow"><span></span>AI 模型接入网关</div>
        <h1>登录 ccodezh Relay</h1>
        <p>统一 API 接入、模型路由、调用审计、费用统计、权限管理和安全控制能力。</p>
        <div class="auth-points">
          <span><Icon name="check" size="xs" :stroke-width="2" />统一 API 接入</span>
          <span><Icon name="check" size="xs" :stroke-width="2" />模型路由与费用统计</span>
          <span><Icon name="check" size="xs" :stroke-width="2" />必要日志与安全审计</span>
        </div>
      </section>

      <section class="auth-card">
        <div class="card-heading">
          <h2>欢迎回来</h2>
          <p>登录后进入控制台</p>
        </div>

        <form class="login-form" @submit.prevent="handleLogin">
          <label>
            <span>邮箱</span>
            <input
              v-model="formData.email"
              type="email"
              required
              autocomplete="email"
              :disabled="isLoading"
              placeholder="admin@sub2api.local"
            />
          </label>

          <label>
            <span>密码</span>
            <div class="password-row">
              <input
                v-model="formData.password"
                :type="showPassword ? 'text' : 'password'"
                required
                autocomplete="current-password"
                :disabled="isLoading"
                placeholder="请输入密码"
              />
              <button type="button" :disabled="isLoading" @click="showPassword = !showPassword">
                <Icon :name="showPassword ? 'eyeOff' : 'eye'" size="sm" />
              </button>
            </div>
          </label>

          <p v-if="errorMessage" class="error-message">{{ errorMessage }}</p>

          <button class="submit-button" type="submit" :disabled="isLoading">
            <span v-if="isLoading" class="spinner"></span>
            <Icon v-else name="login" size="sm" :stroke-width="2" />
            {{ isLoading ? '登录中...' : '登录' }}
          </button>
        </form>

        <div class="auth-foot">
          <span>测试账号</span>
          <code>admin@sub2api.local / admin123</code>
        </div>
      </section>
    </main>
  </div>
</template>

<script setup lang="ts">
import { reactive, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import Icon from '@/components/icons/Icon.vue'
import { useAuthStore, useAppStore } from '@/stores'
import { isTotp2FARequired } from '@/api/auth'
import { extractI18nErrorMessage } from '@/utils/apiError'

const router = useRouter()
const authStore = useAuthStore()
const appStore = useAppStore()

const isLoading = ref(false)
const showPassword = ref(false)
const errorMessage = ref('')

const formData = reactive({
  email: '',
  password: ''
})

async function handleLogin(): Promise<void> {
  errorMessage.value = ''
  isLoading.value = true

  try {
    const response = await authStore.login({
      email: formData.email,
      password: formData.password
    })

    if (isTotp2FARequired(response)) {
      errorMessage.value = '当前账号启用了二次验证，请暂时使用官方登录页完成验证。'
      return
    }

    appStore.showSuccess('登录成功')
    const redirectTo = (router.currentRoute.value.query.redirect as string) || '/console/usage'
    await router.push(redirectTo)
  } catch (error: unknown) {
    errorMessage.value = extractI18nErrorMessage(error, (key: string) => key, 'auth.errors', '登录失败')
    appStore.showError(errorMessage.value)
  } finally {
    isLoading.value = false
  }
}
</script>

<style scoped>
.ccode-auth {
  min-height: 100vh;
  background: radial-gradient(circle at top right, rgba(67, 45, 31, .9) 0, rgba(20, 19, 15, 0) 34rem), #14130f;
  color: #e8e6df;
  font-family: Inter, "Noto Sans SC", ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
}

.ccode-header {
  position: fixed;
  inset: 0 0 auto;
  z-index: 30;
  display: flex;
  height: 4rem;
  align-items: center;
  justify-content: space-between;
  border-bottom: 1px solid rgba(59, 57, 51, .5);
  background: rgba(20, 19, 15, .8);
  padding: 0 max(1rem, calc((100vw - 1200px) / 2));
  backdrop-filter: blur(14px);
}

.ccode-brand,
.ccode-back {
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

.ccode-back {
  border-radius: 6px;
  color: #aba9a1;
  font-size: 14px;
  padding: .375rem .75rem;
}

.ccode-back:hover {
  background: rgba(56, 48, 40, .6);
  color: #e8e6df;
}

.auth-main {
  display: grid;
  width: min(100% - 2rem, 1040px);
  min-height: 100vh;
  margin: 0 auto;
  align-items: center;
  gap: 3rem;
  padding: 7rem 0 3rem;
}

.auth-copy {
  display: flex;
  flex-direction: column;
  gap: 1.25rem;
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

.auth-copy h1 {
  max-width: 30rem;
  margin: 0;
  color: #e8e6df;
  font-size: clamp(2.4rem, 6vw, 3.4rem);
  font-weight: 600;
  line-height: 1.08;
}

.auth-copy p {
  max-width: 30rem;
  margin: 0;
  color: #aba9a1;
  font-size: 17px;
  line-height: 1.75;
}

.auth-points {
  display: grid;
  gap: .625rem;
  color: #aba9a1;
  font-size: 13px;
}

.auth-points span {
  display: inline-flex;
  align-items: center;
  gap: .375rem;
}

.auth-points svg {
  color: #c96542;
}

.auth-card {
  border: 1px solid #3b3933;
  border-radius: 8px;
  background: #1f1e19;
  box-shadow: 0 24px 80px rgba(0, 0, 0, .25);
  padding: 1.5rem;
}

.card-heading h2 {
  margin: 0;
  color: #e8e6df;
  font-size: 22px;
  font-weight: 600;
}

.card-heading p {
  margin: .375rem 0 0;
  color: #aba9a1;
  font-size: 13px;
}

.login-form {
  display: grid;
  gap: 1rem;
  margin-top: 1.5rem;
}

.login-form label {
  display: grid;
  gap: .5rem;
}

.login-form label > span {
  color: #aba9a1;
  font-size: 13px;
}

.login-form input {
  width: 100%;
  height: 2.5rem;
  border: 1px solid #34332d;
  border-radius: 6px;
  background: rgba(52, 51, 45, .3);
  color: #e8e6df;
  font-size: 14px;
  outline: none;
  padding: 0 .75rem;
}

.login-form input:focus {
  border-color: #c96542;
  box-shadow: 0 0 0 3px rgba(201, 101, 66, .25);
}

.password-row {
  position: relative;
}

.password-row input {
  padding-right: 2.75rem;
}

.password-row button {
  position: absolute;
  inset: 0 0 0 auto;
  display: grid;
  width: 2.5rem;
  place-items: center;
  border: 0;
  background: transparent;
  color: #aba9a1;
  cursor: pointer;
}

.error-message {
  margin: 0;
  border: 1px solid rgba(239, 68, 68, .35);
  border-radius: 6px;
  background: rgba(127, 29, 29, .18);
  color: #fca5a5;
  font-size: 13px;
  line-height: 1.5;
  padding: .75rem;
}

.submit-button {
  display: inline-flex;
  height: 2.5rem;
  align-items: center;
  justify-content: center;
  gap: .5rem;
  border: 0;
  border-radius: 6px;
  background: #c96542;
  color: #fff;
  cursor: pointer;
  font-size: 14px;
  font-weight: 500;
}

.submit-button:disabled {
  cursor: not-allowed;
  opacity: .65;
}

.spinner {
  width: 1rem;
  height: 1rem;
  border: 2px solid rgba(255, 255, 255, .4);
  border-top-color: #fff;
  border-radius: 999px;
  animation: spin .8s linear infinite;
}

.auth-foot {
  display: flex;
  flex-wrap: wrap;
  gap: .5rem;
  justify-content: space-between;
  margin-top: 1rem;
  border-top: 1px solid #3b3933;
  color: #aba9a1;
  font-size: 12px;
  padding-top: 1rem;
}

.auth-foot code {
  color: #e8e6df;
  font-family: "JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace;
}

@keyframes spin {
  to {
    transform: rotate(360deg);
  }
}

@media (min-width: 768px) {
  .auth-main {
    grid-template-columns: minmax(0, 1fr) minmax(22rem, 26rem);
  }
}
</style>
