# MCP 协议支持与兼容策略

状态：阶段 4 已实现版（2026-12-30 更新）
更新日期：2026-12-30
调研依据（均为本地静态阅读）：
- MCP 规范仓库 `main` @ `b01915d4bbce59b39f65a36a89282f40e72921a4`（2026-12-29），规范版本 `2026-07-28` 及历史版本 `2025-11-25`/`2025-06-18`/`2025-03-26`/`2024-11-05`（源码解包于 `/tmp/mcp-spec-src`）
- `github.com/modelcontextprotocol/go-sdk` `v1.9.1`（源码解包于 `/tmp/gosdk/...`），其 `README.md` 版本兼容表：v1.7.0+ 支持最新规范 `2026-07-28` 以及 `2025-11-25*`、`2025-06-18`、`2025-03-26`、`2024-11-05`
- 阶段 1 调研时未安装 Go 工具链；阶段 2 起已安装 Go 1.27.5 并用 SDK v1.9.1 实际运行了集成测试（见 §12 与 `tests/`）。

## 1. 协议版本支持矩阵

### 1.1 对外（mcp-hub 作为 MCP Server）

| 客户端协议版本 | 传输 | 模式 | 支持级别 | 说明 |
|---|---|---|---|---|
| `2026-07-28` | Streamable HTTP（单端 POST） | 无状态（per-request `_meta`） | **一等支持** | `server/discover`、`tools/list`、`tools/call`、`subscriptions/listen`、`resultType`、`ttlMs`/`cacheScope`、`Mcp-Method`/`Mcp-Name` 头校验全部由 SDK 实现；mcp-hub 必须使用 `StreamableHTTPOptions.Stateless=true`（SDK 规定该版本只接受无状态 handler，`mcp/streamable.go` `serveStateless`） |
| `2025-11-25`、`2025-06-18`、`2025-03-26` | Streamable HTTP（有状态 Session） | 旧版 `initialize` 握手 + `Mcp-Session-Id` | **支持** | 由 SDK `StreamableHTTPHandler{Stateless:false}` 提供；Session 空闲超时 `server.session_timeout`（默认 30m）；支持独立 `GET` SSE 流、`DELETE` 终止会话；`Last-Event-ID` 断点续传不启用（不配置 `EventStore`，避免内存无限增长，对应 SDK #580） |
| `2024-11-05` | Streamable HTTP | 旧版握手 | best-effort（随 SDK） | SDK 仍将其列为支持版本，但该版本原生传输为 HTTP+SSE；**mcp-hub 不对外提供 Legacy HTTP+SSE 服务端端点**（已废弃，SEP-2596） |

不支持的协议版本：请求头 `Mcp-Protocol-Version` 出现在支持列表之外时，门面返回 JSON-RPC `-32022`（HTTP 400，`data.supported` 列出 5 个支持版本，`data.requested` 为请求值）。旧版 `initialize` 携带未支持的 `protocolVersion` 时，SDK 按旧版协商语义回应它支持的最新旧版版本（如 `2025-11-25`），客户端应按旧版规范在无法支持时断开；这是旧版握手的既有行为。

### 1.2 对内（mcp-hub 作为 MCP Client 连接上游）

| 上游 transport 配置值 | 使用的 SDK 客户端 Transport | 支持的上游协议版本 | 说明 |
|---|---|---|---|
| `stdio` | 自实现 `mcp.Transport`（见 `architecture.md` 第 5 节） | SDK 支持的全部版本 | SDK `Client.Connect` 先发 `server/discover`，按规范对非现代错误回退 `initialize`；`2024-11-05` 上游走旧版握手 |
| `streamable_http` | `mcp.StreamableClientTransport`（注入 SSRF 安全的 `HTTPClient`） | `2026-07-28`（stateless 会话）、`2025-11-25`/`2025-06-18`/`2025-03-26`（带 `Mcp-Session-Id`、可选 GET SSE） | SDK 客户端内部维护会话、对 `404` 会话失效的重新初始化（由 SDK 处理） |
| `sse`（Legacy HTTP+SSE，已废弃） | `mcp.SSEClientTransport`（注入 SSRF 安全的 `HTTPClient`） | `2024-11-05` 风格 `endpoint` 事件 + POST | 独立适配器，不混入 Streamable HTTP 代码路径；`endpoint` 必须与配置 URL 同源（`security.md` 4.5）；断线不自动续传，按上游状态机重连 |

**不在外部传输层做协议代理**：mcp-hub 自身是完整的 MCP Server/Client（任务书 §1.3），不把 HTTP 请求转发到上游。

## 2. 双 era 下游路由（单一 `/mcp` 端点）

任务书 §2.1 与规范 `basic/versioning.mdx` 明确两种模式并存（dual-era）。SDK 的 `StreamableHTTPHandler` 在 `Stateless=true` 时拒绝 `initialize`/GET/DELETE，在 `Stateless=false` 时拒绝 `2026-07-28` 请求，因此需要门面分流：

```
请求 → 外层中间件（请求体限长、Host/Origin、Token、并发）
     → 分流器
        ├─ method GET/DELETE                    → statefulHandler
        ├─ POST 且带 Mcp-Session-Id              → statefulHandler
        ├─ POST 且 Mcp-Protocol-Version >= "2026-07-28" 或 body _meta protocolVersion >= "2026-07-28"
        │                                          → statelessHandler
        └─ 其他 POST（initialize / notifications/initialized / 旧版未带头）→ statefulHandler
     → mcp.Server（每 Profile 一个实例，按请求认证上下文选择）
```

实现要点：

1. 分流器读取 POST body（受 `server.max_request_body_bytes` 限制，先读入有界缓冲）后必须**完整还原** `r.Body = io.NopCloser(bytes.NewReader(buf))` 与 `r.ContentLength`；配置上限由 `dualHandler` 用 `http.MaxBytesReader` 按当前快照统一执行，SDK 的 `StreamableHTTPOptions.MaxRequestBodyBytes` 设为极大值（避免双重截断）。捕获 `http.MaxBytesError` 统一返回 413。
2. 版本字符串为 `YYYY-MM-DD`，字典序比较等价于时间比较（与 SDK 内部一致）。
3. `Stateless` handler 配置：`MaxRequestBodyBytes`（极大值，实际上限由 `dualHandler` 执行）、`JSONResponse=false`（允许 SSE 流式返回进度）、`SessionTimeout` 不适用、`PropagateRequestCancellation=true`（2026-07-28 下 POST/SSE 断开即取消）、`StreamKeepAlive` 设为固定 15s 内部常量（长流保活，不暴露为配置项）、`DisableLocalhostProtection=false`。
4. `Stateful` handler 配置：`MaxRequestBodyBytes`（极大值，实际上限由 `dualHandler` 执行）、`SessionTimeout=server.session_timeout`、`EventStore=nil`、`PropagateRequestCancellation=false`（旧版取消由 `notifications/cancelled` 或流关闭由 SDK 旧版逻辑处理）、`DisableLocalhostProtection=false`。**不使用** `CrossOriginProtection` 字段（已 Deprecated，改用外层中间件）。
5. `getServer(req)` 从请求上下文取当前 Token→Profile，再返回该 Profile 对应的 `*mcp.Server`；未认证请求已被中间件拦截，不存在 nil Profile。

> 规范要求/注意（`6.2.2`）：`Mcp-Protocol-Version` 是版本头，**不是**无状态模式开关；旧版 Streamable HTTP 的 Session 生命周期（`Mcp-Session-Id`、DELETE、GET SSE）仍按对应旧版规范由 SDK 实现；`2026-07-28` 请求不强制套用 Session（SDK 在 stateless/新版路径忽略 `Mcp-Session-Id`、`Last-Event-ID`，GET/DELETE 返回 405）。

## 3. 能力声明与不支持能力处置

### 3.1 首版声明

对外 Server（每个 Profile 的 `*mcp.Server`）：

- `capabilities.tools = { listChanged: true }`（显式 `ServerCapabilities`，禁用 SDK 默认的历史 `logging` 能力——logging 在 2026-07-28 已按 SEP-2577 弃用，且避免产生无关能力）。
- 不声明 `resources`、`prompts`、`completions`、`logging`、`experimental`（extensions 不支持）。
- 不向客户端主动发起 sampling/roots/elicitation 请求；任何版本都不会。现代协议下规范本身就禁止服务端主动请求；旧版下游也不会收到网关发起请求。
- 2026-07-28 `server/discover` 由 SDK 自动实现，返回版本列表、能力、serverInfo；缓存提示由 `ServerOptions.SetCacheable` 设置（见 §7）。

上游 Client：

- `ClientOptions.Capabilities = &mcp.ClientCapabilities{}`（空能力：不声明 roots/sampling/elicitation，覆盖 SDK 默认的 roots 能力）。
- `ClientOptions.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: true}`（网关不替下游应答/重放 MRTR，见 3.2）。
- 设置 `ToolListChangedHandler`（使 SDK 在现代上游自动建立 `subscriptions/listen` 订阅；旧版上游收到 `notifications/tools/list_changed` 时回调）。不设置 Prompt/Resource 变更处理器（能力未声明）。
- 发送给上游的 `_meta` 不透传下游 `clientInfo`；仅保留 SDK 自动注入的 `io.modelcontextprotocol/*` 键和必要的协议字段。`x-mcp-header`/`Mcp-Param-*` 由 SDK `StreamableClientTransport` 按上游工具定义自动处理（mcp-hub 缓存上游 `inputSchema` 恰好供 SDK `CallTool` 使用）。

### 3.2 不支持的能力的明确处置（不静默吞掉）

| 能力 / 方法 | 下游调用时行为 |
|---|---|
| `resources/list`、`resources/read`、`resources/templates/list`、`prompts/list`、`prompts/get`、`completion/complete` | 未注册对应能力与 handler → SDK 按版本返回 JSON-RPC `-32601`（Method not found）；2026-07-28 Streamable HTTP 规范要求未实现方法返回 HTTP 404 + `-32601`，旧版返回 HTTP 200/400 由 SDK 处理。文档/README 明确“当前仅支持 Tools” |
| `logging/setLevel`（2026-07-28 已移除） | 未知方法 → `-32601`；旧版不声明 logging 能力，同返回 `-32601` |
| `subscriptions/listen` 订阅 prompts/resources | 未声明对应 `listChanged` 能力；SDK `allowedSubscriptions` 会忽略未支持类型，仅确认 `toolsListChanged`（`server.go` `subscriptionsListen`）；不回发不支持的变更 |
| 下游 `notifications/roots/list_changed` 等客户端通知 | SDK 忽略（未注册 handler） |
| 上游返回 `resultType: "input_required"`（MRTR：elicitation/sampling/roots） | 网关声明空客户端能力且禁用自动 MRTR。上游返回需输入的中间结果时，网关**不向客户端重试**，对该次 `tools/call` 返回 JSON-RPC 应用错误 `1007`（`UNSUPPORTED_CAPABILITY`，HTTP 200），消息为固定英文 `upstream requires client input which is not supported`。旧版上游发出的服务端请求（sampling/roots/elicitation）网关未注册 handler，SDK 客户端自动回 `-32601`/方法不支持错误（由 SDK `client.go` handler 返回） |
| 上游旧版 SSE 断流/Streamable 会话丢失 | 不重放 `tools/call`（禁止非幂等重试）；仅重建会话与重新 `tools/list`（见 `architecture.md` 状态机） |

资源/提示词扩展点：首版在 `server` 的 MCP 接收中间件中集中拒绝 `resources/*`、`prompts/*`、`completion/*`（返回 `-32601`；2026-07-28 Streamable HTTP 映射 HTTP 404），不声明对应能力、不提供对应配置；后续实现时在 router/server 增加对应能力处理器并更新能力声明。不得在 README 宣称支持。

## 4. 工具命名规则（对外暴露名）

1. **server 名**：配置加载阶段校验 `^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$` 且不含 `__`。
2. **原始工具名清洗**：将连续不允许字符（`[^A-Za-z0-9_-]+`）替换为单个 `-`；保留 Unicode 字母数字转为 `-` 会破坏可读性，因此非 ASCII 同样替换为 `-`。结果为空时使用 `tool`。
3. **暴露名** = `server + "__" + sanitizedTool`，UTF-8 安全截断到最多 64 字节（先保证 `server__` 前缀不截断；截断发生在 tool 部分；`server__` 自身长度 ≤ 34）。
4. **冲突消解**：按（配置中 upstream 顺序升序，原始工具名按字典序）遍历全部启用上游工具，若暴露名已被占用（含截断碰撞与清洗碰撞），依次尝试 `base_2`、`base_3`…（追加在 64 字节限制内，超长时进一步截断 base 腾出后缀）；同一输入集合产生完全相同的结果（确定性）。
5. **映射表**：注册表保存 `ExposedName → (UpstreamName, OriginalToolName)` 与反向表 `(UpstreamName, OriginalToolName) → ExposedName`；**不通过解析字符串反查**（避免 `__` 出现在工具名等歧义）。命名在全部启用上游的工具全集上计算，不随 Profile 变化，保证 Token 间同名工具一致。
6. **保留名**：`find_tools`、`call_tool` 不含 `__`，与 `<server>__<tool>` 空间不冲突；若上游名恰好为 `find_tools`/`call_tool` 也不可能产生相等暴露名。任何其他保留前缀（如 MCP 规范的 `mcp_` 无限制）无需特殊处理。
7. 暴露名满足 MCP 规范 SHOULD：1–128 字符、`[A-Za-z0-9_-]`（本项目上限 64，兼容更多客户端，参考 magpie 的 64 字节上限）。

## 5. 工具折叠（按需暴露）契约

折叠判定（每个 Profile 独立，基于当前快照的可见工具集）：

- `visible = 可见工具`（权限过滤后）。
- `always` = `visible ∩ always_load(glob)` ∪（`tools.always_load_vendor_meta=true` 时带 `_meta["anthropic/alwaysLoad"]==true` 或 `_meta["antigravity/alwaysLoad"]==true` 的可见工具；该 `_meta` 是厂商私有扩展，非 MCP 标准，默认关闭）。
- `eligible = visible − always`。
- 折叠开启 ⇔ `profile.collapse.enabled && len(eligible) > threshold`（`threshold` = profile 覆盖值或 `tools.collapse_threshold` 默认 10）。
- 折叠开启时 `tools/list` = `[find_tools, call_tool] ∪ always`；折叠关闭时 = `visible` 全量。
- 折叠计数**不包含** `find_tools`/`call_tool`；`always` 不计入 `eligible`，且始终直接暴露。

调用路由：

- 折叠关闭：`tools/call` 只允许可见工具暴露名，否则 `-32602`。
- 折叠开启：
  - 直接 `tools/call` 暴露名（`find_tools`/`call_tool`/always 工具除外）一律按**未知工具**拒绝（`-32602 unknown tool`），促使客户端通过 `call_tool`；`always` 工具直接可调；`find_tools`、`call_tool` 始终可调。
  - `call_tool` 内调用目标：先按当前 Profile 重新计算可见性并校验，再按折叠状态判断：折叠开启时允许调用任意可见 `eligible` 工具（折叠只是暴露优化，不是权限）；折叠关闭时也允许（等价于直接调用）。
- 任一 Profile 的折叠状态变化（热重载）需要刷新该 Profile 的工具列表并触发 `list_changed`。
- 折叠开关关闭（`collapse.enabled=false`）仅影响暴露形态，不影响权限。

`find_tools` 与 `call_tool` 的参数/返回 Schema 见 `api-contract.md` 第 4 节。

## 6. 会话、请求关联、并发与取消

### 6.1 下游

- 2026-07-28：每个 POST 是完整生命周期，无会话状态；同一客户端的多个 POST 并发独立；取消 = 客户端关闭响应的 SSE 流（`PropagateRequestCancellation=true` 使 handler ctx 取消）；不期待 `notifications/cancelled`。
- 旧版（在 Streamable HTTP 有状态模式下）：会话由 `Mcp-Session-Id` 标识并在 `initialize` 时与 `TokenInfo.UserID` 绑定（SDK `lookupSession`）；`GET` 独立流只推给本会话；取消由客户端发送 `notifications/cancelled`（SDK `call` 逻辑将 ctx 取消并回传）或断流（由 SDK handler 取消对应请求 ctx）。不启用 `EventStore`，断流后不重放。
- 不跨会话、不跨 Profile 复用任何请求/响应/通知流；所有事件（progress、list_changed）按会话/订阅 ID 由 SDK 路由，mcp-hub 不自行广播。

### 6.2 上游

- 每个上游实例一个 `*mcp.ClientSession`（由 `Client.Connect` 建立）。SDK 在单连接上并发发请求、按 JSON-RPC `id` 关联响应（`jsonrpc2` 连接层）；stdio 写入由连接层串行化；HTTP 上游每次调用独立 POST（SDK 处理 streamable 会话头）。
- **每个下游请求对应一次上游调用**：不合并不同下游的参数相同调用（避免副作用共享与取消串扰）；不把多个下游请求复用到同一上游请求 ID。一个下游取消只会取消它自己映射的上游 `CallTool` ctx（SDK 发送 `notifications/cancelled` 或关闭该请求流），不影响其他下游的上游调用。
- 进度通知：SDK 客户端不自动把上游 `notifications/progress` 转发给下游；首版**不转发** progress（`_meta.progressToken` 不透传，避免 token 命名空间冲突/跨会话串流），文档标注为不支持；上游 `notifications/message`（logging）忽略。
- 上游 `notifications/tools/list_changed` → 触发实例重新 `tools/list` → 更新全局注册表 → 同步所有受影响 Profile 的 `*mcp.Server`（AddTool/RemoveTools）→ SDK 向旧版会话广播并在 2026-07-28 下通知已订阅 `toolsListChanged` 的 `subscriptions/listen` 流。
- 上游并发限制：每实例 `max_concurrency`（0 不限；1 串行化该实例所有请求含 `tools/list`）通过实例内信号量实现；等待期间响应下游取消。
- `tools/call` **绝不自动重试**。SDK 客户端对 2026-07-28 上游 `CodeHeaderMismatch` 的 `tools/list` 刷新并重试一次 `CallTool`（`client.go` 1261 行）是协议级参数头修正，会重新下发 `tools/call`——**这是唯一例外**且仅发生在 `x-mcp-header` 注解变化时；由于重试前参数未变且由上游明确拒绝（未执行），可接受，需在验收用例中覆盖并记录。其余 infra 层重试仅用于幂等的初始化/`tools/list`/订阅重建。

### 6.3 会话/连接断开处理

- 下游断开：取消该下游在途请求 ctx（若旧版断流，SDK 取消该请求）；其他下游调用不受影响（每个上游调用独立 ctx）。
- 上游进程退出/连接断开：在途上游调用立即以 `ErrConnectionClosed` 结束 → 下游收到错误码 1004（上游不可用）；实例状态转 Failed/Degraded 并按状态机重连；不重试在途 `tools/call`；重连成功后重新 `tools/list` 与订阅；断线期间 `tools/list` 使用缓存（stale）并在有缓存时仍返回，无缓存则省略该上游工具（不阻塞其他上游）。
- 下游 2026-07-28 `subscriptions/listen` 流断：按规范客户端重发即可，SDK 以订阅请求重建。

## 7. 缓存提示（2026-07-28 必填字段）

通过 `ServerOptions.SetCacheable` 统一设置：

| 结果 | `ttlMs` | `cacheScope` | 说明 |
|---|---|---|---|
| `server/discover` | 60000 | `public` | 能力与版本与 Profile 无关（工具细节不在 discover 中） |
| `tools/list` | `tools.list_ttl`（默认 300000） | `private` | 结果按 Profile 授权上下文裁剪，规范要求 private 不得跨授权上下文共享 |
| `resources/*`、`prompts/*`、`resources/read` | 不适用（首版未实现） | — | 后续实现时按同样原则：列表 private，读结果 private |

旧版协议（≤2025-11-25）规范未要求 `ttlMs`/`cacheScope`；SDK v1.9.1 的 `Cacheable` 字段无 `omitempty`，因此旧版 JSON 响应中也会出现这两个字段（实测值 `ttlMs` = 列表 TTL、`cacheScope` = `private`/`public`），对旧版客户端属于可忽略的额外字段；这是已记录的 SDK 行为，不改变缓存语义。上游工具变更通过 `list_changed` 立即失效并通知；`tools.list_ttl` 用于决定客户端何时重新拉取。mcp-hub 内部对上游工具列表的缓存 TTL 同为 `tools.list_ttl`（上游若提供 `ttlMs` 则取其较小值，仅 2026-07-28 上游有该字段；SDK 客户端自身在 2026-07-28 下按 ttl 缓存列表并在通知时失效）。

工具列表确定性：按暴露名字典序升序返回（规范 SHOULD），同一快照与缓存下输出稳定。

## 8. Headers 与 `_meta`

- 下游 HTTP 头：`MCP-Protocol-Version`（规范常用大写 `MCP-Protocol-Version`，Go HTTP 头大小写不敏感）、`Mcp-Method`、`Mcp-Name`、`Mcp-Param-*`、`Mcp-Session-Id`、`Origin`、`Authorization`。`Mcp-Method`/`Mcp-Name` 与 body 不匹配由 SDK 返回 `-32020`（HTTP 400）；`Mcp-Name` 的 Base64 sentinel 由 SDK 解码。
- 网关内部请求头：入口中间件对每个 HTTP 请求覆盖设置 `X-Mcp-Hub-Internal-Request-Id`（服务端生成的 `request_id`），仅用于把当前 HTTP 请求 ID 传入 SDK 有状态会话的请求上下文以实现日志关联；不参与鉴权/Host/Origin/协议校验，不下发上游，不写入日志；客户端同名头一律被服务端覆盖。
- 中间件额外输出 `X-Request-Id` 响应头并回显到日志。
- `_meta` 透传规则：
  - 下游 → 网关：SDK 自动校验 2026-07-28 必需的 `io.modelcontextprotocol/protocolVersion` 与 `io.modelcontextprotocol/clientCapabilities`（缺返回 `-32602`，HTTP 400）；**首版不把任何下游 `_meta` 透传到上游**：`progressToken` 丢弃（不转发进度）、`clientInfo` 不转发（上游只看到 mcp-hub 身份）、`traceparent`/`tracestate`/`baggage` 亦不转发（首版限制，已在 README 标注）；其他自定义键丢弃。
  - 网关 → 上游：由 SDK `ClientSession` 按协商版本生成（现代上游自动带 `protocolVersion`/`clientCapabilities`/`clientInfo`）；网关自身 `clientInfo = {name:"mcp-hub", version: <build version>}`。
  - 上游 → 网关 → 下游：`CallToolResult` 原样返回 `content`、`structuredContent`、`isError`；`_meta` 仅保留 `traceparent`/`tracestate`/`baggage` 与 `io.modelcontextprotocol/*` 中除 `serverInfo` 外的保留键，其余自定义 `_meta` 丢弃；结果总大小受 `tools.max_call_result_bytes` 约束。`Tool` 定义透传 `title`、`description`、`inputSchema`、`outputSchema`、`annotations`、`icons` 这些标准字段，不透传上游自定义 `_meta`。
- `icons`：规范要求 URI 安全处理（仅 https/data、防外链泄漏）；首版透传 `icons` 定义给客户端（客户端负责渲染安全），网关自身不抓取任何 icon URL；不提供 strip 开关。

## 9. 工具参数校验与恶意 Schema 防护

- 网关不手写 JSON Schema 实现：使用 `github.com/google/jsonschema-go`（与 go-sdk 相同，2020-12）。
- 校验触发条件（`tools.validate_arguments: true` 时）：
  1. 该工具 `inputSchema` 大小 ≤ `tools.max_schema_bytes`；
  2. 可解析为 JSON 对象且根 `type` 为 `object`（规范要求 inputSchema 根为 object）；
  3. 未显式声明非 2020-12 的 `$schema`（如 draft-07）——声明其他草案则跳过校验（无法保证语义）；
  4. 不包含指向网络 URI 的 `$ref`（`http://`/`https://` 或其他非片段 `#/...` 引用）——规范禁止自动解引用网络 `$ref`，网关不解引用；遇到外部 `$ref` 跳过校验（并由 jsonschema-go 若编译失败同样跳过），记录 `DEBUG`。
- 校验失败 → JSON-RPC `-32602 Invalid params`（不调用上游）。校验通过 → 原始 `arguments` 原样转发（不注入、不删改、不自动补默认值——保持原始参数结构；默认值由上游自行处理；`jsonschema-go` 的 ApplyDefaults 不用）。
- 编译/校验防护边界：按 schema 内容的 SHA-256 在 router 内缓存已解析校验器（上限约 4096 个 schema，超过后清空重建）；schema 结构节点数（按 `{` 计数）> 10000 或解析失败则跳过校验（不缓存失败细节，仅缓存 skip 标记）。校验本身无网络访问。
- `call_tool` 的 `arguments` 必须为 JSON 对象；`tools/call` 的 `arguments` 缺省视为 `{}`。
- 上游返回的 `tools/list` 中非法工具定义（无 `name`、`name` 非字符串、`inputSchema` 不是对象/不是合法 JSON）→ 跳过该工具并记录 `WARN`（不使整页失败）；`x-mcp-header` 非法由 SDK 在客户端 `ListTools` 自动过滤（`filterValidTools`）。

## 10. `tools/list` 行为细节

- 每个 Profile 一个 `*mcp.Server`；工具通过 `Server.AddTool`（低层 `ToolHandler`，不做 SDK 自动参数校验，校验由网关按 §9 执行）注册；不使用泛型 `mcp.AddTool[In,Out]`。
- 列表获取流程：`tools/list` handler（或调用路径需要缺失工具定义时）读取快照 → 对每个可见且 `enabled` 的上游并行请求 `tools/list`（经实例 `ensureTools(ctx)`，受 `list_timeout` 与实例 singleflight 保护）→ 构建可见工具集 → 应用折叠 → 返回。**单上游失败不使整个请求失败**，超时的上游使用其缓存列表（若有），并在内部打点 `upstream_status`/`upstream_errors`；全部上游都不可用时返回空工具列表（而非报错），仍声明 tools 能力。
- 工具列表结果中的 `name` 为暴露名；`description` 保持上游描述原文（不改写、不拼接提示词注入内容）；为避免恶意长描述，描述长度按 `tools.max_description_bytes`（默认 8192 字节）UTF-8 安全截断；超长记录 `WARN`。
- `ServerOptions.PageSize`：使用 SDK 默认；客户端 cursor 由 SDK 生成。
- `tools/list` 的 `cacheScope: private` 与 `ttlMs` 见 §7。

## 11. 规范差异与版本策略记录

1. 最新规范版本截至调研日为 `2026-07-28`（`draft` 目录存在但未冻结，不实现）。
2. 旧版 `2025-11-25` 的 `ping`、`logging/setLevel`、`notifications/roots/list_changed` 在 `2026-07-28` 已移除；旧版下游由 SDK 按旧版处理，mcp-hub 不主动发 `ping`（不设 `KeepAlive` 的 server 选项；上游客户端 `KeepAlive` 也不启用，靠 HTTP 连接池/连接错误检测）。
3. `Mcp-Protocol-Version` 头大小写：规范写 `MCP-Protocol-Version`，SDK 常量 `Mcp-Protocol-Version`；HTTP 头大小写不敏感，保持一致处理。
4. 2026-07-28 `tools/call` 结果必须带 `resultType`（SDK `annotateResultType` 自动补齐）；`input_required` 见 §3.2。
5. 2026-07-28 下 `server/discover` 必须实现（SDK 自动）。
6. 显式禁止：不把 `Mcp-Protocol-Version` 当作无状态标志；不得对 `2026-07-28` 客户端强行下发 `Mcp-Session-Id`；不得把 Legacy SSE 逻辑写入 Streamable HTTP 适配器；不得跳过非法协议输出（stdio 脏数据视为上游协议错误）。

## 12. 阶段 2 实测结果（SDK v1.9.1 / Go 1.27.5）

以下设计假设已通过集成测试验证：双 era 门面（2026-07-28 stateless 与 2025-11-25 stateful 均连通）、SDK `Stateless=true` 仅 POST、上游自动 `server/discover`→`initialize` 回退（legacy stateful HTTP 与 SSE 上游均连通）、2026-07-28 上游 `subscriptions/listen` 收到 `tools/list_changed` 并刷新下游注册表、SDK `SetCacheable` 输出 `ttlMs`/`cacheScope=private`、旧版会话与 `TokenInfo.UserID` 绑定（跨 Token 会话 403）、`resources/list`/`prompts/list` 被集中拒绝为 `-32601`。详见 `tests/`。

## 13. 依据缺口/需实现阶段验证的项

- SDK 的 `StreamableHTTPHandler` 在 `Stateless=true` 下对 `initialize`/GET/DELETE 返回 405，分流器必须确保旧客户端不会误入（§2 规则覆盖）。实现阶段需用 SDK v1.9.1 补集成测试验证。
- SDK 有状态 handler 与 stateless handler 共用同一个 `*mcp.Server` 实例时，内部会话表分别维护（两个 handler 各持 `sessions` map，Server 自身 `sessions` 集合由 Connect 注册，`AddTool` 的 `notifySessions` 会遍历全部会话）——预期可行，实现阶段需验证：同一 Profile 的旧版会话与新版 `subscriptions/listen` 均能收到 `list_changed`。
- SDK `SubscribeHandler`/`UnsubscribeHandler` 未设置（无 resources），旧版客户端发 `resources/subscribe` 返回 `-32601`。
- `server/discover` 的 `ttlMs` 通过 `SetCacheable` 回调返回值按方法判断（`req.GetMethod()` 在回调 `Request` 接口可用——实现阶段核对 SDK API 签名）。
- 实现/验收环境已安装 Go 1.27.5 并实际运行 SDK 集成测试，上述假设已验证（见 §12）；生产构建要求 Go ≥ 1.25。
