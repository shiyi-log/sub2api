# Sub2API 多站点管理台

一个独立部署的管理台，用于管理多套 Sub2API 和 New API 的账号、模型分组、调用密钥和报价。自有 Sub2API 可以把外站密钥接为原生上游，并在管理台调整调度参数。原网关项目保留在 [sub2api/](sub2api/README_CN.md)，有自己的数据库、构建和发布流程。

## 启动

1. 复制 `.env.example` 为 `.env`。生成数据库密码（`openssl rand -hex 24`）和加密密钥（`openssl rand -base64 32`），设置初始管理员密码。
2. 运行 `docker compose up -d --build`。管理台默认监听宿主机 `127.0.0.1:8098`，PostgreSQL 只在 Compose 网络中可访问。
3. 本机 HTTP 验收时设置 `MANAGER_SECURE_COOKIES=false`，打开 [本地管理台](http://127.0.0.1:8098)。对外访问时由反向代理终止 HTTPS，保留 `MANAGER_SECURE_COOKIES=true`。首次启动写入管理员凭证，之后重启继续使用数据库中的管理员账号。

单独运行后端时，设置 `MANAGER_DATABASE_URL`、`MANAGER_ENCRYPTION_KEY` 和适用的管理员变量。构建界面用 `cd dashboard && pnpm install --frozen-lockfile && pnpm build`，从仓库根目录启动后端时使用已构建的 `dashboard/dist`，或通过 `MANAGER_WEB_DIR` 指定产物路径。后端使用 Go 1.27.4，前端使用 Node 24 和项目锁定的 pnpm。

前端基于 Vue Vben Admin 5.7 二次开发。业务页面位于 [dashboard/src/views](dashboard/src/views)，通用页面和弹窗使用 Vben 的 Page 和 Modal。工作区维护的上游组件及版本见 [dashboard/vendor](dashboard/vendor/README.md)。

## 接入方式

1. 在「外部接入」登记上游供应商并绑定账号。通过「上游密钥」创建、检查调用 Key，或从 CC Switch 导入已有供应商。
2. 在「自有站点」添加接收上游的 Sub2API 实例，并设置该实例的管理员 Key。
3. 在自有站点选择外部调用 Key，绑定到目标原生账户及分组，再按需设置优先级和负载因子。一个外部来源可以供多台自有站点使用。

| 站点 | 账号管理授权 | 管理操作授权 |
| --- | --- | --- |
| Sub2API | 用户邮箱和密码，按站点提示输入 TOTP。登录完成后保存加密会话。 | 在站点「系统设置 → 安全」创建受限管理员 Key，按目标账号和分组授予读取、分组模型更新、账号创建、凭证、调度、分组及网络权限。 |
| New API v1.0.0-rc.52 | 个人访问令牌。授权 `profile:read`、`api_key:read`、`api_key:write`，需要主动读取调用密钥时加 `api_key:reveal`。 | 管理凭证需要 `group:read`。为需操作的渠道授予读取、修改权限。全站分组倍率另需 Root、`option:read` 和 `option:write`。 |
| New API v0.12.0 | 系统访问令牌与匹配的数字用户 ID，登记时启用旧版模式。 | 渠道修改需要远端管理员。全站分组倍率需要 Root。 |
| CC Switch 或通用网关 | 粘贴单个供应商导入链接，预览后登记调用地址、协议和密钥。 | 站点管理接口依平台授权单独绑定。 |

外站登录前，管理台会检查 Sub2API 的人机验证和后台模式。开启 Turnstile 的站点需要有效的一次性验证令牌。若外站没有为第三方提供验证方式，可使用「上游密钥」导入已有的调用配置。此方式无法同步账号余额。后台模式下，普通用户需等外站恢复自助访问后再同步。

面板地址用于账号与配置操作，调用地址用于模型检查和客户端配置。有独立调用域名时明确填写。默认连接允许公开 HTTPS 站点。网关在内网时，通过 `MANAGER_ALLOW_PRIVATE_CIDRS` 显式放行必要的地址范围，建议按实际部署使用尽可能小的网段。

从空库部署的 Sub2API，需要先在该站自己的管理员后台完成原站要求的合规确认，再绑定管理凭证。

- 每个站点可以关联多个用户账号。默认巡检间隔为 15 分钟，目录、密钥和推理结果分别显示。模型目录同步记录获取列表的耗时，不发起推理。只有已保存加密凭证的有效密钥才会自动刷新目录。
- 自有 Sub2API 的优先级数值越小越优先，负载因子为空时沿用并发数。修改前核对目标站、分组和账号。New API 的全站倍率变更适用于选中的现有分组。
- 从 API Key 页导入 CC Switch 时，选择与站点能力匹配的 Codex、Claude Code 或 Gemini 配置。入口使用单条供应商协议，推荐 CC Switch v4.0.10 或更高。
- 比价输入的是本次请求的非缓存输入、输出、缓存读取和写入 Token，四项分别计费。单次调用报价按一次计算。各币种分别排序，动态、过期或资料不足的报价单独显示。实际采购价可以手动录入。

## 模型同步与定时测速

管理台启动后先巡检账号和密钥，此后每 15 分钟同步一次模型目录。目录读取失败时保留上次成功同步的模型，并标注失败状态和耗时。打开「API Key」或「上游密钥」时，列表每分钟读取一次管理台的最新结果。关闭页面后后台任务继续运行。

真实调用可能产生费用，定时测速默认关闭。若密钥尚未保存在管理台，先点击「检查」保存加密调用凭证。再点击「定时测速」，为这把密钥选择一个模型、协议和间隔，确认开启。间隔可选 15 分钟、30 分钟、1 小时、6 小时或 24 小时，表单默认选择 1 小时。手动「验证调用」不会开启定时任务。

后台在首次巡检后及此后每分钟检查到期任务。首次开启的任务在下一轮执行。每次发送一条简短文本请求，最多请求 16 个输出 Token。任务在请求前记录尝试时间，下一次从此时间起算，重启不会补发错过的请求。站点关闭巡检、密钥停用或过期时暂停。分组或调用地址变化后需要重新设置。

「模型调用」显示最近一次请求从发出到完整响应或失败的耗时、状态、模型、触发方式和时间。管理台不保存推理内容。

## 本地账单与响应评分

两页直接读取本机 Sub2API 的用量明细。打开页面、调整日期后查询或切换页面时，管理台使用该自有站点已有的管理凭证，只读访问 `GET /api/v1/admin/usage`。不会查询外站账单，也不读取旧外站账单缓存。原有外站密钥管理和模型目录巡检独立运行。

在「自有站点」登记本机 Sub2API 并绑定具有读取用量明细权限的管理凭证。将 `MANAGER_LOCAL_SUB2API_URL` 设为与该站点一致的面板地址，将本机地址加入 `MANAGER_ALLOW_PRIVATE_CIDRS`。使用 Docker 时填写管理台容器可以访问的内网地址。未配置、站点不匹配、地址未放行或原站不可用时，页面显示错误，不回退到其他站点。

| 页面 | 管理台只读接口 | 返回内容 |
| --- | --- | --- |
| 本地账单 | `GET /api/v1/local/billing` | 上游账户、分组、用户和密钥编号、模型、用量、耗时和实际扣费 |
| 响应评分 | `GET /api/v1/local/score-samples` | 分组及评分所需的用量记录编号、账户、模型、倍率、计费类型和耗时 |

- 按北京时间查询，默认今天。起止日期均包含在内，最长 31 天。支持 `start_date`、`end_date`、`page` 和 `page_size`，每页最多 500 条。后续页带上首页的 `snapshot` 以核对站点和查询条件。数据实时读取，页面以首页总数为目标，按用量记录 ID 去重。单次最多 2 万条或 200 页，未读全时仅显示已读小计并暂停评分，可缩短日期范围后重查。
- 账单按本地上游账户汇总 `actual_cost`，分别展示余额、订阅和未知计费类型的扣费。金额反映本机 Sub2API 记账口径，不能直接推算外站采购成本。
- 体验分默认用请求总耗时，目标为 10 秒。也可切换为首 Token 耗时，默认目标为 2 秒。目标时间内的请求计 1 分，超过目标且不超过目标 4 倍计 0.5 分，其他计 0 分。对有效耗时取平均再乘以 100 并四舍五入，缺失或非正耗时不计入样本，少于 5 条有效样本不评分。分组按账号、请求模型、分组、历史倍率和计费类型拆分。只覆盖已出账的请求，不能由此推断请求成功率。

## 备份与恢复

备份前妥善保管部署时的 `MANAGER_ENCRYPTION_KEY`，恢复远程凭证需要同一把密钥。

```sh
docker compose exec -T postgres pg_dump -U manager -Fc manager > manager.backup
# 在使用相同加密密钥的新部署中，启动数据库，恢复之前保持管理台停止。
docker compose stop manager
docker compose up -d postgres
docker compose exec -T postgres pg_restore --exit-on-error -U manager -d manager < manager.backup
docker compose up -d manager
```

恢复命令的目标数据库应为空库。备份和环境文件应按凭证保护要求保存。管理台迁移不会读取原 Sub2API 的数据库或卷。

## 本地验收

`cd server && go test ./... && go vet ./...` 运行后端检查。提供隔离的 PostgreSQL 测试库并设置 `MANAGER_TEST_DATABASE_URL` 可运行数据库集成测试。界面运行 `cd dashboard && node --test tests/*.test.mjs && pnpm typecheck && pnpm build`。真实站点上线验收使用你可操作的测试实例和对应授权。

上游契约参考 [Sub2API 管理员密钥权限](sub2api/docs/admin-api-keys.md)、[New API 新版路由](https://github.com/QuantumNous/new-api/blob/v1.0.0-rc.52/router/api-router.go)、[New API 旧版路由](https://github.com/QuantumNous/new-api/blob/v0.12.0/router/api-router.go) 和 [CC Switch 导入指南](https://github.com/farion1231/cc-switch/blob/main/docs/guides/deeplink-site-integration-guide-en.md)。

## 开源许可证

本项目采用 GNU Lesser General Public License v3.0（LGPL v3.0），完整条款见 [LICENSE](LICENSE)。
