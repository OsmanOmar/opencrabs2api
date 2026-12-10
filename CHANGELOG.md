# 更新日志

本文件记录本网关的 notable changes。详细证据、复测记录与逐项核对见 [验证记录](docs/verification.md)，早期上游拒绝问题的诊断过程见 [维护者诊断报告](docs/upstream-access-report.md)。

## [Unreleased]

### 新增

- 网关可托管 Codex 远程模型目录：配置 `models.codex_catalog_file` 指向 Codex ModelsResponse JSON 后，带 `client_version` 的 `GET /v1/models` 请求原样返回该文件（校验 slug 唯一非空且含 instructions）；未配置或文件无效时合成满足必填字段的最小目录（跳过语音模型），普通客户端的 OpenAI 列表格式不变。Codex 侧删去 `model_catalog_json`、改用 `model_catalog_url`（命令认证下也可走默认发现路径）后由网关集中维护目录。

## [2026-12-09]

### 变更

- **对齐 OpenCrabs v0.6.2**（`87f84a3`）：发往上游的 User-Agent 改为 `OpenCrabs/0.6.2` 并接通 `upstream_user_agent` 配置覆盖。官方客户端自 0.6.1 起在 Chat 路由改发 `combo`（#3203），但代理目录仍只发布 `deepseek-v4.1-flash` 别名且 Messages/Responses 拒绝裸 `combo`（实测），故默认模型与别名目标保持 `deepseek-v4.1-flash`，`combo` 成为解析到 `default_model` 的内置名称。安装申请补齐官方 acquire 的第三个阶段：同 ID reissue 仍被 409 拒绝时才持久化新 ID 再申请。内置模型窗口仍为 200k。
- **从参考项目 opencode2api v1.5.2 选择性移植适用部分**（源码已更新至 `fc7744a` 及 #198 `2e938ef`）：Responses 相邻 assistant 项合并为一轮、SSE 累计帧界限（16 MiB）、媒体恢复保留最近 HTTP 响应、Retry-After 值校验、Chat 折叠超 64 MiB 显式报错、opt-in 轮转日志文件（`logging.file_path`）。未移植部分（Zen 匿名流续写、free-tier shaping、ForwardStream 重写、别名系统替换）及原因见验证记录。
- **适配残留排查**：删除两个 Zen 专属输出预算下限（64 与 16；实测上游接受 `max_tokens=1`，转换现原样保留预算）与无生产调用方的适配代码（commentary 续写、rotation stream、工具改名 machinery、SystemOne、`ForcedEffort`、Responses 目标请求编码器及 `tool_result` 特判）。上游把工具前缀改为 `mcp_` 是 Zen 闸门专属理由、不采纳，保留内嵌标记 `clint_`。
- Termux 部署脚本补回设备侧验证过的 TLS 证书环境变量（`SSL_CERT_FILE`/`SSL_CERT_DIR`）。

### 仓库

- 清理研究归档、构建产物与测试状态；修复 Termux 示例配置与状态脚本中硬编码的真实 API Key（改为占位符与运行时 `-print-key`）。
- 首次发布到 GitHub：`OsmanOmar/opencrabs2api`。

## [2026-11-22]

### 修复

- **上游 403 `client_required` 已解决**：根因是按客户端 User-Agent 前缀实施的接入限制（`claude-cli/*`、`opencrabs2api/*` 被拒），不是 token 被撤销。网关改为丢弃 `anthropic-*`、`x-stainless-*`、`x-claude-code-*`、`user-agent` 等第三方请求头，发往上游的指纹严格对齐官方原生客户端。2026-11-24 复测 Messages 与 Responses 均恢复 200。

## [2026-11-11]

### 新增

- 网关初版形态：默认按客户端协议原生转发 Messages/Responses/Chat，保留工具定义、thinking、beta 字段与原始错误；复用本机 OpenCrabs 安装凭证，无需账号登录，不需要 Node.js/Python/数据库。
- Claude Code 2.1.322 实测通过读文件、编辑并运行测试、并行工具、错误恢复、连续会话、MCP、图片读取与 JSON Schema 输出；Messages/Responses 的 JSON、SSE 与工具循环均有真实成功记录。

### 已知限制（当时状态）

- Chat 路由遇到上游容量错误；`count_tokens` 上游返回 404（截至 2026-12-09 仍未实现）。
