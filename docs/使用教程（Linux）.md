# Codex Feishu Bridge 0.4.4 Linux 使用教程

Linux 标准隔离部署以不同 OS 账户运行两个 systemd 服务：

| 服务 | 用户 | 进程组 |
|---|---|---|
| `codex-feishu-worker.service` | `codex-feishu-worker` | `codex-feishu-ipc`，附加私有组 `codex-feishu-worker` |
| `codex-feishu-gateway.service` | `codex-feishu-gateway` | `codex-feishu-ipc` |

唯一共享能力是 `/run/codex-feishu-bridge/worker.sock`。Gateway 通过 `worker.ready` 确认 Worker 后才连接飞书。

## 安装前检查

1. 使用带 systemd 的 amd64 或 arm64 Linux。
2. 以 root 执行安装阶段，但常驻服务不得使用 root。
3. 停止旧 `codex-feishu-bridge.service`。
4. 确保 `/usr/local/bin/codex` 或配置的绝对 `codex.bin` 可由 Worker 账户执行。
5. 校验发布包 SHA256。

```bash
./codex-feishu-worker -version
./codex-feishu-gateway -version
```

必须输出：

```text
codex-feishu-worker 0.4.4
codex-feishu-gateway 0.4.4
```

## 首次安装

在解压后的发布目录执行：

```bash
sudo bash ./install-linux.sh
```

安装器创建：

```text
/usr/local/bin/codex-feishu-worker
/usr/local/bin/codex-feishu-gateway
/etc/codex-feishu-bridge/worker.json
/etc/codex-feishu-bridge/worker.env
/etc/codex-feishu-bridge/gateway.env
/var/lib/codex-feishu-worker/data
/var/lib/codex-feishu-worker/codex-home
/srv/codex-workspaces
/etc/systemd/system/codex-feishu-worker.service
/etc/systemd/system/codex-feishu-gateway.service
```

它还创建 `codex-feishu-worker`、`codex-feishu-gateway` 和唯一共享组 `codex-feishu-ipc`。如果账户属于 `sudo`、`wheel`、`docker`、`disk` 或其他附加组，安装器会拒绝。

首次安装不会自动启动服务，`gateway.env` 中的飞书凭据为空。

## 编辑配置

```bash
sudo editor /etc/codex-feishu-bridge/worker.json
sudo editor /etc/codex-feishu-bridge/gateway.env
sudo editor /etc/codex-feishu-bridge/worker.env
```

`worker.json` 默认使用：

```text
workspace: /srv/codex-workspaces
data_dir: /var/lib/codex-feishu-worker/data
codex.mode: isolated
codex.home: /var/lib/codex-feishu-worker/codex-home
codex.allow_full_access: false
codex.approval_policy: on-request
codex.approvals_reviewer: user
```

至少填写真实 `allowed_open_ids`，按需启用群聊，并把 `codex.bin` 设为 Worker 可执行路径。

默认组合是飞书人工审批。安装后可用 `/permissions` 按 Session 切换人工审批、自动审查或无人值守；任务接收时固定权限快照，运行中任务不变。标准 `isolated` system service 必须保持 `allow_full_access=false`，不能使用 Full Access。所有模式都保持 `auto_approve=false`。

Linux 使用独立飞书应用时，必须使用该应用事件中的用户 Open ID 和群 Chat ID，不能复制 Windows 或另一应用的值：

```json
{
  "allowed_open_ids": [
    "ou_linux_app_user"
  ],
  "allowed_chat_ids": [
    "oc_linux_app_group"
  ],
  "allow_group_chats": true
}
```

`0.4.4` 只读取 `/etc/codex-feishu-bridge/worker.json`，不读取旧版 `config.json`。修改白名单后按顺序重启：

```bash
sudo systemctl stop codex-feishu-gateway.service
sudo systemctl restart codex-feishu-worker.service
sudo systemctl start codex-feishu-gateway.service
```

`gateway.env` 只允许：

```text
FEISHU_APP_ID=cli_xxxxxxxxxxxxxxxx
FEISHU_APP_SECRET=replace_me
CFB_IPC_SECRET=<保留安装器生成值>
```

`worker.env` 保留同一个 `CFB_IPC_SECRET`，可追加 Codex/provider 环境变量。禁止 `FEISHU_*`、`CODEX_HOME` 和 `CFB_PIPE_SDDL`。

编辑后再次验证并安装 unit：

```bash
sudo bash ./install-linux.sh
```

## 准备 Codex 与项目

Bridge 不运行 `codex login`，不要求特定 provider。管理员自行把配置放到 `/var/lib/codex-feishu-worker/codex-home`，或把环境型配置放到 `worker.env`。

项目统一放在：

```bash
sudo install -d -m 0750 -o codex-feishu-worker -g codex-feishu-worker /srv/codex-workspaces
sudo cp -a /path/to/project /srv/codex-workspaces/project
sudo chown -R codex-feishu-worker:codex-feishu-worker /srv/codex-workspaces/project
```

如果项目必须保持其他 owner，使用最小 ACL/组权限给 Worker 读写；不要把 Worker 加入项目 owner 的高权限组。

检查：

```bash
sudo -u codex-feishu-worker test -r /srv/codex-workspaces
sudo -u codex-feishu-worker test -w /srv/codex-workspaces
sudo -u codex-feishu-worker /usr/local/bin/codex --version
```

## Host Agent 模式

上述 systemd system service 流程默认使用 `codex.mode=isolated`。需要让飞书读取桌面用户已有的 CLI/Desktop 会话时，Host Worker 使用：

```json
{
  "codex": {
    "mode": "host",
    "bin": "codex",
    "sandbox": "workspace-write",
    "allow_full_access": false,
    "approval_policy": "on-request",
    "approvals_reviewer": "user",
    "auto_approve": false
  }
}
```

- `host` 必须省略 `codex.home`。Worker 优先继承桌面用户进程的 `CODEX_HOME`，未设置时使用该运行用户的 `~/.codex`。
- Host Worker 必须由拥有目标 Codex 目录的桌面登录用户运行，可使用前台进程或该用户的 user service。系统账户 `codex-feishu-worker` 与桌面用户不是同一身份，且标准 unit 的 `ProtectHome=true` 会阻止读取用户 home。
- 不要把桌面用户 home 开放给系统账户，也不要以 root 常驻。Host 配置应使用独立 `data_dir`，与宿主 `CODEX_HOME`、workspace 和隔离 Worker 数据分开。
- 若 Gateway 保持 system service，IPC socket 的 owner/group/mode 必须精确允许 Host Worker 用户和 Gateway 访问；不要用 `chmod 777`。

Host Worker 显式传递任务接收时快照的审批与 sandbox 设置，宿主 Desktop/CLI 的 `config.toml` 不控制飞书任务。使用 `/permissions` 可按 Session 在人工审批、自动审查和无人值守间切换，无需重启 Worker。要让白名单私聊额外显示 Full Access，必须在宿主机把 `allow_full_access` 改为 `true`；群聊不能开启。Full Access 可读写桌面用户有权访问的 workspace 外路径，workspace 白名单不再是文件边界。

Host Agent 可读取允许 workspace 内已落盘的 thread，但当前 Codex 没有跨进程 attach 外部活动 turn 的接口。`notLoaded` 不在 `/sessions` 中展示，仅在 `/status` 诊断中表示 Host Agent 未持有该 thread，不能判断另一个 CLI/Desktop 进程是否仍在运行或卡住。

飞书使用 `/sessions [页码]` 和 `/session <序号|thread ID>` 查看经 `thread/read` 验证且位于 workspace 白名单内的宿主会话；列表以 `[可续写]`、执行中/等待交互状态或 `[只读]` 标记，切换后其他 thread 的任务继续后台运行。`/tasks [active|all] [页码]` 打开以会话名称和请求摘要组织的任务中心卡片，内部 `queued` 状态显示“启动中”，卡片可直接查看状态、切换会话或取消任务；最近打开的卡片会在任务启动、等待交互、恢复和结束时原位刷新状态与按钮，按钮点击时重新读取 Store。`/task <序号|task ID>`、`/status <序号|task ID>`、`/cancel <序号|task ID>` 均支持最近一次 `/tasks` 当前页序号或 task ID；数字序号固定绑定该页 task ID 顺序且仅有效 10 分钟，状态刷新不会改变序号。多会话同时运行需将 `max_concurrent_tasks` 设为至少 `2`。Worker 重启后旧卡片映射不恢复，需重新使用 `/tasks`。外部 thread 必须 `/fork [序号|thread ID]` 后才能续写。`/permissions` 打开当前 Session 的权限卡片；切换只影响下一任务，图片任务仍强制 `read-only`。`/watch on|off|status` 只告警，不自动发送“继续”或审批；它依赖 Worker、Gateway 和 IPC 正常，不替代 systemd 进程存活监控。`/release` 在无活动任务时立即停止飞书侧写入、关闭监控并 unsubscribe，但不保证 thread 立即卸载。Codex app-server `0.144.6` 的实现会在最后订阅者退出且无 thread 活动 30 分钟后才卸载；本地需立刻继续同一上下文时建议再 fork，或确认 Host app-server 已关闭/卸载。`/status` 显示来源、托管状态和最后一个已落盘 turn，不提供外部进程实时状态。

## 运行 Worker doctor

先停止常驻服务：

```bash
sudo systemctl stop codex-feishu-gateway.service codex-feishu-worker.service
```

使用 transient systemd service，让 doctor 在真实账户、环境文件和独立 runtime directory 中运行：

```bash
sudo systemd-run --quiet --wait --pipe --collect \
  --unit=codex-feishu-worker-doctor \
  --uid=codex-feishu-worker \
  --gid=codex-feishu-ipc \
  --property=SupplementaryGroups=codex-feishu-worker \
  --property=EnvironmentFile=/etc/codex-feishu-bridge/worker.env \
  --property=Environment=HOME=/var/lib/codex-feishu-worker \
  --property=Environment=PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
  --property=WorkingDirectory=/var/lib/codex-feishu-worker \
  --property=RuntimeDirectory=codex-feishu-worker-doctor \
  --property=RuntimeDirectoryMode=0750 \
  /usr/local/bin/codex-feishu-worker \
  -config /etc/codex-feishu-bridge/worker.json \
  -ipc /run/codex-feishu-worker-doctor/worker.sock \
  -doctor
```

预期：

```text
OK role=worker version=0.4.4 codex_platform=linux codex_config=isolated ...
```

## 运行 Gateway doctor

启动 Worker，保持常驻 Gateway 停止：

```bash
sudo systemctl start codex-feishu-worker.service
sudo systemd-run --quiet --wait --pipe --collect \
  --unit=codex-feishu-gateway-doctor \
  --uid=codex-feishu-gateway \
  --gid=codex-feishu-ipc \
  --property=EnvironmentFile=/etc/codex-feishu-bridge/gateway.env \
  --property=Environment=HOME=/nonexistent \
  --property=Environment=PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
  /usr/local/bin/codex-feishu-gateway \
  -ipc /run/codex-feishu-bridge/worker.sock \
  -doctor
```

预期：

```text
OK role=gateway version=0.4.4 worker_version=0.4.4 ipc_protocol=6 ...
```

Gateway doctor 退出后 Worker 保持运行并等待重连。

## 启动与日志

```bash
sudo systemctl enable --now codex-feishu-worker.service codex-feishu-gateway.service
sudo systemctl status codex-feishu-worker.service codex-feishu-gateway.service --no-pager
sudo journalctl -u codex-feishu-worker.service -u codex-feishu-gateway.service -n 200 --no-pager
```

实时日志：

```bash
sudo journalctl -u codex-feishu-worker.service -u codex-feishu-gateway.service -f -o cat
```

群聊无回复时，从群里的 `@` 候选列表精确选择机器人并发送 `/help`，再按日志分层判断：

- `sender is not allowed`：把该条日志的 `open_id` 写入 `allowed_open_ids`。
- `chat is not allowed`：把该条日志的 `chat_id` 写入 `allowed_chat_ids`。
- `feishu message handled`：事件已通过 Gateway 解析并完成 Worker 调用；先关联同一时间点的 Worker 拒绝日志，没有拒绝且仍无回复时再检查回复 API 错误。
- 两个服务完全没有新日志：查看飞书后台同一时间点的 `im.message.receive_v1` 投递记录。无记录时检查群消息权限、事件订阅、应用是否发布以及机器人是否在群内；有记录时再检查 SDK 分发、事件去重和 mention 静默过滤。

未知 ID 时可以按[完整使用教程](使用教程.md)中的受控拒绝日志流程发现。发现消息会故意不回复；取得真实值后立即替换临时值并重启两端。

## 验证 systemd 边界

```bash
sudo systemctl show codex-feishu-worker.service \
  -p User -p Group -p SupplementaryGroups -p ProtectSystem -p ProtectHome -p ReadWritePaths -p InaccessiblePaths
sudo systemctl show codex-feishu-gateway.service \
  -p User -p Group -p SupplementaryGroups -p ProtectSystem -p ProtectHome -p ReadWritePaths -p InaccessiblePaths
```

两个 unit 必须保留：

```text
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
InaccessiblePaths=...
```

跨账户检查：

```bash
sudo -u codex-feishu-gateway test ! -r /srv/codex-workspaces
sudo -u codex-feishu-gateway test ! -r /var/lib/codex-feishu-worker/data/state.json
sudo -u codex-feishu-gateway test ! -r /etc/codex-feishu-bridge/worker.json
sudo -u codex-feishu-worker test ! -r /etc/codex-feishu-bridge/gateway.env

stat -c '%A %U %G %n' \
  /etc/codex-feishu-bridge/worker.env \
  /etc/codex-feishu-bridge/gateway.env \
  /run/codex-feishu-bridge/worker.sock
```

两个 env 文件应为 root:root `0600`，socket 应为 Worker owner、`codex-feishu-ipc` group、`0660`。systemd 以 root 读取各自 `EnvironmentFile` 后降权，服务账户不能直接读取凭据文件。

## 升级

```bash
sudo systemctl stop codex-feishu-gateway.service codex-feishu-worker.service
sudo bash ./install-linux.sh
sudo systemctl start codex-feishu-worker.service codex-feishu-gateway.service
```

安装器保留已有配置、env 和 Worker 数据。升级前备份：

```bash
sudo cp -a /etc/codex-feishu-bridge /root/codex-feishu-bridge-config-backup
sudo cp -a /var/lib/codex-feishu-worker/data/state.json /root/codex-feishu-state.json
```

从 `0.3.x` 升级时先禁用旧 unit；不要同时运行旧单进程和新 Gateway/Worker。

升级到 `0.4.4` 必须同时替换 Gateway 与 Worker；IPC v6 不接受 v5 或更旧端，并新增权限卡片发送和原位更新 RPC。Worker 首次启动会把 `0.4.2` 的 state v5 迁移到 v6；更早状态继续按既有 ownership 规则处理。升级前备份 `data_dir`。

## 常见错误

| 现象 | 处理 |
|---|---|
| Worker 报 `FEISHU_*` | 从 `worker.env` 和 systemd manager environment 删除飞书变量 |
| Gateway 报 Codex 变量 | Gateway env 只保留三项允许值 |
| `permission denied` 访问项目 | 修正 `/srv/codex-workspaces` owner/ACL，不要加 sudo/docker 组 |
| Worker 找不到 Codex | 使用机器级绝对 `codex.bin`，确认 Worker 可执行 |
| Host 看不到桌面会话 | Worker 是否由正确桌面用户运行，`CODEX_HOME` 是否正确，thread CWD 是否位于配置 workspace |
| Host 状态为 `notLoaded` | 不能据此判断外部进程 live 状态；回原进程检查，或用 `/fork` 创建托管分支 |
| socket 连接失败 | 检查 Worker unit、`codex-feishu-ipc` 和两端 `CFB_IPC_SECRET` |
| `worker.ready` 前 Gateway 不连飞书 | 正常行为；查看 Worker 的 Codex initialize 错误 |
| 群聊出现 `sender is not allowed` | 使用 Linux 这套飞书应用事件中的 Open ID，不要复用 Windows 值 |
| 群聊出现 `chat is not allowed` | 使用 Linux 这套飞书应用事件中的 Chat ID，更新 `worker.json` 后重启两端 |
| 精确 `@` 后无任何新日志 | 核对飞书后台 `im.message.receive_v1` 投递记录；无记录不是 Worker 白名单问题 |

不要把 `/` 配为 workspace，不要移除 `InaccessiblePaths`，不要用 `chmod 777` 或 root 常驻来绕过。Host 模式必须切换 Worker 的运行身份，而不是放宽系统服务账户权限。
