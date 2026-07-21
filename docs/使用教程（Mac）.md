# Codex Feishu Bridge 0.4.4 macOS 使用教程

macOS 标准隔离部署使用两个 LaunchDaemon 和两个隐藏系统账户：

| LaunchDaemon | 账户 | 数据权限 |
|---|---|---|
| `com.cinlan.codex-feishu-worker` | `_codex_feishu_worker` | Worker 配置、状态、Codex home、workspace |
| `com.cinlan.codex-feishu-gateway` | `_codex_feishu_gateway` | 飞书长连接 |

两个账户只共享 `_codex_feishu_ipc` group，用于访问持久 socket `/Library/Application Support/CodexFeishuIPC/worker.sock`。

## 安装前检查

1. 根据 Intel/Apple Silicon 选择对应发布包。
2. 校验 SHA256。
3. 停止旧单进程 LaunchAgent/LaunchDaemon。
4. 确保 Codex CLI 位于系统账户可执行的位置；不要开放整个宿主用户目录。
5. 未签名/未公证二进制只能按组织内部测试策略处理，不要全局关闭 Gatekeeper。

```bash
./codex-feishu-worker -version
./codex-feishu-gateway -version
```

必须输出 `0.4.4` 的两个产品名。

## 首次安装

在发布目录执行：

```bash
sudo bash ./install-macos.sh
```

安装器创建：

```text
/usr/local/libexec/codex-feishu-bridge/codex-feishu-worker
/usr/local/libexec/codex-feishu-bridge/codex-feishu-gateway
/Library/Application Support/CodexFeishuBridge/worker.json
/Library/Application Support/CodexFeishuBridge/worker.env
/Library/Application Support/CodexFeishuBridge/gateway.env
/Library/Application Support/CodexFeishuWorker/data
/Library/Application Support/CodexFeishuWorker/codex-home
/Library/Application Support/CodexFeishuIPC
/Users/Shared/CodexWorkspaces
/Library/LaunchDaemons/com.cinlan.codex-feishu-worker.plist
/Library/LaunchDaemons/com.cinlan.codex-feishu-gateway.plist
```

首次运行会生成共享 `CFB_IPC_SECRET`。当飞书凭据仍为空时，只安装文件和账户，不加载 LaunchDaemon。

## 编辑配置

```bash
sudo nano '/Library/Application Support/CodexFeishuBridge/worker.json'
sudo nano '/Library/Application Support/CodexFeishuBridge/gateway.env'
sudo nano '/Library/Application Support/CodexFeishuBridge/worker.env'
```

默认 Worker 配置使用：

```text
workspace: /Users/Shared/CodexWorkspaces
data_dir: /Library/Application Support/CodexFeishuWorker/data
codex.mode: isolated
codex.home: /Library/Application Support/CodexFeishuWorker/codex-home
```

至少填写真实 `allowed_open_ids`、按需配置群聊，并把 `codex.bin` 设为系统账户可执行的绝对路径。

`gateway.env` 只允许：

```text
FEISHU_APP_ID=cli_xxxxxxxxxxxxxxxx
FEISHU_APP_SECRET=replace_me
CFB_IPC_SECRET=<保留安装器生成值>
```

`worker.env` 可加入 Worker/Codex 的 provider 环境：

```text
CFB_IPC_SECRET=<same-value>
OPENAI_API_KEY=<optional-provider-value>
```

禁止 `FEISHU_*`、`CODEX_HOME`、`CFB_PIPE_SDDL`、`HOME` 和 `PATH`。安装器把 Worker 额外环境安全转义后写入 root-only Worker plist，不传给 Gateway。

## 准备项目与 Codex

```bash
sudo cp -a /path/to/project '/Users/Shared/CodexWorkspaces/project'
sudo chown -R _codex_feishu_worker:_codex_feishu_worker \
  '/Users/Shared/CodexWorkspaces/project'
sudo chmod -R u+rwX,go-rwx '/Users/Shared/CodexWorkspaces/project'
```

如果项目需由其他用户维护，使用最小 macOS ACL 给 Worker 访问，不要把 Worker 加入 `admin`、`wheel`、`staff` 或 `_developer`。

Bridge 不执行 Codex 登录。文件型配置放在：

```text
/Library/Application Support/CodexFeishuWorker/codex-home
```

环境型配置放在 `worker.env`。不要指向宿主用户的 `~/.codex`。

## Host Agent 模式

上述 LaunchDaemon 流程默认使用 `codex.mode=isolated`。需要让飞书读取桌面用户已有的 CLI/Desktop 会话时，Host Worker 使用：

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
- Host Worker 必须由拥有目标 Codex 目录的桌面登录用户运行，可使用前台进程或该用户的 LaunchAgent。隐藏系统账户 `_codex_feishu_worker` 与桌面用户不是同一身份，不能直接读取桌面用户 `~/.codex`。
- 不要给系统账户开放用户 home 或 Full Disk Access。Host 配置应使用独立 `data_dir`，与宿主 `CODEX_HOME`、workspace 和隔离 Worker 数据分开。
- 若 Gateway 保持 LaunchDaemon，持久 socket 的 owner/group/mode 必须精确允许 Host Worker 用户和 Gateway 访问；不要使用 `chmod 777`。

默认配置为飞书人工审批。安装后可用 `/permissions` 按 Session 切换人工审批、自动审查或无人值守；任务接收时固定权限快照，运行中任务不变。标准 `isolated` LaunchDaemon 必须保持 `allow_full_access=false`，不能使用 Full Access。所有模式都保持 `auto_approve=false`。

Host Worker 显式传递任务接收时快照的审批与 sandbox 设置，宿主 Desktop/CLI 的 `config.toml` 不控制飞书任务。使用 `/permissions` 可按 Session 在人工审批、自动审查和无人值守间切换，无需重启 Worker。要让白名单私聊额外显示 Full Access，必须在宿主机把 `allow_full_access` 改为 `true`；群聊不能开启。Full Access 可读写桌面用户有权访问的 workspace 外路径，workspace 白名单不再是文件边界。

Host Agent 可读取允许 workspace 内已落盘的 thread，但当前 Codex 没有跨进程 attach 外部活动 turn 的接口。`notLoaded` 不在 `/sessions` 中展示，仅在 `/status` 诊断中表示 Host Agent 未持有该 thread，不能判断另一个 CLI/Desktop 进程是否仍在运行或卡住。

飞书使用 `/sessions [页码]` 和 `/session <序号|thread ID>` 查看经 `thread/read` 验证且位于 workspace 白名单内的宿主会话；列表以 `[可续写]`、执行中/等待交互状态或 `[只读]` 标记，切换后其他 thread 的任务继续后台运行。`/tasks [active|all] [页码]` 打开以会话名称和请求摘要组织的任务中心卡片，内部 `queued` 状态显示“启动中”，卡片可直接查看状态、切换会话或取消任务；最近打开的卡片会在任务启动、等待交互、恢复和结束时原位刷新状态与按钮，按钮点击时重新读取 Store。`/task <序号|task ID>`、`/status <序号|task ID>`、`/cancel <序号|task ID>` 均支持最近一次 `/tasks` 当前页序号或 task ID；数字序号固定绑定该页 task ID 顺序且仅有效 10 分钟，状态刷新不会改变序号。多会话同时运行需将 `max_concurrent_tasks` 设为至少 `2`。Worker 重启后旧卡片映射不恢复，需重新使用 `/tasks`。外部 thread 必须 `/fork [序号|thread ID]` 后才能续写。`/permissions` 打开当前 Session 的权限卡片；切换只影响下一任务，图片任务仍强制 `read-only`。`/watch on|off|status` 只告警，不自动发送“继续”或审批；它依赖 Worker、Gateway 和 IPC 正常，不替代 launchd 进程存活监控。`/release` 在无活动任务时立即停止飞书侧写入、关闭监控并 unsubscribe，但不保证 thread 立即卸载。Codex app-server `0.144.6` 的实现会在最后订阅者退出且无 thread 活动 30 分钟后才卸载；本地需立刻继续同一上下文时建议再 fork，或确认 Host app-server 已关闭/卸载。`/status` 显示来源、托管状态和最后一个已落盘 turn，不提供外部进程实时状态。

## 加载服务

完成配置后再次执行：

```bash
sudo bash ./install-macos.sh
```

安装器会：

- 验证账户没有特权组；
- 验证两个 IPC secret 一致；
- 以 root-only `0600` 生成包含各自最小环境的 plist；
- 先 bootstrap Worker，再 bootstrap Gateway；
- 保持 socket 目录 owner 为 Worker、group 为 `_codex_feishu_ipc`、mode `2750`。

## 查看状态

```bash
sudo launchctl print system/com.cinlan.codex-feishu-worker
sudo launchctl print system/com.cinlan.codex-feishu-gateway
ps -axo user,pid,ppid,command | grep codex-feishu
```

进程用户必须分别是 `_codex_feishu_worker` 和 `_codex_feishu_gateway`。

## Worker doctor

先卸载常驻服务：

```bash
sudo launchctl bootout system/com.cinlan.codex-feishu-gateway 2>/dev/null || true
sudo launchctl bootout system/com.cinlan.codex-feishu-worker 2>/dev/null || true
```

读取安装器生成的 IPC secret，并在空环境中以 Worker 账户运行：

```bash
worker_secret="$(sudo awk -F= '$1 == "CFB_IPC_SECRET" { print substr($0, index($0, "=") + 1) }' \
  '/Library/Application Support/CodexFeishuBridge/worker.env')"

sudo -u _codex_feishu_worker env -i \
  HOME='/Library/Application Support/CodexFeishuWorker' \
  PATH='/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin' \
  CFB_IPC_SECRET="${worker_secret}" \
  '/usr/local/libexec/codex-feishu-bridge/codex-feishu-worker' \
  -config '/Library/Application Support/CodexFeishuBridge/worker.json' \
  -ipc '/Library/Application Support/CodexFeishuIPC/doctor.sock' \
  -doctor
unset worker_secret
```

预期包含：

```text
OK role=worker version=0.4.4 codex_platform=macos codex_config=isolated ...
```

如果 Codex initialize 依赖 `worker.env` 中的额外 provider 变量，使用安装器生成的 Worker LaunchDaemon 做启动验收；不要把 secret 打印到终端。

## Gateway doctor

重新运行安装器加载两个服务，然后只卸载 Gateway：

```bash
sudo bash ./install-macos.sh
sudo launchctl bootout system/com.cinlan.codex-feishu-gateway 2>/dev/null || true
```

```bash
gateway_env='/Library/Application Support/CodexFeishuBridge/gateway.env'
app_id="$(sudo awk -F= '$1 == "FEISHU_APP_ID" { print substr($0, index($0, "=") + 1) }' "${gateway_env}")"
app_secret="$(sudo awk -F= '$1 == "FEISHU_APP_SECRET" { print substr($0, index($0, "=") + 1) }' "${gateway_env}")"
ipc_secret="$(sudo awk -F= '$1 == "CFB_IPC_SECRET" { print substr($0, index($0, "=") + 1) }' "${gateway_env}")"

sudo -u _codex_feishu_gateway env -i \
  HOME=/var/empty \
  PATH='/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin' \
  FEISHU_APP_ID="${app_id}" \
  FEISHU_APP_SECRET="${app_secret}" \
  CFB_IPC_SECRET="${ipc_secret}" \
  '/usr/local/libexec/codex-feishu-bridge/codex-feishu-gateway' \
  -ipc '/Library/Application Support/CodexFeishuIPC/worker.sock' \
  -doctor
unset app_id app_secret ipc_secret
```

预期：

```text
OK role=gateway version=0.4.4 worker_version=0.4.4 ipc_protocol=6 ...
```

doctor 后再次运行安装器恢复常驻 Gateway。

## 验证文件隔离

```bash
sudo -u _codex_feishu_gateway test ! -r '/Users/Shared/CodexWorkspaces'
sudo -u _codex_feishu_gateway test ! -r '/Library/Application Support/CodexFeishuWorker/data/state.json'
sudo -u _codex_feishu_gateway test ! -r '/Library/Application Support/CodexFeishuBridge/worker.json'
sudo -u _codex_feishu_worker test ! -r '/Library/Application Support/CodexFeishuBridge/gateway.env'

sudo stat -f '%Sp %Su %Sg %N' \
  '/Library/Application Support/CodexFeishuBridge/worker.env' \
  '/Library/Application Support/CodexFeishuBridge/gateway.env' \
  '/Library/LaunchDaemons/com.cinlan.codex-feishu-worker.plist' \
  '/Library/LaunchDaemons/com.cinlan.codex-feishu-gateway.plist' \
  '/Library/Application Support/CodexFeishuIPC/worker.sock'
```

env 和最终 plist 应为 root:wheel `0600`。socket 应为 Worker owner、`_codex_feishu_ipc` group、`0660`；socket 父目录是持久目录，不依赖重启后会清空的 `/var/run`。

## 升级

```bash
sudo launchctl bootout system/com.cinlan.codex-feishu-gateway 2>/dev/null || true
sudo launchctl bootout system/com.cinlan.codex-feishu-worker 2>/dev/null || true
sudo bash ./install-macos.sh
```

安装器保留已有 `worker.json`、两个 env 和 Worker 数据。升级前备份配置与 `data/state.json`。

从 `0.3.x` 升级时删除旧 LaunchAgent 的自动启动入口，但不要在未备份前删除旧数据。不要同时运行旧单进程和 `0.4.4` LaunchDaemon。

升级到 `0.4.4` 必须同时替换 Gateway 与 Worker。IPC v6 不兼容 v5 或更旧端，并新增权限卡片发送和原位更新 RPC。Worker 首次启动会把 `0.4.2` 的 state v5 迁移到 v6；更早状态继续按既有 ownership 规则处理。升级前备份 `data_dir`。

## 常见错误

| 现象 | 处理 |
|---|---|
| 安装后没有进程 | 首次飞书凭据为空是预期行为；编辑后重新运行安装器 |
| `reserved Worker variable` | 删除 Worker env 中的飞书、HOME/PATH 或保留变量 |
| Gateway 反复重启 | 检查 Worker 状态、IPC secret、socket owner/group/mode |
| Worker 找不到 Codex | 使用机器级绝对 `codex.bin`，不要开放宿主用户目录 |
| Host 看不到桌面会话 | Worker 是否由正确桌面用户运行，`CODEX_HOME` 是否正确，thread CWD 是否位于配置 workspace |
| Host 状态为 `notLoaded` | 不能据此判断外部进程 live 状态；回原进程检查，或用 `/fork` 创建托管分支 |
| `Operation not permitted` | 检查项目位置和最小 ACL；不要给全磁盘访问作为默认修复 |
| plist 无法加载 | 执行 `sudo plutil -lint /Library/LaunchDaemons/com.cinlan.codex-feishu-*.plist` |

隔离模式不要创建普通管理员账户代替系统账户；Host 模式则必须由目标桌面用户运行 Worker。不要全局关闭 Gatekeeper，也不要使用 `chmod 777`。
