# Codex 飞书 Bridge 0.4.4 Windows 白名单配置

Windows 的 workspace 白名单位于：

```text
C:\ProgramData\CodexFeishuBridge\worker.json
```

它只由 `NT SERVICE\CodexFeishuWorker` 读取，Gateway service SID 不在该文件或 workspace ACL 中。

## 推荐布局

```text
C:\ProgramData\CodexFeishuWorker\workspaces\
  project-a\
  project-b\
C:\ProgramData\CodexFeishuWorker\data\
C:\ProgramData\CodexFeishuWorker\codex-home\
```

把专用项目根设为一个别名：

```json
{
  "default_workspace": "all-projects",
  "workspaces": {
    "all-projects": "C:\\ProgramData\\CodexFeishuWorker\\workspaces"
  },
  "allowed_open_ids": ["ou_real_user_id"],
  "allowed_chat_ids": [],
  "allow_group_chats": false,
  "data_dir": "C:\\ProgramData\\CodexFeishuWorker\\data",
  "codex": {
    "mode": "isolated",
    "bin": "C:\\Program Files\\Codex\\codex.exe",
    "home": "C:\\ProgramData\\CodexFeishuWorker\\codex-home",
    "sandbox": "workspace-write",
    "allow_full_access": false,
    "approval_policy": "on-request",
    "approvals_reviewer": "user",
    "auto_approve": false
  }
}
```

`codex.bin` 路径仅为布局示例，必须改成目标机真实且服务账户可执行的文件。

此示例是标准 `isolated` 服务部署和人工审批默认值。`/permissions` 可按 Session 切换人工审批、自动审查或无人值守；任务接收时固定权限快照，已排队或运行中的任务不变。标准服务必须保持 `allow_full_access=false`，不支持 Full Access；所有模式都必须保持 `auto_approve=false`。

Host Agent 使用相同 workspace 白名单，但 `codex.mode=host` 时必须删除 `codex.home`，并由拥有目标 `%USERPROFILE%\.codex`/`CODEX_HOME` 的桌面登录用户运行 Worker。Windows 虚拟服务账户不能代替桌面用户；不要给它开放整个用户目录。Host Worker 的任务权限以 Session 快照为准，Desktop/CLI `config.toml` 不控制飞书任务。只有宿主机设置 `codex.allow_full_access=true` 后，白名单私聊才能在 `/permissions` 中选择 Full Access；群聊不能开启。Full Access 越过 workspace 文件边界，可访问桌面用户有权访问的其他路径。Host 的 `/sessions` 仍只列 thread CWD 落在这些 workspace 内的会话，外部 thread 必须 `/fork` 后才能从飞书续写，`/release` 只保证 Bridge 停止写入并 unsubscribe，不保证 Codex `0.144.6` 立即卸载 thread。

## 使用外部项目目录

先确认目录已存在，再编辑 `workspaces`：

```json
{
  "workspaces": {
    "frontend": "D:\\Company\\project-frontend",
    "backend": "D:\\Company\\project-backend"
  }
}
```

然后在发布目录中按当前管理员终端二选一重新运行安装器；不要先输入 `pwsh` 或 `powershell` 切换到另一个交互 shell。

Windows PowerShell 5.1：

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1
```

PowerShell 7：

```powershell
pwsh.exe -NoProfile -ExecutionPolicy Bypass -File .\install-windows.ps1
```

安装器只向每个配置 workspace 根增加 Worker service SID 的继承 `Modify` 规则，不替换原 owner 和其他 ACL。不存在的外部目录会直接拒绝，避免在错误路径自动创建。

检查：

```powershell
icacls 'D:\Company\project-frontend'
icacls 'D:\Company\project-backend'
```

## 用户和聊天白名单

- `allowed_open_ids`：允许发起任务的飞书用户。
- `allowed_chat_ids`：只用于群聊的 Chat ID 白名单，不限制私聊。
- 开启 `allow_group_chats=true` 时，必须配置 `allowed_chat_ids`。
- 群任务审批、选项和取消只接受原发起人。

不要把 App ID、App Secret 或 IPC secret 写入 JSON。

## 禁止配置

不要将以下目录设为 workspace：

```text
C:\
C:\Windows
C:\Program Files
C:\ProgramData\CodexFeishuBridge
C:\ProgramData\CodexFeishuWorker\data
C:\ProgramData\CodexFeishuWorker\codex-home
宿主用户整个 C:\Users\<name>
```

配置文件、state 和 Codex home 与任何 workspace 重叠时，Worker 会拒绝启动。

不要：

- 给 Worker 加 Administrators；
- 给 Gateway 加 workspace ACL；
- 在标准 `isolated` Service 中设置 `allow_full_access=true` 或 `danger-full-access`，或者在任何模式设置 `auto_approve=true`；
- 把宿主 `%USERPROFILE%\.codex` 用作 `codex.home`；
- 使用机器级 `setx` 注入飞书或 provider secret。

## 审批边界

- `on-request + user` 由飞书原发起人审批；`on-request + auto_review` 由 Codex Guardian 做风险判断，可能批准或拒绝，Bridge 的人工按钮策略不参与该内部决定。
- `never + user + workspace-write` 不等待人工，也不自动授予 sandbox escape；越界操作直接失败。
- `/permissions` 的模式按 Session 保存，并在任务接收时快照；Full Access 仅限本地授权的 Host 白名单私聊，且 workspace 不再构成文件边界。
- 文件修改只有在完整 patch 可见且路径全部位于当前 workspace 时才能批准。
- command approval 的 CWD 必须位于当前 workspace。
- 额外网络/文件权限和 persistent/session approval 被拒绝。
- 飞书人工审批路径中的递归删除、提权、磁盘/电源、进程终止和破坏性 Git 命令硬拒绝；自动审查和无人值守不经过这条过滤链。

白名单不是宿主管理授权。即使目录在 workspace 内，任务仍受 Codex sandbox、Bridge 审批策略和 Worker OS ACL 同时限制。

## 验证

1. Worker doctor 输出 `role=worker version=0.4.4`。
2. Gateway doctor 输出 `worker_version=0.4.4 ipc_protocol=6`。
3. 请求读取/修改白名单内文件，按策略正常执行或展示审批。
4. 请求访问白名单外文件，直接拒绝。
5. `/permissions` 验证三种受限模式、任务权限快照和图片强制只读；人工审批模式请求递归删除 workspace，直接拒绝且无可批准按钮。
6. Host 另行验证：未设置 `allow_full_access` 时没有 Full Access；本地授权后仅白名单私聊可选，并确认其 workspace 越界风险。
7. `NT SERVICE\CodexFeishuGateway` 无法读取 workspace 和 `worker.json`。
8. 宿主用户原有 `.codex` 未修改。
