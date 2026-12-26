# 0.2.32 网关负载兼容补丁

版本标签为 `gateway-v0.2.32-loadfactor.1`。受限账户列表和详情现在都会返回 `load_factor`。显式配置的值按原数值返回，未配置时返回 `null`。原有账户读取范围、凭证脱敏、写入权限和数据库结构保持不变。

本补丁适用于 [Wei-Shaw/sub2api 的 0.2.32 源码](https://github.com/Wei-Shaw/sub2api/commit/998890b2d8841464191cea06a297b27d39adb2f6)。仓库内的 [网关源码](../../sub2api/) 仍为 0.2.28，已单独移植相应修复。要构建此次 0.2.32 发布版，请使用下方生成的源码目录，或下载发布附件中的已打补丁源码包。

## 准备和核对源码

从本仓库根目录运行以下命令。使用支持 tar 归档解包过滤器的 Python 3、Git 和 curl。输出目录的父目录须已存在，已有路径不会被覆盖。

```sh
python3 -B deploy/gateway-loadfactor-0.2.32/prepare.py ./gateway-0.2.32-fixed
```

脚本使用锁定提交的 GitHub 源码归档。已有同一归档时可离线运行。

```sh
python3 -B deploy/gateway-loadfactor-0.2.32/prepare.py --archive /path/to/official-source.tar.gz ./gateway-0.2.32-fixed
```

脚本检查归档与补丁的 SHA-256、归档中的提交号、网关版本及应用补丁后的五个文件。若 GitHub 重新打包导致摘要变化，应核实来源与内容后再更新锁定值。

| 文件 | SHA-256 |
| --- | --- |
| 官方源码归档 | `832f4ea0b41f0f3ea14f610f962bfb8a57278c61ed03ac231b50e92d00d949d7` |
| [完整补丁](load-factor-0.2.32.patch) | `5057618549c07aed03e2b498f30a8f6e2e8d63ba2b74053225cf4b8081573a97` |
| 已验证的 Linux amd64 程序（解包后） | `e86220076d59473c554639f9da4d7777f59d48def7447c86083d6b954d2d30e7` |

## 构建与验证

在生成的源码目录中使用 Go 1.27.5、Node.js 24 和 pnpm 9.15.9。先运行前端生产构建，再将其嵌入网关。构建时间、工具链和环境可能影响二进制摘要。

```sh
cd gateway-0.2.32-fixed
(cd frontend && pnpm install --frozen-lockfile && pnpm run build)
cd backend
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -buildvcs=false -trimpath -tags=embed \
  -ldflags="-s -w -X main.Commit=998890b2d8841464191cea06a297b27d39adb2f6+loadfactor.50576185 -X main.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ) -X main.BuildType=release" \
  -o sub2api ./cmd/server
```

在 `backend` 中把 `SCOPED_ADMIN_TEST_DSN` 指向独立的 PostgreSQL 测试库，使用空格分隔的连接参数。测试会创建并清理临时 schema。未设置连接时数据库用例会跳过。

```sh
go test -mod=readonly -tags=unit -count=1 -v ./internal/repository ./internal/handler/admin \
  -run 'TestScopedAdmin(Account|Permissions)'
```

上线后用同一受限管理身份对照 `GET /api/v1/admin/accounts` 与 `GET /api/v1/admin/accounts/{id}`。分别检查显式负载与空值，确认名单仍受原有分组限制，响应中没有新增凭证明文。若上游版本升级，先在隔离环境复验这两条读取路径。
