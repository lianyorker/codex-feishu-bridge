# Codex Feishu Bridge 0.4.4 Windows 使用教程

Windows 标准隔离部署使用两个原生 Windows Service：

| 服务 | 虚拟账户 | 可访问内容 |
|---|---|---|
| `CodexFeishuGateway` | `NT SERVICE\CodexFeishuGateway` | 飞书凭据、named pipe |
| `CodexFeishuWorker` | `NT SERVICE\CodexFeishuWorker` | Worker 配置、状态、Codex home、workspace、named pipe |

安装器不使用 `setx`，不修改宿主用户 `CODEX_HOME`，也不把服务改成 root/Administrator。

## 安装前检查

1. 使用 Windows 10/11 amd64。
2. 以管理员身份打开 Windows PowerShell 5.1 或 PowerShell 7；安装器同时支持两者。
3. 停止旧 `codex-feishu-bridge` 单进程服务或计划任务。
4. 确保 Codex CLI 安装在服务账户可执行的位置。用户 `%APPDATA%` 下的私有 npm 安装不适合作为服务路径。
5. 校验发布包 SHA256，并确认解压后只有一个顶层目录。

执行版本检查：

```powershell
.\codex-feishu-gateway.exe -version
.\codex-feishu-worker.exe -version
```

必须精确输出：

```text
codex-feishu-gateway 0.4.4
codex-feishu-worker 0.4.4
```

## 首次安装

在发布目录按当前管理员终端二选一执行完整命令。不要先输入 `pwsh` 或 `powershell` 切换到另一个交互 shell。

Windows PowerShell 5.1：

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1
```

PowerShell 7：

```powershell
pwsh.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1
```

默认目录：

```text
C:\Program Files\CodexFeishuBridge\
C:\ProgramData\CodexFeishuBridge\worker.json
C:\ProgramData\CodexFeishuBridge\worker.env
C:\ProgramData\CodexFeishuBridge\gateway.env
C:\ProgramData\CodexFeishuWorker\data
C:\ProgramData\CodexFeishuWorker\codex-home
C:\ProgramData\CodexFeishuWorker\workspaces
```

首次运行会：

- 复制两个二进制；
- 创建两个虚拟服务账户和 SCM service；
- 生成共享 `CFB_IPC_SECRET`；
- 计算两个 service SID 和 named pipe SDDL；
- 为安装目录、配置、Worker 私有目录和 workspace 设置精确 ACL；
- 不自动启动服务。

若旧服务仍在运行，安装器会拒绝继续。

## 编辑配置

### Worker JSON

```powershell
notepad "$env:ProgramData\CodexFeishuBridge\worker.json"
```

默认示例把 `C:\ProgramData\CodexFeishuWorker\workspaces` 作为 `all-projects`。如需使用其他现有目录，改为绝对路径；安装器重新运行时只给 Worker service SID 增加继承的 `Modify` 权限，不替换宿主原有 ACL。

生产环境至少修改：

- `allowed_open_ids`
- 按需修改 `allowed_chat_ids` / `allow_group_chats`
- `codex.bin`，优先填写服务账户可执行的绝对路径
- workspace 映射

启用 Windows 群聊时使用当前 Windows Gateway 对应飞书应用产生的 ID：

```json
{
  "allowed_open_ids": [
    "ou_windows_app_user"
  ],
  "allowed_chat_ids": [
    "oc_windows_app_group"
  ],
  "allow_group_chats": true
}
```

不同飞书应用下同一用户的 Open ID 可能不同。不要复制 Linux、测试环境或另一飞书应用的用户/群 ID。未知 ID 时按[完整使用教程](使用教程.md)中的拒绝日志发现流程获取；真实值只写本机受保护的 `worker.json`。

修改白名单后按顺序重启：

```powershell
Stop-Service CodexFeishuGateway
Restart-Service CodexFeishuWorker
Start-Service CodexFeishuGateway
```

保持：

```json
{
  "codex": {
    "mode": "isolated",
    "sandbox": "workspace-write",
    "allow_full_access": false,
    "approval_policy": "on-request",
    "approvals_reviewer": "user",
    "auto_approve": false
  }
}
```

以上是人工审批默认值。安装后可用 `/permissions` 按 Session 切换人工审批、自动审查或无人值守；任务接收时固定权限快照，运行中任务不变。标准 `isolated` Service 必须保持 `allow_full_access=false`，不能使用 Full Access。`auto_approve` 仍必须为 `false`。

### Gateway 环境

```powershell
notepad "$env:ProgramData\CodexFeishuBridge\gateway.env"
```

只允许三项：

```text
FEISHU_APP_ID=cli_xxxxxxxxxxxxxxxx
FEISHU_APP_SECRET=replace_me
CFB_IPC_SECRET=<保留安装器生成值>
```

### Worker 环境

```powershell
notepad "$env:ProgramData\CodexFeishuBridge\worker.env"
```

保留相同 IPC secret，可按需加入 Codex/provider 环境，例如：

```text
CFB_IPC_SECRET=<same-value>
OPENAI_API_KEY=<optional-provider-value>
```

禁止加入 `FEISHU_*`、`CODEX_HOME` 和 `CFB_PIPE_SDDL`。Bridge 不执行登录或 provider 校验。

## Host Agent 模式

上述 Windows Service 流程默认且推荐使用 `codex.mode=isolated`。要让飞书读取同一台电脑上桌面 Codex 的本地会话，使用单独的 Host Agent 配置：

```json
{
  "codex": {
    "mode": "host",
    "bin": "codex.cmd",
    "sandbox": "workspace-write",
    "allow_full_access": false,
    "approval_policy": "on-request",
    "approvals_reviewer": "user",
    "auto_approve": false
  }
}
```

- `host` 必须删除 `codex.home`；Worker 优先使用桌面用户启动环境中的 `CODEX_HOME`，未设置时使用 `%USERPROFILE%\.codex`。
- Host Worker 必须由拥有该 Codex 目录的桌面登录用户运行，可使用前台进程或仅在该用户登录时运行的用户级进程管理器。
- `NT SERVICE\CodexFeishuWorker` 是虚拟服务账户，看到的不是桌面用户 `%USERPROFILE%\.codex`。不要仅修改标准服务的 `worker.json` 为 `host`，也不要给虚拟账户开放整个用户目录。
- Host 配置应使用独立 `data_dir`，不得与 `%USERPROFILE%\.codex`、配置 workspace 或标准隔离 Worker 数据重叠。
- 若 Gateway 继续作为服务运行，named pipe SDDL 必须精确允许 Host Worker 的桌面用户 SID 和 Gateway service SID；不能用 `Everyone` 或宽泛 ACL 代替。

Host Worker 会显式传递任务接收时快照的审批与 sandbox 设置，因此宿主 Desktop/CLI 的 `config.toml` 不控制飞书任务。使用 `/permissions` 可按 Session 在人工审批、自动审查和无人值守间切换，无需重启 Worker。要让白名单私聊额外显示 Full Access，必须在宿主机把 `allow_full_access` 改为 `true`；群聊不能开启。Full Access 使用 `danger-full-access + never`，可读写桌面用户有权访问的 workspace 外路径，workspace 白名单不再是文件边界。

Host Agent 可读取允许 workspace 内已落盘的 CLI/Desktop thread，但 Codex 当前没有跨进程 attach 活动 turn 的接口。`notLoaded` 不在 `/sessions` 中展示，仅在 `/status` 诊断中表示 Host Agent 未持有该 thread，不能判断原 CLI/Desktop 是否仍在运行或卡住。

飞书命令：

- `/sessions [页码]` 只列经 `thread/read` 验证且位于 workspace 白名单内的宿主 thread，并以 `[可续写]`、执行中/等待交互状态或 `[只读]` 标记；`/session <序号|thread ID>` 切换查看，其他 thread 的任务继续后台运行。
- `/tasks [active|all] [页码]` 打开以会话名称和请求摘要组织的任务中心卡片，内部 `queued` 状态显示“启动中”；卡片可直接查看状态、切换会话或取消任务。最近打开的任务中心卡片会在任务启动、等待交互、恢复和结束时原位刷新状态与按钮，按钮点击时重新读取 Store。`/task <序号|task ID>`、`/status <序号|task ID>` 和 `/cancel <序号|task ID>` 均支持最近一次 `/tasks` 当前页序号或 task ID；数字序号固定绑定该页 task ID 顺序且仅有效 10 分钟，状态刷新不会改变序号，过期后重新使用 `/tasks`。多会话同时运行需将 `max_concurrent_tasks` 设为至少 `2`。Worker 重启后旧卡片映射不恢复，也需重新打开任务中心。
- 外部 thread 直接续写会被拒绝；使用 `/fork [序号|thread ID]` 创建 Host Agent 托管分支后再发送消息。
- `/permissions` 打开当前 Session 的权限卡片；切换只影响下一任务，已排队、执行或等待交互的任务保持原权限。图片任务仍强制 `read-only`。
- `/watch on|off|status` 只告警，不自动发送“继续”或审批；它依赖 Worker、Gateway 和 IPC 正常，不替代 SCM 服务存活监控。
- `/release` 在无活动任务时立即停止飞书侧写入、关闭监控并 unsubscribe，但不保证 thread 立即卸载。Codex app-server `0.144.6` 的实现会在最后订阅者退出且无 thread 活动 30 分钟后才卸载；本地需立刻继续同一上下文时建议再 fork，或确认 Host app-server 已关闭/卸载。
- `/status` 显示来源、托管状态和最后一个已落盘 turn，不提供外部进程实时状态。

## 同步服务环境

编辑配置后必须重新执行“首次安装”中与当前管理员终端对应的完整命令。

服务的独立环境写在：

```text
HKLM\SYSTEM\CurrentControlSet\Services\CodexFeishuWorker\Environment
HKLM\SYSTEM\CurrentControlSet\Services\CodexFeishuGateway\Environment
```

Registry ACL 只允许 SYSTEM 和 Administrators。不要把 provider 变量写入 Gateway，也不要使用机器级环境变量代替。

## 运行 Worker doctor

doctor 需要独立 named pipe，且当前 PowerShell 环境不能带 `FEISHU_*`。安装器已把所需值写入 Worker service Registry：

```powershell
Stop-Service CodexFeishuGateway -ErrorAction SilentlyContinue
Stop-Service CodexFeishuWorker -ErrorAction SilentlyContinue

$entries = (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Services\CodexFeishuWorker').Environment
foreach ($entry in $entries) {
  $name, $value = $entry -split '=', 2
  Set-Item -Path "Env:$name" -Value $value
}
Get-ChildItem Env: | Where-Object Name -Like 'FEISHU_*' | Remove-Item

& "$env:ProgramFiles\CodexFeishuBridge\codex-feishu-worker.exe" `
  -config "$env:ProgramData\CodexFeishuBridge\worker.json" `
  -ipc '\\.\pipe\codex-feishu-bridge-doctor' `
  -doctor
```

预期：

```text
OK role=worker version=0.4.4 codex_platform=windows codex_config=isolated ...
```

该命令验证配置、目录 marker、named pipe listener 和 Codex app-server initialize，不验证模型认证。完成后关闭这个管理员终端，清除刚才载入的 Worker/provider 环境。

## 运行 Gateway doctor

关闭运行 Worker doctor 的 PowerShell，重新打开一个管理员 PowerShell，避免任何 Worker/provider 环境残留。然后启动 Worker，保持 Gateway service 停止：

```powershell
Start-Service CodexFeishuWorker

$entries = (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Services\CodexFeishuGateway').Environment
foreach ($entry in $entries) {
  $name, $value = $entry -split '=', 2
  Set-Item -Path "Env:$name" -Value $value
}
Remove-Item Env:CODEX_HOME, Env:OPENAI_API_KEY, Env:CODEX_ACCESS_TOKEN, Env:ANTHROPIC_API_KEY -ErrorAction SilentlyContinue

& "$env:ProgramFiles\CodexFeishuBridge\codex-feishu-gateway.exe" `
  -ipc '\\.\pipe\codex-feishu-bridge-worker' `
  -doctor
```

预期：

```text
OK role=gateway version=0.4.4 worker_version=0.4.4 ipc_protocol=6 ...
```

完成后关闭这个管理员终端，清除其中的飞书凭据；再打开新的管理员终端启动常驻服务。

## 启动与查看状态

```powershell
Start-Service CodexFeishuGateway
Get-Service CodexFeishuWorker, CodexFeishuGateway
Get-CimInstance Win32_Service -Filter "Name='CodexFeishuWorker' OR Name='CodexFeishuGateway'" |
  Select-Object Name, StartName, State, PathName
```

`StartName` 必须分别是两个不同的 `NT SERVICE\...` 账户。

查看失败退出和重启：

```powershell
sc.exe queryex CodexFeishuWorker
sc.exe queryex CodexFeishuGateway
sc.exe qfailure CodexFeishuWorker
sc.exe qfailure CodexFeishuGateway
```

## 验证隔离

```powershell
icacls "$env:ProgramData\CodexFeishuWorker"
icacls "$env:ProgramData\CodexFeishuBridge"
foreach ($service in 'CodexFeishuWorker', 'CodexFeishuGateway') {
  $entries = (Get-ItemProperty "HKLM:\SYSTEM\CurrentControlSet\Services\$service").Environment
  [pscustomobject]@{
    Service = $service
    Variables = (($entries | ForEach-Object { ($_ -split '=', 2)[0] }) -join ', ')
  }
}
```

验收结果应满足：

- Gateway service SID 不在 WorkerRoot、workspace 或 Worker 配置 ACL 中。
- Worker service SID 不在 `gateway.env` ACL 中。
- named pipe SDDL 只给 Worker 完全控制、Gateway 读写，以及 SYSTEM/Administrators 管理权。
- 宿主用户原来的 `%USERPROFILE%\.codex` 和 `CODEX_HOME` 未修改。

## 升级与回滚

升级：

```powershell
Stop-Service CodexFeishuGateway
Stop-Service CodexFeishuWorker
```

重新执行“首次安装”中与当前管理员终端对应的完整安装命令。仅当安装命令成功退出后再启动服务：

```powershell
Start-Service CodexFeishuWorker
Start-Service CodexFeishuGateway
```

安装器保留已有 `worker.json`、`worker.env`、`gateway.env` 和 Worker 数据。升级前备份整个配置目录和 Worker `data_dir`；`isolated` 还要备份独立 `codex.home`。备份必须在两个服务停止后完成。

从 `0.3.x` 升级时不要直接复制旧环境文件：先停止旧单进程，再按 `0.4.4` 的三文件边界重新配置。旧 thread 是否可继续取决于独立 `codex.home` 中的 Codex 状态；不要复制宿主 `.codex` 来强行恢复。

升级到 `0.4.4` 必须同时替换 Gateway 与 Worker；IPC v6 不接受 v5 或更旧端，并新增权限卡片发送和原位更新 RPC。Worker 首次启动会把 `0.4.2` 的 state v5 迁移到 v6；更早状态继续按既有 ownership 规则处理。升级前备份 Worker 的 `data_dir`；`isolated` 还需备份 `codex.home`，Host Agent 不复制或改写宿主 `.codex`。

回滚时先停止两个服务，再恢复同一旧版本的 Gateway、Worker 和配置。若旧版本使用较低的 state 格式，必须同时恢复升级前的整个 `data_dir`，不能让旧 Worker 打开已经迁移的新 state；`isolated` 的 Codex 数据发生版本迁移时也应恢复配套的 `codex.home` 备份。恢复完成后依次运行旧版 Worker doctor、Gateway doctor，再按 Worker -> Gateway 顺序启动。

## 常见错误

| 错误 | 处理 |
|---|---|
| 旧 `0.4.3` 包在 Windows PowerShell 5.1 下调用 `sc.exe create/config` 时 `binPath` 引号失真、服务创建失败 | 不要现场修改下载包或手工拼接 `sc.exe` 参数；升级到 `0.4.4`，校验新 SHA256 后重新安装 |
| 旧 `0.4.3` 包在 PowerShell 7 下于 `$key.SetAccessControl($acl)` 报 RegistryKey 只读错误 | 不要现场修改下载包或注册表 ACL 代码；升级到 `0.4.4`，校验新 SHA256 后重新安装 |
| `worker.env contains reserved variable` | 删除飞书、`CODEX_HOME` 或安装器保留变量 |
| `gateway.env contains unexpected variable` | Gateway 只保留三项允许变量 |
| workspace 不存在 | 先创建目录，再重新运行安装器；安装器不会隐式创建外部路径 |
| `start codex.cmd` 失败 | 改为服务账户可执行的机器级绝对路径 |
| Gateway 连接失败 | 检查 Worker 状态、两个 IPC secret 和 pipe SDDL |
| doctor 提示 pipe active | 停止常驻 Gateway/Worker，或使用独立 doctor pipe 名称 |
| Host 模式仍看不到桌面会话 | Worker 是否由正确桌面用户运行，实际 `CODEX_HOME` 是否正确，thread CWD 是否位于配置 workspace |
| Host 状态为 `notLoaded` | 不能据此判断外部进程 live 状态；回原进程检查，或用 `/fork` 创建托管分支 |
| Full Access 未显示或被拒绝 | 必须由桌面用户运行 Host Worker，并在本机 `worker.json` 设置 `codex.allow_full_access=true`；该模式只对用户白名单中的私聊开放 |
| 群聊出现 `sender is not allowed` | `allowed_open_ids` 必须使用当前 Windows 飞书应用事件中的 Open ID |
| 群聊出现 `chat is not allowed` | 将当前 Windows 飞书应用事件中的 Chat ID 写入 `allowed_chat_ids`，再按 Gateway→Worker 停止、Worker→Gateway 启动 |
| 精确 `@` 后没有任何新日志 | 在飞书后台核对同一时间点的 `im.message.receive_v1` 投递记录，不能仅凭无回复判定白名单错误 |

不要通过给虚拟账户加入 Administrators、开放宿主用户目录或关闭 sandbox 来修复。Host 模式必须切换 Worker 的运行身份，而不是放宽虚拟服务账户权限。
