# Codex Feishu Bridge

通过飞书私聊或群聊控制目标主机上的 Codex CLI。当前版本为 `0.4.4`；飞书接入和 Codex 执行使用两个进程，通过本机认证 IPC 通信，不监听公网端口。默认隔离部署使用两个 OS 账户；Host Agent 模式则让 Worker 以桌面登录用户运行，共享该用户的 Codex 会话空间。

[GitHub Releases](https://github.com/lianyorker/codex-feishu-bridge/releases) · [简版更新记录](https://github.com/lianyorker/codex-feishu-bridge/blob/main/CHANGELOG.md) · [完整版本与 SHA256](https://github.com/lianyorker/codex-feishu-bridge/blob/main/version.md)

> 当前 Gateway/Worker 使用 IPC 协议 v6，必须来自同一构建，不能与 IPC v5 或更旧版本、旧单进程 `codex-feishu-bridge` 混用。v6 新增 `feishu.sendPermissionsCard` 和 `feishu.updatePermissionsCard`，用于发送并原位更新会话权限卡片。

> `0.4.4` 使用 state v6；首次启动会自动迁移 `0.4.2` 的 state v5。升级前必须备份 Worker `data_dir`，不得手工编辑 `state.json` 绕过 ownership 校验。

Bridge 不执行 `codex login`，不校验 provider，不要求 `CINLAN_API_KEY`，也不访问 `api.cinlan.online`。`codex.mode=isolated` 使用 Worker 独立 `codex.home`；`codex.mode=host` 使用启动 Worker 的桌面用户 `CODEX_HOME`。

## 架构

```mermaid
flowchart LR
    F[飞书长连接] --> G[Gateway\n飞书凭据]
    G <-->|双 nonce + HMAC-SHA256| W[Worker\nCodex 与状态]
    W --> C[codex app-server]
    C --> P[白名单 workspace]
```

- Gateway 只依赖飞书 SDK 和 IPC，不依赖 Worker 的 `bridge/codex/config/store` 包。
- Worker 不依赖飞书 SDK，不接收任何 `FEISHU_*` 环境变量。
- Windows 使用带显式 SDDL 的 named pipe；Linux/macOS 使用 `0660` Unix socket。
- IPC 使用 4 字节大端长度前缀 JSON、16 MiB frame 上限、双向 HMAC 握手和角色绑定。
- Gateway 收到 Worker 的 `worker.ready` 确认后才连接飞书；断线后自动重连，Worker 和任务状态继续保留。

## 功能

- 私聊：会话按 `(chat_id, open_id)` 绑定 Codex thread，可连续追问；群聊白名单不限制私聊。
- 群聊：只响应精确 `@` 机器人；每个成员拥有独立 Session，任务、取消、审批、选项和历史会话选择均绑定原发起人。
- 历史会话选择：`/resume` 展示当前用户、当前聊天、当前项目最近 10 个已结束会话；点击卡片或使用 `/resume <序号>` 切换会话。
- 宿主会话：Host 模式下，`/sessions` 仅展示经 `thread/read` 验证且位于允许 workspace 内的本地 CLI/Desktop/Host Agent thread，并按 `[可续写]`、执行中/等待交互状态或 `[只读]` 标记；`/session` 可切换查看。`notLoaded` 不在会话列表中展示，只在 `/status` 诊断中说明 Host Agent 是否持有 thread。
- 后台任务：同一飞书用户可在一个 thread 运行时使用 `/new`、`/project`、`/resume` 或 `/session` 切换到其他会话；`/tasks [active|all] [页码]` 打开带会话名称和请求摘要的任务中心卡片，可直接查看状态、切换会话或取消任务。最近打开的任务中心卡片会在任务启动、等待交互、恢复和结束时原位刷新状态与按钮；按钮触发时重新读取 Store，不信任旧卡面。`/task <序号|task ID>` 切换到任务会话，`/status` 和 `/cancel` 也支持最近一次 `/tasks` 当前页的序号或 task ID；数字序号固定绑定该页 task ID 顺序且仅有效 10 分钟，状态刷新不会改变序号。实际并发数受 `max_concurrent_tasks` 限制。Worker 重启后旧卡片映射不恢复，应重新使用 `/tasks`。
- 安全接管：外部 CLI/Desktop thread 只读；必须使用 `/fork` 创建 Host Agent 托管分支后才能从飞书续写，使用 `/release` 停止 Bridge 侧续写并取消订阅。
- 监控：`/watch` 只在 Worker、Gateway 和 IPC 正常时监控 Host Agent 托管会话，并在长期无事件或系统错误时告警；不自动发送“继续”或审批，也不替代 OS 进程存活监控。
- 权限：`/permissions` 卡片按飞书会话切换人工审批、自动审查、无人值守和经宿主机授权的 Full Access；任务接收时固定权限快照，已排队或运行中的任务不随之后的切换变化。
- 审批：文件修改的人工审批必须展示完整 patch 且路径位于当前 workspace。
- 选项：Bridge 子进程在 Default mode 启用 Codex `requestUserInput`，支持 1-3 道枚举题，不会把任务切换为 Plan mode。
- 进度：任务卡展示启动中、执行、等待交互、完成、失败和取消；内部 `queued` 状态对用户显示为“启动中”，执行进度最多每 2 秒推送一次。
- 图片：私聊单张图片或“文字 + 单图”富文本可触发只读分析，最大 10 MiB；多图显式忽略。图片任务始终使用 `read-only`，不受 `/permissions` 模式影响，并禁止命令和文件审批。
- 恢复：状态原子持久化、事件去重；同一用户的不同 thread 和不同用户任务均可按 `max_concurrent_tasks` 并发，同一 thread 最多一个活动任务。

## 安全边界

1. 默认 `codex.sandbox` 只使用 `read-only` 或 `workspace-write`；`danger-full-access` 仅允许 `codex.mode=host` 且宿主机显式配置 `codex.allow_full_access=true`。
2. `approval_policy` 只允许 `untrusted`、`on-request` 或 `never`；`approvals_reviewer` 只允许 `user` 或 `auto_review`，`auto_approve` 必须为 `false`。
3. runtime workspace roots 只声明当前任务 workspace；额外文件系统、网络、session/persistent approval 一律拒绝。
4. 当请求进入飞书人工审批链时，递归删除、磁盘/电源操作、提权、进程终止和破坏性 Git 命令在 Bridge 层硬拒绝，不能通过飞书批准。
5. Gateway 无权读取 workspace、Worker 状态、Worker 配置或 Codex 配置；Worker 无权读取飞书凭据。
6. 默认 `isolated` 安装不修改宿主用户的 `~/.codex`、`CODEX_HOME`、全局环境变量或 root 权限。
7. `host` 是显式信任模式：Worker 能读取桌面用户的 Codex 配置和允许 workspace 内的历史 thread；只应在个人受控主机上启用。
8. Full Access 只对 `allowed_open_ids` 中用户的私聊开放，群聊不显示也不能通过命令开启；启用后 workspace 白名单不再构成文件读写边界，实际边界退化为 Worker 宿主账户的 OS 权限。

危险命令识别是纵深防御，不是通用 shell 证明器。真正边界仍是不同 OS 账户、最小 ACL、Codex sandbox 和 workspace 白名单。不要给服务账户 `sudo`、`wheel`、`docker`、`disk`、管理员组或系统根目录权限。

## 支持范围

| 平台 | 架构 | 服务方式 |
|---|---|---|
| Windows 10/11 | amd64 | 两个原生 Windows Service、虚拟服务账户 |
| Linux | amd64 / arm64 | 两个 systemd service、两个系统账户 |
| macOS | Intel / Apple Silicon | 两个 LaunchDaemon、两个隐藏系统账户 |

- Codex CLI 协议基线：`0.144.6`。升级 Codex 后必须重新跑协议测试和真实 app-server gate。
- 源码构建：Go 1.22 或更高版本。
- 飞书：企业自建应用、长连接接收事件。
- 标准 Windows Service/systemd/LaunchDaemon 安装默认且推荐使用 `isolated`。Host Agent 必须以拥有目标 `CODEX_HOME` 的桌面登录用户运行；Windows 虚拟服务账户不能读取该桌面用户的 `%USERPROFILE%\.codex`。

## 飞书配置

1. 创建企业自建应用并启用机器人。
2. 添加 `im:message:send_as_bot`、单聊消息读取和 `im:message:readonly` 权限。
3. 如需群聊，添加“接收群聊中 @ 机器人消息”。
4. 在“事件与回调”中选择长连接，订阅 `im.message.receive_v1` 和 `card.action.trigger`。
5. 发布应用版本并安装到企业，取得 App ID 和 App Secret。

飞书凭据只写入 Gateway 的受保护环境文件：

```text
FEISHU_APP_ID=cli_xxxxxxxxxxxxxxxx
FEISHU_APP_SECRET=replace_me
CFB_IPC_SECRET=<installer-generated-secret>
```

## 快速部署

### Windows

安装器同时支持 Windows PowerShell 5.1 和 PowerShell 7。在解压后的发布目录中打开对应的管理员终端，按当前终端二选一执行完整命令；不要先输入 `pwsh` 或 `powershell` 切换到另一个交互 shell。

Windows PowerShell 5.1：

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1
```

PowerShell 7：

```powershell
pwsh.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1
```

首次运行会创建两个服务和隔离目录，但不会启动。编辑：

```text
C:\ProgramData\CodexFeishuBridge\worker.json
C:\ProgramData\CodexFeishuBridge\gateway.env
C:\ProgramData\CodexFeishuBridge\worker.env
```

`worker.env` 可放 Worker/Codex 所需的 provider 环境变量，但禁止 `FEISHU_*`、`CODEX_HOME` 和 `CFB_PIPE_SDDL`。编辑后重新执行上面与当前管理员终端对应的完整安装命令，将环境同步到两个服务的独立 Registry `Environment`，再启动：

```powershell
Start-Service CodexFeishuWorker
Start-Service CodexFeishuGateway
```

详见 [Windows 使用教程](docs/使用教程（Windows）.md)。

### Linux

```bash
sudo bash ./install-linux.sh
sudo editor /etc/codex-feishu-bridge/worker.json
sudo editor /etc/codex-feishu-bridge/gateway.env
sudo editor /etc/codex-feishu-bridge/worker.env
sudo bash ./install-linux.sh
sudo systemctl enable --now codex-feishu-worker.service codex-feishu-gateway.service
```

账户为 `codex-feishu-worker`、`codex-feishu-gateway`，唯一共享组为 `codex-feishu-ipc`。详见 [Linux 使用教程](docs/使用教程（Linux）.md)。

### macOS

```bash
sudo bash ./install-macos.sh
sudo nano '/Library/Application Support/CodexFeishuBridge/worker.json'
sudo nano '/Library/Application Support/CodexFeishuBridge/gateway.env'
sudo nano '/Library/Application Support/CodexFeishuBridge/worker.env'
sudo bash ./install-macos.sh
```

首次凭据为空时安装器只安装文件；第二次凭据有效后才加载两个 LaunchDaemon。详见 [macOS 使用教程](docs/使用教程（Mac）.md)。

## Worker 配置

发布包内 `worker.example.json` 是平台对应示例。关键字段：

| 字段 | 规则 |
|---|---|
| `workspaces` | 已存在的绝对目录；手机只能选择这里的别名 |
| `allowed_open_ids` | 允许发起任务的飞书用户；生产环境不得为空 |
| `allowed_chat_ids` | 群聊 Chat ID 白名单；不限制私聊，开启群聊时必须配置 |
| `allow_group_chats` | 默认 `false` |
| `data_dir` | Worker 私有状态目录，必须在 workspace 外 |
| `max_concurrent_tasks` | 1-8；要让同一用户的多个 thread 同时运行，至少设为 `2` |
| `codex.mode` | `isolated`（默认）或 `host` |
| `codex.bin` | 服务账户可执行的 Codex 绝对路径最可靠 |
| `codex.home` | 仅 `isolated` 使用的独立 `CODEX_HOME`；`host` 必须省略 |
| `codex.sandbox` | `read-only`、`workspace-write`，或仅限已授权 Host 的 `danger-full-access` |
| `codex.allow_full_access` | 默认 `false`；仅 Host Worker 可设为 `true`，作为飞书 Full Access 的本地授权门禁 |
| `codex.approval_policy` | `untrusted`、`on-request` 或 `never` |
| `codex.approvals_reviewer` | `user`（默认）或 `auto_review` |
| `codex.auto_approve` | 必须为 `false` |

常用组合：

| 工作方式 | `approval_policy` | `approvals_reviewer` | `sandbox` | 行为 |
|---|---|---|---|---|
| 人工审批 | `on-request` | `user` | `workspace-write` | 审批请求发送到飞书，由原发起人决定 |
| 自动审查 | `on-request` | `auto_review` | `workspace-write` | Codex Guardian 按风险批准或拒绝，不等待 Bridge 人工按钮 |
| 无人值守 | `never` | `user` | `workspace-write` | 不弹审批；sandbox 或 workspace 边界外操作直接失败，不会自动获得权限 |
| Full Access | `never` | `user` | `danger-full-access` | 不弹审批；可越过 workspace 文件边界，仅限本地授权的 Host 白名单私聊 |

`auto_review` 不是无条件批准：Guardian 可能批准或拒绝请求，Bridge 的人工审批按钮策略不参与该内部决定。`auto_approve` 也不是无人值守开关，任何模式都必须保持 `false`。`never + user + workspace-write` 不等待人工但仍保留 workspace sandbox；Full Access 则显式取消该文件边界。

使用 `/permissions` 或 `/permissions <manual|auto-review|unattended|full-access>` 可查看或切换当前飞书会话的模式。选择结果保存在该 `(chat,user)` Session 中；Worker 接收任务时把当时模式、sandbox、审批策略和 reviewer 写入任务快照，因此切换只影响下一项任务。修改 `worker.json` 的 `allow_full_access` 后必须重启 Worker，卡片内切换模式则无需重启。自动审查、无人值守和 Full Access 不经过 Bridge 的飞书人工审批过滤链；启用前必须提交或备份未保存数据。Full Access 还能读取、修改或删除 workspace 外且 Worker 宿主账户有权访问的文件，应只短时用于个人受控 Host。

三个平台的推荐根目录：

| 平台 | workspace | state / Codex home |
|---|---|---|
| Windows | `C:\ProgramData\CodexFeishuWorker\workspaces` | `C:\ProgramData\CodexFeishuWorker` |
| Linux | `/srv/codex-workspaces` | `/var/lib/codex-feishu-worker` |
| macOS | `/Users/Shared/CodexWorkspaces` | `/Library/Application Support/CodexFeishuWorker` |

`isolated` 下配置、`data_dir` 和 `codex.home` 必须在所有 workspace 外。`host` 下 `data_dir` 仍必须与 workspace 和宿主 `CODEX_HOME` 隔离。不要把 `/`、`C:\`、`/root`、用户主目录或系统配置目录设为 workspace。

## Codex 配置

Bridge 只启动 `codex app-server --stdio`，不会替用户认证。两种模式：

- `isolated`：默认模式。文件配置写入独立 `codex.home`，Bridge 不读取、复制、迁移或修改宿主账户的 Codex 配置。
- `host`：省略 `codex.home`；Worker 优先使用启动环境的 `CODEX_HOME`，未设置时使用当前运行用户的 `~/.codex`。Worker 必须以拥有该目录的桌面登录用户运行，不能使用 Windows 虚拟服务账户或另一系统账户代替。
- 环境型 provider 配置写入 `worker.env`，只传给 Worker/Codex，不传给 Gateway。
- `CFB_IPC_SECRET` 由安装器生成，两个服务必须一致；它不会传给 app-server。
- 运行 Worker 的账户必须能执行 `codex.bin`。不要通过放宽整个宿主用户目录权限让服务账户伪装 Host 模式。

无论 `isolated` 还是 `host`，Bridge 都会显式传递任务接收时快照的 sandbox、`approval_policy` 与 `approvals_reviewer`。因此 Host 模式下 Desktop/CLI 的 `config.toml` 审批设置不会控制飞书任务；`worker.json` 定义初始默认值和 Full Access 本地门禁，日常模式可由每个飞书 Session 使用 `/permissions` 独立切换，无需重启 Worker。

Host Agent 拥有自己的 app-server。它可读取同一 `CODEX_HOME` 中已落盘且位于配置 workspace 范围内的 thread，飞书创建的托管 thread 也会写回同一会话空间。Codex CLI `0.144.x` 没有跨进程 attach 外部活动 turn 的控制通道，因此普通 CLI/Desktop 正在运行的 thread 不能被 Host Agent 无损实时接管；`thread.status=notLoaded` 只在 `/status` 诊断中展示，也不能判断另一个进程是否卡住或仍在运行。Bridge 采用显式 `/fork` 和 `/release`，避免两个进程同时写同一 thread。

Bridge 启动自己的 app-server 时会传入 `--enable default_mode_request_user_input`，只影响 Bridge 子进程，不修改 Host 用户的 `config.toml`，也不改变 Desktop/CLI 的默认模式。

`/release` 会立即禁止 Bridge 继续写当前 thread、关闭监控，并向 Host app-server 发送 unsubscribe；它不保证 thread 立即变成另一个 CLI/Desktop 可接管的 `notLoaded`。Codex app-server `0.144.6` 的实现会在最后订阅者退出且无 thread 活动 30 分钟后才卸载。需要立刻回本地继续同一上下文时，优先从已落盘 thread 再 fork；或者先确认 Host app-server 已关闭或该 thread 已卸载。

## 验证

发布二进制必须精确输出：

```text
codex-feishu-gateway 0.4.4
codex-feishu-worker 0.4.4
```

Worker doctor 验证配置、隔离目录、IPC listener 和 app-server initialize；Gateway doctor 必须连接已运行且 ready 的 Worker。预期分别包含：

```text
OK role=worker version=0.4.4 ... codex_config=isolated ...
OK role=gateway version=0.4.4 worker_version=0.4.4 ipc_protocol=6 ...
```

平台命令见对应教程。完整验收至少覆盖：私聊连续会话、`/resume`、任务中心卡片及序号操作、群聊多人 Session 隔离、`/permissions` 三种受限模式、权限任务快照、命令/文件审批、选项卡、只读图片、进度更新、Gateway 重连和跨账户文件拒绝。Host 模式还需覆盖 Full Access 本地门禁与私聊限制、`/sessions` 状态标记、`/session`、外部会话拒绝直接续写、`/fork` 后续写、`/watch` 只告警以及 `/release` 后停止飞书侧写入。

## 构建与发布

```powershell
$env:GOCACHE = Join-Path (Get-Location) '.tmp\go-build'
.\build.ps1 -OutputDir .\bin -Version '0.4.4'
.\release.ps1 -Version '0.4.4'
```

发布 gate 会运行 Go tests、`go vet`、Gateway/Worker 依赖图检查、真实 Codex app-server 初始化和 schema 契约测试，并校验五个平台的 PE/ELF/Mach-O、双二进制、归档精确文件清单与 SHA256。`-UseGarble` 仅为可选构建方式，不是交付要求；主机安全软件删除混淆产物时不得通过关闭防护绕过。

正式产物由 `release.ps1` 生成到 `dist/0.4.4/`。归档名称和哈希以该目录的 `SHA256SUMS` 为唯一校验源；文件缺失或哈希不一致时停止部署。不要使用项目根目录残留的旧 `codex-feishu-bridge.exe`。

## 文档

- [版本记录](https://github.com/lianyorker/codex-feishu-bridge/blob/main/version.md)
- [部署提示词](https://github.com/lianyorker/codex-feishu-bridge/blob/main/部署提示词.md)
- [完整使用教程](docs/使用教程.md)
- [Windows 使用教程](docs/使用教程（Windows）.md)
- [Linux 使用教程](docs/使用教程（Linux）.md)
- [macOS 使用教程](docs/使用教程（Mac）.md)
- [交付文档](docs/交付文档.md)
