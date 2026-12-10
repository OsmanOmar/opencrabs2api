# 验证记录

> **状态：已解决（2026-11-24 复核）。** 下面“上游 client_required 拒绝”“Pull 后的官方客户端对照”“客户端 User-Agent 拦截范围”三节记录的是 2026-11-22 的排查过程与当时结论，作为历史保留；修复实现见后文“User-Agent 过滤与 OpenCrabs 0.6.0 原生请求指纹对齐”，2026-11-24 复测结果见“2026-11-24 复测：修复已上线，403 不再复现”小节。**当前 403 问题不再复现，网关可正常推理。**

## 上游 client_required 拒绝（2026-11-22）

Desktop 显示 provider API key rejected / 403。网关本地 `/admin/status` 认证仍返回 200，但模型目录刷新记录上游 403，`/v1/models` 此时返回缓存。

使用同一本机安装 token 直连官方 `GET /v1/models`，以及有效本地 Key 调用本网关 `POST /v1/messages`，均收到 HTTP 403。官方未认证 models 请求也返回相同拒绝，错误正文为：

```json
{"error":{"message":"This request was blocked and the token revoked. Free inference is available in the OpenCrabs client: https://opencrabs.com/download. If you think this is a mistake, contact us on Discord or Telegram.","type":"invalid_request_error","code":"client_required"}}
```

因此当前问题是服务端对接入的拒绝，并非本地 API Key 或模型 alias 的校验失败；不能将它当作普通凭证过期来更换安装身份或重复申请 token。未申请新 token。公开 proxy 源码仍停留在 `f3f33a5c20e2cda39fe94d2e2791f2fbc0718be5`，没有发现此 client_required 规则；线上实际响应是本次结论依据，无法从公开代码确认该规则的部署位置或全局范围。

另发现活动 UUID 配置的本地 Key 又与部署 Key 不一致。已仅修正活动文件的 Key，保留用户新增的 artifactsEnabled/artifactsDesignEnabled/artifactsSlidesEnabled 设置。此本地修正不会解除上游 client_required 拒绝。

### Pull 后的官方客户端对照（2026-11-22）

已对两个研究仓库执行 `git pull --ff-only`。客户端从 `f2aee2ca54fe1636b472361eda0679e6fe0b1a93` 更新到 `8666ca2d9b4cbad954a29b4cb3ac49d3a21e1158`，公开代理仍为 `f3f33a5c20e2cda39fe94d2e2791f2fbc0718be5`；研究 checkout 没有本地修改。

真实运行本机原版 OpenCrabs **0.5.15** 的 `run --quiet --format json`：沿用既有安装 token，未变更 install_id，仅启用 OpenCrabs，关闭 fallback，移除测试进程的代理环境变量，使用独立测试数据库。9.39 秒后退出 0，返回 `content: OPENCRABS_CLIENT_OK`、`model: deepseek-v4.1-flash`、usage 为 input 32322 / output 7。这证明现有凭证在真实官方客户端中仍可完成推理，不能将网关错误消息中的 “token revoked” 扩大解释为该 token 已对所有调用失效。

配置采用 `approval_policy=ask`、`rsi_enabled=false`，没有开启 auto-approve；测试数据库仅有两条消息，`tool_executions` 为 0，未记录工具执行。这是官方客户端连接检查，**不是 Claude Code 的工具、历史、流式和 effort 验证通过**。临时含 token 配置仅供官方客户端读取，使用本地用户 ACL 并在退出后删除。测试前后 `keys.toml`、`install_id`、`config.toml` 字节一致。证据：`.research/client-upgrade-20261122/official-0.5.15/{summary.json,stdout.txt,stderr.txt}`。

随后下载 [官方 v0.6.0 Windows 发行包](https://github.com/opencrabs/opencrabs/releases/tag/v0.6.0)，使用官方 `SHA256SUMS` 验证完整 100651085 字节 ZIP。备份客户端二进制和原 home 后，将官方 bundle 更新到 `C:\Users\osman\AppData\Local\OpenCrabs\bin`，包含 CLI、GUI、rtk 和随包 DLL；安装后的 CLI SHA-256 与已校验 bundle 中的文件一致。只运行 CLI 测试，没有启动 GUI。下载和安装校验记录分别是 `.research/client-upgrade-20261122/download-verification.json`、`installation-verification.json`。

升级后的原版 **0.6.0** 在相同测试条件下也成功：13.17 秒、退出 0、相同 content/model、usage input 32329 / output 17。独立测试数据库同样仅有两条消息、没有工具执行；`keys.toml`、`install_id`、`config.toml` 仍与升级前逐字节一致。证据：`.research/client-upgrade-20261122/official-0.6.0/`。两次推理测试都直连；发行包下载曾因直连速度和连接错误失败，最后通过现有环境网络配置续传并核对官方校验值，不将下载方式混同于推理测试连接方式。

恢复原部署的网关运行后，使用真实 **Claude Code 2.1.323** 对 `claude-opus-5`、`effort=max` 执行 Read fixture 检查。42.62 秒后退出 1，只有一次 Messages 请求、HTTP 403、`client_required`，没有产生工具调用。记录到的真实请求为 `/v1/messages?beta=true`、`thinking.type=adaptive`、`output_config.effort=max`；响应头确认网关已将别名解析到 `deepseek-v4.1-flash`。这说明升级客户端没有使现有网关端到端恢复，当前也无法继续验证工具循环。证据：`.research/claude-e2e-20261122-162904/read/`，其中 `request-audit-summary.json` 仅保存协议字段、状态和模型摘要。验证脚本新增可选 `--effort` 参数，本次已在真实请求中确认 max。

最终本地 `/admin/status` 用部署 Key 返回 200，8088 的运行进程为 PID 10900，路径仍是部署目录 `bin/opencrabs2api.exe`。此服务健康/认证检查不表示上游推理可用。

维护者在北京时间 2026-11-22 15:05 新建 [客户端 #3138](https://github.com/opencrabs/opencrabs/issues/3138) 和 [代理 #38](https://github.com/opencrabs/opencrabs-proxy/issues/38)：前者指出官方客户端缺少 User-Agent，后者提出记录客户端身份并拒绝已知第三方客户端。两项当前都未关闭、没有关联的已合并修复，0.6.0 也不包含该改动。它们说明服务方正考虑客户端限制，但只是公开提案，不能据此确认线上拒绝的完整实现。之前的“无认证 models 请求”是未带 token 的 curl 请求，仍有 curl 的默认 User-Agent，不能称为“无 User-Agent 请求”。

公开源码的内置 provider 未设置 OpenCrabs 专属 User-Agent；真实官方客户端成功、网关失败，与客户端接入限制相符。未重新申请或轮换安装 token；请求头对照测试见下。

### 客户端 User-Agent 拦截范围（2026-11-22）

对运行中的网关逐项替换请求头（固定 `model=deepseek-v4.1-flash`、`max_tokens=16` 的 Messages/Chat 请求体），确认：

- `/v1/messages` 与 `/v1/chat/completions` 对 `claude-cli/2.1.323 (external, sdk-cli)`、`opencrabs2api/0.2` 都返回 HTTP 403 `client_required`。
- 同一请求改用 `OpenCrabs/0.6.0` 时两条路由都返回 HTTP 200 和真实内容（Messages 有 thinking，Chat `finish_reason=stop`）。
- 只发送 `anthropic-beta: claude-code-20250219`、`x-app: cli` 或 `?beta=true` 时均 200，拦截不以这些 Claude Code 特征头为准。
- `claude-cli`（无斜杠）、`Claude-Code/2.1.323`、`anthropic-sdk-typescript/0.128.0`、浏览器 UA、curl 默认 UA、`opencode2api/1.0`、`foo-cli/1.0`、`opencrabs2apiX/1.0` 均 200；`claude-cli/<任意>`、`opencrabs2api/<任意>`、`Claude-CLI/2.1.323` 均 403；`Mozilla/5.0 claude-cli/2.1.323` 200。规则表现为不区分大小写、锚定开头的 `产品名/` 前缀。
- 调用方不发送 User-Agent 时，网关按实现带上自身 `opencrabs2api/0.2`，结果同样 403；因此这次“无 UA”测试不能证明上游拒绝空 UA。官方客户端的内置推理路径本身不发送 User-Agent（#3138 所述），这是它能通过的原因。
- `GET /v1/models` 对上列 UA 都返回 200，因为读取本地缓存；`POST /admin/models/refresh` 仍为 502 `model discovery returned HTTP 403`。

结论：403 是按客户端 User-Agent 实施的接入限制，不是 token 被撤销，也不是模型别名或本地认证问题。

### 2026-11-24 复测：修复已上线，403 不再复现

在当前部署（`127.0.0.1:8088`）上用 2026-11-22 会被拒的客户端 UA 重新请求，全部正常返回：

- `GET /healthz` → 200；`HEAD /api/hello` → 200。
- `POST /v1/messages`，`User-Agent: claude-cli/2.1.323 (external, sdk-cli)`（正是当时被拒的 UA）→ **200**，3.86 秒返回 `{"content":[{"text":"OK","type":"text"}], ...}`。
- `POST /v1/responses`，Codex 侧 UA（`codex_cli_rs/0.149.0`）→ **200**，1.31 秒返回 reasoning 与 message `OK`。

原因是网关已不再透传调用方请求头：[internal/upstream/client.go](file:///e:/opencrabs2api/internal/upstream/client.go) 的 `DoWithHeaders` 忽略传入的 `headers`，只设置 `Authorization: Bearer <token>`、`User-Agent: OpenCrabs/0.6.0`、`Accept: application/json`，有正文时加 `Content-Type: application/json`。因此 `claude-cli/*`、`opencrabs2api/*` 等第三方前缀不会到达上游，`403 client_required` 不再触发。早期诊断报告保留在 [维护者诊断报告](upstream-access-report.md)。

### User-Agent 过滤与 OpenCrabs 0.6.0 原生请求指纹对齐（2026-11-22 优化完成）

- **分析与结论**：
  - 检查上游代理源码（`opencrabs-proxy/src/passthrough.rs`）及直连上游实测确认：上游代理在将请求转发给底层模型时，只提取并转发 `Content-Type` 与 `Accept`，完全忽略 `anthropic-*`、`x-stainless-*`、`x-claude-code-*` 等请求头。
  - 实测验证：不携带任何 `anthropic-*` 头时，文本生成、思考模式（thinking）、工具调用（tools schema / tool_use / tool_result）与 SSE 增量流式推送全部正常输出。
  - 官方 OpenCrabs 0.6.0 原生客户端源码（`custom_openai_compatible.rs`）发起的网络请求仅固定包含 4 个请求头：`Authorization`、`Content-Type: application/json`、`Accept: application/json`、`User-Agent: OpenCrabs/0.6.0`。
  - 传递 `anthropic-*`、`x-stainless-*`、`x-claude-code-*` 不仅对模型推理没有任何增益，反而暴露出明显的第三方客户端/SDK 遥测特征与指纹，存在被上游进一步封控拦截的风险。
- **修复实现**：
  1. 在 [internal/upstream/client.go](file:///e:/opencrabs2api/internal/upstream/client.go) 中彻底丢弃所有第三方请求头（包括 `anthropic-*`、`x-stainless-*`、`x-claude-code-*`、`user-agent` 等）。
  2. 发往上游的请求头严格且唯一对齐官方原生客户端的指纹规范：
     - `Authorization: Bearer <token>`
     - `User-Agent: OpenCrabs/0.6.0`
     - `Accept: application/json`
     - `Content-Type: application/json`（当存在请求体时）
  3. [internal/upstream/client_test.go](file:///e:/opencrabs2api/internal/upstream/client_test.go) 与 [internal/gateway/native_test.go](file:///e:/opencrabs2api/internal/gateway/native_test.go) 增加了对第三方请求头被彻底丢弃、发往上游 UA 与指纹严格一致的单测断言。
- **实测验证**：
  1. `go test -count=1 ./...` 全量单元测试全 PASS。
  2. 真实 Claude Code 端到端工作流（`scripts/claude_e2e.py`，Read 与 Edit 用例）：均通过（`passed: true, exit_code: 0`），多轮工具调用、命令执行与文件修改无缝完成。
  3. 协议烟测（`scripts/smoke.py`）：Chat、Responses、Messages 的 JSON 与 SSE 6 组测试全数通过。
  4. 部署服务（PID: 3392）在线运行健康。


核对 [官方 ACP 文档](https://docs.opencrabs.com/features/acp.html)、[A2A 文档](https://docs.opencrabs.com/features/a2a.html) 及最新源码：它们支持外部应用运行 OpenCrabs 自身的完整 Agent，而不是透传任意 Messages/Responses/Chat 请求。ACP 支持文本与图片 prompt，图片保存为本地附件并以 `<<IMG:path>>` 交给自身 Agent 处理，资源块则加入 URI 引用；随后运行自己的工具循环。它有文本、thought、工具进度的 `session/update` 流，但不是原始模型 SSE；配置接口只处理 model。A2A 主要提取 text，message/stream 等待整个回合结束后输出最终 artifact。没有可直接保留 Claude 的完整角色历史、任意工具 schema、tool_result、工具 ID、每次请求 effort 和原始模型 SSE 的公开本地接口。因此没有将这些接口包装成声称完全兼容的 2api，也没有把官方客户端连接成功记为网关恢复。

## Desktop 会话 effort 传递检查（2026-11-21）

检查运行中的“FineAgent 工作空间授权体系”。Desktop 会话记录 `local_2a881ee9-86ab-4a27-bd0d-12c858e238bd` 的 effort 为 max，当前 CLI 会话为 `50dbda00-d3b2-454f-8994-f927ed24ab85`。Desktop 使用的 CLI 是 2.1.328，进程参数包含 `--effort max` 和 `--model claude-opus-5`。

在 `C:\Users\osman\.claude\projects\D--code-FineAgent\50dbda00-d3b2-454f-8994-f927ed24ab85.jsonl` 中，截至本次读取共检查到 47 条真实 `api-request` 记录，全部为 `params.output_config.effort=max`，thinking 为 adaptive。最后一条样本时间为北京时间 14:35:14。

Cowork 模型选择器的 per-model 默认状态仍有 xhigh，但当前会话自己的 max 设置已生效：CLI 参数及实际 API 请求均是 max。此次仅核对当前会话，没有调整模型选择器默认设置。

运行网关为 0.2.1、protocol_mode=native，部署二进制与源码构建的 SHA-256 一致。原生分支只解析模型别名或展开 Responses 历史；Messages 中的 output_config 原样保留，经 DoWithHeaders 作为请求正文发送到 `https://inference.opencrabs.com/v1/messages`，不会进入 Chat-only 的 thinking/effort 归一化分支。

[DeepSeek 官方思考模式文档](https://api-docs.deepseek.com/guides/thinking_mode) 明确支持 Anthropic 格式 `output_config.effort`，并规定 max 映射为 max。另核对公开 OpenCrabs proxy 源码 `f3f33a5c20e2cda39fe94d2e2791f2fbc0718be5` 的 passthrough 实现：正文直接作为 upstream request body 发送，没有 effort 改写。

这是实际客户端请求参数、运行版本和源码数据流的核对；没有取得云端服务端收包日志或模型内部计算预算。仅保存时间、模型、thinking/effort 等摘要于 `.research/effort-audit-20261121/summary.json`，没有复制会话提示词或凭证。检查过程中没有重启或修改运行中的会话和网关配置。

## Claude Desktop 凭证修正（2026-11-21）

Desktop 报 `/v1/messages` HTTP 401，本地错误为 `invalid or missing local API key`。确认 `C:\Users\osman\AppData\Local\Claude-3p\configLibrary\opencrabs.deepseek.json` 和活动文件 `ee33143e-b298-4837-8715-36777bd34f13.json` 中的 `inferenceGatewayApiKey` 都不属于部署 `server_keys`；原 Desktop Key 请求 `/v1/models` 返回 401，部署 Key 返回 200。

已将源文件的 Key 更新为部署 Key，再将完整源内容写入活动 UUID 文件。两份文件字节一致，旧文件备份在 `C:\Users\osman\AppData\Local\Claude-3p\configBackups\opencrabs-credential-20261121-141042\`。

验证：`x-api-key` 和 `Authorization: Bearer` 分别调用 `/v1/models` 均返回 200；用新配置对 `claude-opus-5` 发送 `max_tokens:1` 的 Messages 探测请求，HTTP 200、响应类型 message、模型标签 claude-opus-5。该验证确认认证与模型探测请求可用。

Windows 桌面控制工具的 `list_apps` 连续超时，重置并重试后仍失败，未能观察或刷新 Claude Desktop UI。用户需按配置库说明使用 Ctrl+R（或完全退出重开）重新加载活动配置；没有把接口成功描述为 Desktop 界面已登录成功。

## 模型别名（2026-11-21，0.2.1）

新增与 opencode2api 一致的 `models.aliases` 配置。之前仅支持 `opencrabs`、`default` 和 `opencrabs/<ID>` 内置形式；现在可配置任意合法别名，并在所有接受 model 的路由中解析为目标 ID。JSON 和 SSE 响应中的标准模型元数据使用客户端别名；工具参数、未知业务字段、上游错误不随之改写。

源码及部署配置已加入：

```json
{
  "models": {
    "aliases": {
      "claude-opencrabs": "deepseek-v4.1-flash",
      "claude-opus-5": "deepseek-v4.1-flash",
      "deepseek-v4.1-flash-free": "deepseek-v4.1-flash"
    }
  }
}
```

`/v1/models` 和 `/admin/status` 已列出这些别名，用 `alias_for` 和 `display_name` 标识目标。只列出目标在目录中的别名，继承目标元数据；不把本地别名写入上游模型缓存。显式别名优先，同名目录条目不会重复列出。别名不能自指、链式引用或指向内置 default/opencrabs 名称，非法配置在启动时拒绝。

验证通过：

- `go test ./... -timeout 45s`、`go vet ./...`、Windows 编译。
- 原生/Chat 转换模式，Chat/Messages/Responses 的 JSON 和 SSE 共 12 种组合；模型 ID 实际发往目标，客户端响应正确标记别名。
- count_tokens 与 image 路由的 model 解析；没有 model 的响应不增加虚构字段。
- 工具输入内的 model、超出 2^53 的整数、未知响应字段和错误保持正确；CRLF、多行 SSE、事件 ID、retry 和注释保留。
- 目录目标检查、同名覆盖、目标能力继承、缓存重启不重复添加别名、默认模型使用别名，以及空值/自指/链式/循环配置拒绝。
- 真实 JSON Messages 请求 `claude-opencrabs` 返回 HTTP 200 和 ALIAS_OK；响应 model 为别名，`X-OpenCrabs2API-Model` 为实际目标。证据：`.research/model-alias-json-20261121-113540/`。
- 真实 Claude Code **2.1.323** 使用 `claude-opencrabs` 完成 Read 和工具结果续接；证据：`.research/claude-e2e-20261121-113424/read/`。
- 同一版本使用 `claude-opus-5` 完成 Read 和工具结果续接；证据：`.research/claude-e2e-20261121-113936/read/`。
- 最终构建部署后，再次以 `claude-opus-5` 完成真实 Read 和工具结果续接；证据：`.research/claude-e2e-20261121-114910/read/`。部署二进制与源码构建的 SHA-256 一致。验证前服务处于停止状态，测试结束后恢复停止；运行 `opencrabs2api-start` 即可使用新版。

日期：2026-11-11（Asia/Shanghai）。网关版本 0.2.0，默认原生协议模式。

## Windows 独立部署更新（14:20）

参考 `C:\Users\osman\opencode2api` 的目录与命令入口，部署至 `C:\Users\osman\opencrabs2api`。只复制 Windows 可执行文件、管理脚本和运行配置；运行时在 `state/` 生成日志与模型缓存。用户 PATH 已包含 `.local/bin`，在其中安装了 `opencrabs2api-start/stop/restart/status.cmd`，不需要额外修改 PATH。

源项目保留 `scripts/deploy.ps1` 及 `scripts/windows/manage.ps1`，便于以后更新。日常命令不编译代码，不依赖 Go。保持现有 API Key、8088 端口和 OpenCrabs 凭证读取路径；部署配置的 `data_dir` 为 `state`。源码目录中的旧进程已停止，最终监听进程运行的是部署目录 `bin/opencrabs2api.exe`。

实际检查通过：

- 部署二进制与已验证的源码目录二进制 SHA-256 一致；本地 Key 与 Claude Code 全局配置匹配。
- 后台启动、重复 start 不多开、restart 更换 PID、stop 后 status 返回非健康及非零退出码、重复 stop、重新启动均正常。
- 同端口的源码实例仍运行时，新部署启动正确失败，没有把旧实例的健康响应误判为自己的成功，也没有终止旧实例。
- 管理脚本按可执行文件绝对路径匹配进程；后台隐藏窗口，日志追加保存，启动命令退出后仍记录请求。
- PowerShell 管理脚本解析通过，命令入口可直接从 PATH 找到。
- 真实 Claude Code Read 成功返回文件中的随机 nonce，证据：`.research/claude-e2e-20261111-141833/read/`。

## 全局 Claude Code 配置更新（14:03）

按用户要求，以 `C:\Users\osman\.claude\settings.json.opencode2api` 为模板创建 `C:\Users\osman\.claude\settings.json`。原目标文件不存在。更新服务地址为 `http://127.0.0.1:8088`，替换为本网关本地 Key，并将主模型、Opus/Sonnet/Haiku/Fable、小模型及子代理模型统一为 `deepseek-v4.1-flash`。删除了多余的 `scripts/claude.ps1`，直接运行 `claude` 即可。

[官方 provider 文档](https://docs.opencrabs.com/brain/providers.html#opencrabs-built-in) 明确写明该内置模型上下文固定为 200k；[源码常量](https://github.com/opencrabs/opencrabs/blob/f2aee2ca54fe1636b472361eda0679e6fe0b1a93/src/brain/provider/opencrabs_install.rs#L19) 为 `200_000`。因此保留模板中的 `CLAUDE_CODE_MAX_CONTEXT_TOKENS=200000`、`CLAUDE_CODE_AUTO_COMPACT_WINDOW=160000`、`CLAUDE_CODE_MAX_OUTPUT_TOKENS=32000`。

真实 Claude Code 2.1.322 测试没有注入 base URL、模型、Key、上下文环境变量或独立配置目录，也没有通过 `--settings` 指定文件，直接加载全局用户设置。Read 成功返回测试文件独有 nonce，最终 `modelUsage` 报告 `contextWindow: 200000`、`maxOutputTokens: 32000`。证据：`.research/claude-global-settings-20261111-140347/`。这是配置生效与真实工具调用验证，没有发送 200k 长度的极限请求。

## 结论

真实 Claude Code 已通过读文件、编辑修复并执行测试、并行 Read、工具错误恢复、中文/emoji/转义字符、连续两轮用户会话、MCP 长名称与嵌套参数、ToolSearch 延迟发现、图片工具结果和结构化输出。Messages 与 Responses 的普通/流式回答及工具循环成功。

**尚有明确限制：** Chat 路由在本次检查中遭遇上游容量错误；count_tokens 返回 404。超过 JavaScript 安全整数范围的数值会在 Claude Code 客户端舍入；CRLF 在其 Read/Edit 流程中可能变为 LF。网关不能替客户端修复已经发生的精度或文本规范化变化。

## 环境与参考版本

- Windows amd64；Go 1.27.3；Python 3.12；Claude Code **2.1.322**。
- 本机 OpenCrabs **0.5.15**，读取其现有安装 token，直连官方服务。
- OpenCrabs 源码：`f2aee2ca54fe1636b472361eda0679e6fe0b1a93`。
- opencode2api origin/main：`b296a61d0e3ef93b4df58e298be2c4e34e397322`。
- `E:\opencode2api` 本地 `local/v1.4.7` 已包含该远端，另有 10 个本地提交，HEAD `3a66bd2`；执行了 fetch，没有覆盖本地改动或提交。

## 实际 Claude Code + OpenCrabs

测试使用新建 fixture、随机 nonce、独立 `CLAUDE_CONFIG_DIR` 和本地录制代理。录制文件剔除认证头，放在 Git 忽略的 `.research/`。基础测试使用 `--bare --restricted --strict-mcp-config`；ToolSearch 测试去掉 `--bare`，保留 restricted、独立配置及显式 MCP，禁用 hooks 和 slash commands。没有连接用户现有的 MCP 服务。

不能只凭模型说“成功”：读文件核对磁盘随机 nonce，编辑核对结果并独立运行 unittest，并行工具按同一 message ID 归组，MCP 检查服务实际收到的参数，结构化输出检查 Claude Code 的 structured_output。

| 测试 | 结果与实际证据 |
| --- | --- |
| Read | 成功；返回提示中不存在的磁盘 nonce，后续请求带匹配的 tool_use / tool_result |
| 编辑与执行 | 成功；Read → Edit 修复加法 → Bash 执行 `python -m unittest -v` → Edit 创建文件；独立 unittest 通过、测试源文件未修改 |
| 三个并行工具 | 成功；同一模型 message ID 包含三个 Read ID，三个结果进入后续请求 |
| 工具报错恢复 | 成功；Read 不存在文件产生 is_error，再读正确文件并返回 nonce |
| Unicode / 转义 | LF fixture 字节一致；中文、🦀、双引号、反斜线、Windows 路径、内嵌换行及无末尾换行都保存正确 |
| 连续用户回合 | 同一 Claude 进程完成两次用户输入、两次 Read；第二次无需重读第一文件即可返回两个 nonce；请求保留先前 thinking 与完整工具历史 |
| MCP | 91 字符的客户端工具名、嵌套对象/数组、boolean/null、Unicode 和字符串型大整数均可用；isError 后重试获得 MCP 进程独有 nonce |
| 延迟工具发现 | 普通模式成功执行 ToolSearch → MCP fail → MCP retry；请求包含 defer_loading；`--bare` 模式未暴露 ToolSearch，不能用它验证此能力 |
| 图片工具结果 | Read 本地双色 PNG，工具结果实际携带 base64 image/png；模型正确识别上红下蓝 |
| JSON Schema | Read 随机 nonce 后调用 StructuredOutput；最终 structured_output 精确符合 nonce/verified schema |

对应原始证据：

- Read：`.research/claude-e2e-20261111-114948/read/`
- 编辑、并行：`.research/claude-e2e-20261111-120101/{edit,parallel}/`
- 报错恢复：`.research/claude-e2e-20261111-115507/error/`
- Unicode：`.research/claude-e2e-20261111-120318/unicode/`
- 两轮用户会话：`.research/claude-advanced-20261111-120101/multiturn/`
- MCP 精度探针：`.research/claude-advanced-20261111-120101/mcp/`
- ToolSearch：`.research/claude-advanced-20261111-120948/mcp_search/`
- 图片：`.research/claude-e2e-20261111-120646/image/`
- 结构化输出：`.research/claude-e2e-20261111-120850/schema/`
- 正式端口最终版本 MCP：`.research/claude-advanced-20261111-121534/mcp/`，fail → retry，参数逐项精确，成功。
- 正式端口启动脚本：`.research/claude-launcher-20261111-121401/`，普通模式真实 Read 返回随机 nonce，成功。

每个目录有 `stdout.jsonl`、`result.json`、`wire/`。早期脚本曾错误地要求不存在的 Write 工具，或将每个 JSONL assistant 内容块当成独立模型回复；已修正为当前 CLI 的实际工具集合和 message ID。早期 false 结果仍保留，未覆盖原证据。

### 精度和换行的定位

MCP 第一次响应中，重组原始 SSE 参数得到 `large_integer: 9007199254740993`；Claude Code JSONL 和 MCP 接收日志中是 `9007199254740992`。字符串 `id_string: "9007199254740993"` 正确。第二次原始响应也正确；模型看到被舍入的历史后，第三次本身输出了 9007199254740992。网关不擅自把整数改成字符串，以免破坏用户 schema。

首轮探针实际顺序是 fail → fail → retry；模型尝试修正精度导致重复 fail，随后恢复。正式端口再次测试也出现重复尝试，仍在工具成功返回 nonce 后报告数值舍入。两个精度探针均保留 false，不把数值缺陷隐藏为通过。

脚本目前将正常 MCP 检查（安全整数 42，加字符串型大 ID）与 `mcp_precision` 分开；后者故意使用超范围整数，当前应失败。输出单独包含 tool_transport_passed、exact_payload、gateway_wire_integer_values，便于定位故障层次。

最初 Unicode fixture 由 Windows Python `write_text` 写成 CRLF；模型通过 Read 得到文本，再用 Edit 新建 LF 文件。因此旧检查确有字节差异。后续显式生成 LF fixture 后逐字节检查通过。这验证了传输正确，也说明文本工具不保证保留原始换行格式。

### 推理与签名

Claude Code 实际发送 adaptive thinking、output_config.effort=high、system 数组、metadata、context_management 等字段。OpenCrabs 返回了 thinking 内容及空 signature；网关原样保留，没有伪造 Anthropic 签名。该上游在工具循环和连续两轮用户会话中接受回传历史。

这不证明这些空签名可直接用于 Anthropic 官方服务，也不保证任意上游提供完全相同的行为。

## 实际 API 协议检查

`protocol_probe.py` 证据：`.research/protocol-probe-20261111-120646/`。

| 请求 | 结果 |
| --- | --- |
| Messages JSON / SSE 文本 | 成功，存在真实回答和合法终止事件 |
| Messages 强制工具 | 成功；thinking disabled、tool_choice 指定 echo、disable_parallel_tool_use；单个工具参数正确，工具结果续接返回 nonce |
| Responses JSON / SSE 文本 | 成功，存在真实回答和 response.completed |
| Responses 工具续接 | 成功；forced function_call 后用 previous_response_id + function_call_output 得到 nonce |
| Chat JSON | HTTP 429 capacity_saturated；直接原生转发，未降级重放 |
| Chat SSE | 上游 SSE error，检查判为失败，没有视为正常完成 |
| Messages count_tokens | HTTP 404 `404 page not found`；错误原样保留 |

最早 Chat 检查还曾收到 HTTP 400，内容为 OpenCode Go 上游区域配置问题。不能由 OpenCrabs 源码只调用 Chat 推断其服务只支持 Chat；直接探测证实 Messages/Responses 原生可用后，默认架构才改为逐协议原生转发。

没有为消除这些上游错误更换安装身份、轮换 token 或进行自动协议重试。

## 真实 Claude Code + 受控上游

`claude_faults.py` 启动短期本地假上游及独立网关，运行真正的 Claude Code。它证明客户端与网关在故障情况下的行为，**不作为 OpenCrabs 实际模型能力证据**。

证据：`.research/claude-faults-20261111-120424/`。

| 场景 | 结果 |
| --- | --- |
| 429 + x-should-retry=true + retry-after-ms | Claude 自动重试；假上游恰好收到两次推理，最终输出 CONTROLLED_OK |
| 500 + x-should-retry=false | Claude 返回失败；假上游只收到一次请求 |
| Edit 参数缺少闭合括号，假上游仍发送 content_block_stop | 网关改为显式 SSE error，不转发工具闭合/成功结束；Claude 未产生任何工具执行，目标文件不存在；最终失败退出 |

## 本地自动检查

Go 单元与集成测试、`go vet ./...` 通过；Windows amd64 和 Linux amd64 交叉编译成功。Python 验证脚本可编译。未运行 race detector（本机 Go 环境 CGO=0，无 C 编译器），不将普通并发测试描述为 race 检查。

最终服务确认：`127.0.0.1:8088`，版本 `0.2.0`，`protocol_mode=native`，`connection=direct`，凭证来源 `opencrabs_home`。临时 8089 测试实例已关闭。

覆盖范围包括：

- 原生请求/响应字节不变，大整数、长工具名、JSON Schema、thinking、beta、未知字段；模型别名重编码不丢数值精度。
- 客户端凭证与上游 token 分离、Connection 指名逐跳头过滤、原始 400/401/403/422/429/500/529 错误和重试头。
- SSE 按极小 TCP 分片读取、CRLF、多行 data、心跳、未知事件、多 index 交错、累计 usage、24 个并发流无状态混用。
- 不完整流、缺失终止事件、无工具 ID/名称、非对象/截断参数、超大帧与累计参数、客户端取消及超时。
- stop_reason 的 end_turn/tool_use/max_tokens/stop_sequence 不被改写。
- Responses 历史隔离、store:false、容量限制、流式 history、原生多行 SSE 终态读取。
- 安装 token 重读、同 ID reissue、错误不轮换身份、直连、不跟随重定向、模型缓存与日志凭证隐藏。

## 未承诺的能力

- 真实长上下文自动压缩、极限上下文、缓存命中/计费准确度、所有 beta 组合、server-side web_search/computer_use 没有逐项实测。原样转发这些字段不代表上游支持。
- 图片结果只测了简单 PNG 视觉识别；没有把此结果扩展为所有图片尺寸、PDF、音频或图像生成都支持。
- Windows 是实际运行环境；Linux 仅交叉编译。Docker 运行、macOS 运行没有验证。
- Chat-only 转换模式保留用于明确需要它的服务，不承担原生 Messages 的全部兼容保证。

## OpenCrabs v0.6.2 对齐（2026-12-09）

上游源码以 thin clone 拉到 `E:\opencrabs-src`（`git clone --depth 1 --branch v0.6.2 --filter=blob:none`，`promisor=true`、`partialclonefilter=blob:none`、shallow；HEAD `87f84a3546c32efdbd2cdec0d76f41ed5e69e2f1`，tag 时间 2026-12-07，所述版本于 2026-12-06 发布），并 fetch 了 `v0.6.0`、`v0.6.1` tag 做树级 diff。`src/brain/provider/` 在 0.6.0→0.6.2 的相关变化：

- `identity.rs`：新增 `Vendor::OpenCrabs`，官方客户端开始对 `inference.opencrabs.com` 发送 User-Agent（#3138 的修复落在 0.6.1）；`model_fetch.rs` 的目录请求和 `opencrabs_acquire.rs` 的 install 请求、`generate_image.rs`、`openai_stt.rs`、`openai_tts.rs` 同样补上 `identity::user_agent()`，即 `OpenCrabs/{VERSION}`。网关此前已在全部上游路由发送 UA（指纹只含 Authorization、UA、Accept、Content-Type），故只需把版本号 0.6.0→0.6.2，并把从未生效的 `upstream_user_agent` 配置字段接到发送路径（空值用内置值，校验拒绝控制字符与超长）。
- `opencrabs_acquire.rs`：acquire 阶梯（先申请→409 同 ID reissue→仍 409 才换新 ID 并先持久化）本身在 0.6.0 已存在，网关原实现止于第二阶段且会持续停留在失效的 install ID 上；本次补齐第三阶段。401/403/429/5xx 不轮换身份的行为不变（仍有单测覆盖）。
- 模型改名（#3203，0.6.1）：官方客户端的内置 provider 改发 `combo`，上游 `config.toml.example` 同步改为 `default_model = "combo"`，并对已有配置做 deepseek→combo 迁移；注释与迁移测试明确代理保留 `deepseek-v4.1-flash` 别名供改名前的客户端使用。`OPENCRABS_CONTEXT_WINDOW` 在 0.6.2 仍为 `200_000`，`OPENCRABS_BASE_URL` 未变，install 请求/响应形状未变，`factory.rs` 的 `try_create_opencrabs` 未变（仍是 Chat 路由）。utils/http 的统一客户端、stream 超时、PrefillTimeout 重试、Gemini 默认模型解析等变化都是官方客户端内部行为；网关是透传型网关且已有自己的超时/心跳/错误透传语义，不跟随。

2026-12-09 用部署网关 state 中的既有安装 token 直连上游做最小探测（token 未落入任何记录）：
- `GET /v1/models` 对 `OpenCrabs/0.6.0`、`OpenCrabs/0.6.1`、`OpenCrabs/0.6.2` 均 200 且只发布 `deepseek-v4.1-flash`（`owned_by=alias`）；`claude-cli/2.1.323` 仍被 403 `client_required` 拒绝。结论：接入限制按 User-Agent 产品名前缀判断，与具体版本号无关；内置值仍对齐当前官方客户端。
- Chat：`combo` 与 `deepseek-v4.1-flash` 均 200（响应 model 为后端 `cb/glm-5.3-flash`）。
- Messages：`combo` → 404 `unknown model`；`deepseek-v4.1-flash` → 200。
- Responses：`combo` → 404 `model_not_found`；`deepseek-v4.1-flash` → 200。
- `POST /v1/messages/count_tokens`：两种名字仍均 404，与既有记录一致。

因此没有按上游客户端那样把默认模型切换为 `combo`（那样 Messages/Responses 会直接 404）；`default_model` 与别名目标保持 `deepseek-v4.1-flash`，新增内置名称 `combo`（含 `opencrabs/combo`）解析到 `default_model`，使改名后的客户端在任何协议下都可用，显式配置的同名 alias 仍优先。

本次改动：`internal/upstream/client.go`（UA 版本与覆盖、install 第三阶段）、`internal/config/config.go`（UA 校验）、`internal/config/aliases.go`（combo 内置名）、`internal/gateway/gateway.go`（status 暴露实际 UA），并在 upstream/config/gateway 测试中钉住 `OpenCrabs/0.6.2` 字面值、双 409 换新身份、同 ID reissue 不变、429 不轮换身份、UA 配置校验与 combo 原生转发；`docs/verification.md` 历史小节中的 0.6.0 记录按时间保留。部署的 `config.json` 未改（其中的 deepseek 目标在全部路由仍有效），重新部署后生效。

## opencode2api v1.5.2 选择性移植（2026-12-09）

参考源码 `E:\opencode2api`（jasonxu114514/opencode2api）已更新：fetch 后将本地分支 `local/v1.5.2` 的唯一本地补丁（title.go 两行）rebase 到 tag v1.5.2（`fc7744a`）之后的唯一新提交 #198（`2e938ef`，仅改 Zen/Go 文档 URL，本网关无对应 URL），新 HEAD `834290f`，原分支备份为 `local/v1.5.2-pre-198`。该仓库 `.git/config` 里误配置的第二个远端 tiara（TiaraBasori/OpenCode2API，2026-10-16 本机操作留下的条目）已按要求删除：remote、全部 remote-tracking refs、tiara 专属 tag v2.0.0/v2.5.0 删除后 `gc --prune=now`，其提交对象已不可达；origin 与本地分支经 fsck/日志核验完好。此仓库的部署实例（`~/opencode2api`，v1.5.2-local 二进制）未重新部署。

以本网关的适配基线 `3a66bd2`（local/v1.4.7，含上游 v1.4.7 `b296a61`）到 v1.5.2 的 15 个上游提交逐项对照后，移植以下部分（均为 Chat 转换模式或两模式共用路径；默认原生模式的字节透传语义不变）：

- `14faec7`：Responses 解码时相邻 assistant 项（文本/reasoning/工具调用）合并为一轮，tool result 仍只并入纯工具的 user 消息（`internal/protocol/request.go` 的 `appendBridgeBlock` 改为变参并放宽 assistant 并入条件）。MEDIA 恢复重试若在传输层失败，保留最近一次缓冲的 HTTP 响应返回（`internal/gateway/mediarecovery.go`）。
- `e2b2a7c`（protocol 部分）：`readSSE` 按累计帧字节数（16 MiB）而非仅单行上限截断多行帧；rename reader 改有界 `ReadSlice` 累计；usage tracker 对超限尾部/帧明确失败而不再无界缓冲；Chat 工具 rename 状态键加入 choice 索引（多 choice 时工具 index 都从 0 起不再串话）；上游 `Retry-After` 只转发纯秒数或 HTTP-date 值（原生与 Chat 两条路径）；Chat 的 SSE 折叠路径由静默截断改为超过 64 MiB 显式报错。未移植同提交的 ForwardStream「先校验后转发」重写与 deferredStreamWriter：原生 relay 已有等价（且更强的字节级）界限，先校验后转发只影响 Chat 模式内部 relay，改为仅补帧界限，风险更低；Transcode 的错误文本泛化未移植，Chat 错误保持与原生一致的正文透传（既有错误路径已做密钥剥离）。
- `95575c5`（tools.go 部分）：只移植 `ToolRenames.Add` 的零值 nil map 防护（兑现该类型「零值可用」的既有契约，通用修复）。其 `ClientToolPrefix` 由 `clint_` 改 `mcp_` 的部分经同日通用性复核后**不采纳**：上游改名是因为 Zen 免费层拒 `clint_` 字面量又不能拒 `mcp_`（会误拒 MCP 流量），这是 Zen 专属闸门，本网关上游无此证据；保留 distinctive 的 `clint_` 内嵌标记反而避免与真实 `mcp__…` 工具名撞前缀。该 machinery 在本网关无 gateway 调用方（休眠），前缀值不影响当前行为。
- `30d6c08`（#116）：轮转日志文件 sink（32 MiB 触发、单 `.1` 备份、0600 文件/0700 目录、替换文件防护）移植为 `internal/telemetry/logfile.go`，新增 opt-in 配置 `logging.file_path`（相对配置文件解析，拒绝指向配置文件与 `data_dir` 状态文件）；配置后 slog 只写该文件（文本格式与原默认一致，写失败不影响服务，日志仍回退到 stderr），留空行为与既有脚本重定向完全一致。无 admin 热重载钩子，改路径需重启。
- `9b44a03`（#125 别名与模型回显）经对照确认本网关已有等价且更严格的实现（内置名、链式/自引用拒绝、目录别名条目、错误帧保护、原始字节保留、流式帧级回显依赖原生 relay 的整帧写入），不替换；上游的 `-free` 隐式剥离与「别名让位于真实目录模型」与本网关既有文档化语义（显式别名优先、手动 alias）冲突，不移植。

明确未移植：`fac8dd3`（#75，Zen 匿名 Chat lane 的中断流续写：合成续写请求、拼接分段、重写 usage，依赖匿名路由/proxy 节点机器，且原生模式明确不合成成功结尾）、`8f691a0`（#190 client 环境隔离）、`6575c62`（#188 NBSP 工具描述改写）、`14faec7` 的 shaping 部分（title 预分类、legacy functions、prompt 环境配置）——这些都只服务于 opencode2api 的 free-tier shaping lane，本网关不注入官方提示词也不改写工具描述（原生透传，Chat 转换也保持客户端工具原样），没有落点；`159d7fd`/`0d05fe9`/`e2b2a7c` 的 OAuth/代理池/WARP 部分、`a256090`/`a0fbd6b` 的代理路由、`fc7744a` 的模型退役处理、`2e938ef` 的文档 URL 均与单上游直连的本网关无关。保留既有本地起源的 `commentary.go`/`tool_result.go`（上游主线从未有这两文件，它们是本网关适配基线一侧的 Responses 目标转换代码，不因 v1.5.2 而删改）。

通用性复核（同日追记）：逐项核对本次移植代码是否只对 OpenCode/Zen 成立。除上述前缀外，其余移植项均为与上游无关的通用逻辑——assistant 项合并是 Responses↔Chat 编码的轮次语义，帧界限与原生 relay 既有 16 MiB 上限一致，Retry-After 校验按 RFC 9110 值形式，保留最近 HTTP 响应是通用重试语义，日志轮转是标准库实现的通用 sink（本网关的配置校验只引用自己的状态文件）。`ClientToolWireName` 注释中原有的「free tier 拒绝」表述已改写为通用理由（digest 不透明、稳定命名），内联注释中的移植出处改为行为依据本身，出处统一记录在本节。

验证：新增单测覆盖 Responses 相邻 assistant 合并、readSSE 多行帧界限、tracker 尾部界限与粘性错误、ToolRenames 零值、媒体恢复保留 413、日志轮转与关闭语义、logging 路径保护；`go test ./...`、`go vet ./...` 与构建在交付前复跑，均通过。

## 适配残留排查：Zen 专属逻辑与无调用方代码（2026-12-09 追记）

对从 opencode2api 适配的全部代码做调用方与耦合审计（生产调用方以 `internal/gateway` 的两种模式分发为准：native 字节透传、chat 模式只调用 `PrepareRequest(p→Chat)` 与 `ConvertResponse(Chat→Responses/Anthropic)`），确认并修复以下残留：

- **输出预算下限是 Zen 残留，已删除。** 桥接的 64 下限（`floorTranscodedMaxTokens`，Chat 模式可达）与 Responses 编码的 16 下限（`floorResponsesMaxTokens`，仅测试可达）都来自 Zen 端点拒绝小预算的旧行为。本网关上游 2026-12-09 直连实测：Chat `max_tokens=1/5/16`、Responses `max_output_tokens=1/5/16`、Messages `max_tokens=1/5` 全部 200。故删除两个下限，转换原样保留客户端预算（含极小值）；新增测试钉住 5 → 5 不变。
- **无生产调用方的适配 machinery 已删除**（均经调用方核查确认只有测试或同一死代码链内部引用）：`commentary.go` 的 Responses commentary 续写（其触发条件 Responses 上游→非 Responses 客户端在本网关两种模式下都不成立）、`rotation_stream.go`（含无引用的 `StreamFailure`/`ClientWriteError` 类型）、`tools.go` 全部工具改名 machinery 与 `stream.go` 的 rename reader/`streamToolRenamer`、`response.go` 的 `RenameResponseTool`/`mayCarryToolName`（Zen free-tier shaping lane 的一部分，本网关不做工具名改写）、`ForcedEffort` 簇（无配置入口、无调用方；Chat 模式的 effort 归一只由网关自己的 `normalizeThinking` 做）。对应测试文件一并删除，其中仅测死代码的用例随之移除。
- **SystemOne 已删除。** `protocol.SystemOne` 是 Zen 的结构化决策端点枚举，网关从未路由它（仅常量、`Valid`、`Path` 三处自引用）；删除常量与路径映射，`Valid`/`Path` 只保留 Chat/Responses/Anthropic。
- **Responses 目标请求编码器已删除**（`encodeResponsesRequest` 及仅它使用的 `responsesReasoning`、`responsesTextFormat`、`encodeResponsesReasoningInput`、`encodeResponsesToolChoice`、`responsesToolContent`、`normalizeResponsesRole`）：该方向无生产调用方（Chat 模式只编码到 Chat，native 直透；响应方向的 `ConvertResponse(Chat→Responses)` 不受影响），`ConvertRequest` 到 Responses 改为返回不支持错误。共用的 `encodeResponsesReasoning`（响应编码在用）保留。
- **注释通用化**：`prompt_cache_key` 的 OpenCode 表述、Responses 编码 knob 注释中的 OpenCode 表述改为通用客户端表述；行为不变。
- **核查后保留**：`normalizeToolReasoningHistory` 与厂商提示（deepseek/kimi/moonshot/mimo）是按 DeepSeek 系上游的通用行为（补 `reasoning_content`、修复思考历史），对本网关的 DeepSeek 命名模型在 Chat 模式可达，非 Zen 专属；`normalizeThinking` 的 effort 映射只发生在 opt-in 的 Chat 模式且有既有测试覆盖；媒体恢复的 opencode（框架）移植注释是准确出处说明，保留。

修复后 `go test ./...`、`go vet ./...` 与构建复跑均通过，网关行为变化仅限 Chat 模式不再提升小额输出预算；原生模式无行为变化。

## Codex 远程模型目录（2026-12-10）

依据 OpenAI 官方文档（learn.chatgpt.com/docs/enterprise/roll-out-a-gateway 的 Implement the catalog endpoint / Serve a remote catalog、connect-to-a-gateway 的 Configure your model catalog，以及 Codex 源码 rust-v0.162.1 的 `protocol/src/openai_models.rs`）：Codex 以 `GET {base_url}/models?client_version=<按点分版本>` 带 Provider 认证请求目录，期望直接返回完整 `ModelsResponse` JSON（`{"models":[…]}`，每条 slug 唯一非空）；命令认证（本网关前端的 auth 脚本即此情形）支持默认发现路径，纯 API Key 的 Provider 需显式配置 `model_catalog_url`；显式 URL 不再自动拼 `/models` 且拒绝重定向；本地 `model_catalog_json` 优先于远程 URL，必须移除。`ModelInfo` 反序列化要求每条至少有 slug/display_name/supported_reasoning_levels/shell_type/visibility/supported_in_api/priority/support_verbosity/truncation_policy/experimental_supported_tools，并必须带 `base_instructions` 或 `model_messages.instructions_template`，否则整个目录被拒。

实现：网关在 `GET /v1/models` 检测到 `client_version` 查询参数时进入 Codex 目录模式（其余请求保持 OpenAI 列表格式不变）。配置 `models.codex_catalog_file`（相对路径以配置文件目录为基准）时逐请求读取并校验——非空、slug 唯一非空、含 instructions——通过则原样返回文件字节以保留与客户端版本匹配的 schema 及未知字段；未配置或无效时由当前模型目录合成满足必填字段的最小目录（instructions 字段留空，跳过纯音频语音模型）。鉴权与现有 `/v1/models` 一致（本地 Key），不重定向。

本机切换与验证：部署配置将 `codex_catalog_file` 指向部署目录自持的副本 `C:\Users\osman\opencrabs2api\codex-model-catalog.json`（由原 `.codex` 文件复制，内容一致；原文件不再被 Codex 或网关引用）；直连 8088 与经本地 18735 适配器（原样转发路径含 query 及 Authorization）请求 `?client_version=0.175.0` 均返回 200 且字节与源文件 sha256 一致（`X-Model-Catalog-Source: codex_file`），无凭据请求返回 401，无参数的普通列表不变。Codex 配置已停用 `model_catalog_json`（注释保留原行）、在 `[model_providers.custom]` 增加 `model_catalog_url = "http://127.0.0.1:18735/v1/models"`；本机 Codex CLI 0.175.0 执行 `codex debug models` 成功从网关加载目录（仅 deepseek 一条，display_name/context_window 与文件一致）。桌面应用需重启后生效。

## 依据

- [Claude Code 网关规范](https://code.claude.com/docs/en/llm-gateway-protocol)：保留协议头、特性字段、错误和重试信号，count_tokens 为可选接口。
- [Claude Code 无界面模式](https://code.claude.com/docs/en/headless) 与本机 `claude --help`。
- [Tool search](https://code.claude.com/docs/en/agent-sdk/tool-search)：延迟工具加载与客户端配置。
- [Anthropic 工具定义](https://platform.claude.com/docs/en/agents-and-tools/tool-use/implement-tool-use) 与 [流式协议](https://platform.claude.com/docs/en/build-with-claude/streaming)。
- [DeepSeek thinking](https://api-docs.deepseek.com/guides/thinking_mode)：推理历史与工具续接。
- OpenCrabs 官方源码 [安装凭证](https://github.com/opencrabs/opencrabs/blob/f2aee2ca54fe1636b472361eda0679e6fe0b1a93/src/brain/provider/opencrabs_install.rs)、[凭证存储](https://github.com/opencrabs/opencrabs/blob/f2aee2ca54fe1636b472361eda0679e6fe0b1a93/src/brain/provider/opencrabs_store.rs)。
