# Codex 飞书 Bridge 0.4.4 macOS 白名单配置

macOS 推荐 workspace 根目录为 `/Users/Shared/CodexWorkspaces`，Worker 私有数据位于 `/Library/Application Support/CodexFeishuWorker`。

```json
{
  "default_workspace": "all-projects",
  "workspaces": {
    "all-projects": "/Users/Shared/CodexWorkspaces"
  },
  "allowed_open_ids": ["ou_real_user_id"],
  "allowed_chat_ids": [],
  "allow_group_chats": false,
  "data_dir": "/Library/Application Support/CodexFeishuWorker/data",
  "codex": {
    "mode": "isolated",
    "bin": "/usr/local/bin/codex",
    "home": "/Library/Application Support/CodexFeishuWorker/codex-home",
    "sandbox": "workspace-write",
    "allow_full_access": false,
    "approval_policy": "on-request",
    "approvals_reviewer": "user",
    "auto_approve": false
  }
}
```

此示例是标准 `isolated` LaunchDaemon 部署和人工审批默认值。`/permissions` 可按 Session 切换人工审批、自动审查或无人值守；任务接收时固定权限快照，已排队或运行中的任务不变。标准服务必须保持 `allow_full_access=false`，不支持 Full Access；所有模式都必须保持 `auto_approve=false`。

Host Agent 使用相同 workspace 白名单，但 `codex.mode=host` 时必须删除 `codex.home`，并由拥有目标 `~/.codex`/`CODEX_HOME` 的桌面登录用户运行 Worker。隐藏系统账户 `_codex_feishu_worker` 不能代替桌面用户；不要给它开放整个 home 或 Full Disk Access。Host Worker 的任务权限以 Session 快照为准，Desktop/CLI `config.toml` 不控制飞书任务。只有宿主机设置 `codex.allow_full_access=true` 后，白名单私聊才能在 `/permissions` 中选择 Full Access；群聊不能开启。Full Access 越过 workspace 文件边界，可访问桌面用户有权访问的其他路径。Host 的 `/sessions` 仍只列 thread CWD 落在这些 workspace 内的会话，外部 thread 必须 `/fork` 后才能从飞书续写，`/release` 只保证 Bridge 停止写入并 unsubscribe，不保证 Codex `0.144.6` 立即卸载 thread。

## 准备项目

```bash
sudo cp -a /path/to/project '/Users/Shared/CodexWorkspaces/project'
sudo chown -R _codex_feishu_worker:_codex_feishu_worker \
  '/Users/Shared/CodexWorkspaces/project'
sudo chmod -R u+rwX,go-rwx '/Users/Shared/CodexWorkspaces/project'
```

需要其他 owner 时，使用最小 macOS ACL，不要给 `_codex_feishu_worker` 加 `admin`、`wheel`、`staff` 或 `_developer`。

多项目也可以分别映射：

```json
{
  "workspaces": {
    "ios": "/Users/Shared/CodexWorkspaces/ios",
    "backend": "/Users/Shared/CodexWorkspaces/backend"
  }
}
```

## 不要开放的目录

```text
/
/System
/Library
/Users
宿主用户整个 home
/Library/Application Support/CodexFeishuBridge
/Library/Application Support/CodexFeishuWorker
/Library/Application Support/CodexFeishuIPC
```

不要默认授予全磁盘访问。若项目位于 Desktop/Documents 等受 TCC 保护位置，优先迁移到 `/Users/Shared/CodexWorkspaces`，不要全局放宽隐私权限。

## 用户与群聊

- `allowed_open_ids` 只列出允许使用者。
- 群聊必须同时开启 `allow_group_chats` 并配置 `allowed_chat_ids`。
- `allowed_chat_ids` 不限制私聊，私聊只检查 `allowed_open_ids`。
- 群任务的审批、选项和取消绑定原发起人。

飞书凭据只在 root-only `gateway.env` 和 Gateway plist；不要写入 `worker.json`。

## 审批边界

- `on-request + user` 由飞书原发起人审批；`on-request + auto_review` 由 Codex Guardian 做风险判断，可能批准或拒绝，Bridge 的人工按钮策略不参与该内部决定。
- `never + user + workspace-write` 不等待人工，也不自动授予 sandbox escape；越界操作直接失败。
- `/permissions` 的模式按 Session 保存，并在任务接收时快照；Full Access 仅限本地授权的 Host 白名单私聊，且 workspace 不再构成文件边界。
- 仅完整可见且位于 workspace 内的 patch 可批准。
- command CWD 必须在 workspace。
- 网络、额外文件权限和 session/persistent approval 被拒绝。
- 飞书人工审批路径中的递归删除、提权、磁盘/电源、进程终止和破坏性 Git 命令硬拒绝；自动审查和无人值守不经过这条过滤链。

白名单、Codex sandbox、Bridge policy 和 `_codex_feishu_worker` 文件权限同时生效；任何一层拒绝都不能由飞书按钮绕过。

## 验证

```bash
sudo -u _codex_feishu_worker test -r '/Users/Shared/CodexWorkspaces'
sudo -u _codex_feishu_worker test -w '/Users/Shared/CodexWorkspaces'
sudo -u _codex_feishu_gateway test ! -r '/Users/Shared/CodexWorkspaces'
sudo -u _codex_feishu_gateway test ! -r '/Library/Application Support/CodexFeishuBridge/worker.json'
sudo -u _codex_feishu_worker test ! -r '/Library/Application Support/CodexFeishuBridge/gateway.env'
```

再从飞书验证：白名单内任务正常、越界请求拒绝、群成员不能操作他人任务、危险命令无批准入口、`/permissions` 三种受限模式、任务权限快照和图片强制只读。Host Full Access 另行验证本地门禁、仅白名单私聊可选及 workspace 越界风险。Worker/Gateway doctor 必须分别显示 `version=0.4.4` 和 `ipc_protocol=6`。不要用 `chmod 777`、管理员常驻或全局关闭 Gatekeeper 处理失败。
