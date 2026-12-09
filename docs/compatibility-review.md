# 协议审查与验证设计

2026-11-11。重点为 Claude Code 2.1.322 的实际工具工作流。

## 修改前的证据与结论

1. OpenCrabs 自身使用 Chat API，不代表其网关只提供 Chat API。实际直接 POST 官方 `/v1/messages` 和 `/v1/responses` 均得到 HTTP 200 和 `OK`。上一版对所有客户端强制做跨协议转换，依据不足。
2. Claude Code 官方网关规范要求保留 `anthropic-*`、beta 与对应请求字段、完整 SSE、ping、原始错误及重试响应头。当前网关丢弃这些头，而且重写错误，可能破坏客户端自动降级。
3. Anthropic 的工具 `input` 是 JSON 对象，OpenAI 工具 arguments 是 JSON 字符串。工具名称、调用 ID、字符串中的引号/反斜线/换行、Unicode、大整数都必须不变。当前通用解码使用 float64，会让超过 2^53 的参数丢失精度。
4. Claude Code 会发送 system 数组、cache_control、adaptive thinking、output_config、strict、defer_loading、tool_reference、context_management 等字段。它们不能因为转换器暂不认识就被无声删除；支持与否应由原生接口明确回答。
5. DeepSeek 工具模式要求所有相关 assistant 回合完整回传 reasoning_content，包括没有调用工具的回合。不能用虚构的 reasoning 文本代替真实历史，也不能为了 Anthropic 形状伪造厂商签名。
6. HTTP 200、拿到模型列表、单句回答均不证明工具循环可用。必须让真实 Claude Code 执行工具，再检查后续模型请求和最终文件/命令结果。

## 实现边界

- 默认逐协议原生转发：Chat → Chat、Messages → Messages、Responses → Responses。保留完整请求、响应和未知扩展，不自行重构工具调用。
- 只有显式配置 Chat-only 兼容模式时才启用原有转换器；不能因一个失败响应自动更换协议重放请求。
- 本地认证与上游 token 分离。仅转发协议/客户端元数据，不转发调用者认证、Cookie 或 hop-by-hop 头。
- SSE 持续输出、保留原始帧与 ping；观察完成/错误/usage 不应依赖全部内容块枚举。中途断流必须失败，不补造成功结束或执行不完整工具参数。
- Responses 的本地 previous_response_id 保持 API Key 隔离和有界存储。未知/淘汰 ID 返回明确错误；不把其他调用者的 ID交给共享上游 token。
- count_tokens 优先原生转发。没有上游计数时允许 Claude Code 使用官方说明的本地估算，不把字符估算当作真实 tokenizer 结果。
- 不主动重试已经输出内容或工具调用的请求；保留上游重试信号供客户端决定。

## 验证矩阵

| 领域 | 必须验证的行为 | 验证方式 |
| --- | --- | --- |
| 基础请求 | system/消息顺序、模型、max_tokens、stop、未知字段与 beta | 原始字节回归 + 真实 Claude Code 请求 |
| 工具定义 | JSON Schema、strict、defer_loading、input_examples、长 MCP 名称 | 原生无损回归 + Claude Code/MCP |
| 工具参数 | 引号、反斜线、换行、中文/emoji、嵌套、空对象、大整数 | 分片回归 + 文件/MCP 结果 |
| 工具生命周期 | 单调用、多个并行调用、ID 配对、多轮、is_error、重试修正 | 真实 Claude Code Read/Edit/命令执行；当前版本用 Edit 创建文件 |
| 流式 | 参数跨 TCP/SSE 分片、不同 index 交错、ping、未知事件、usage | 原始帧回归 + 官方客户端解析 |
| 终止 | end_turn/tool_use/max_tokens/stop_sequence、截断、无终止事件 | 故障注入 + Claude Code 行为 |
| 推理 | adaptive/enabled/disabled、签名、工具后历史、不同 effort | 真实上游 + 请求回录 |
| 多模态 | 图片/文档/工具结果内容块不损坏 | 字节回归；真实模型能力另列 |
| 兼容恢复 | 400 beta/签名/角色错误、429/529/Retry-After/x-should-retry | 故障注入 + 原始响应保留 |
| 运行边界 | 客户端取消、超时、慢客户端、并发、请求大小、认证隔离 | Go 集成测试 |
| 会话 | 连续用户输入、工具结果回传、Responses ID 隔离与淘汰 | 真实 Claude Code + Go 集成测试 |

真实 Claude Code 的受控上游测试只证明客户端与网关的协议行为；只有连接 OpenCrabs 实际模型并完成任务才记为真实模型通过。两类结果分别记录，不混用。

## 依据

- [Claude Code gateway compatibility](https://code.claude.com/docs/en/llm-gateway-protocol)
- [Claude Code headless mode](https://code.claude.com/docs/en/headless)
- [Anthropic tool definitions](https://platform.claude.com/docs/en/agents-and-tools/tool-use/implement-tool-use)
- [Anthropic streaming](https://platform.claude.com/docs/en/build-with-claude/streaming)
- [Anthropic token counting](https://platform.claude.com/docs/en/build-with-claude/token-counting)
- [DeepSeek thinking and tool history](https://api-docs.deepseek.com/guides/thinking_mode)
- [Anthropic TypeScript MessageStream accumulator](https://github.com/anthropics/anthropic-sdk-typescript/blob/main/src/lib/MessageStream.ts)
