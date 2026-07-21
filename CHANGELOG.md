# Changelog

这里记录每个公开版本面向使用者的主要变化。完整兼容性说明、产物名称和 SHA256 见 [version.md](version.md)。

## 0.4.4 - 2026-07-21

- 修复 Windows PowerShell 5.1 调用 `sc.exe create/config` 时服务 ImagePath 引号失真和空密码参数丢失的问题。
- 修复 PowerShell 7 使用只读 Registry 句柄写服务环境与 DACL 失败的问题。
- 重写 Windows 安装与升级步骤，分别提供 PowerShell 5.1 和 7 的完整入口，并减少 doctor 输出中的敏感信息暴露。
- 将 Go module 迁移为独立仓库地址 `github.com/lianyorker/codex-feishu-bridge`。

## 0.4.3 - 2026-07-21

- 新增 `/permissions` 会话权限卡片：人工审批、自动审查、无人值守和 Full Access。
- 权限在任务接收时快照，已排队或运行中的任务不随之后的切换变化。
- Full Access 增加 Host 模式、本地配置、白名单私聊三重门禁；群聊禁止启用。
- IPC 和 state 升级到 v6，Gateway 与 Worker 必须成对升级。

## 0.4.2 - 2026-07-21

- 新增 Host Agent 模式，可读取宿主 Codex 会话空间，并通过 `/sessions`、`/session`、`/fork`、`/release` 和 `/watch` 管理会话。
- 新增多会话后台任务与 `/tasks` 任务中心，支持按钮查看状态、切换会话和取消任务，任务卡会原位刷新。
- 支持私聊“文字 + 单图”只读分析，以及 Default mode 的 `request_user_input` 选项卡。
- 新增人工审批、Guardian 自动审查和 workspace 内无人值守三种审批组合。

## 0.4.1 - 2026-07-16

- Session 改为按 `(chat_id, requester_open_id)` 隔离，修复群聊成员共享 thread 的问题。
- 恢复 `/resume` 和历史会话选择卡片，并增加用户、聊天、项目、任务终态和 thread 所有权校验。
- state 升级到 v4，无法证明唯一归属的旧 thread 按 fail closed 处理。

## 0.4.0 - 2026-07-15

- 将单进程拆分为 Gateway 与 Worker，通过本机认证 IPC 隔离飞书凭据和 Codex/workspace 权限。
- Windows、Linux 和 macOS 使用独立服务账户、配置目录与最小 ACL。
- 支持私聊、群聊、审批、原生选项、任务进度、取消、图片只读分析和状态恢复。
- 移除外部中转校验，不再要求 `CINLAN_API_KEY`，也不修改宿主 Codex 配置。
