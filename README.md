# opencrabs2api

将 OpenCrabs 内置推理服务接入 Claude Code、Anthropic Messages、OpenAI Responses 和 Chat Completions 客户端的 Go 网关。默认直连、复用本机 OpenCrabs 安装凭证（无需账号登录），运行不需要 Node.js、Python 或数据库；默认按客户端协议**原生转发**（保留工具定义、thinking、beta 字段与原始错误），参考 [opencode2api](https://github.com/jasonxu114514/opencode2api) 的转换代码仅在显式设置的 Chat 模式下使用。

当前状态：上游接入限制（`403 / client_required`）已通过对齐官方请求指纹解决（见[维护者诊断报告](docs/upstream-access-report.md)）；版本更新与实测记录见 [CHANGELOG.md](CHANGELOG.md) 与[验证记录](docs/verification.md)。

## 启动

本机 Windows 部署位于 `C:\Users\osman\opencrabs2api`，日常命令（位于用户 PATH 的 `~/.local/bin`）：

```powershell
opencrabs2api-start    # 后台启动，重复执行不建第二实例；-Foreground 前台运行
opencrabs2api-status
opencrabs2api-restart
opencrabs2api-stop
```

部署目录只放运行文件（`bin/opencrabs2api.exe`、`scripts/`、`config.json`），日志与模型缓存写入 `state/`。从源码构建/更新（需 Go 1.24+）：

```powershell
cd E:\opencrabs2api
go build -trimpath -o opencrabs2api.exe ./cmd/opencrabs2api
opencrabs2api-stop; .\scripts\deploy.ps1; opencrabs2api-start
```

`deploy.ps1` 默认部署到 `~\opencrabs2api`（`-DeployDir` 可指定），首次部署复制配置并设 `data_dir` 为 `state`，后续保留部署配置。客户端所需的本地 Key 只在自己的终端看：

```powershell
& "$env:USERPROFILE\opencrabs2api\bin\opencrabs2api.exe" -config "$env:USERPROFILE\opencrabs2api\config.json" -print-key
```

直接运行源码构建适合开发（或 `scripts/start.ps1`），首次启动创建 `config.json` 与随机 Key 并监听 `127.0.0.1:8088`，已有部署运行时不要再启源码实例占同一端口。Linux/macOS：`go build -trimpath -o opencrabs2api ./cmd/opencrabs2api && ./opencrabs2api`（参数 `-config`/`-listen`/`-version`/`-print-key`）。配置修改后重启生效。Termux 部署见 [deploy/termux/opencrabs2api.md](deploy/termux/opencrabs2api.md)。

## Claude Code

网关运行后在项目目录直接执行 `claude`（或 `claude -p '…'` 无界面调用），工具由 Claude Code 执行并管理权限。在 `~/.claude/settings.json` 的相关字段保留以下预算（内置模型窗口固定 200k，160k 为本地自动压缩设置；`--bare`/`--restricted` 会跳过用户设置）：

```json
{ "env": {
  "CLAUDE_CODE_MAX_CONTEXT_TOKENS": "200000",
  "CLAUDE_CODE_AUTO_COMPACT_WINDOW": "160000",
  "CLAUDE_CODE_MAX_OUTPUT_TOKENS": "32000"
} }
```

| 项目 | 值 |
| --- | --- |
| Anthropic Base URL | `http://127.0.0.1:8088`（不要附加 `/v1`） |
| OpenAI Base URL | `http://127.0.0.1:8088/v1` |
| API Key | `config.json` 的 `server_keys`（不是 OpenCrabs token） |
| 当前模型 | `deepseek-v4.1-flash`（以 `/v1/models` 为准） |
| 模型别名 | `opencrabs`、`default`、`combo`、`opencrabs/<模型名>`；`combo` 解析到 `default_model` |

支持 `Authorization: Bearer …` 或 `x-api-key: …`（同时提供以 Authorization 为准）。Claude Code 的主模型及默认 Sonnet/Opus/Haiku 必须指向真实可用的 OpenCrabs 模型。可在配置里加别名（`config.example.json` 有示例）：

```json
{ "models": { "aliases": { "claude-opencrabs": "deepseek-v4.1-flash" } } }
```

客户端发别名时网关向上游发送目标模型，响应中的模型标签保持客户端所用别名（响应头 `X-OpenCrabs2API-Model`/`X-OpenCrabs2API-Model-Alias` 分别标识目标与别名）；`/v1/models` 会列出目标在目录中的别名（`alias_for`/`display_name`）。别名区分大小写、目标须为真实模型 ID（不能链式/自指/指向内置名），显式别名优先，修改后重启。

## 接口与工具协议

| 路由 | 行为 |
| --- | --- |
| `GET /v1/models` | 上游目录、磁盘缓存、备用目录与本地语音模型，可按 `output_modalities` 筛选；带 `client_version`（Codex）时按下方 Codex 目录格式返回 |
| `POST /v1/messages` | 原生 Messages JSON/SSE，保留 `?beta=true` |
| `POST /v1/messages/count_tokens` | 原生转发（当前上游 404，Claude Code 可自估） |
| `POST /v1/responses` | 原生 Responses JSON/SSE；本地 `previous_response_id` |
| `POST /v1/chat/completions` | 原生 Chat JSON/SSE |
| `POST /v1/images/generations` | 原生 JSON；默认图像模型 `gemini-2.5-flash-image` |
| `POST /v1/audio/speech` | OpenAI Create speech 格式，按 `model` 选混元或 Gemini TTS |
| `GET /api/ws/text_to_speech/text_stream` | Claude Desktop Read Aloud WebSocket（按客户端采样率逐段返回 PCM） |
| `HEAD /api/hello` | Claude Code 连接预热 |
| `GET /healthz` | 本地进程存活（不代表上游推理可用） |

原生模式不重建工具名/ID/Schema/`tool_choice`/reasoning/签名/内容块或未知字段：除别名改写与 Responses 历史展开外正文按原始字节发送（重编码时保留数字精度）。发往上游只带 `Authorization`、`User-Agent`（默认 `OpenCrabs/0.6.2`，可用 `upstream_user_agent` 覆盖）、`Accept` 与有正文时的 `Content-Type`；调用方的 `anthropic-*`、`x-stainless-*`、`x-claude-code-*`、`user-agent`、凭证、Cookie 与逐跳头一律丢弃。上游状态、错误正文、请求 ID 与限流头原样保留交客户端处理，网关不自动重放推理请求。SSE 保留原始事件与分片（CRLF、ping、未知事件、多工具交错），空闲每 10 秒心跳；断流或无终止事件明确报错、绝不补造成功结束，工具参数未完整成 JSON 对象时不闭合工具调用；单帧与累计工具参数上限 16 MiB、最多 1024 个未闭合工具，慢客户端写超时 30 秒、断开即取消上游。网关只传输工具协议、不执行工具。

两个客户端边界：超过 2^53−1 的整数 ID，Claude Code 自身可能舍入，应在 schema 中定义为字符串；Read/Edit 可能把 CRLF 规范为 LF，需保留原始字节时不能依赖模型重写。

Responses 历史按本地 Key 隔离（内存最多 128 条/32 MiB/1 小时，`store:false` 不存，流式录制超 8 MiB 或单条超 16 MiB 不缓存，重启/淘汰后需重发完整 `input`）。`background`、共享上游 `conversation`、GET response、WebSocket、文件上传、音频转录未实现。

显式设置 `protocol_mode: "chat"` 才用 Chat 转换器（损失不可跨协议表达的特性，不自动回退，Claude Code 不用此模式）；其 DeepSeek effort 映射为 minimal→low、medium/xhigh→high、ultra→max，原生模式不改 effort/thinking。

## 语音合成

`POST /v1/audio/speech` 用 OpenAI Create speech 格式，`model`、`input`、`voice` 必填：

```powershell
$config = Get-Content -LiteralPath "$env:USERPROFILE\opencrabs2api\config.json" -Raw | ConvertFrom-Json
$headers = @{ Authorization = "Bearer $($config.server_keys[0])" }
$body = @{ model='gemini-3.8-flash-lite-tts'; input='欢迎使用语音合成。'; voice='Kore'; response_format='wav' } | ConvertTo-Json -Compress
Invoke-WebRequest -Uri 'http://127.0.0.1:8088/v1/audio/speech' -Method Post -Headers $headers -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes($body)) -OutFile '.\speech.wav' -UseBasicParsing
```

语音模型查 `GET /v1/models` 中 `output_modalities` 含 `audio` 的 `id`（同一鉴权头）。混元用 `hunyuan-tts-2.5`（WorkBuddy 登录，固定配置音色）；Gemini 支持 `gemini-3.8-flash-lite-tts`、`gemini-3.8-flash-tts`、`gemini-3.1-flash-tts-preview`、`gemini-2.5-flash-preview-tts`、`gemini-2.5-pro-preview-tts`；别名 `tts-1` 跟随默认朗读模型。字段要点：`input` 非空且受 `tts.max_input_runes` 限制；`voice` Gemini 可指定（如 `Kore`），两者接受 `alloy` 等 OpenAI 音色别名；`response_format` 默认 `mp3`，另支持 `wav/pcm/opus/aac/flac`（`pcm` 为 24 kHz 单声道 s16le）；`speed` 默认 1（0.25–4）；`instructions` 仅 Gemini；`stream_format: sse` 仅 Gemini 支持分帧。响应头 `X-TTS-Model`/`X-TTS-Voice`/`X-TTS-Chunks` 给出实际模型、音色与段数；变速、Gemini 压缩音频、混元 Opus/AAC/FLAC 需 PATH 里有 FFmpeg。

切换 Claude Desktop/ChatGPT Desktop 朗读模型：改部署 `config.json` 的 `tts.read_aloud_model` 后 `opencrabs2api-restart`（留空用 `tts.model`）。关键配置：`tts.enabled`、`tts.gemini_key_file`（AI Studio Key 文件路径）、`tts.gemini_voice`（默认 `Kore`）、`tts.model`/`tts.voice`（混元，默认 `hunyuan-tts-2.5`/`f191_female_cn_tts2.5_flash`）、`tts.proxy`/`tts.gemini_proxy`（代理，空直连，后者省略继承前者）、`tts.sanitize`（默认清理 Markdown/代码块/URL）、`tts.max_input_runes`、`tts.chunk_runes`。朗读按 WorkBuddy 方式整篇请求并逐段转发 PCM；超长按上限拆分，上游 413 时按 `chunk_runes` 分段；未送出音频前对临时限流退避重试。

## 凭证与配置

上游凭证优先级：`OPENCRABS_API_KEY` → `~/.opencrabs/keys.toml` 的 `[providers.opencrabs].api_key` → `data_dir` 安装 token → `auto_install` 时申请。每次请求重读本机文件、不修改 OpenCrabs 配置；申请先持久化安装 ID，409 同 ID reissue、再被拒才换新 ID，401/403/429/5xx 不轮换身份。自定义 `base_url` 不读取本机 token，须用 `OPENCRABS_API_KEY`。默认上游为 `https://inference.opencrabs.com/v1` 且直连（忽略代理环境变量）。

| 配置 | 默认值 |
| --- | --- |
| `listen` | `127.0.0.1:8088` |
| `server_keys` | 首次启动生成随机 Key，可配多个 |
| `base_url` | `https://inference.opencrabs.com/v1` |
| `upstream_user_agent` | `""`（内置 `OpenCrabs/0.6.2`），非空覆盖 UA |
| `opencrabs_home` | `~/.opencrabs`，`""` 禁用 |
| `data_dir` | `data`（相对配置文件） |
| `auto_install` | `true` |
| `default_model` | `deepseek-v4.1-flash` |
| `models.aliases` | `{}` |
| `models.codex_catalog_file` | `""`（未启用）；Codex ModelsResponse JSON 文件路径，Codex 请求目录时原样返回 |
| `protocol_mode` | `native` |
| `logging.file_path` | `""`（stderr）；非空只写该文件并按 32 MiB 轮转 |
| `timeout_seconds` | `300`（含完整流式输出） |
| `max_body_mb` | `32` |

环境覆盖（不写回文件）：`OPENCRABS2API_LISTEN/KEY/BASE_URL/DATA_DIR/MODEL`、`OPENCRABS_HOME`、`OPENCRABS_API_KEY`。字段全貌见 `config.example.json`（使用前更换示例 Key）。模型目录每 5 分钟刷新（`X-Model-Catalog-Source` 区分 live/cache/fallback，在目录中不证明可用）。管理页与 `/admin/status`、`POST /admin/models/refresh` 共用本地认证、非运行依赖；日志只记请求元数据（不存提示词/回复），配置 `logging.file_path` 后只写该文件轮转（不得指向配置文件或 `data_dir` 状态文件），留空保持 stderr 加脚本重定向。

## 验证与复现

```powershell
go test ./... -timeout 45s; go vet ./...
python scripts/claude_e2e.py --cases read,edit,parallel,error,unicode,image,schema
python scripts/claude_advanced.py --cases multiturn,mcp,mcp_search
python scripts/claude_faults.py; python scripts/protocol_probe.py; python scripts/smoke.py
```

真实脚本受上游可用性影响（`protocol_probe.py` 的 count_tokens、`smoke.py` 的 Chat 仍可能失败；`mcp_precision` 探针对客户端整数舍入预期失败）。`claude_faults.py` 用受控本地上游，其余真实脚本在新建 fixture 中逐项核对工具事件与文件结果，细节见[验证记录](docs/verification.md)。

## Docker

```sh
docker compose up -d --build
docker compose exec opencrabs2api opencrabs2api -config /data/config.json -print-key
```

默认只发布到宿主机回环、数据用命名卷、容器用自有安装凭证；可只读挂载宿主 OpenCrabs 目录并设 `OPENCRABS_HOME`。容器运行尚未验证。

GPL-3.0。更新日志见 [CHANGELOG.md](CHANGELOG.md)。
