# Fuwu 发行接入

Sub2API 的原网关发行流程可以把 GitHub Release 接入 Fuwu 的发行存储。当前接入范围是发行发现、校验、同步和匿名下载，Fuwu 的一键安装适配器与服务器初始化仍需单独设计。

## Fuwu 项目

在 Fuwu 中注册并启用下面的项目。项目仓库绑定后不能直接修改。

| 字段 | 值 |
| --- | --- |
| 项目 ID | `sub2api` |
| 名称 | `Sub2API` |
| GitHub 仓库 | `shiyi-log/sub2api` |

项目说明页面会直接读取绑定仓库根目录的 `README.md`。发行同步使用 `stable` 渠道。

## GitHub Actions 配置

给一个只拥有 `sub2api` 项目发行权限的 Fuwu `release-manager` 账号配置下面的 Actions secrets。

| Secret | 说明 |
| --- | --- |
| `FUWU_BASE` | Fuwu 的 HTTPS 根地址，例如 `https://fuwu.example.com` |
| `FUWU_USERNAME` | 发行管理员登录名 |
| `FUWU_PASSWORD` | 发行管理员密码 |

可选的 Actions variable `FUWU_PROJECT` 用于覆盖项目 ID，默认值为 `sub2api`。没有配置 `FUWU_BASE` 时，发布流程仍会生成并上传 Fuwu 清单，但不会调用 Fuwu API。

每次正式发布时，Release workflow 会在 GoReleaser 上传归档后执行以下步骤。

1. 从实际发布归档生成根级 `manifest.json` 和 `SHA256SUMS`。
2. 将两个文件作为 GitHub Release 资产上传。
3. 配置了 `FUWU_BASE` 时，登录 Fuwu、调用 `POST /api/release-storage/sync-latest`，并轮询同步任务直到完成。

清单中的 `revision` 绑定发布标签对应的 40 位提交，归档的大小和 SHA-256 由发布工作区重新计算。Fuwu 只会同步正式的 `vX.Y.Z` 标签和 `draft=false`、`prerelease=false` 的 GitHub Release。
简化版发布和带预发布后缀的版本不会上传 Fuwu 清单，因为它们不提供 Fuwu 可同步的完整稳定归档。
清单将跨平台二进制归档放在 Fuwu v1 兼容的 `assets.python` 分组中，当前只用于发行存储，不代表提供 Python 安装包。

## 验证

可以先使用 workflow 的 `dry_run=true` 手动运行，不会创建 GitHub Release，也不会调用 Fuwu。运行产物中的 `manifest.json` 和 `SHA256SUMS` 可交给 Fuwu 管理员做远端暂存校验。

正式发布后，可匿名读取稳定版指针。将 `FUWU_BASE` 替换为实际地址，将项目 ID 替换为实际值。

```bash
curl --fail-with-body -sS --proto '=https' \
  "$FUWU_BASE/api/downloads/sub2api/stable/latest.json"
```

Fuwu 项目注册、对象存储和权限配置不由本仓库的 GitHub Actions 自动完成。首次接入时，需要先在 Fuwu 管理台登记项目并配置可用的对象存储。
