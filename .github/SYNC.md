# 个人仓库主分支同步

开发以 `shiyi-work/sub2api:main` 为基线。功能分支推到 `shiyi-log/sub2api`，向组织仓库提交 PR。组织合并后，个人仓库通过普通快进保留相同的合并提交编号。

## 一次完整的同步

1. 个人仓库的 [Sync shiyi-work main](workflows/sync-shiyi-work-main.yml) 在每小时第 11、26、41、56 分钟安排检查。GitHub 可能延迟执行。如果个人主分支已经包含组织提交，任务直接结束。
2. 当需要新审查时，只有个人主分支的首次 `schedule` 运行能生成信号。信号文件仅含两端的提交编号，名称为 `sync-review-个人提交-组织提交`。其他事件和重跑不产生信号。
3. 已登录的本机每分钟查询一次最近的定时运行。服务只接受一小时内完成、首次运行成功、仓库和分支匹配、两端提交仍然有效的信号。它使用本机 GitHub CLI 创建从 `shiyi-work:main` 到个人 `main` 的 PR，并在正文链接该次定时运行。已有 PR 会复用，人工关闭同一提交的请求后不会重复创建。
4. GitHub 自动进行审查和 CI。审查或 CI 完成事件以及后续定时运行均会重新检查。个人仓库要求目标提交上指定的 Shiyi PR Agent 返回 `success` 或 `neutral`，普通 CI 和安全检查的七个固定作业全部成功，其他检查无失败或等待。确认 PR 可合入、两端分支未改变后，GitHub 工作流才执行快进。
5. 本机在 `main` 上使用 `git fetch upstream main` 和 `git merge --ff-only upstream/main` 获取结果。先确认 `upstream` 指向组织仓库。

## 安装本机定时服务

在 macOS 普通用户的登录会话中，使用 Python 3.11 以上版本，确认 `gh` 已登录个人仓库所有者账号。仅从审查过的版本安装。

```sh
python3 -B .github/scripts/install_sync_review_agent.py
launchctl print "gui/$(id -u)/cc.shiyi.sub2api-sync-review"
```

安装程序只复制两个 Python 脚本到 `~/Library/Application Support/cc.shiyi.sub2api-sync-review/`，不会复制或上传登录凭据。启动配置不设置登录即执行。脚本更新后重新安装，避免在切换分支时执行工作树内的未审改动。

- 本机服务只创建审查请求。工作流使用内置令牌只读 PR 和检查记录，并在满足条件时快进。两者都不会批准 PR、放行 CI、强推或修改分支保护。
- 本机休眠、离线或注销时，等待本机恢复和后续有效的定时信号。检查上述目录的 `review.log` 与 `error.log`，可按运行编号核对 PR 来源。
- 分叉时保留双方提交，等待人工处理。拒绝或中断的检查须查明原因。手动运行不能替代真实定时事件的验收证据。
- 涉及工作流文件更新时，先通过个人仓库已审查的 PR 快进安装，再将包含相同历史的分支按流程合入组织仓库。
- 如需停用本机服务，执行 `launchctl bootout "gui/$(id -u)/cc.shiyi.sub2api-sync-review"`，再移除 `~/Library/LaunchAgents/cc.shiyi.sub2api-sync-review.plist`。
