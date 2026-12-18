# 开发版在线版本管理

本组件单独发布为 `manager-updater-v0.1.0`，适用于使用 Docker Compose 的 Linux amd64 管理台。管理台主程序沿用 `manager-v*` 发布渠道。先登录管理台，再进入同域名的 `/versions/`，选择「更新」或「降级」并确认。切换会短暂重建管理台容器。版本页会自动刷新。若管理台暂时不可用，登录校验恢复后会继续显示结果。

## 适用范围

- 初始版本为 0.6.2，内置许可目录仅包含 0.6.1 和 0.6.2。组件会从 [GitHub Releases](https://github.com/shiyi-log/sub2api/releases) 下载指定 Linux amd64 包并核对 SHA256。返回 0.6.2 时复用安装前核验过的本地镜像。
- 默认管理 `sub2api-manager` 项目的 `manager` 服务，数据库、Redis 和原版网关保持运行。Web 进程没有 Docker 权限。切换进程只从受限 Unix 套接字接收当前版本和目标版本。
- [approved.json](approved.json) 只允许已核验的版本。新增候选前，需要核对发布摘要，并在独立网络内用数据副本验证双向启动、业务数据兼容和迁移记录。管理台 0.7.7 的迁移列表为 `[1, 2]`。迁移 2 新增管理库账单归档表和索引，首次升级须从 0.7.6 开始。切换失败时允许恢复至 0.7.6 并保留已提交的归档表和迁移记录。已迁移实例只展示验证过兼容性的候选，未知迁移会阻止切换。发布新管理台不会自动变更许可目录。
- 页面显示最近一次确认的运行状态。如果在组件外手动换版，应核对实际镜像及数据库后再处理版本记录。状态与运行环境不符时，切换会被拒绝。

## 首次安装

安装包包含部署模板。请先在隔离环境验证并备份管理库、配置、加密密钥与 Caddyfile。不要将现场配置和备份提交到仓库。

1. 准备 Linux x86_64、Python 3.11 或更高版本、systemd、UFW、Docker Compose v2、Caddy、curl 和 flock。现有生产 Compose 文件应使用独立管理库，管理台镜像为本地固定标签并设置 `pull_policy: never`，容器位于固定地址。初次安装脚本要求存在站点配置副本，且入口为 `reverse_proxy manager:8098`，具体格式见 [caddy_config.py](caddy_config.py) 中的 `before`。
2. 在 `versions.py` 和 `install.sh` 中替换示例域名 `manager.example.invalid` 和 `gateway.example.invalid`。保留管理台 HTTPS 与安全 Cookie。核对 Caddy 容器名、配置路径、站点副本路径和管理台项目路径。
3. 同步调整 `versions.py`、`install.sh`、`smoke.sh` 及 systemd 服务中的示例网桥地址和容器名。管理台专用网络示例为 `172.28.90.0/28`，测试网络示例为 `172.28.91.0/28`。只允许指定 Caddy 容器访问内网版本服务。
4. 核对本机初始镜像内的程序与静态文件是否和 0.6.2 发布包一致。将 `BASE` 设置为对应镜像标签，将 `BASE_ID` 中的占位符替换为已核对的 Docker 镜像 ID 的 64 位十六进制部分。镜像 ID 与压缩包 SHA256 各自独立。运行 `bash install.sh` 需要 root 权限，保留占位符时脚本会拒绝安装。已安装实例请保留现场配置和状态，避免重复初始化。
5. 脚本校验 Caddy 配置，热加载路由并检查管理台及原版网关。请登录后回读当前版本与候选列表。排查时可用 `journalctl -u sub2api-manager-versions.service -u sub2api-manager-versions-web.service` 查看日志。

## 备份与恢复

切换前备份管理库和 Compose 配置到 `/var/lib/sub2api-manager-versions/backups/<任务 ID>/`，检查归档目录并为数据库备份写入 SHA256。切换后核对实际镜像、管理台首页、健康检查、登录接口及迁移记录。验收失败时，在迁移兼容且原镜像可用的条件下恢复先前镜像。程序不会用备份覆盖正在使用的数据库。若显示「需要运维处理」，请检查现场容器、配置、迁移记录和日志后再判断恢复方式。备份在本机保留，应另行安排容量管理及异地备份。

## 验证

- 运行 `python3 -B -m unittest -v`。设置 `MANAGER_TEST_BUNDLE` 为 0.6.2 Linux amd64 压缩包路径可追加真实发布包校验。
- 按实例实际配置调整 `smoke.sh` 后，使用 `python3 -B -c 'import versions as v; print(v.build("0.6.1", v.approved()["0.6.1"]["sha256"]))'` 构建候选镜像。以 root 运行 `bash smoke.sh`，用现有管理库副本和隔离容器验证降级、更新及验收失败恢复。脚本结束后保留仅 root 可读的测试备份目录。
