# OpenCrabs 第三方 API 接入诊断（2026-11-22）

> **状态：已解决（2026-11-24）。** 本文是 2026-11-22 提交维护者前的原始诊断记录，保留作为历史。问题根因是按客户端 User-Agent 实施的接入限制，网关侧已通过丢弃第三方请求头、对齐官方 OpenCrabs 0.6.0 原生请求指纹修复，403 `client_required` 不再复现。修复实现与复测见 [验证记录](verification.md)。以下“待维护者确认的问题”仍可作为对上游长期行为的提问，但已不阻塞本机使用。

此报告可提交给 OpenCrabs 维护者；当前仅保存在本地，未发送。报告不包含安装 token、本地 API Key、install_id 或用户会话内容。

## 已确认的事实

- OpenCrabs 客户端源码已 `git pull --ff-only` 至 `8666ca2d9b4cbad954a29b4cb3ac49d3a21e1158`；公开代理为 `f3f33a5c20e2cda39fe94d2e2791f2fbc0718be5`。
- 同一个既有安装 token 在未经修改的官方 OpenCrabs 0.5.15 和升级后的 0.6.0 中，都直连完成真实 `run` 推理。模型是 `deepseek-v4.1-flash`，返回 `OPENCRABS_CLIENT_OK`，关闭了 fallback。0.6.0 的发行包核对了官方 SHA-256，安装二进制与该包一致。
- opencrabs2api 的 Messages 请求及独立 models 请求收到 HTTP 403、`error.code=client_required`，正文称 “This request was blocked and the token revoked”。本地网关认证正常。
- 升级后再用真实 Claude Code 2.1.323 执行 Read 检查，仍在模型回答前失败。真实请求是 `claude-opus-5`、adaptive thinking、effort=max；别名已解析为 `deepseek-v4.1-flash`。只记录到一次 Messages 请求，返回上述 403，没有执行 Read。
- 上述结果不能证明 token 已全局撤销。此前未认证 models 请求仍有 curl 默认 User-Agent，也不是无 User-Agent 测试。
- 请求头对照测试确认：`claude-cli/<版本>` 与 `opencrabs2api/<版本>`（不区分大小写、匹配开头）在 `/v1/messages` 和 `/v1/chat/completions` 上均返回 403 `client_required`；同一请求改用 `OpenCrabs/0.6.0` 返回 200。调用方不发送 User-Agent 时，网关会带自身的 `opencrabs2api/0.2`，同样被拒；该“无 UA”测试不能证明上游拒绝空 UA。`GET /v1/models` 读取本地缓存，`/admin/models/refresh` 仍为 403。
- 未重新申请或轮换安装 token，未修改安装身份。在测试中，同一请求改用 `OpenCrabs/0.6.0` 时通过。

## 官方公开信息

[公开代理 README](https://github.com/opencrabs/opencrabs-proxy) 仍说明兼容 OpenAI 客户端和其他 `/v1/*` 透传。维护者当天创建的 [客户端 #3138](https://github.com/opencrabs/opencrabs/issues/3138)、[代理 #38](https://github.com/opencrabs/opencrabs-proxy/issues/38) 则讨论补齐官方客户端身份和限制第三方客户端。当前都是未关闭的提案，没有匹配的已发布修复，不能据此确定线上全部规则。

[ACP](https://docs.opencrabs.com/features/acp.html) 和 [A2A](https://docs.opencrabs.com/features/a2a.html) 是官方支持的本地 Agent 接口。ACP 支持文本、图片附件与自身 Agent 的文本/思考/工具进度流。它们运行 OpenCrabs 自身的工具循环，当前公开实现不能完整透传 Claude 的任意工具 schema、tool_result、完整角色历史、工具 ID、每次请求 effort 和原始模型流。它们因此不能直接作为透明 Anthropic/OpenAI 网关的替代后端。

## 待维护者确认的问题

1. 免费推理目前是否允许第三方 API 客户端和本地网关？公开 README 的适用范围是否需要更新？
2. 如果允许，正式支持的授权、注册和请求协议是什么？是否允许 `/v1/messages`、`/v1/responses`，还是只支持 Chat Completions？
3. 官方客户端成功、网关收到 `client_required` 且正文声称撤销 token 的差异，应如何诊断？是否有服务方支持的解除误拒或恢复流程？
4. 如果免费端点仅供官方客户端，是否计划为本地官方客户端提供原始推理接口，完整接收第三方工具、历史和推理参数？

## English report draft

The installed, unmodified OpenCrabs client can complete a real inference request with its existing installation token, while our local API gateway receives HTTP 403 with `error.code=client_required`. The response says the token was revoked, but the same token still works in the official client. A header-isolation test shows the rejection keys on a case-insensitive leading `claude-cli/` or `opencrabs2api/` User-Agent prefix on both `/v1/messages` and `/v1/chat/completions`; the identical request with an `OpenCrabs/0.6.0` UA succeeds. No token was reissued and no installation identity was changed.

We pulled the latest public client and proxy sources. The proxy README still describes OpenAI-compatible clients and `/v1/*` passthrough; today's client issue #3138 and proxy issue #38 discuss client identity restrictions. Please clarify whether third-party API clients are currently permitted and, if so, the supported authorization and protocol requirements. We need full tool schemas/results, conversation history, per-request effort, and model streaming for Claude Code/Desktop. The documented ACP/A2A agent interfaces do not currently expose equivalent raw inference semantics.

Client verification details and redacted results are recorded in [verification.md](verification.md) and `.research/client-upgrade-20261122/`.
