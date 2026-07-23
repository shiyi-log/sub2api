# ccodezh 用户端与 Sub2API 底层

## 目标

本二开版本将 Sub2API 作为底层服务，负责认证、用户、API Key、模型路由、计费、用量和管理后台；用户端首页采用 ccodezh 的公开站点内容，保持品牌展示和产品入口一致。

## 页面边界

- `/`：用户端首页。后台配置了 `home_content` 时优先使用后台内容；未配置时使用 `https://ccodezh.com/` 首页。
- `/login`、`/register`：继续使用本地 Sub2API 认证流程。
- `/dashboard`：采用 ccodezh 控制台的信息架构，余额、用量、模型统计和公告均读取本地 Sub2API API，不提供伪造回退数据。
- `/keys`、`/usage` 等：使用统一的 ccodezh 左侧控制台导航，业务页面和 API 继续由本地 Sub2API 提供。
- `/admin/*`：继续使用原生 Sub2API 管理后台。

## 控制台路由映射

| ccodezh 导航 | 本地路由或地址 |
| --- | --- |
| 仪表盘 | `/dashboard` |
| API 密钥 | `/keys` |
| 使用统计 | `/usage` |
| 开票管理 / 立即充值 | `/purchase` |
| 充值记录 | `/orders` |
| 消费明细 | `/usage` |
| 系统公告 | `/dashboard#announcements` |
| 模型列表 | `/models` |
| 配置文档 | `https://docs.codexzh.com/claude-code/config` |
| 服务状态 | `https://status.codexzh.com` |

## 本地运行

当前 Docker 宿主机端口为 `7890`，配置位于被 Git 忽略的 `deploy/.env`：

```bash
export PATH=/Applications/OrbStack.app/Contents/MacOS/xbin:$PATH
docker-compose -f deploy/docker-compose.local.yml up -d
curl http://127.0.0.1:7890/health
```

## 发布约定

前端入口、路由和文档变更需要在当前二开分支提交并推送；`deploy/.env`、数据库目录和运行日志不得提交。发布前至少验证首页、登录页、用户仪表盘和 `/health`。
