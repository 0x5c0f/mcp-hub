# 错误码定义

状态：阶段 4 已实现版（2026-12-30 更新）
更新日期：2026-12-30
依据：MCP 规范 `2026-07-28/basic/index.mdx` 错误码分配策略（`-32000..-32019` legacy 不得新用；`-32020..-32099` 规范保留；应用自定义错误 SHOULD 分配在 `-32768..-32000` 之外）；`basic/transports/streamable-http.mdx` HTTP 状态要求；SDK `mcp/shared.go` 常量（`CodeHeaderMismatch=-32020`、`CodeMissingRequiredClientCapabilities=-32021`、`CodeUnsupportedProtocolVersion=-32022`）。

## 1. JSON-RPC 标准错误（-32768..-32000）

| 码 | 名称 | 何时返回 |
|---|---|---|
| `-32700` | Parse error | 请求体不是合法 JSON（SDK/net/http 层） |
| `-32600` | Invalid Request | 不是合法 JSON-RPC 2.0（缺 jsonrpc/id 等）、batch 不支持（网关不接受 JSON-RPC batch，SDK 可能返回 invalid） |
| `-32601` | Method not found | 未实现方法：`resources/*`、`prompts/*`、`completion/complete`、`logging/setLevel`、旧版 `tools/list` 之外未注册方法等；2026-07-28 Streamable HTTP 下规范要求 HTTP 404 + `-32601` |
| `-32602` | Invalid params | 参数结构非法、`_meta` 缺必需字段（2026-07-28，HTTP 400）、工具不存在/不可见/被折叠隐藏（统一消息 `unknown tool "<name>"`，`data.reason=unknown_tool`）、`find_tools` cursor/limit 非法、`call_tool` 参数形态非法、工具参数 Schema 校验失败（`data.reason=schema_invalid`）；其余 `data.reason=invalid_params` |
| `-32603` | Internal error | 网关内部 panic 恢复后的兜底、未分类内部错误 |

## 2. MCP 规范保留错误（-32020..-32099）

| 码 | 名称 | HTTP 状态 | 何时返回 |
|---|---|---|---|
| `-32020` | `HeaderMismatch` | 400 | `Mcp-Protocol-Version`/`Mcp-Method`/`Mcp-Name`/`Mcp-Param-*` 与 body 不一致、缺失必需头、非法头编码（SDK 实现） |
| `-32021` | `MissingRequiredClientCapabilities` | 400 | 处理请求需要客户端未声明的能力（SDK 实现；首版 Tools 路径一般不触发） |
| `-32022` | `UnsupportedProtocolVersion` | 400 | 请求的协议版本未实现，`data: {"supported":[...],"requested":"..."}`（SDK 实现） |

**禁止输出**：`-32002`（旧版 resource not found）、`-32042`（旧版 URL elicitation required）等 2026-07-28 明确禁止的码；`-32000..-32019` 不新分配。

## 3. 网关应用错误码（1001–1999，位于 JSON-RPC 保留区之外）

在 JSON-RPC `error.code` 中返回（HTTP 200，除非另有说明）；`error.message` 固定英文短句；`error.data` 仅允许非敏感字段（`request_id`、`retry_after_seconds`、`reason` 枚举），不得含 Token、上游原始错误文本、内部路径。

| 码 | 常量名 | 含义 | 传输层位置 | `message` |
|---|---|---|---|---|
| `1001` | `CodeAuthRequired`（HTTP 层标识，不作为 JSON-RPC error 输出） | 认证失败/缺失（实现：HTTP 层统一返回纯 JSON 错误体，不作为 JSON-RPC error 码输出） | HTTP 401 + `WWW-Authenticate: Bearer` | 响应体 `{"error":"unauthorized"}` |
| `1002` | `CodeForbidden`（HTTP 层标识，不作为 JSON-RPC error 输出） | Origin/Host 校验失败（HTTP 层返回 `{"error":"forbidden"}`）；旧版会话 Token 不匹配由 SDK 返回 403 纯文本 | HTTP 403 | `forbidden` |
| `1003` | `CodeRateLimited` | Profile 工具调用并发信号量满或速率超限；或全局 POST 并发/SSE 长流上限拒绝（`reason=limit_concurrency` / `limit_sse_streams`） | Profile 级：JSON-RPC error（HTTP 200）；全局中间件：HTTP 429 + `Retry-After: 1` + JSON-RPC error | `rate or concurrency limit exceeded` |
| `1004` | `CodeUpstreamDown` | 上游实例 Failed / 熔断 Open / 初始化失败 / 连接断开且无缓存可服务 | JSON-RPC error（HTTP 200） | `upstream unavailable` |
| `1005` | `CodeResultTooLarge` | 工具结果（或 `find_tools` 最小页仍超限的单条）超过 `tools.max_call_result_bytes` | JSON-RPC error（HTTP 200） | `tool result too large` |
| `1006` | `CodeProcessLimit` | 达到 `process.max_processes` 且无可驱逐空闲实例（配置校验另限制上游条目 ≤256） | JSON-RPC error（HTTP 200） | `process limit exceeded` |
| `1007` | `CodeUnsupportedCap` | 上游返回 `resultType:"input_required"`（MRTR：elicitation/sampling/roots），网关不转发/不支持 | JSON-RPC error（HTTP 200） | `upstream requires client input which is not supported` |
| `1010` | `CodeRequestTimeout` | 上游调用超过 `call_timeout`（或初始化/列表超时在调用路径上表现为上游不可用 1004） | JSON-RPC error（HTTP 200） | `upstream request timed out` |
| `1011` | `CodeUpstreamProtocol` | 上游返回 JSON-RPC error 响应、非法消息帧、握手失败等协议级错误 | JSON-RPC error（HTTP 200） | `upstream protocol error` |
| `1012` | `CodeNotReady`（文档标识，非 JSON-RPC error） | `/readyz` 503 的 HTTP 语义；MCP 路径不使用 | HTTP 503 + `{"status":"not_ready","critical_unready":[...]}` | — |

保留未用：1008、1009（保留给取消/配置一致性，如需分配后续版本追加）；1013–1999 预留给后续版本，已发布码不复用。

### 3.1 与 `call_tool` 的映射

`call_tool` 是 Tool，内部调用的失败按 `api-contract.md` §4.2 第 6 点返回 `CallToolResult{isError:true}`，**不返回上述 JSON-RPC error**（`call_tool` 自身的参数形态错误除外，该错误属于协议级 `-32602`）。固定映射文本：

| 内部原因 | `call_tool` 的 Tool 错误文本 |
|---|---|
| 目标不存在/不可见 | `tool not found or not permitted` |
| 参数 Schema 校验失败 | `invalid tool arguments` |
| 超时（1010） | `request timed out` |
| 上游不可用（1004） | `upstream unavailable` |
| 并发/速限（1003） | `rate or concurrency limit exceeded` |
| 进程上限（1006） | `process limit exceeded` |
| 结果过大（1005） | `result too large` |
| MRTR（1007） | `upstream requires client input which is not supported` |
| 上游协议错误（1011） | `upstream protocol error` |

直接 `tools/call` 对这些内部原因返回第 3 节的 JSON-RPC error 码。

## 4. HTTP 状态码映射（`/mcp` 与其他端点）

| HTTP 状态 | 场景 | 响应体 |
|---|---|---|
| `200 OK` | 成功；旧版下 JSON-RPC 级错误（应用错误码、Tool 结果、isError 结果） | JSON-RPC 响应 |
| `202 Accepted` | 通知类 POST 被接受（旧版 Streamable HTTP 通知；SDK 行为） | 空 |
| `400 Bad Request` | JSON 解析失败；`-32020`/`-32021`/`-32022`；2026-07-28 缺必需 `_meta` 字段或 `-32602`（未知工具/参数校验失败/limit 越界，SDK 按 SEP-2575 映射 HTTP 400）；旧版 `Accept` 头不合法（SDK） | JSON-RPC 错误 |
| `401 Unauthorized` | 缺少/无效/已禁用/已删除 Token | 见 1001 |
| `403 Forbidden` | Origin/Host 校验失败；旧版会话 Token 不匹配（SDK 返回 403）；未授权 `/metrics`（无认证模式仅回环） | `{"error":"forbidden"}`（HTTP 层）；SDK 会话不匹配为纯文本（SDK 行为，验收记录） |
| `404 Not Found` | 未知路径；2026-07-28 未实现方法（规范要求，`-32601`）；旧版会话不存在（SDK） | 未知路径空体；未实现方法 JSON-RPC `-32601` |
| `405 Method Not Allowed` | 路径不支持的方法；2026-07-28 stateless 下 GET/DELETE（SDK 返回 405 + `Allow` 头）；旧版 GET 缺少 `Mcp-Session-Id` 时为 400（SDK） | 纯文本/SDK |
| `413 Payload Too Large` | 请求体超过 `server.max_request_body_bytes`（由 `dualHandler` 用 `http.MaxBytesReader` 执行；SDK 内部上限设为极大值避免双重截断） | JSON 错误或纯文本（SDK） |
| `429 Too Many Requests` | 全局并发中间件拒绝；`Retry-After: 1` | JSON-RPC `1003`（若可解析）或 `{"error":"rate limited"}` |
| `500 Internal Server Error` | 未恢复的内部错误；SDK 连接失败兜底 | JSON-RPC `-32603` 或纯文本（SDK） |
| `503 Service Unavailable` | 仅 `/readyz`；`/mcp` 保持可用（上游故障不应导致整个网关不可用） | `{"status":"not_ready","critical_unready":[...]}` |

## 5. 配置校验错误（非 JSON-RPC）

- CLI `check-config`/`serve` 校验失败：stderr 多行 `config error: <field path>: <reason>`，退出码 2；不得包含敏感值（只显示引用名，如 `${ENV:REMOTE_MCP_TOKEN}`）。
- 常见原因枚举（用于测试断言）：`version missing/unsupported`、`unknown field`、`duplicate key`、`invalid name`、`duplicate name`、`unknown profile`、`invalid token_hash`、`remote listen without auth`、`missing reference`、`invalid url scheme`、`invalid duration`、`invalid glob`。
- 热重载失败：返回码不适用（进程运行中）；日志事件 `config_reload_failed` + `mcp_hub_config_reload_total{result="error"}`；保留旧配置并继续服务。

## 6. 日志中的 `error_code` 取值

- 成功：空/`ok`。
- JSON-RPC/MCP 错误：`jerr_<code>`（如 `jerr_-32602`、`jerr_1004`）或直接数字字符串。
- 内部原因（仅日志/指标，不作为响应）：`unknown_tool`、`denied`、`collapsed_hidden`、`schema_invalid`、`upstream_timeout`、`upstream_transport_error`、`upstream_protocol_error`、`circuit_open`、`limit_concurrency`、`limit_rate`、`limit_process`、`result_too_large`、`mrtr_unsupported`、`cancelled_by_client`、`client_disconnected`、`invalid_params`、`body_too_large`、`origin_forbidden`、`host_forbidden`、`auth_missing`、`auth_invalid`、`auth_disabled_token`。

## 7. 安全与一致性约束

1. 401/403 响应无差别化：不暴露 Token 是否存在、是否过期、是否被禁用、Profile 名称。
2. 工具不可见与不存在响应一致（`-32602 unknown tool`）；`find_tools` 只搜索可见工具。
3. 上游原始错误消息永不直接透传；仅内部日志记录脱敏截断版本，且不记录上游响应体。
4. 任何错误响应不包含堆栈、内部文件路径、配置内容、环境变量。
5. 同一场景在不同传输（2026-07-28 / 旧版 / stdio 内）错误码保持一致；HTTP 状态差异仅按规范要求（404 for unknown method in 2026-07-28、400 for header/meta 等）。
6. 验收测试对错误码与状态码做精确断言（见 `acceptance-criteria.md`）。
