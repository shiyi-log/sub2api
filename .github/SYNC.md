# 组织首发和个人镜像

[shiyi-work/sub2api](https://github.com/shiyi-work/sub2api) 是主仓库。[shiyi-log/sub2api](https://github.com/shiyi-log/sub2api) 接收功能分支，并镜像组织发布。个人仓库的 CI、Manager CI、Security Scan、CLA Assistant 和独立 Release 工作流保持停用，只启用 [Mirror shiyi-work main, tags and releases](workflows/sync-shiyi-work-main.yml)。

## 开发和发布顺序

1. 核实远端，拉取组织最新 main，在干净工作树快进本地 main。
2. 在 Mac 上从组织 main 创建功能分支，完成开发、测试和提交。
3. 将功能分支推送到个人仓库。
4. 从个人功能分支向组织 main 创建草稿 PR。
5. 同一候选先由独立 Codex 审查，再由 Shiyi PR Agent 和组织 CI 检查。更新候选后重新审查。
6. 检查通过后按已审提交合并到组织 main。
7. 本地 main 仅快进至实际合并提交，核实分支已合入、无人占用且没有新提交，再清理本次个人和本地功能分支。
8. 在组织仓库创建指向合并提交的标签，发布 Release 并验证公开附件。
9. 个人镜像按组织合并记录核对来源和检查结果，快进个人 main。
10. 同步组织新增标签，保留附注标签原始对象及其指向的提交。
11. 从组织已发布版本生成个人 Release，复制名称、正文、预发布状态、最新正式版本和附件，校验文件名、字节数和 SHA-256。
12. 核对三端 main、标签对象及解引用后的提交。比对两端发布元数据、下载文件与本地校验清单。

## 运行与首次安装

个人镜像每小时第 11、26、41、56 分钟安排检查，GitHub 可能延迟执行。主分支和标签可以先到达，随后才发布的 Release 会在下次检查补齐。组织状态无变化时也会复核发布资产。手动运行同一工作流可立即核验，无需开启个人 CI。

```sh
gh workflow run sync-shiyi-work-main.yml --repo shiyi-log/sub2api --ref main
```

首次启用时，旧个人 main 还没有新版工作流。先在包含组织已审合并提交的干净本地 main 上使用已登录的仓库所有者身份安装。日后如果 GitHub 内置令牌拒绝更新工作流文件，也使用此入口核对并快进。原安装入口现核对个人仓库所有者与工作流状态，快进个人 main，只启用并触发镜像工作流。标签和发布由云端镜像任务同步。

```sh
python3 -B .github/scripts/install_sync_review_agent.py
```

云端使用个人仓库内置令牌，无需长期令牌、Mac 登录会话或本机定时建单程序。旧 `cc.shiyi.sub2api-sync-review` LaunchAgent 应在切换后停用。组织 PR 的 `release-helpers` 作业运行镜像离线测试。组织 `shell` 作业在 Ubuntu 运行部署脚本验证，Apple 容器用例使用测试替身。发布前在 Mac 同步运行该作业的全部 Bash 和 sh 命令，单独记录结果，不能据此推断已运行真实 Apple 容器。Mac 上可运行以下命令。

```sh
python3 -B -m unittest discover -s .github/scripts -p 'test_*.py' -v
```

## 保护与恢复

- 固定两端仓库 ID 和 HTTPS 地址。只从个人 main 上检出的已审脚本运行，不执行组织提交内的新脚本或下载的发布文件。
- 快进前逐个检查新增主线提交对应的组织已合并 PR、个人来源、指定 App ID 6141786、该候选的组织 CI 和 Security Scan。缺失、错误或尚在执行的检查会阻止快进。组织 CI 的七个固定作业必须成功，跳过不计入成功。
- 分叉、同名标签对象不同、新增或已发布标签指向未合入提交、推送前远端变化时停止。双方已有但组织未发布的非主线历史标签（例如 manager-v0.7.1）只记录，不改写。主分支与新增标签使用一次原子普通推送，不强推，不回传个人历史标签，不删除任一仓库的历史版本。
- 只复制已发布版本。仅续传本同步器对应的草稿，已存在的不同内容或不同附件不会被覆盖。中断后先核对远端状态，再重跑同一工作流。缺少文件摘要或发布期间源版本变化时，保留草稿供核对。
- 网关负载兼容补丁的独立版本规则和源码准备步骤见 [0.2.32 补丁说明](../deploy/gateway-loadfactor-0.2.32/README.md)。个人历史上的管理台版本不反向发布到组织仓库。

## 组织发布完成条件

先创建草稿并上传所有制品，最后上传校验清单，核实后再公开。清单使用 UTF-8，每行依次为 64 位 SHA-256、两个空格和附件原名，精确覆盖清单自身以外的全部附件。建议使用 `SHA256SUMS`。也支持 `SHA256SUMS.txt`、`checksums.txt`、`checksums.sha256`，每个版本只使用一份。清单缺失、仍有附件上传或摘要不符时不发布该版本，其他就绪版本继续处理，任务最后汇总未完成项。上线后不追加或替换原附件，内容变化另发新版本。
