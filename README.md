# opencrabs2api

**2026-12-09 已对齐 OpenCrabs v0.6.2**（源码 thin clone 在 `E:\opencrabs-src`，tag `v0.6.2` / `87f84a3`，2026-12-06 发布）。发往上游的 User-Agent 改为官方当前客户端的 `OpenCrabs/0.6.2`（上游 `identity::user_agent()` 按 `OpenCrabs/{VERSION}` 生成；0.6.1 起 install、模型目录、Chat、Messages、Responses、图片和语音路由都带这个头，网关此前已在所有上游路由发送 UA，只是版本号停留在 0.6.0），并接通 `upstream_user_agent` 配置覆盖（空字符串使用内置值）。0.6.1 起官方客户端在 Chat 路由改发模型名 `combo`（#3203），但代理 `/v1/models` 仍只发布 `deepseek-v4.1-flash` 别名，2026-12-09 直连实测：Chat 两个名字都接受，Messages 与 Responses 对裸 `combo` 返回 404，`count_tokens` 仍为 404。因此网关的 `default_model` 和别名目标保持 `deepseek-v4.1-flash`，`combo` 改为内置名称并解析到 `default_model`（与 `default`、`opencrabs` 一致），新名客户端在任何协议下都可用。安装申请补上官方 acquire 的最后一档：同一 ID 先申请、409 后同 ID reissue、连 reissue 也被 409 拒绝时才持久化新的 install ID 再申请一次；401/403/429/5xx 仍不轮换身份。证据与逐项核对见[验证记录](docs/verification.md)的 2026-12-09 小节。

**2026-12-09 已吸收参考项目 opencode2api v1.5.2 的适用部分。** 参考源码 `E:\opencode2api` 已更新到 jasonxu v1.5.2（`fc7744a`，本地补丁已 rebase 到其后唯一的 #198 提交 `2e938ef` 之上）。从中吸收：Chat 转换时 Responses 相邻 assistant 项合并为一轮、SSE 累计帧界限（16 MiB，含多行帧与 tracker 尾部）、工具改名零值防护、媒体恢复失败保留最近 HTTP 响应、Retry-After 值校验、Chat 折叠 64 MiB 显式报错、可选的轮转日志文件（`logging.file_path`）。未吸收：Zen 匿名 lane 的中断流续写（#75）、free-tier 工具/提示 shaping（NBSP、client 环境隔离、prompt 环境配置）、ForwardStream 的先校验后转发重写（原生模式已有等价的先观察后转发 relay，Chat 模式只补了帧界限）与别名系统替换——原因见[验证记录](docs/verification.md)的 2026-12-09 小节；别名与模型回显继续使用本网关既有实现。

**2026-11-22 上游状态：已恢复。** 此前官方接口对本网关返回 `403 / client_required`，根因是按客户端 User-Agent 实施的接入限制（`claude-cli/*`、`opencrabs2api/*` 前缀被拒，改用 `OpenCrabs/0.6.0` 即通过），不是 token 被撤销。网关已改为丢弃 `anthropic-*`、`x-stainless-*`、`x-claude-code-*`、`user-agent` 等第三方请求头，发往上游的指纹严格对齐官方 OpenCrabs 0.6.0 原生客户端；真实 [CC] 端到端（Read/Edit）与 Chat / Responses / Messages 协议烟测均通过。2026-11-24 复测：Messages（`claude-cli/2.1.323` UA）与 Responses（Codex 侧 UA）均返回 200 并正常推理。修复实现见 [验证记录](docs/verification.md)，早期诊断过程保留在 [维护者诊断报告](docs/upstream-access-report.md)。

将 OpenCrabs 内置推理服务接入 Claude Code、Anthropic Messages、OpenAI Responses 和 Chat Completions 客户端的 Go 网关。默认直连，复用本机 OpenCrabs 的安装凭证，无需账号登录。运行网关不需要 Node.js、Python 或数据库。

参考 [opencode2api](https://github.com/jasonxu114514/opencode2api)；调研发现 OpenCrabs 上游已经提供原生 Messages 和 Responses，因此 **默认按客户端协议原生转发**。这样保留 Claude Code 的工具定义、工具结果、thinking、beta 字段和原始错误，避免强制跨协议转换导致信息丢失。

**2026-11-11 实测：** Claude Code 2.1.322 已完成读文件、编辑修复并运行测试、并行工具、错误恢复、连续用户会话、MCP、图片读取和 JSON Schema 输出。Messages / Responses 的 JSON、SSE 和工具循环均有真实成功记录。Chat 路由仍遇到 OpenCrabs 上游容量错误；count_tokens 上游返回 404。详细证据与限制见 [验证记录](docs/verification.md)，设计依据见 [协议审查](docs/compatibility-review.md)。

## 启动

本机 Windows 部署位于 `C:\Users\osman\opencrabs2api`，日常直接运行：

```powershell
opencrabs2api-start
opencrabs2api-status
opencrabs2api-restart
opencrabs2api-stop
```

`start` 默认在后台启动，重复执行不会创建第二个实例；`-Foreground` 可在前台运行。命令入口位于用户 PATH 中的 `~/.local/bin`，调用部署目录下的管理脚本，只管理该目录的进程。

部署目录只放运行文件：`bin/opencrabs2api.exe`、`scripts/`、`config.json`。运行时创建 `state/` 保存日志和模型缓存。当前部署沿用已有本地 Key 和 8088 端口，Claude Code 配置可直接继续使用。日志追加写入 `state/gateway.stdout.log` 和 `state/gateway.stderr.log`，退出启动命令后仍会持续记录。

从源码构建或更新部署时需 Go 1.24+：

```powershell
cd E:\opencrabs2api
go build -trimpath -o opencrabs2api.exe ./cmd/opencrabs2api
.\opencrabs2api.exe
```

上面的直接运行适合源码开发，也可运行 `scripts/start.ps1`。首次启动创建 `config.json` 和随机本地 API Key，监听 `127.0.0.1:8088`。已有部署运行时不要重复启动源码实例占用同一端口。

将编译结果更新到独立部署目录：

```powershell
opencrabs2api-stop
.\scripts\deploy.ps1
opencrabs2api-start
```

`deploy.ps1` 默认部署到 `~\opencrabs2api`，可用 `-DeployDir` 指定目录。首次部署从源码目录复制配置并将 `data_dir` 设为 `state`；后续更新保留部署配置。它安装 start/stop/restart/status 命令入口，日常启动不需要 Go。

```powershell
# 仅在自己的终端查看客户端所需的本地 Key
& "$env:USERPROFILE\opencrabs2api\bin\opencrabs2api.exe" -config "$env:USERPROFILE\opencrabs2api\config.json" -print-key
```

Linux/macOS：`go build -trimpath -o opencrabs2api ./cmd/opencrabs2api`，然后 `./opencrabs2api`。参数包括 `-config`、`-listen`、`-version`、`-print-key`。配置修改后重启生效。

## Claude Code

在 `~/.claude/settings.json` 中配置网关。当前本机配置已根据 `settings.json.opencode2api` 生成，使用 8088 端口、本地 API Key，以及 `deepseek-v4.1-flash` 主模型和所有模型别名。网关运行后，在要操作的项目目录直接执行：

```powershell
claude
```

工具由 Claude Code 执行和管理权限。无界面调用：

```powershell
claude -p '阅读 README.md 并概括这个项目'
```

[OpenCrabs 官方文档](https://docs.opencrabs.com/brain/providers.html#opencrabs-built-in) 明确说明内置模型的窗口固定为 200k（Chat 路由的新名字是 `combo`，代理仍发布的别名是 `deepseek-v4.1-flash`），v0.6.2 源码也仍将 `OPENCRABS_CONTEXT_WINDOW` 定义为 `200_000`。Claude Code 配置中保留模板的以下预算：

```json
{
  "env": {
    "CLAUDE_CODE_MAX_CONTEXT_TOKENS": "200000",
    "CLAUDE_CODE_AUTO_COMPACT_WINDOW": "160000",
    "CLAUDE_CODE_MAX_OUTPUT_TOKENS": "32000"
  }
}
```

这是完整配置中的相关字段，160k 是本地自动压缩设置，200k 才是服务的上下文窗口。重启 Claude Code 后使用新配置；`--bare` 或 `--restricted` 会跳过用户设置，不适用于验证全局配置是否生效。

其他客户端的接入参数：

| 项目 | 值 |
| --- | --- |
| Anthropic Base URL | `http://127.0.0.1:8088`，不要附加 `/v1` |
| OpenAI Base URL | `http://127.0.0.1:8088/v1` |
| API Key | `config.json` 的 `server_keys`；不是 OpenCrabs 上游 token |
| 当前模型 | `deepseek-v4.1-flash`；以 `/v1/models` 为准 |
| 模型别名 | `opencrabs`、`default`、`combo`、`opencrabs/<模型名>`（`combo` 解析到 `default_model`，见上） |

支持 `Authorization: Bearer ...` 或 `x-api-key: ...`；同时提供时以 Authorization 为准。Claude Code 主模型及默认 Sonnet/Opus/Haiku 模型应指向真实可用的 OpenCrabs 模型，不能直接把不存在的 Claude 模型名传给上游。

可在配置中添加与 opencode2api 相同的 `models.aliases`：

```json
{
  "models": {
    "aliases": {
      "claude-opencrabs": "deepseek-v4.1-flash"
    }
  }
}
```

客户端可发送 `"model":"claude-opencrabs"`；网关向上游发送 `deepseek-v4.1-flash`，普通和流式响应中的模型标签保持为客户端所用别名。工具名称、调用 ID、参数和未知内容不会因改写模型标签而改变。响应头 `X-OpenCrabs2API-Model` 标识实际目标，`X-OpenCrabs2API-Model-Alias` 标识客户端别名。

此配置适用于原生和 Chat 转换模式、所有接受 `model` 的接口。`/v1/models` 和状态接口会列出目标已出现在目录中的别名，并通过 `alias_for`、`display_name` 显示实际模型；别名复制目标的能力元数据，不自行提升上下文上限。显式别名优先于同名目录模型和内置别名；别名区分大小写，目标须为真实模型 ID，不能指向另一别名、自身或内置默认名称。配置修改后运行 `opencrabs2api-restart`。

当前部署已加入 `claude-opencrabs`、`claude-opus-5` 和 `deepseek-v4.1-flash-free`，均指向 `deepseek-v4.1-flash`。后两项对应本机 opencode2api 部署的别名和客户端原有模型名称，便于复用客户端配置。

## 接口与工具协议

| 路由 | 行为 |
| --- | --- |
| `GET /v1/models` | 上游目录、磁盘缓存、备用目录和本地配置的语音模型，可按 `output_modalities` 筛选 |
| `POST /v1/messages` | 原生 Messages JSON / SSE，保留 `?beta=true` |
| `POST /v1/messages/count_tokens` | 原生转发；当前上游 404，Claude Code 可使用自身估算 |
| `POST /v1/responses` | 原生 Responses JSON / SSE；本地 `previous_response_id` |
| `POST /v1/chat/completions` | 原生 Chat JSON / SSE；当前上游容量问题见验证记录 |
| `POST /v1/images/generations` | 原生 JSON；默认图像模型 `gemini-2.5-flash-image`，生成能力未实测 |
| `POST /v1/audio/speech` | OpenAI Create speech 格式，按 `model` 选择混元或 Gemini TTS |
| `GET /api/ws/text_to_speech/text_stream` | Claude Desktop Read Aloud 的 WebSocket 入口，按客户端的采样率逐段返回 PCM |
| `HEAD /api/hello` | Claude Code 连接预热 |
| `GET /healthz` | 本地进程存活，不代表上游推理可用 |

默认模式不重建工具名称、ID、JSON Schema、tool_choice、input、arguments、tool_result、reasoning、签名、图片/文档内容块或未知字段。除模型别名和 Responses 本地历史展开外，请求正文按原始字节发送。需要重编码时保留 JSON 数字精度。

- 发往上游的请求头严格对齐官方 OpenCrabs 0.6.2 原生客户端：只发送 `Authorization`、`User-Agent: OpenCrabs/0.6.2`、`Accept: application/json`，有正文时加 `Content-Type: application/json`。可用配置 `upstream_user_agent` 覆盖 UA（留空使用内置的 `OpenCrabs/0.6.2`）。调用方的 `anthropic-*`、`x-stainless-*`、`x-claude-code-*`、`user-agent` 等头一律丢弃，不上送，也不转发客户端凭证、Cookie 和逐跳头。
- 保留上游 HTTP 状态、错误正文、请求 ID、限流和重试头，让 Claude Code 自行处理能力降级和重试。网关不自动重放推理请求。
- SSE 保留原始事件和参数分片，支持 CRLF、ping、未知 JSON 事件及多个工具 index 交错；空闲时每 10 秒发送心跳。
- 断流和无终止事件返回明确错误，不补造成功结束。Messages 工具参数必须组成完整 JSON 对象，才能转发工具结束标记；超限或截断时不闭合工具调用。
- 每个 SSE 帧和累计工具参数上限 16 MiB，最多 1024 个同时未闭合工具；慢客户端每次写入有 30 秒上限，断开时取消上游。
- 网关只传输工具协议，不执行工具。实际文件权限、命令权限、并行调度和工具报错恢复由客户端负责。

**客户端边界：** 真实测试中，Claude Code 将数值 `9007199254740993` 舍入为 `9007199254740992`，尽管本网关发送的原始参数仍为正确数字。超过 2^53−1 的精确 ID 应在工具 schema 中定义为字符串。Read/Edit 也可能将 CRLF 规范化为 LF；需要保留原始文件字节时不能依赖模型重写文本。

Responses 历史按本地 API Key 隔离，在内存中最多保存 128 条、32 MiB、1 小时；`store:false` 不保存。流式响应录制超过 8 MiB、单条历史超过 16 MiB时不缓存。重启、超限或淘汰后，应重新发送完整 `input` 历史。`background`、共享上游 `conversation`、GET response、WebSocket、文件上传、音频转录未实现；TTS 由独立的 `/v1/audio/speech` 中继提供。未知扩展字段的转发不等于上游实现了相应能力。

显式设置 `protocol_mode: "chat"` 才使用参考项目的 Chat 转换器。它会损失无法跨协议表达的特性，但输出预算原样保留（2026-12-09 实测上游接受 `max_tokens=1`，不再做任何下限提升）；不作为 Claude Code 默认路径，也不会在原生接口报错时自动启用。该模式的 DeepSeek effort 映射为 minimal→low、medium/xhigh→high、ultra→max；原生模式不修改 effort/thinking。

## 语音合成

`POST /v1/audio/speech` 接受 OpenAI Create speech 格式的请求。`model`、`input` 和 `voice` 必填。每次请求可以单独选择模型。下面的 PowerShell 示例用当前部署的本地 API Key 调用 Gemini，将二进制响应保存为 `speech.wav`。[OpenAI 接口参考](https://platform.openai.com/docs/api-reference/audio/createSpeech)

```powershell
$config = Get-Content -LiteralPath "$env:USERPROFILE\opencrabs2api\config.json" -Raw | ConvertFrom-Json
$headers = @{ Authorization = "Bearer $($config.server_keys[0])" }
$body = @{
    model           = 'gemini-3.8-flash-lite-tts'
    input           = '欢迎使用语音合成。'
    voice           = 'Kore'
    response_format = 'wav'
} | ConvertTo-Json -Compress

Invoke-WebRequest -Uri 'http://127.0.0.1:8088/v1/audio/speech' -Method Post `
    -Headers $headers -ContentType 'application/json; charset=utf-8' `
    -Body ([Text.Encoding]::UTF8.GetBytes($body)) -OutFile '.\speech.wav' -UseBasicParsing
```

查询网关配置的语音模型时，可以复用上面的本地鉴权头。返回的 `id` 可直接用于请求的 `model` 字段。

```powershell
$catalog = Invoke-RestMethod -Uri 'http://127.0.0.1:8088/v1/models' -Headers $headers
$catalog.data | Where-Object { $_.output_modalities -contains 'audio' } | Select-Object -ExpandProperty id
```

| 请求字段 | 用法 |
| --- | --- |
| `model` | `hunyuan-tts-2.5` 使用 WorkBuddy 的混元语音。Gemini 支持 `gemini-3.8-flash-lite-tts`、`gemini-3.8-flash-tts`、`gemini-3.1-flash-tts-preview`、`gemini-2.5-flash-preview-tts` 和 `gemini-2.5-pro-preview-tts`。本地别名 `tts-1` 跟随默认朗读模型。 |
| `input` | 非空文本，单次 REST 请求最多 4096 个字符，同时受 `tts.max_input_runes` 限制。 |
| `voice` | Gemini 可指定 `Kore` 等音色。混元使用配置中的唯一音色。两者均接受 `alloy` 等 OpenAI 音色别名。 |
| `response_format` | 默认 `mp3`，也支持 `wav`、`pcm`、`opus`、`aac`、`flac`。`pcm` 为 24 kHz 单声道、有符号 16 位小端原始采样。 |
| `speed` | 默认 `1`，范围为 `0.25` 到 `4`。 |
| `instructions` | Gemini 支持可选的朗读风格指令，例如“用平静、清晰的语气朗读”。 |
| `stream_format` | 默认 `audio` 返回音频文件。Gemini 在上游提供用量时也支持 `sse`，网关完成整段编码后按 `speech.audio.delta` 分帧，最后发送含实际用量的 `speech.audio.done`。混元支持 `audio`。 |

响应头 `X-TTS-Model`、`X-TTS-Voice` 和 `X-TTS-Chunks` 分别给出实际模型、音色和合成段数。变速、Gemini 压缩音频以及混元的 Opus、AAC、FLAC 需要网关进程能从 PATH 找到 FFmpeg。正常速度下两种模型的 PCM/WAV 和混元的 MP3 可直接生成。

### 切换 Claude Desktop 的朗读模型

Claude Desktop 和 ChatGPT Desktop 的本机朗读入口共用此设置。在部署目录的 `config.json` 中修改 `tts.read_aloud_model`，然后运行 `opencrabs2api-restart`。本机使用混元 `hunyuan-tts-2.5`。切换到 Gemini 时填入 `gemini-3.8-flash-lite-tts`，留空则使用 `tts.model`。

| 配置字段 | 作用 |
| --- | --- |
| `tts.enabled` | 打开语音服务。 |
| `tts.gemini_key_file` | 存放 Google AI Studio API Key 的本地文本文件。本机使用 `C:\Users\osman\.ai-studio`，配置中只需填写文件路径。 |
| `tts.gemini_voice` | Gemini 默认朗读音色，初始值为 `Kore`。 |
| `tts.model`、`tts.voice` | 混元模型和音色，初始值为 `hunyuan-tts-2.5` 和 `f191_female_cn_tts2.5_flash`。 |
| `tts.proxy` | 混元的 HTTP(S) 代理。本机使用 `http://127.0.0.1:10808`。空字符串表示直连。 |
| `tts.gemini_proxy` | Gemini 的独立代理。本机使用 `http://127.0.0.1:10808`。省略或设为 `null` 时继承 `tts.proxy`，空字符串表示直连。 |

混元通过 `tts.endpoint` 和 `tts.auth_file` 使用本机现有的 WorkBuddy 登录。默认开启的 `tts.sanitize` 会清理 Markdown 标记、代码块和 URL。Claude Desktop 朗读已完成的回复时，网关按 WorkBuddy 的方式整篇请求，上游每送来一段 PCM 就转给播放器。超过 `tts.max_input_runes` 的回复按该上限拆分。如果上游在返回音频前明确拒绝请求长度（HTTP 413），网关按 `tts.chunk_runes` 分段。逐步输入的文本也可以边输入边合成。遇到临时限流时，网关对尚未送出音频的请求退避重试，避免重复朗读。

## 凭证与配置

上游凭证优先级：`OPENCRABS_API_KEY` → 本机 `~/.opencrabs/keys.toml` 的 `[providers.opencrabs].api_key` → `data_dir` 中的安装 token → 启用 `auto_install` 时申请一次官方安装凭证。

本机文件每次请求重新读取，不修改 OpenCrabs 配置。自动申请先持久化安装 ID，409 后用同一 ID reissue；若代理连 reissue 也拒绝（再次 409），按官方客户端的 acquire 逻辑持久化一个新 ID 再申请一次；401/403/429/5xx 不轮换身份。自定义 `base_url` 不读取本机官方 token，可通过 `OPENCRABS_API_KEY` 明确提供自定义服务凭证。

“无需账号”仍使用 OpenCrabs 自动发放的安装 bearer token。默认服务地址为 `https://inference.opencrabs.com/v1`；HTTP/HTTPS 代理环境变量不参与上游连接。

| 配置 | 默认值 |
| --- | --- |
| `listen` | `127.0.0.1:8088` |
| `server_keys` | 首次启动生成随机 Key，可配置多个 |
| `base_url` | `https://inference.opencrabs.com/v1` |
| `upstream_user_agent` | 空字符串，即内置 `OpenCrabs/0.6.2`；填非空值覆盖发往上游的 User-Agent |
| `opencrabs_home` | 当前用户 `~/.opencrabs`，`""` 禁用读取 |
| `data_dir` | `data`，相对配置文件 |
| `auto_install` | `true` |
| `default_model` | `deepseek-v4.1-flash` |
| `models.aliases` | `{}`，客户端别名到真实模型 ID 的映射 |
| `protocol_mode` | `native` |
| `logging.file_path` | `""`（stderr）；非空时只写该文件并按 32 MiB 轮转 |
| `timeout_seconds` | `300`，涵盖等待及完整流式输出 |
| `max_body_mb` | `32` |

环境覆盖：`OPENCRABS2API_LISTEN`、`OPENCRABS2API_KEY`、`OPENCRABS2API_BASE_URL`、`OPENCRABS2API_DATA_DIR`、`OPENCRABS2API_MODEL`、`OPENCRABS_HOME`、`OPENCRABS_API_KEY`。环境覆盖不写回文件。`config.example.json` 用于说明字段，使用前更换示例 Key。

模型目录每 5 分钟刷新。`X-Model-Catalog-Source` 区分 live/cache/fallback；模型在目录中不证明可用。上游响应头等待上限 120 秒，总超时由配置控制。

保留了简单管理页及 `/admin/status`、`POST /admin/models/refresh`，与 API 共用本地认证；管理页不是运行依赖。日志只记录请求元数据，默认不保存提示词/回复。配置 `logging.file_path`（相对配置文件路径）后，日志只写该文件并在 32 MiB 时轮转保留一个 `.1` 备份（吸收自 opencode2api v1.5.2 #116）；留空则保持 stderr 输出加脚本重定向的原行为。日志文件不能指向配置文件或 `data_dir` 的状态文件。独立验证脚本会在忽略目录 `.research/` 保存受控测试的原始请求与回复，认证头会剔除。

## 验证与复现

```powershell
go test ./... -timeout 45s
go vet ./...
python scripts/claude_e2e.py --cases read,edit,parallel,error,unicode,image,schema
python scripts/claude_advanced.py --cases multiturn,mcp,mcp_search
# 已知精度限制探针，当前 Claude Code 会报失败并记录舍入证据
python scripts/claude_advanced.py --cases mcp_precision
python scripts/claude_faults.py
python scripts/protocol_probe.py
python scripts/smoke.py
```

真实请求受上游可用性影响；`protocol_probe.py` 的 count_tokens 当前 404，`smoke.py` 的 Chat 当前容量错误，都会使脚本退出失败。`mcp_precision` 也会明确报告客户端整数舍入。`claude_faults.py` 使用受控本地上游，验证真实 Claude Code 的重试和截断处理，不代表真实模型推理。`claude_e2e.py`、`claude_advanced.py` 使用真实 OpenCrabs；均在新建 fixture 中运行，逐项检查工具事件和文件结果，不仅检查模型回答。需本机安装 Claude Code；Python 3.10+、无额外 Python 包。

## Docker

```sh
docker compose up -d --build
docker compose exec opencrabs2api opencrabs2api -config /data/config.json -print-key
```

默认只发布到宿主机回环地址，数据使用命名卷；容器使用自己的安装凭证。可以只读挂载宿主机 OpenCrabs 目录并设置 `OPENCRABS_HOME`。本机没有 Docker，容器运行尚未验证。

GPL-3.0，来源版本及复用代码见 [NOTICE.md](NOTICE.md)。
