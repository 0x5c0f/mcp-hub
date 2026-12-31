# 对外 API 契约

状态：阶段 4 已实现版（2026-12-30 更新）
更新日期：2026-12-30
相关文档：`protocol.md`、`error-codes.md`、`configuration.md`

## 1. HTTP 端点总览

| 路径 | 方法 | 鉴权 | 说明 |
|---|---|---|---|
| `/mcp` | `POST` | Bearer（`auth.enabled=true`） | MCP 入口；2026-07-28 无状态与旧版有状态共用（见 `protocol.md` §2） |
| `/mcp` | `GET` / `DELETE` | Bearer | 仅旧版有状态 Streamable HTTP 使用（独立 SSE 流 / 终止会话）；携带 `Mcp-Protocol-Version: 2026-07-28` 的 GET/DELETE 路由到 stateless handler 返回 405（`Allow: POST`）；不带该头的旧版 GET 需要 `Mcp-Session-Id` |
| `/healthz` | `GET` | 无 | 存活检查 |
| `/readyz` | `GET` | 无 | 就绪检查 |
| `/metrics` | `GET` | `auth.enabled=true` 且 `observability.metrics.require_auth=true` 时要求 Bearer；否则仅回环可访问 | Prometheus 文本格式 |

契约规则：

1. 未知路径 → HTTP 404，空响应体（不带路径回显）。
2. 非 `/mcp` 路径不会进入 MCP handler。
3. `/mcp` 的 HTTP 状态与错误映射见 `error-codes.md`。
4. 所有响应带 `X-Request-Id`（16 位小写 hex，由服务端用 8 字节随机数生成；不采用客户端传入值）。
5. 鉴权失败（缺失/无效/已禁用 Token）统一 401，响应体固定 `{"error":"unauthorized"}`（Content-Type: application/json），`WWW-Authenticate: Bearer`，不区分原因；不包含 Token 是否存在的信息。
6. Host/Origin 校验失败 → 403 `{"error":"forbidden"}`。
7. 请求体超限 → 413 `{"error":"request body too large"}`；Header 超限由 net/http 处理。

### 1.1 `/healthz`

```
200 {"status":"ok"}
```
始终只要进程 HTTP 服务可响应即返回（不检查上游）。

### 1.2 `/readyz`

```
200 {"status":"ready","critical_unready":[]}
503 {"status":"not_ready","critical_unready":["remote-http"]}
```
判定见 `architecture.md` §4.4。不返回上游地址、错误文本或敏感信息。

### 1.3 `/metrics`

Prometheus 文本格式；指标名与 label 约束见 `security.md` §6.2。额外运维指标（允许）：`mcp_hub_config_reload_total{result}`、`mcp_hub_process_starts_total{upstream,result}`、`mcp_hub_circuit_breaker_state{upstream,state}`、`mcp_hub_tool_calls_total{profile,upstream,result}`（result 枚举 ok/error/denied/timeout/cancelled）。

## 2. MCP 方法与能力契约

### 2.1 支持的方法

| 方法 | 2026-07-28 | 旧版（2025-11-25 及更早） | 说明 |
|---|---|---|---|
| `server/discover` | ✅ 必须（SDK 自动） | —（不存在） | 返回 `supportedVersions`（`2026-07-28` 为首，另含 SDK 支持的旧版本）、`capabilities`（仅 tools）、`serverInfo`（name `mcp-hub`、version 构建版本）、`instructions`（简短说明使用 `<server>__<tool>` 命名与 find_tools/call_tool 用法）、`ttlMs: 60000`、`cacheScope: "public"` |
| `initialize` / `notifications/initialized` | ❌（未被要求） | ✅ | 旧版握手；返回 `protocolVersion` 协商值、`capabilities:{tools:{listChanged:true}}`、`serverInfo` |
| `tools/list` | ✅ | ✅ | 按当前 Profile 可见集返回（折叠规则见 `protocol.md` §5）；结果 2026-07-28 带 `resultType:"complete"`、`ttlMs`、`cacheScope:"private"`；支持 cursor 分页（SDK 默认页大小） |
| `tools/call` | ✅ | ✅ | 支持直接调用暴露名、`find_tools`、`call_tool` |
| `subscriptions/listen` | ✅（SDK） | — | 仅确认 `toolsListChanged`（能力只含 tools）；不支持 prompts/resources 订阅类型（SDK 忽略未支持字段）；每个通知带 `io.modelcontextprotocol/subscriptionId` |
| `notifications/tools/list_changed` | 通过 listen 流 | 旧版会话通道 | 由工具集合变化触发（上游变更/热重载） |
| `notifications/cancelled` | 接收方不要求（流关闭即取消） | 客户端→服务端：取消请求；服务端仅在关闭 listen 流时按规范发 | SDK 处理；网关不向旧版客户端主动发 cancellation（listen 流结束由 SDK 发） |
| `ping` | ❌ 已移除（2026-07-28） | ✅（SDK） | 旧版由 SDK 响应 `{}` |
| `logging/setLevel`、`notifications/message` | ❌ 已移除 | ❌ 未声明 logging 能力 | `-32601` |
| `resources/*`、`prompts/*`、`completion/complete` | ❌ 未实现 | ❌ 未实现 | `-32601`；README 明确标注当前仅 Tools |
| `initialize` 后在 2026-07-28 下发 | — | — | stateless handler 拒绝（405/按 SDK） |

### 2.2 能力声明（旧版 `initialize` 返回）

```json
{
  "capabilities": { "tools": { "listChanged": true } },
  "serverInfo": { "name": "mcp-hub", "version": "<version>" }
}
```

不声明 `logging`（显式 `ServerCapabilities` 覆盖 SDK 默认）、`resources`、`prompts`、`completions`、`experimental`。

### 2.3 参数/结果 `_meta` 过滤

见 `protocol.md` §8 的白名单规则；下游收到的工具定义只含标准字段（`name`、`title`、`description`、`inputSchema`、`outputSchema`、`annotations`、`icons`），不透传上游自定义 `_meta`。

## 3. 工具命名契约（对外）

- 暴露名：`<server>__<tool>`，字符集 `[A-Za-z0-9_-]`，≤64 字节，全局唯一（当前启用上游全集上计算），不随 Profile 改变。
- 大写/小写敏感（与 MCP 规范一致，视为大小写敏感匹配）。
- 冲突后缀 `_2`、`_3`…，确定的遍历顺序（配置顺序 → 原始工具名字典序）。
- 暴露名在任何 Profile 的 `tools/list`/`find_tools` 中一致；Profile 只裁剪可见性，不改变名字。
- 直接 `tools/call`：`name` 必须为当前 Profile 在 `tools/list` 中可见的暴露名（或 `find_tools`/`call_tool`）；否则 `-32602 unknown tool`。折叠开启时被折叠的 eligible 工具不可直接调用（同 `-32602 unknown tool`）。

## 4. 折叠工具契约

### 4.1 `find_tools`

`tools/list` 中暴露的 `find_tools` 定义（在折叠开启时；`collapse.enabled=false` 时不暴露）：

```json
{
  "name": "find_tools",
  "description": "Search the tools available to this client (named <server>__<tool>). Returns matching tools with their full description and inputSchema. Use call_tool with a returned name to run one. An empty query lists every tool.",
  "inputSchema": {
    "type": "object",
    "properties": {
      "query": { "type": "string", "description": "Words describing what you want to do, or a tool name. Empty lists all visible tools." },
      "server": { "type": "string", "description": "Only tools from this server." },
      "limit": { "type": "integer", "minimum": 1, "maximum": "<tools.search_max_limit，默认 50>", "default": "<tools.search_default_limit，默认 5>", "description": "Number of matches to return with full definition (Top-K)." },
      "cursor": { "type": "string", "description": "Opaque pagination cursor from a previous find_tools result." }
    }
  },
  "outputSchema": {
    "type": "object",
    "properties": {
      "tools": { "type": "array", "items": { "type": "object" } },
      "total": { "type": "integer" },
      "nextCursor": { "type": "string" },
      "suggestions": { "type": "array", "items": { "type": "object" } }
    },
    "required": ["tools", "total"]
  }
}
```

行为：

- 可见集：当前 Profile 的可见工具（折叠只影响 `tools/list` 暴露，不影响 `find_tools` 的搜索范围；`find_tools` 可搜索全部可见工具，含 always_load 工具）。
- `query` 去空白后为空：按暴露名字典序返回全部可见工具，`limit` 同样生效（默认 `tools.search_default_limit=5`，调用方可通过 `limit` 增大到 `tools.search_max_limit=50`；`find_tools` 输入 schema 的 `default`/`maximum` 会随配置和热重载动态更新），`cursor` 分页。
- 非空 `query`：搜索评分（见 4.3）取命中；返回前 `limit` 个完整定义，`total` 为命中总数，`nextCursor` 为下一页 opaque token（base64url 编码的 `{q_hash, server, offset, gen}`，`gen` 为工具视图版本，版本失效时返回 `-32602 invalid cursor`，提示客户端重新搜索）。空字符串 cursor 视为有效起始（规范要求不得把空字符串当结束）。
- 每条 `tools[]`：

```json
{
  "name": "filesystem__read_file",
  "server": "filesystem",
  "tool": "read_file",
  "description": "<上游原描述（UTF-8 安全截断 ≤8192 字节）>",
  "inputSchema": { "...": "上游原始 inputSchema（原样，不补默认）" },
  "outputSchema": { "...": "若上游有则原样" },
  "annotations": { "...": "若上游有则原样" },
  "always_load": true
}
```

  仅 `name`、`description`、`inputSchema` 必有；`outputSchema`/`annotations`/`always_load` 为可选字段（`always_load` 仅在 true 时出现；其余省略）。
- `suggestions`：当 `query` 命中 0 个工具时，按 4.3 近似算法返回最多 5 个候选（`{"name","server","tool","description","score"}` 仅名称/短描述，不含 inputSchema），**仅供提示**；客户端必须再次用明确工具名调用 `call_tool`，网关不会自动选择/修正/执行。命中 >0 时不返回 `suggestions`。
- 返回形式：`CallToolResult`，`content[0]` 为 `{"type":"text","text":"<JSON 字符串>"}`，同时 `structuredContent` 为上述对象（并符合 `outputSchema`），`isError` 不置位；`content[0].text` 即 `structuredContent` 的紧凑 JSON 序列化，不拼接额外文本。
- 结果大小受 `tools.max_call_result_bytes` 约束：超限时逐条减少 `tools` 返回条数直到 ≤ 上限（`limit` 最小 1）；仍超限（单条 schema 过大）→ JSON-RPC error 1005。单条 `inputSchema` 超过 `tools.max_schema_bytes` 的工具在 `tools/list` 与 `find_tools` 中省略并记录 `WARN`（保证结果有界）。
- 错误：无效参数（`limit` 越界、`cursor` 无效、`server` 非字符串等）→ JSON-RPC `-32602`；`server` 指定了不可见/不存在的上游 → 返回空结果（`tools: []`, `total: 0`），不泄漏上游是否存在（`suggestions` 省略）。

### 4.2 `call_tool`

`tools/list` 中暴露的 `call_tool` 定义：

```json
{
  "name": "call_tool",
  "description": "Run a tool by its server and tool name (or by its full <server>__<tool> name). The arguments object is passed to the tool unchanged and must match the tool's inputSchema.",
  "inputSchema": {
    "type": "object",
    "properties": {
      "server": { "type": "string", "description": "Upstream server name (as shown by find_tools)." },
      "tool": { "type": "string", "description": "The upstream tool name (or the full <server>__<tool> exposed name)." },
      "name": { "type": "string", "description": "Alias: full <server>__<tool> exposed name. Do not combine with server/tool." },
      "arguments": { "type": "object", "description": "The tool's arguments, matching its inputSchema (omit or {} for no arguments)." }
    }
  }
}
```

参数归一化规则：

1. 允许两种形态（互斥）：
   - 规范形态：`{ "server": "<upstream>", "tool": "<raw tool name or exposed name>", "arguments": {...} }`
   - 别名形态：`{ "name": "<exposed name>", "arguments": {...} }`
   - 同时提供 `name` 与 `server`/`tool` → JSON-RPC `-32602 invalid params`。
   - `arguments` 缺省/`null` → `{}`；非对象 → `-32602`。
2. `tool` 解析：若值形如 `<server>__<tool>` 且该暴露名存在（且 server 等于 `server` 字段，若给出）→ 用该暴露名映射；否则按 `(server, toolRaw)` 精确查注册表映射（仅当前上游工具集；不做大小写不敏感、不做模糊匹配、不自动纠正）。
3. 权限：按当前快照的 Profile 在当前可见工具集内校验；不可见或不存在均按“工具不存在”处理（不泄漏存在性）。
4. 折叠状态：`call_tool` 可调用任何**可见**工具（折叠仅决定 `tools/list` 暴露形态，`call_tool` 是折叠开启时的调用通道）；折叠关闭时 `call_tool` 未暴露，客户端直接调用按未知工具拒绝（`-32602 unknown tool`），与 `tools/list` 保持一致（不提供隐藏后门入口）。
5. 执行：复用 `router.Invoke`（Schema 校验 → 并发/限流 → 上游调用 → 结果大小检查），与直接 `tools/call` 完全同一路径。
6. 结果与错误（`call_tool` 自身的 MCP 工具结果语义）：
   - 目标工具成功：直接返回目标工具原始 `CallToolResult`（`content`/`structuredContent`/`isError` 原样，`_meta` 过滤后）。
   - 目标工具返回 `isError: true`：原样返回。
   - 目标不存在/不可见：`CallToolResult{isError: true, content:[{type:"text",text:"tool not found or not permitted"}]}`（不区分两种原因；日志/指标内部记录 reason）。
   - 目标执行失败（超时/上游不可用/并发限流/进程上限/结果过大/不支持）、Schema 校验失败（参数无效）：统一 `CallToolResult{isError: true, content:[{type:"text",text:"<固定英文消息>"}]}`，固定文本映射：
     - 参数无效：`invalid tool arguments`
     - 请求超时：`request timed out`
     - 上游不可用：`upstream unavailable`
     - 并发/速率限制：`rate or concurrency limit exceeded`
     - 进程上限：`process limit exceeded`
     - 结果过大：`result too large`
     - 不支持的输入请求（MRTR）：`upstream requires client input which is not supported`
     - 上游协议错误：`upstream protocol error`
   - 下游取消：不返回结果（连接/流关闭）。
   - 调用未暴露的工具导致的 `call_tool` 不存在：若 `call_tool` 未被暴露（折叠关闭），对 `tools/call name=call_tool` 返回 JSON-RPC `-32602 unknown tool`。
7. `call_tool` 的 description 与 `inputSchema` 在折叠开启（即暴露时）返回；折叠关闭不暴露（见第 4 点）。

### 4.3 `find_tools` 搜索与近似算法（确定性、可测试）

1. 预处理：`query` 截断至 `max_find_query_bytes`（2048 UTF-8 安全截断）；小写化；按非字母数字切分为 tokens（保留非 ASCII 连续片段为整 token）；去停用词（`the,a,an,to,of,for,and,or,in,on,with,is,it,this,that` 等固定英文表）；单字符 ASCII token 丢弃；去重保序；最多取前 `max_find_keys`（64）个。
2. 每个工具的匹配文本：`exposedName` 与 `rawToolName` 的 tokens（权重 3，tokens 在原始工具名中额外 +1）、`server` 名 tokens（权重 1）、`description` tokens（权重 1）。token 匹配：精确相等，或长度 ≥4 的前缀匹配，或简单词干归一（去掉 `-ing/-ed/-s/-tion/-ations` 类后缀后比较前缀，固定小表，不做词典/第三方库）。
3. 命中规则（`clears`）：`exact`（query 等于暴露名或原始工具名，大小写不敏感）直接命中；否则统计每个关键 token 是否命中名称或描述，要求命中比例 ≥ 2/3 且至少 1 个 token 命中名称/服务器名，或者全部 token 命中（全在描述也可）。key count 为 0 → 0 命中。
4. 排序分数：命中时 `score = 3*nameHits + rawHits + descHits`，精确匹配额外 `+100`；同分按暴露名字典序升序（实现：`discovery.go` `matches`）。
5. 近似候选（`suggestions`）：仅当无命中时按名称 token 重叠加权（原始工具名命中 4，暴露名命中 2，服务器名命中 1；不做归一），取 `score > 0` 最高的 5 个；描述截断 160 字节。仅候选名称，不含 schema。
6. 空查询或仅 `server` 过滤：按暴露名升序全量分页。
7. 算法完全确定性；不依赖 map 遍历顺序（排序稳定，同分按暴露名）；测试用固定夹具覆盖中英文/近义/拼写错误用例。

## 5. 直接 `tools/call` 的错误语义（非 `find_tools`/`call_tool`）

| 场景 | 返回 |
|---|---|
| 暴露名不存在 | JSON-RPC `-32602`，`message: "unknown tool \"<name>\""`（`<name>` 长度截断 128 且只含安全字符，避免反射注入） |
| 暴露名存在但当前 Profile 不可见 | 同上（统一，内部日志标 `denied`） |
| 折叠开启且目标为被折叠的 eligible 工具 | 同上（内部日志标 `collapsed_hidden`） |
| 参数不符合工具 inputSchema（可校验时） | JSON-RPC `-32602`，`message: "invalid params: tool arguments do not match inputSchema"`（不透传校验细节与参数值） |
| 上游超时 | JSON-RPC `1010`，`message: "upstream request timed out"` |
| 上游不可用/熔断 | JSON-RPC `1004`，`message: "upstream unavailable"` |
| 进程上限 | JSON-RPC `1006`，`message: "process limit exceeded"` |
| Profile 限流/并发满 | JSON-RPC `1003`，`message: "rate or concurrency limit exceeded"`，`data: {"retry_after_seconds": "<可选整数>"}` |
| 结果过大 | JSON-RPC `1005`，`message: "tool result too large"` |
| 上游需要 MRTR 输入 | JSON-RPC `1007`，`message: "upstream requires client input which is not supported"` |
| 上游返回 JSON-RPC error 或协议错误 | JSON-RPC `1011`，`message: "upstream protocol error"` |
| 上游返回 `isError:true` 的 CallToolResult | 原样作为成功响应返回（Tool 级错误） |
| 下游取消 | 不返回（按传输取消语义） |

HTTP 状态：旧版 Streamable HTTP 下上述 JSON-RPC error 均为 HTTP 200；**2026-07-28 现代协议下 SDK 按 SEP-2575 将 `-32602`（如未知工具/参数校验失败）映射为 HTTP 400、`-32601` 映射为 HTTP 404**（其余应用错误码 1003–1011 仍为 HTTP 200）；流控/鉴权/头校验另有 429/401/403/400（见 `error-codes.md`）。

## 6. CLI 契约

```
mcp-hub serve --config <path> [--log-level debug|info|warn|error] [--log-format json|text]
mcp-hub check-config --config <path> [--json]
mcp-hub token generate --name <token-name> --profile <profile-name>
mcp-hub token hash
mcp-hub version
```

- 配置查找顺序：`--config` 指定 > 环境变量 `MCP_HUB_CONFIG` > `./mcp-hub.yaml`；找不到文件/读取失败 → 退出码 2，stderr 可读错误。
- `check-config`：成功退出 0 并向 stdout 打印 `ok`（`--json` 时打印 `{"ok":true,"upstreams":N,"profiles":M}`）；失败退出 2，stderr 列出所有校验错误（字段路径 + 原因，不含敏感值）。
- `token generate`：从 `crypto/rand` 生成 Token；向 stdout 输出：
  ```
  token: mcphub_<43 字符 base64url>
  token_hash: "sha256:<64 hex>"
  ```
  不写任何文件/日志；同名 Token 是否已存在于配置由用户自行处理（命令不读取配置，避免覆盖）。`--name`/`--profile` 仅用于输出提示片段（校验命名正则）。
- `token hash`：从 stdin 读取一行 Token，输出 `sha256:<hex>`；不记录内容。
- `version`：输出 `mcp-hub <version> (go <runtime.Version()>, <os>/<arch>)`。
- 信号：`SIGHUP` 触发热重载；`SIGTERM`/`SIGINT` 优雅关闭；第二次 SIGTERM/SIGINT 立即退出（退出码 1）。
- 退出码：0 成功；1 运行时错误（监听失败、内部错误）；2 配置/用法错误。
- 所有子命令不依赖网络；`serve` 不修改任何客户端/上游配置文件（任务书 §0.2）。

## 7. 环境变量契约

| 变量 | 用途 |
|---|---|
| `MCP_HUB_CONFIG` | `--config` 未指定时的配置路径 |
| `MCP_HUB_LOG_LEVEL` / `MCP_HUB_LOG_FORMAT` | 日志默认值（flag 优先） |
| 用户配置中 `${ENV:NAME}` 引用的变量 | 由管理员选择；仅用于上游 `env`/`headers` |

不得读取或继承以下环境变量作为运行时行为来源：`HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`/`NO_PROXY`（明确忽略，`Proxy:nil`）、`GODEBUG`（不由程序干预，但文档说明不依赖）、`NODE_OPTIONS`（不传给子进程）。

## 8. 向后兼容策略

- 配置 `version: 1`；未来增加字段保持向后兼容（新字段必须有默认值）；不兼容变更必须递增 `version` 并在 README 说明迁移。
- 应用错误码 1001–1999 一经发布不复用；新增只追加。
- 暴露工具命名规则、`find_tools`/`call_tool` 请求/响应字段在本版冻结；新增可选字段允许，删除/改变语义需新版本号并在 `docs/` 记录。
- 不支持的能力（Resources/Prompts/采样等）在 README、`protocol.md`、`/readyz` 外文档中如实标注，不在运行时伪装支持。
