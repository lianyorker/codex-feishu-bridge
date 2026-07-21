# Codex 飞书 Bridge 0.4.4 Linux 白名单配置

Worker 配置位于 `/etc/codex-feishu-bridge/worker.json`，推荐将全部业务项目放在 `/srv/codex-workspaces`：

```json
{
  "default_workspace": "all-projects",
  "workspaces": {
    "all-projects": "/srv/codex-workspaces"
  },
  "allowed_open_ids": ["ou_real_user_id"],
  "allowed_chat_ids": [],
  "allow_group_chats": false,
  "data_dir": "/var/lib/codex-feishu-worker/data",
  "codex": {
    "mode": "isolated",
    "bin": "/usr/local/bin/codex",
    "home": "/var/lib/codex-feishu-worker/codex-home",
    "sandbox": "workspace-write",
    "allow_full_access": false,
    "approval_policy": "on-request",
    "approvals_reviewer": "user",
    "auto_approve": false
  }
}
```

此示例是标准 `isolated` system service 部署和人工审批默认值。`/permissions` 可按 Session 切换人工审批、自动审查或无人值守；任务接收时固定权限快照，已排队或运行中的任务不变。标准服务必须保持 `allow_full_access=false`，不支持 Full Access；所有模式都必须保持 `auto_approve=false`。

Host Agent 使用相同 workspace 白名单，但 `codex.mode=host` 时必须删除 `codex.home`，并由拥有目标 `~/.codex`/`CODEX_HOME` 的桌面登录用户运行 Worker。系统账户 `codex-feishu-worker` 和 `ProtectHome=true` 的标准 unit 不能代替桌面用户；不要放宽整个 home。Host Worker 的任务权限以 Session 快照为准，Desktop/CLI `config.toml` 不控制飞书任务。只有宿主机设置 `codex.allow_full_access=true` 后，白名单私聊才能在 `/permissions` 中选择 Full Access；群聊不能开启。Full Access 越过 workspace 文件边界，可访问桌面用户有权访问的其他路径。Host 的 `/sessions` 仍只列 thread CWD 落在这些 workspace 内的会话，外部 thread 必须 `/fork` 后才能从飞书续写，`/release` 只保证 Bridge 停止写入并 unsubscribe，不保证 Codex `0.144.6` 立即卸载 thread。

## 准备目录

```bash
sudo install -d -m 0750 \
  -o codex-feishu-worker -g codex-feishu-worker \
  /srv/codex-workspaces
sudo cp -a /path/to/project /srv/codex-workspaces/project
sudo chown -R codex-feishu-worker:codex-feishu-worker \
  /srv/codex-workspaces/project
```

若项目保持其他 owner，使用最小 POSIX ACL：

```bash
sudo setfacl -R -m u:codex-feishu-worker:rwX /srv/codex-workspaces/project
sudo setfacl -R -d -m u:codex-feishu-worker:rwX /srv/codex-workspaces/project
```

不要把 Worker 加入 `sudo`、`wheel`、`docker`、`disk` 或项目 owner 的高权限组。

## 多 workspace

```json
{
  "default_workspace": "frontend",
  "workspaces": {
    "frontend": "/srv/codex-workspaces/frontend",
    "backend": "/srv/codex-workspaces/backend"
  }
}
```

所有路径必须已存在且可由 Worker 读写。手机只能切换这些别名。

## 用户和群聊

- `allowed_open_ids` 至少配置真实管理员/使用者。
- `allow_group_chats=true` 时必须限制 `allowed_chat_ids`。
- `allowed_chat_ids` 只限制群聊；私聊只检查 `allowed_open_ids`。
- 未精确 `@` 的群消息被忽略。
- 群内任务归原发起人，其他成员不能审批、回答选项或取消。

## 禁止范围

不要配置：

```text
/
/root
/home
/etc
/usr
/var
/var/lib/codex-feishu-worker
/etc/codex-feishu-bridge
```

`data_dir`、`codex.home`、配置文件和 workspace 不能互相包含。不要把 `/root/.codex` 或部署用户的 `~/.codex` 作为 Worker home。

systemd unit 必须保留：

```text
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/codex-feishu-worker /srv/codex-workspaces /run/codex-feishu-bridge
InaccessiblePaths=...
```

Gateway 的 `InaccessiblePaths` 显式屏蔽 workspace、Worker state/config/env；不要删掉这些条目。

## 审批与危险命令

- `on-request + user` 由飞书原发起人审批；`on-request + auto_review` 由 Codex Guardian 做风险判断，可能批准或拒绝，Bridge 的人工按钮策略不参与该内部决定。
- `never + user + workspace-write` 不等待人工，也不自动授予 sandbox escape；越界操作直接失败。
- `/permissions` 的模式按 Session 保存，并在任务接收时快照；Full Access 仅限本地授权的 Host 白名单私聊，且 workspace 不再构成文件边界。
- 文件 patch 必须完整显示且全部路径位于当前 workspace。
- command CWD 必须位于当前 workspace。
- 网络、额外文件权限、policy amendment 和 persistent/session approval 被拒绝。
- 递归删除、提权、磁盘/电源、进程终止和破坏性 Git 命令硬拒绝。

即使用户在飞书点击批准，硬拒绝命令也不会发送 `accept` 给 Codex。该保证只覆盖飞书人工审批路径；自动审查和无人值守不经过这条过滤链，`never` 仍可在 workspace 内修改或删除。

## 验证

```bash
sudo -u codex-feishu-worker test -r /srv/codex-workspaces
sudo -u codex-feishu-worker test -w /srv/codex-workspaces
sudo -u codex-feishu-gateway test ! -r /srv/codex-workspaces
sudo -u codex-feishu-gateway test ! -r /etc/codex-feishu-bridge/worker.json
sudo -u codex-feishu-worker test ! -r /etc/codex-feishu-bridge/gateway.env
```

然后验证白名单内修改、白名单外拒绝、群聊发起人绑定、危险命令拒绝、`/permissions` 三种受限模式、任务权限快照和图片强制只读。Host Full Access 另行验证本地门禁、仅白名单私聊可选及 workspace 越界风险。Worker/Gateway doctor 必须分别显示 `version=0.4.4` 和 `ipc_protocol=6`。不要用 root 常驻、`chmod 777` 或关闭 sandbox 处理权限问题。
