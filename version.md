# Codex Feishu Bridge 版本记录

当前版本：`0.4.4`
发布日期：`2026-07-21`
Codex CLI 协议基线：`0.144.6`

> `0.4.4` 使用 IPC 协议 v6 和 state v6。Gateway 与 Worker 必须来自同一构建，不能与 IPC v5 或更旧版本混用。旧版单进程 `codex-feishu-bridge` 仍不受支持。

## 0.4.4

### Windows 安装兼容修复

- 修复 Windows PowerShell 5.1 legacy native argument binder 拆分 `sc.exe create/config` 的 `binPath` 引号，导致旧服务删除后无法重新创建的问题。
- 修复 legacy binder 丢弃 `sc.exe config` 最后一个空密码参数的问题；PowerShell 7 Standard/Windows 参数模式继续使用原生空参数。
- 服务 Registry `Environment` 与 DACL 改用显式申请 `SetValue + ReadPermissions + ChangePermissions` 的可写 `RegistryKey` 句柄，修复 PowerShell 7 中 `$key.SetAccessControl($acl)` 因只读句柄失败的问题。
- 新增 Windows 原生 argv 探针测试：实际经过 Windows PowerShell 5.1 参数绑定器，并在存在 `pwsh` 时覆盖 PowerShell 7 默认与 Legacy 模式；不创建真实服务、不要求管理员权限。

### Windows 教程修订

- 安装、配置同步和升级统一提供 Windows PowerShell 5.1 与 PowerShell 7 的完整非交互入口，不再要求在一个交互 Shell 中手动切换另一个 Shell。
- doctor 示例清理所有 `FEISHU_*`，并要求每次 doctor 后关闭载入密钥的管理员终端。
- 隔离验收只显示 Registry Environment 的变量名，不再把飞书/provider 值打印到屏幕；补充 state 与 `codex.home` 的回滚边界。

### 兼容性

- IPC 协议和状态格式继续使用 v6；从 `0.4.3` 升级不会再次迁移 state，现有 `worker.json`、Session、任务记录和 Codex thread 保持兼容。
- `0.4.3` 归档与 SHA256 保持不变，不原地覆盖。Windows 用户应升级到 `0.4.4`，并从同一个 `0.4.4` 包成对安装 Gateway 与 Worker。
- 正式发布运行 `release.ps1 -Version '0.4.4'` 后写入 `dist/0.4.4/`；归档名称和 SHA256 以该目录的 `SHA256SUMS` 为准。

### 正式产物

正式产物位于 `dist/0.4.4/`：

| 平台 | 文件 | SHA256 |
| --- | --- | --- |
| Windows amd64 | `codex-feishu-bridge-0.4.4-windows-amd64.zip` | `97e47331dc34d22f7e8d9dbf9dea5bb04f518ab842e380dc56d11b2c59790a6e` |
| Linux amd64 | `codex-feishu-bridge-0.4.4-linux-amd64.tar.gz` | `e7078e88113b72d40b0354c9fbb01e6a2ea0337c5523f400521e95dbc2634c90` |
| Linux arm64 | `codex-feishu-bridge-0.4.4-linux-arm64.tar.gz` | `c09cc00f390a53195a59e2fee7ff839ec658a1567fa3168aedbf25b09aaedeb9` |
| macOS Intel | `codex-feishu-bridge-0.4.4-darwin-amd64.tar.gz` | `d88320b49be14b2e416da518ca31969282a75bec576e41d767ce64d7888ac566` |
| macOS Apple Silicon | `codex-feishu-bridge-0.4.4-darwin-arm64.tar.gz` | `669ed23769dfc481e8b09a2289110feb0ac2cd02990a0204e2b5c5fa6770f50a` |

## 0.4.3

### 会话级权限卡片

- 新增 `/permissions` 交互卡片和 `/permissions <manual|auto-review|unattended|full-access>` 命令，按 `(chat,user)` Session 保存人工审批、自动审查、无人值守或 Full Access 模式。
- Worker 接收任务时快照权限模式、sandbox、`approval_policy` 和 `approvals_reviewer`；之后切换模式只影响下一项任务，已经排队、执行或等待交互的任务保持原权限。
- 人工审批使用 `workspace-write + on-request + user`；自动审查使用 `workspace-write + on-request + auto_review`；无人值守使用 `workspace-write + never + user`；Full Access 使用 `danger-full-access + never + user`。
- 图片任务继续强制 `read-only`，不读取 Session 的权限模式，也不允许命令或文件审批。

### Full Access 门禁

- 默认 `codex.allow_full_access=false`。只有 `codex.mode=host` 且宿主机在 `worker.json` 显式设置 `codex.allow_full_access=true` 并重启 Worker 后，Full Access 才能启用。
- Full Access 只向 `allowed_open_ids` 白名单用户的私聊开放；群聊卡片不显示该选项，群聊命令也会拒绝。
- Full Access 越过 workspace 文件边界，Worker 可读写宿主账户有权访问的其他路径。workspace 列表仍用于选择项目和枚举宿主会话，但不再是任务的文件安全边界。
- Desktop/CLI 的 `config.toml` 仍不控制飞书任务；本地 `allow_full_access` 是不可由飞书绕过的宿主机授权门禁，Session 选择决定后续任务使用的具体模式。

### IPC 与升级

- IPC 协议由 v5 升级到 v6，新增 `feishu.sendPermissionsCard` 与 `feishu.updatePermissionsCard`；权限切换后原位更新卡片。
- Worker 状态格式由 v5 升级到 v6，首次启动自动迁移 `0.4.2` 的 v5 状态并持久化 Session 权限模式；升级前必须备份 `data_dir`。
- Gateway 与 Worker 必须成对替换；v6 协议门禁会拒绝 v5 或更旧端。
- 正式发布运行 `release.ps1 -Version '0.4.3'` 后写入 `dist/0.4.3/`；归档名称和 SHA256 以该目录的 `SHA256SUMS` 为准。

### 正式产物

正式产物位于 `dist/0.4.3/`：

| 平台 | 文件 | SHA256 |
| --- | --- | --- |
| Windows amd64 | `codex-feishu-bridge-0.4.3-windows-amd64.zip` | `f45ed2aeadb607593eae5935c8218a51779f5d3eb0efe0aa0af50c166c1fc649` |
| Linux amd64 | `codex-feishu-bridge-0.4.3-linux-amd64.tar.gz` | `5ee5a3ea0a7b8ffca4151d7bbbed343bccaf21d1aab8c2ca145df58c0cf9ed90` |
| Linux arm64 | `codex-feishu-bridge-0.4.3-linux-arm64.tar.gz` | `c5a19e94432a44d0667d3b0d176804805394fdb607721b591b9d4cd08acd2492` |
| macOS Intel | `codex-feishu-bridge-0.4.3-darwin-amd64.tar.gz` | `b28de148295fbe8f5c84fe9e05ec9ccb81cdde3776c09e667b09c019e9887b22` |
| macOS Apple Silicon | `codex-feishu-bridge-0.4.3-darwin-arm64.tar.gz` | `cbc8768bded9d7fe327ff24cf5a4e77fce48067ae42bb1d273f1416cc1316ba0` |

## 0.4.2

### 当前修订：任务中心原位刷新

- IPC 协议由 v4 升级到 v5，新增 `feishu.updateTaskListCard`；Gateway 与 Worker 必须成对替换。
- 最近打开的任务中心卡片会在任务启动、等待交互、恢复和结束时原位刷新状态与按钮。按钮操作始终重新读取 Store，不以旧卡面状态作为授权或执行依据。
- 卡片刷新保持该页原 task ID 顺序不变；数字序号快照仅有效 10 分钟，过期后需重新使用 `/tasks`。Worker 重启后旧卡片映射不恢复，也需重新打开任务中心。

### Host Agent 与宿主会话

- 新增 `codex.mode`：默认 `isolated` 保持独立 `codex.home`；显式 `host` 共享启动用户的 `CODEX_HOME`，未设置时使用该运行用户的 `~/.codex`。
- Host Worker 必须由拥有目标 Codex 会话空间的桌面登录用户运行。Windows 虚拟服务账户、Linux 系统账户和 macOS 隐藏账户不能代替桌面用户读取其 Codex home。
- 新增 `/sessions`、`/session`、`/fork`、`/release`、`/watch`，`/status` 增加 thread 来源、控制归属、实例状态和已落盘 turn。`/sessions` 使用 `[可续写]`、执行中/等待交互状态和 `[只读]`，`notLoaded` 仅保留在 `/status` 诊断中。
- `/sessions` 不再信任 `thread/list` 的 CWD 或标题；每个候选必须通过 `thread/read` 重新授权后才可展示，避免越界 thread 元数据泄露。
- 外部 CLI/Desktop thread 只读；必须 `/fork` 创建 Host Agent 托管分支后才能从飞书续写。飞书创建的托管 thread 写入同一 Codex 会话空间。
- watchdog 只在 Worker、Gateway 和 IPC 正常时告警，不自动发送“继续”、自动恢复或自动审批，也不替代 OS 进程存活监控。

### 多会话、图文与选项

- 同一用户可在一个 thread 运行时使用 `/new`、`/project`、`/resume` 或 `/session` 切换会话，原任务继续后台运行；新增任务中心卡片 `/tasks [active|all] [页码]` 和 `/task <序号|task ID>`，卡片提供查看状态、切换会话和取消任务按钮。`/status`、`/cancel`、`/task` 均支持最近一次 `/tasks` 当前页序号或 task ID，序号快照有效 10 分钟；内部 `queued` 状态显示为“启动中”。同一 thread 保持单任务，实际并发受 `max_concurrent_tasks` 限制。
- 飞书私聊支持纯图片和“文字 + 单图”富文本；图片任务仍为只读，多图消息不派发。
- Bridge app-server 子进程启用 `default_mode_request_user_input`，Default mode 可显示枚举选项卡，不修改宿主 `config.toml`，也不强制切入 Plan mode。

### 跨进程边界

- Host Agent 使用自己的 app-server。Codex CLI `0.144.6` 没有跨进程 attach 普通 CLI/Desktop 活动 turn 的接口，不能无损实时接管外部正在运行的任务。
- `notLoaded` 只在 `/status` 诊断中说明 Host Agent 未持有该 thread，不在 `/sessions` 列表中展示，也不能用来判断外部进程正在运行、卡住或已经退出。
- `/release` 立即停止 Bridge 侧续写、关闭监控并 unsubscribe，但不保证 thread 立即卸载。Codex app-server `0.144.6` 的实现会在最后订阅者退出且无 thread 活动 30 分钟后才卸载；本地需立即续写同一上下文时建议再 fork，或确认 Host app-server 已关闭/卸载。

### 状态与 IPC

- Worker 状态格式升级到 v5；首次打开 v4 状态时迁移并持久化 per-thread ownership，无法证明唯一所有权的旧 thread 保持只读/fail closed。
- `0.4.2` 初始构建将 IPC 协议升级到 v4，保留 Worker 主动通知所需的 `feishu.sendText`，并新增任务中心卡片 RPC `feishu.sendTaskListCard`；当前修订已在此基础上升级到 v5。

### 审批模式

- 新增 `codex.approvals_reviewer=user|auto_review`，默认 `user`；`approval_policy` 允许 `untrusted|on-request|never`，`auto_approve` 仍必须为 `false`。
- 推荐组合为人工审批 `on-request + user`、自动审查 `on-request + auto_review`、无人值守 `never + user + workspace-write`。`auto_review` 由 Codex Guardian 做风险决策，可能批准或拒绝，Bridge 的人工按钮策略不参与该内部决定；无人值守不弹审批，也不授予 sandbox escape，但仍可在 workspace 内执行修改或删除。自动审查和无人值守不经过 Bridge 的飞书人工审批过滤链，启用前必须缩小 workspace 并备份未保存数据。
- `danger-full-access` 仍不受支持。Bridge 显式传递 Worker 审批和 sandbox 配置，Host 模式不会继承 Desktop/CLI `config.toml` 中的审批设置。

### 发布状态

正式产物位于 `dist/0.4.2/`：

| 平台 | 文件 | SHA256 |
| --- | --- | --- |
| Windows amd64 | `codex-feishu-bridge-0.4.2-windows-amd64.zip` | `a1d2b0721ca58d43873a5891a9661dcf3436842d67ad57f97210dbb1872eadbf` |
| Linux amd64 | `codex-feishu-bridge-0.4.2-linux-amd64.tar.gz` | `0ff1818425355e4e336dfdb62a6f8673e6ee60c4c81bd73806e936c38290f4d6` |
| Linux arm64 | `codex-feishu-bridge-0.4.2-linux-arm64.tar.gz` | `5e601662c47c20f6aefafd22c01bdffea923efe873beaf00795de8ba9d53b107` |
| macOS Intel | `codex-feishu-bridge-0.4.2-darwin-amd64.tar.gz` | `2b9586a7273a75321143a9eff6298d9fc70c70580a959c98148e568fb7577e5e` |
| macOS Apple Silicon | `codex-feishu-bridge-0.4.2-darwin-arm64.tar.gz` | `e51dbd7663108b2eaa12d2802a75dab1e7c170d8fe1a65200df2aa44a0e3dd04` |

以同目录的 `SHA256SUMS` 为机器校验源。发布 gate 已完成 Go tests、`go vet`、真实 Codex app-server 协议测试、五个平台二进制格式/架构检查、归档清单与解压一致性检查。

## 0.4.1

发布日期：`2026-07-16`

### 会话隔离与恢复

- Session 从按聊天改为按 `(chat_id, requester_open_id)` 隔离；群聊不同成员不再共享 Codex thread、当前项目或恢复列表。
- 私聊不再检查群聊 `allowed_chat_ids`；用户仍必须位于 `allowed_open_ids`。
- 群聊不同成员的任务可在 `max_concurrent_tasks` 上限内并发，同一用户作用域内仍保持串行。
- 重新提供 `/resume`、`/resume <序号>` 和飞书历史会话选择卡片；列表只显示当前用户、当前聊天、当前 workspace 最近 10 个已结束会话，选择后切换到对应 thread。
- 恢复操作会再次验证用户、聊天、workspace、任务终态和 thread 所有权，不能跨人或跨项目接管会话。

### 状态与 IPC

- Worker 状态格式升级到 v4。v3 首次迁移时只保留能唯一归属 `(chat,user,workspace)` 的 thread。
- 旧群聊多人共享的 thread、以及 v1/v2 无法证明用户归属的 thread 会 fail closed，不进入 `/resume`；任务记录仍保留，但清除无法安全归属的 `ThreadID/TurnID`。
- IPC 协议升级到 v2，新增 `feishu.sendResumeCard`；旧 Gateway/Worker 组合会被协议门禁拒绝。

### 正式产物

正式产物位于 `dist/0.4.1/`：

| 平台 | 文件 | SHA256 |
|---|---|---|
| Windows amd64 | `codex-feishu-bridge-0.4.1-windows-amd64.zip` | `3079b0816834f2e182ecbf9fc1175b779e041da60cb194b502fbd1b8f4caf770` |
| Linux amd64 | `codex-feishu-bridge-0.4.1-linux-amd64.tar.gz` | `826dc91443dc2cd2f69ba57762e8547442a742a4f2dcaa9ee22394a8e7214733` |
| Linux arm64 | `codex-feishu-bridge-0.4.1-linux-arm64.tar.gz` | `94640a53bc465c89e7ca43a4755c0de853664cb3ca80595101e2cd41560cd7dc` |
| macOS Intel | `codex-feishu-bridge-0.4.1-darwin-amd64.tar.gz` | `804ba16cf6dbbd7d972348c9222417874eb79fcf2a38694a1318d43c9c9908d9` |
| macOS Apple Silicon | `codex-feishu-bridge-0.4.1-darwin-arm64.tar.gz` | `8def6fb8fc98277804b35894c08a1f76eab684868918fdd40ec024568d955d54` |

以同目录的 `SHA256SUMS` 为机器校验源。`0.4.0` 发布目录保留，不覆盖。

### 已验证

```text
go test ./...                         PASS
go vet ./...                          PASS
TestRealAppServerInitialize           PASS
TestInstalledAppServerSchemaContract  PASS
Gateway/Worker dependency boundaries PASS
Group user/session isolation tests    PASS
Store v1/v2/v3 -> v4 migration tests  PASS
Five-platform release                 PASS
Post-release SHA256 audit             PASS
Windows package -version              PASS
```

本机真实协议 gate 使用 `codex-cli 0.144.4`。`go test -race` 未通过执行环境门禁：当前 Windows 主机缺少 `gcc`，错误为 `cgo: C compiler "gcc" not found`。

### 目标机待验收

- 从 `0.4.0` 成对升级 Gateway/Worker，并备份 Worker `data_dir` 与独立 `codex.home`。
- Windows SCM、Linux systemd、macOS launchd 下的真实账户、ACL、doctor、服务启动和重启恢复。
- 真实飞书私聊、群聊多人、`/help`、`/resume`、审批、选项、进度推送和 Gateway 重连。
- 部署方自己的 Codex provider/model 推理配置；Bridge 不执行登录或认证。

上述目标机项目完成前，状态是“`0.4.1` 已构建，可进入目标机部署验收”，不能写成所有目标机均已升级。

## 0.4.0

### 架构与隔离

- 拆分 Gateway 与 Worker：Gateway 只持有飞书凭据，Worker 只持有 Codex、provider、workspace 和运行状态。
- 两个进程仅通过受 ACL 保护的本机 IPC 通信；Windows 使用带显式 SDDL 的 named pipe，Linux/macOS 使用 `0660` Unix socket。
- IPC 增加双 nonce、HMAC-SHA256 双向认证、角色绑定、4 字节大端帧长度和 16 MiB frame 上限。
- Gateway 收到 `worker.ready` 后才连接飞书；Gateway 重启或断线不销毁 Worker、Codex thread 或任务状态。
- 安装器使用独立 OS 账户、配置目录和服务环境，不修改宿主用户的 `~/.codex`、`CODEX_HOME`、全局环境变量或 root 权限。
- Worker 必须使用独立 `codex.home`，且 `data_dir`、配置目录和 `codex.home` 均不得位于 workspace 内。

### 认证与配置

- 移除 `api.cinlan.online` 中转校验，不再要求 `CINLAN_API_KEY`。
- Bridge 不执行 `codex login`，不校验 provider，也不复制或迁移宿主 Codex 配置。
- 部署方可在 Worker 独立 `codex.home` 或 `worker.env` 中维护自己的 Codex/provider 配置；这些内容不会传给 Gateway。
- 飞书凭据只允许进入 Gateway；Worker 拒绝 `FEISHU_*`，Gateway 不接收 `CODEX_HOME` 和 provider 配置。

### 业务能力

- 支持飞书私聊连续会话，并按聊天隔离 Codex thread。
- 支持群聊精确 `@`、多用户任务归属，以及审批、选项和取消操作的原发起人绑定。
- 支持文件修改审批、命令审批和 Codex 原生 `requestUserInput` 枚举选项。
- 支持排队、执行、审批、完成、失败和取消状态的任务卡与限频进度推送。
- 支持私聊单张图片的只读分析，图片任务禁止命令和文件审批。
- 支持事件去重、同聊天串行、不同聊天并发、原子状态持久化和 Gateway 重连恢复。

### 安全修复

- `codex.sandbox` 仅允许 `read-only` 或 `workspace-write`，拒绝 `danger-full-access`。
- `approval_policy` 仅允许 `untrusted` 或 `on-request`；拒绝 `never` 和 `codex.auto_approve=true`。
- runtime workspace roots 仅声明当前任务 workspace；额外文件系统、网络和 session/persistent approval 请求均 fail closed。
- 文件审批必须展示完整 patch，且修改路径必须位于当前 workspace。
- 递归删除、磁盘或电源操作、提权、进程终止及破坏性 Git 命令由 Bridge 硬拒绝，不能通过飞书批准。
- 修复 Bridge 启动后影响宿主 Codex sandbox、配置和权限的问题：服务账户、Codex home、环境变量和文件 ACL 现已隔离。

### 平台与发布产物

正式产物位于 `dist/0.4.0/`：

| 平台 | 文件 | SHA256 |
|---|---|---|
| Windows amd64 | `codex-feishu-bridge-0.4.0-windows-amd64.zip` | `115ac5df5ef43f0f2b603ae768ff8ab37656bdd50bb92e47322bf18b9c6ce461` |
| Linux amd64 | `codex-feishu-bridge-0.4.0-linux-amd64.tar.gz` | `954046c31c68089f8662fc696af0e2a39775f66446b01b3aa997cd926014c575` |
| Linux arm64 | `codex-feishu-bridge-0.4.0-linux-arm64.tar.gz` | `9ceb9861cfd54f7bd68dde26c7385463e763fb9cec89f75c73608797606969a0` |
| macOS Intel | `codex-feishu-bridge-0.4.0-darwin-amd64.tar.gz` | `3c5e7fad164557a7068da6f8cceeee4041c18ecf80b9499174764c5218bdf238` |
| macOS Apple Silicon | `codex-feishu-bridge-0.4.0-darwin-arm64.tar.gz` | `8d0ac20365ab1c8d136603f5f76d7bac7b3f4b26cf9c339e280b9925b4842f87` |

以同目录的 `SHA256SUMS` 为机器校验源。正式包使用非混淆 `-trimpath -ldflags "-s -w"` 构建。

### 已验证

```text
go test ./...                         PASS
go vet ./...                          PASS
TestRealAppServerInitialize           PASS
TestInstalledAppServerSchemaContract  PASS
Gateway/Worker dependency boundaries PASS
Windows named pipe transport          PASS
Five-platform release                 PASS
Post-release SHA256 audit             PASS
```

同聊天并发时序测试改为确定性控制后已连续运行 50 次通过。Windows 正式包内两个二进制的版本输出均为 `0.4.0`。

### 目标机待验收

- Windows SCM、Linux systemd、macOS launchd 的真实安装、账户、ACL、服务启动和重启恢复。
- 真实飞书企业应用下的私聊、群聊多人、审批、选项、进度推送和 Gateway 重连。
- 部署方自己的 Codex provider/model 推理配置。
- `go test -race`：当前 Windows 构建环境缺少可用的 C race toolchain。
- Linux/macOS 安装脚本的原生 Bash/shellcheck 验证。

上述项目完成前，只能标记为“`0.4.0` 已构建，可进入目标机部署验收”，不能标记为“目标机已部署”。

## 升级与部署

1. 停止旧 `0.3.x` 单进程服务并备份旧配置和状态，不要删除旧数据。
2. 选择目标平台归档并校验 SHA256。
3. 按发布包安装脚本创建 Gateway/Worker 两个服务和隔离账户。
4. 重新配置 `worker.json`、`worker.env`、`gateway.env`，不要直接复制旧环境文件或宿主 `.codex`。
5. 依次完成 Worker doctor、Gateway doctor、跨账户隔离检查和飞书业务验收。

完整说明：

- [README](README.md)
- [部署提示词](部署提示词.md)
- [使用教程](docs/使用教程.md)
- [交付文档](docs/交付文档.md)
