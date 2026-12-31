# mcp-hub 完整配置参考与全额模板说明

对应版本：`0.2.1`
适用文件：运行时配置文件（默认路径 `./mcp-hub.yaml`，由 `init` 生成或手工复制模板；不随仓库提交；可用 `--config` / `MCP_HUB_CONFIG` 指定）
配套文件：
- **全额 YAML 模板（可直接 `check-config`）**：[`docs/config-template.yaml`](config-template.yaml)
- **快速上手模板（`mcp-hub init` 生成）**：[`internal/cli/templates/default-config.yaml`](../internal/cli/templates/default-config.yaml)
- 设计期 Schema 说明：[`docs/spec/configuration.md`](spec/configuration.md)
- 安全设计：[`docs/spec/security.md`](spec/security.md)

```sh
cp docs/config-template.yaml ./mcp-hub.yaml
./dist/mcp-hub check-config --config ./mcp-hub.yaml   # 校验（不启动服务）
./dist/mcp-hub serve --config ./mcp-hub.yaml
```

> 本文档逐项解释 `docs/config-template.yaml` 中的每一个可配置项：**类型 / 默认值 / 必填 / 校验规则 / 作用与使用建议**。
> 配置采用 YAML **严格解析**：未知字段、重复键、类型错误都会导致 `check-config` 失败（退出码 2），不会静默忽略。

---

## 0. 加载、覆盖与通用规则

### 0.1 配置来源与优先级

| 来源 | 优先级 | 说明 |
|---|---|---|
| 命令行 `--config <path>` | 最高 | `serve` / `check-config` / `service install` 支持 |
| 环境变量 `MCP_HUB_CONFIG` | 中 | 未传 `--config` 时使用 |
| 默认 `./mcp-hub.yaml` | 最低 | 前两者都未设置时使用 |

其他命令行覆盖（优先级高于配置文件同名字段）：

| 参数 / 环境变量 | 作用 | 作用域 |
|---|---|---|
| `--listen host:port` / `MCP_HUB_LISTEN` | 覆盖 `server.listen`；覆盖后仍执行完整校验（含远程访问闸门）；SIGHUP 重载后保持覆盖 | `serve` / `check-config` / `service install` |
| `--log-level` / `MCP_HUB_LOG_LEVEL` | 覆盖 `observability.log.level` | `serve` |
| `--log-format` / `MCP_HUB_LOG_FORMAT` | 覆盖 `observability.log.format` | `serve` |
| `--log-file <path>` | 日志写入文件（追加，权限收紧 0640） | `serve` / `service install` |

### 0.2 语法与校验规则

- `version` 必填且必须为 `1`；未来不兼容变更会递增版本号。
- 时长写法：Go duration 字符串，如 `500ms`、`30s`、`10m`、`2h`、`1h30m`；纯数字会报错。
- 字节/数量：非负整数。0 的含义按字段定义（部分字段 0 表示不限制/禁用，部分字段必须 > 0）。
- 顶层未知字段、未知枚举、重复键、非法 YAML → `config error: ...`，退出码 2，错误信息包含字段路径且**不回显敏感值**。
- 数量上限（校验阶段拒绝）：`auth.tokens ≤ 256`、`profiles ≤ 64`、`upstreams ≤ 256`。
- 命名规则：
  - 上游名 `upstreams[].name`：`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`，且**不能包含 `__`**；全局唯一。
  - Profile 名、Token 条目 name：`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`；Token name 全局唯一。
- 敏感值引用：仅允许出现在 `upstreams[].env`（stdio）与 `upstreams[].headers`（HTTP/SSE）字符串值中：
  - `${ENV:NAME}`：读取 mcp-hub 进程环境变量 `NAME`；不存在 → 校验失败。
  - `${FILE:/abs/path}`：读取普通文件（会跟随符号链接后检查目标为普通文件；≤64 KiB，去单个末尾 `\n` 或 `\r\n`，含 NUL 拒绝，读取有硬上限）；仅允许在配置校验阶段解析，不写日志。
  - 展开结果**不再递归展开**；不进入日志/指标/健康检查；实例复用键仅使用其哈希摘要。
  - 其他字段出现 `${...}` 按普通字符串处理（不展开）。
- `check-config` 退出码：`0` 有效；`2` 配置错误/文件不存在。`serve` 启动失败退出码 `1`。warnings 打印到 stderr（`--json` 时输出在 `warnings` 字段），覆盖：`auth.enabled=false`（未鉴权/Token 被忽略）、`auth.enabled=true` 但无有效 Token、`server.allow_remote=true` 但 `listen` 为回环、`server.write_timeout > 0`、`server.session_timeout=0`、`upstreams[].keep_alive=true` 与显式 `idle_timeout` 冲突等。

### 0.3 `listen` 与 `allow_remote` 的关系（常见疑问）

- **`listen` 决定真实监听地址**：`127.0.0.1:8080` 只监听本机回环；`0.0.0.0:8080` / `192.168.x.x:8080` 等非回环地址才会对外可达。
- **`allow_remote` 不改地址，只是一道安全确认闸门**：当且仅当 `listen` 是非回环地址时它必须为 `true`（并连带强制 `auth.enabled: true` + 至少一个有效 Token）。它用于避免“把 listen 改成 0.0.0.0 却未明确确认对外暴露”的误操作。
- 因此**对外提供服务**需要同时满足四件事（缺一不可）：
  1. `server.listen: "0.0.0.0:8080"`（或指定 IP/主机名）
  2. `server.allow_remote: true`
  3. `auth.enabled: true` + 至少一个未禁用 `token_hash`
  4. `server.allowed_hosts`（`0.0.0.0`/`::` 时必填，如 `["127.0.0.1","hub.example.com"]`；按需配置 `allowed_origins`）
- 只改 `allow_remote: true` 但 `listen` 仍是 `127.0.0.1:8080`：服务仍只监听本机（`check-config`/`serve` 会给出 warning 提示）。反过来，只改 `listen: "0.0.0.0:8080"` 而 `allow_remote: false`：配置校验失败并提示需要 `allow_remote: true`。

### 0.4 同名/相近字段辨析（层级关系与语义边界）

| 容易混淆的字段 | 作用域 / 关系 | 结论 |
|---|---|---|
| `server.max_concurrent_requests` / `profiles.<p>.max_concurrency` / `upstreams[].max_concurrency` | 三层独立闸门：全局非流式 POST（默认 256）→ 本 Profile `tools/call`（默认 8）→ 该上游实例请求（默认 0 不限，含 `tools/list`） | 不是重复实现，但三层可分别触发；SSE 长流另有固定 256 上限，不占全局 POST 额度 |
| `server.idle_timeout` / `process.idle_timeout` / `upstreams[].idle_timeout` / `security.http.idle_connection_timeout` | HTTP keep-alive 连接空闲 → stdio/实例空闲回收（默认 10m，0 不回收；可被上游覆盖）→ 上游 HTTP 连接池空闲连接（90s） | 作用对象不同；`upstreams[].idle_timeout` 覆盖 `process.idle_timeout`，`keep_alive: true` 使回收失效（显式配置 >0 的 `idle_timeout` 会 warning） |
| `tools.collapse_threshold` / `profiles.<p>.collapse.threshold` | 全局默认值 vs 每个 Profile 覆盖值 | Profile 未显式设置时继承全局；显式 `0` 是有效阈值，**省略**才继承 |
| `tools.list_timeout` / `upstreams[].list_timeout` / `security.http.response_header_timeout` | 默认单上游 `tools/list` 等待上限（整次列表调用）vs 上游覆盖 vs 非流式 HTTP 响应头等待 | 前两者是同一字段的默认/覆盖关系；`response_header_timeout` 只约束响应头，不能替代列表超时 |
| `process.startup_timeout` / `upstreams[].startup_timeout` / `tools.list_timeout` | 所有 transport 的上游启动+初始化（Connect）默认超时（30s）及其覆盖；`tools/list` 由独立 list_timeout 约束 | 字段位于 `process` 章节是历史命名，但**对 HTTP/SSE 上游同样生效**；不覆盖 `tools/list` |
| `security.ssrf.max_redirects` / `security.reload.upstream_drain_timeout` | HTTP 重定向上限 vs 删除/键变更实例的在途排空上限 | 不同阶段；前者校验每一跳 SSRF，后者只等待在途请求结束 |
| `process.max_stderr_bytes` / `process.shutdown_grace_period` | 子进程 stderr 环形缓冲上限 / 停止进程宽限期 | 均在**子进程启动时**生效；热重载修改会使受影响的 stdio 实例重建（旧实例排空后停止） |
| `upstreams[].call_timeout` / `upstreams[].critical` | 条目级策略（管理器按条目读取） | 不进入共享实例键；相同的启动配置条目可共享实例但各自有独立 `call_timeout`/`critical` |
| `process.env_whitelist` / `upstreams[].env_allow` / `upstreams[].env` | 基础宿主机白名单 → 额外继承指定宿主机变量 → 显式键值 | 三层叠加；显式 `env` 同名校验后覆盖；敏感值通过 `${ENV:...}`/`${FILE:...}` 引用，不写日志 |
| `auth.enabled` / `observability.metrics.require_auth` | 全局 Bearer 鉴权总开关 vs `/metrics` 是否要求 Token | `auth.enabled=false` 时 `metrics.require_auth` 不生效（仅回环可访问 `/metrics`）；此时 `auth.tokens` 被忽略并输出 warning |

---

## 1. 顶层 `version`

| 字段 | 类型 | 默认 | 必填 | 说明 |
|---|---|---|---|---|
| `version` | int | 无 | 是 | 配置结构版本，目前只接受 `1`。缺失/其他值 → 校验失败 |

---

## 2. `server` —— 监听、入口与 HTTP 资源限制

| 字段 | 类型 | 默认 | 校验 / 约束 | 作用与建议 |
|---|---|---|---|---|
| `listen` | string `host:port` | `127.0.0.1:8080` | 必须是合法 host:port；**非回环地址**（含 `0.0.0.0`、`:8080`、局域网 IP）必须同时满足：`allow_remote: true` + `auth.enabled: true` + 至少一个未禁用 Token，否则拒绝启动 | 监听地址与端口。默认仅本机可访问。可用 `--listen` 覆盖 |
| `mcp_path` | string | `/mcp` | 必须以 `/` 开头、不能以 `/` 结尾、不能是 `/`、`/healthz`、`/readyz`、`/metrics`；不能包含空白/控制字符、`?`、`#`、`%`（否则端点不可达） | 对外 MCP Streamable HTTP 入口路径。客户端连接 `http://<listen><mcp_path>` |
| `allow_remote` | bool | `false` | 仅当 `listen` 非回环时必须为 `true`；否则启动失败 | 显式确认允许远程监听（安全闸门之一） |
| `allowed_hosts` | []string | 自动派生 | 精确主机名/IP（不带端口）；**不支持通配符 `*`**，禁止空白、scheme、path、`?`/`#`；不匹配返回 HTTP 403 | Host 头白名单（防 DNS rebinding/错误 Host）。回环监听默认含 `localhost`/`127.0.0.1`/`[::1]`；反向代理/对外域名必须显式加入；`listen` 为 `0.0.0.0`/`::` 时必填 |
| `allowed_origins` | []string | `[]` | 必须为 `http(s)://host[:port]` 精确 Origin（不带路径/查询/userinfo）；`null` 永远拒绝 | 浏览器请求带 `Origin` 时才校验：同源始终允许；其他必须命中此列表；无 `Origin` 的非浏览器 MCP 客户端放行（仍需 Token） |
| `max_request_body_bytes` | int64 | `1048576`（1 MiB） | 必须 > 0；超限 HTTP 413 | 单次 HTTP 请求体上限；热重载后按新快照即时生效 |
| `max_header_bytes` | int | `65536`（64 KiB） | 必须 > 0 | HTTP 请求头上限（`http.Server.MaxHeaderBytes`） |
| `max_concurrent_requests` | int | `256` | 必须 > 0；超限 HTTP 429 + `Retry-After: 1`（JSON-RPC 1003 `limit_concurrency`） | 全局并发上限（非流式 POST）。旧版 GET/DELETE 与 2026-07-28 `subscriptions/listen` 使用独立 256 长流上限，不占此额度 |
| `read_header_timeout` | duration | `10s` | > 0 | 读取 HTTP 请求头超时 |
| `read_timeout` | duration | `30s` | > 0 | 读取 HTTP 请求超时（含请求体读取） |
| `write_timeout` | duration | `0s` | ≥ 0；0 = 不限制；> 0 会输出 warning（可能截断 SSE/长流） | 写响应超时；SSE 长流必须保持 0 |
| `idle_timeout` | duration | `120s` | > 0 | HTTP keep-alive 空闲连接超时 |
| `shutdown_timeout` | duration | `30s` | > 0 | SIGTERM/SIGINT 后优雅关闭总时限（HTTP 关闭 + 上游停止） |
| `session_timeout` | duration | `30m` | ≥ 0；0 表示永不回收并输出 WARN | 旧版（≤2025-11-25）有状态 `Mcp-Session-Id` 会话空闲超时；修改后需重启（或触发 auth 变更重建 handler）才完全生效 |

---

## 3. `auth` —— Token 鉴权

### 3.1 `auth` 主字段

| 字段 | 类型 | 默认 | 校验 / 约束 | 作用与建议 |
|---|---|---|---|---|
| `enabled` | bool | `true` | `false` 时只允许 `listen` 为回环地址（否则启动失败），并输出 warning：请求未鉴权、固定使用 `default` Profile、已配置 `auth.tokens` 被忽略；`true` 且无有效 Token 时回环可启动但所有请求 401（输出 WARN），非回环拒绝启动 | 是否启用 Bearer Token 鉴权。本地免 Token 可设 `false`（仅限回环）；对外必须 `true` |
| `tokens` | list | `[]` | 最多 256 项；`name` 唯一；`token_hash` 必须匹配 `^sha256:[0-9a-f]{64}$`；`profile` 必须存在 | Token 条目列表。认证时对未禁用 Token 做 SHA-256 常量时间比较；失败统一 HTTP 401 `{"error":"unauthorized"}` |

### 3.2 `auth.tokens[]`

| 字段 | 类型 | 默认 | 必填 | 说明 |
|---|---|---|---|---|
| `name` | string | — | 是 | Token 稳定 ID（不参与认证密钥本身），用于日志/会话归属（`TokenInfo.UserID`）；改名会让旧版会话与新 Token 不再匹配，建议稳定 |
| `profile` | string | — | 是 | 该 Token 绑定的 Profile 名称（必须在 `profiles` 中存在；`auth.enabled=false` 且未定义 `default` 时可用内置默认 Profile） |
| `token_hash` | string | — | 是 | Token 明文的 SHA-256，格式 `sha256:<64位小写hex>`。**配置不接受明文 Token**。生成：`mcp-hub token generate --name <name> --profile <profile>` |
| `disabled` | bool | `false` | 否 | `true` 立即禁用（等效删除但保留条目）；热重载后下一个请求即生效 |

Token 生成/校验：

```sh
./dist/mcp-hub token generate --name laptop --profile default
# token: mcphub_...            ← 交给客户端（只显示一次）
# token_hash: "sha256:..."     ← 粘贴到 auth.tokens[].token_hash
printf '%s' "$TOKEN" | ./dist/mcp-hub token hash   # 手动核对哈希
```

---

## 4. `profiles` —— 权限、折叠与限流（map：名称 → Profile）

`profiles` 是 YAML map，key 即 Profile 名称（满足 `^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`）。未定义 `default` 且 `auth.enabled: false` 时使用内置默认 Profile（所有默认值）。

| 字段 | 类型 | 默认 | 校验 | 作用与使用建议 |
|---|---|---|---|---|
| `allow_upstreams` | []string | `["*"]` | 每项为 `*` 或已存在的上游名（否则配置错误）；**显式写 `[]` 表示不允许任何上游**（与省略不同） | 允许该 Profile 访问的上游白名单 |
| `allow_tools` | []string | `["*"]` | glob 仅支持 `*` 通配（如 `github__*`、`context7__query-*`）；其他字符按字面量；显式 `[]` 表示不允许任何工具（最小权限） | 对**暴露名** `<server>__<tool>` 的允许列表；仍受 `allow_upstreams` 约束；空省略=全部允许 |
| `deny_tools` | []string | `[]` | 同上 glob | 禁止工具列表，**优先级最高**：命中即拒绝（即使 allow_tools 命中） |
| `collapse.enabled` | bool | `true` | bool | 是否对该 Profile 启用工具折叠。`false` 时 `tools/list` 始终直接暴露全部可见工具，并隐藏 `find_tools`/`call_tool` |
| `collapse.threshold` | int | 继承 `tools.collapse_threshold` | ≥ 0；**省略=继承**，显式 `0`=阈值 0（≥1 个 eligible 即折叠） | 折叠阈值：`eligible = 可见工具 − always_load 命中`，`len(eligible) > threshold` 时折叠为 `find_tools` + `call_tool` + always_load 工具 |
| `always_load` | []string | `[]` | 暴露名 glob | 始终直接暴露、不参与折叠计数、忽略折叠的工具（也计为可调用直接工具） |
| `max_concurrency` | int | `8` | ≥ 0；0 = 仅受全局限制 | 本 Profile 并发 `tools/call`（含 `call_tool`）上限；满时**立即**返回 JSON-RPC 1003（不排队） |
| `rate_limit.requests_per_minute` | int | `0` | ≥ 0；0 = 关闭 | 本 Profile 每分钟工具调用上限；固定窗口计数；超限返回 1003（带 `retry_after_seconds`） |

> 权限检查不依赖隐藏：每次 `tools/call` / `call_tool` / `find_tools` 都在最终路径按当前配置快照重新计算 Profile 可见集。
> 折叠不是安全边界（折叠后 `call_tool` 仍可调用所有可见工具）；不可见与不存在的工具统一报 `-32602 unknown tool`。

---

## 5. `tools` —— 工具发现、搜索、Schema 校验与大小限制

| 字段 | 类型 | 默认 | 校验 | 作用 / 使用建议 |
|---|---|---|---|---|
| `collapse_threshold` | int | `10` | ≥ 0 | 全局默认折叠阈值；Profile 未显式设置 `collapse.threshold` 时使用 |
| `search_default_limit` | int | `5` | > 0 且 ≤ `search_max_limit` | `find_tools` 未传 `limit` 时返回的完整定义条数（Top-K）；同时写入 `find_tools` 输入 schema 的 `default` |
| `search_max_limit` | int | `50` | > 0 | `find_tools` 的 `limit` 上限；超出返回 `-32602`；同时写入输入 schema 的 `maximum`（热重载后 schema 随配置更新） |
| `always_load_vendor_meta` | bool | `false` | bool | 是否识别上游私有 `_meta`：`anthropic/alwaysLoad`、`antigravity/alwaysLoad`（非 MCP 标准）作为 always_load 补充；推荐用 Profile `always_load` 显式控制 |
| `validate_arguments` | bool | `true` | bool | 调用前是否用 JSON Schema 2020-12 校验工具参数。仅校验可解析的 2020-12 根 `type:"object"` schema；draft-07、外部 `$ref`、无法解析/过大（schema 节点>10000）时跳过校验并放行；校验失败返回 `-32602` 且不调用上游 |
| `list_ttl` | duration | `5m` | > 0 | 上游工具列表缓存 TTL；同时作为下游 2026-07-28 `tools/list` 的 `ttlMs` 提示值 |
| `list_timeout` | duration | `30s` | > 0 | 默认等待单个上游 `tools/list` 的超时；可被 `upstreams[].list_timeout` 覆盖 |
| `max_tools_per_upstream` | int | `1000` | > 0 | 单上游工具数量上限；超出的工具丢弃并 WARN；可被 `upstreams[].max_tools` 覆盖 |
| `max_schema_bytes` | int | `262144`（256 KiB） | > 0 | 单个工具 `inputSchema`/`outputSchema` 字节上限；超限工具被丢弃并告警 |
| `max_call_result_bytes` | int64 | `4194304`（4 MiB） | > 0 | 工具结果序列化后上限；超限返回 JSON-RPC 1005（`call_tool` 返回 `isError:true` 文本 `result too large`）；`find_tools` 超限会自动减少返回条数 |
| `max_find_query_bytes` | int | `2048` | > 0 | `find_tools` 查询截断上限（UTF-8 安全） |
| `max_find_keys` | int | `64` | > 0 | `find_tools` 查询最多分析的关键词（token）数量 |
| `max_description_bytes` | int | `8192` | > 0 | 工具 `description`/`title` 截断上限；`annotations` 序列化后超过 `max_description_bytes*4` 则丢弃；Icons 限制最多 16 个且总 JSON 字节 ≤64 KiB |

**工具命名**：对外暴露名 `<server>__<tool>`（server 名为上游名；tool 名清洗 `[^A-Za-z0-9_-]+`→`-`，结果为空用 `tool`；总长 ≤64 字节；冲突按确定性顺序追加 `_2`、`_3`…）。`find_tools`/`call_tool` 为保留折叠工具名（不含 `__`，不会冲突）。

---

## 6. `process` —— 本地 stdio 进程管理

| 字段 | 类型 | 默认 | 校验 | 作用 / 使用建议 |
|---|---|---|---|---|
| `idle_timeout` | duration | `10m` | ≥ 0（0 不回收） | stdio 进程/上游实例空闲回收时间（`busy == 0` 后计时）；上游 `keep_alive: true` 例外；可被 `upstreams[].idle_timeout` 覆盖；热重载即时生效 |
| `startup_timeout` | duration | `30s` | > 0 | **所有 transport** 的默认上游启动 + 初始化（Connect）超时；`tools/list` 由独立 `list_timeout` 约束；可被 `upstreams[].startup_timeout` 覆盖 |
| `shutdown_grace_period` | duration | `5s` | > 0 | 关闭时：关 stdin → 等自然退出；POSIX 再 SIGTERM→宽限→SIGKILL 并等待进程组消失；Windows 宽限后 `TerminateJobObject`；热重载修改会重建相关 stdio 实例 |
| `max_processes` | int | `50` | > 0 | 全局 stdio 进程数上限（含 `per_profile` 副本）；达上限驱逐最久未用的空闲实例，无空闲则新启动返回错误码 1006 |
| `default_cwd` | string | `""` | 路径字符串 | 上游未配置 `cwd` 时的默认工作目录；空 = `$HOME`（Windows `USERPROFILE`），无 HOME 用进程当前目录 |
| `env_whitelist` | []string | 平台默认（见下） | 每个变量名 `^[A-Za-z_][A-Za-z0-9_]*$`；省略=平台默认；显式 `[]`=不继承任何宿主机变量 | 允许从宿主机继承给 stdio 子进程的环境变量（默认不继承 `os.Environ()` 全部）。**不会**透传 `NODE_OPTIONS`、`HTTP_PROXY` 等。注意：即使 `PATH` 不在白名单，只要 stdio `command` 为路径形式且未显式设置空 `PATH`，仍会自动把命令目录追加到子进程 `PATH`（见 §9.2 `command`） |
| `max_stderr_bytes` | int | `65536` | > 0 | 每个子进程 stderr 环形缓冲字节上限（只用于内部诊断/截断日志，不转发给客户端）；热重载修改会重建相关 stdio 实例 |

**平台默认 `env_whitelist`：**

- **Linux/macOS**：`PATH`, `HOME`, `LANG`, `LC_ALL`, `TZ`, `TMPDIR`, `TERM`, `USER`, `LOGNAME`
- **Windows**：`PATH`, `HOME`, `USERPROFILE`, `SystemRoot`, `SystemDrive`, `ComSpec`, `PATHEXT`, `APPDATA`, `LOCALAPPDATA`, `ProgramFiles`, `ProgramW6432`, `ProgramData`, `TEMP`, `TMP`, `LANG`, `TZ`, `USERNAME`, `NUMBER_OF_PROCESSORS`, `OS`, `PROCESSOR_ARCHITECTURE`

> `npx` 上游通常需要 `PATH` + 可写 `HOME`（Windows `USERPROFILE`/`LOCALAPPDATA`）或显式配置 `env.npm_config_cache`。作为 systemd 服务运行时安装器会注入 `Environment=HOME=<服务用户 home>`；`PrivateTmp=true` 下不要将配置/数据目录放在 `/tmp`。

---

## 7. `security` —— SSRF、HTTP 连接池与热重载策略

> `security.ssrf.*` / `security.http.*` 会进入 HTTP/SSE 上游实例键：SIGHUP 热重载修改后，这些上游实例会用新策略重建（旧连接排空后关闭），后续请求立即使用新策略；stdio 上游不受影响。

### 7.1 `security.ssrf`

| 字段 | 类型 | 默认 | 校验 | 作用 |
|---|---|---|---|---|
| `max_redirects` | int | `5` | ≥ 0；0=禁止重定向 | HTTP 上游重定向上限；每一跳重新校验 URL/解析/IP，禁 https→http 降级、userinfo、非 http(s)；跨源剥离认证头 |
| `dial_timeout` | duration | `10s` | > 0 | 上游 TCP 拨号（含 DNS 解析）超时 |
| `tls_handshake_timeout` | duration | `10s` | > 0 | 上游 TLS 握手超时 |

SSRF 地址策略（不可被配置关闭的始终封禁项与 `allow_private` 放行项详见 [`docs/spec/security.md`](spec/security.md) 第 4 节）：

- 默认封禁：回环、RFC1918、ULA、链路本地、**云元数据（`169.254.169.254`、`fd00:ec2::254`、`100.100.100.200`）**、CGNAT、基准/fake-IP `198.18.0.0/15`、TEST-NET 1/2/3、保留/文档/NAT64/6to4/Teredo/ORCHID 等。
- 上游设置 `allow_private: true` 时放行回环/RFC1918/ULA/CGNAT/`198.18.0.0/15`（适配本地 HTTP 上游或 fake-IP/TUN DNS 代理），但**链路本地/云元数据/保留段仍永久封禁**。
- DNS 解析后**所有**地址逐 IP 校验，固定校验通过的 IP 拨号（防 rebinding）；`Proxy=nil` 不继承 HTTP_PROXY 环境变量。
- 上游非 SSE JSON 响应体硬限 64 MiB、响应头 1 MiB；SSE 单事件由 SDK 限制 8 MiB。

### 7.2 `security.http`

| 字段 | 类型 | 默认 | 校验 | 作用 |
|---|---|---|---|---|
| `max_connections_per_host` | int | `20` | > 0 | 每个上游主机（host:port）最大连接数 |
| `max_idle_connections` | int | `100` | > 0 | 上游连接池最大空闲连接数 |
| `idle_connection_timeout` | duration | `90s` | > 0 | 空闲连接保活超时 |
| `response_header_timeout` | duration | `30s` | > 0 | 非流式响应头超时（SSE 长流不受此限制，由调用超时/取消控制） |

### 7.3 `security.reload`

| 字段 | 类型 | 默认 | 作用 |
|---|---|---|---|
| `auth_drain_timeout` | duration | `30s` | auth/既有 Token/Profile 变化导致旧版会话失效时，在途请求宽限时间；到点关闭当时已存在的客户端连接（含旧 GET SSE 流） |
| `upstream_drain_timeout` | duration | `30s` | 被删除或实例键变更的上游：等待在途请求结束的上限；超时取消并停止进程/连接 |
| `cancel_inflight_on_auth_change` | bool | `false` | `true`：auth 变化立即取消在途调用并关闭连接；`false`：在 `auth_drain_timeout` 内允许完成 |

---

## 8. `observability` —— 日志与指标

| 字段 | 类型 | 默认 | 校验 | 作用 / 说明 |
|---|---|---|---|---|
| `log.level` | string | `info` | `debug`\|`info`\|`warn`\|`error` | 主日志级别；可被 `--log-level`/`MCP_HUB_LOG_LEVEL` 覆盖（CLI/env 优先）；SIGHUP 热重载动态生效。`debug` 额外输出 HTTP 访问摘要、上游生命周期/初始化耗时/工具刷新、进程启停、熔断器、`find_tools`/`call_tool`/工具调用起止等安全元数据 |
| `log.format` | string | `json` | `json`\|`text` | 日志格式；修改后需重启生效 |
| `log.max_field_bytes` | int | `512` | > 0 | 单字段字符串截断长度；修改后需重启生效 |
| `metrics.enabled` | bool | `true` | bool | 是否暴露 `/metrics`（false → 404） |
| `metrics.require_auth` | bool | `true` | bool | `/metrics` 是否要求有效 Bearer Token；`false` 时无认证开放但仅允许回环 RemoteAddr（非回环 403）。`auth.enabled=false` 时同样仅回环可访问 |

日志安全约定：不记录 Token/哈希、Authorization、环境变量值、工具参数/结果内容、上游原始 stderr；SDK 日志过滤 `session_id` 及已关闭短流上的无害 `notifications/*` 投递警告；上游 URL 的 query/userinfo 在错误日志中剔除，错误文本截断。DEBUG 字段清单（`tool`、`raw_tool`、`http_status`、`response_bytes`、`tools_count`、`reason`、`result_bytes` 等有界元数据）与禁止项见 [`docs/spec/security.md`](spec/security.md) 第 6 节；上游状态/进程生命周期事件通常为实例级、无 `request_id`，HTTP/MCP/工具调用事件通过 `request_id` 关联。

---

## 9. `upstreams` —— 上游 MCP Server

`upstreams` 是列表（最多 256 项），每项声明一个上游 MCP Server。

### 9.1 通用字段（三种 transport 均可用）

| 字段 | 类型 | 默认 | 必填/校验 | 作用 |
|---|---|---|---|---|
| `name` | string | — | 必填；`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`，不含 `__`，唯一 | 上游名称，也是暴露工具名前缀 `<name>__<tool>` |
| `transport` | string | — | 必填；`stdio` \| `streamable_http` \| `sse`（`sse`=Legacy HTTP+SSE） | 上游传输方式 |
| `enabled` | bool | `true` | bool | `false` 时不连接、不列工具；热重载可启用/禁用 |
| `critical` | bool | `false` | bool | 仅影响 `/readyz`：为 `true` 的上游不在 Ready/Degraded 时 `/readyz` 503 并列出名称；`serve` 启动时会对 critical 上游后台预热（运行中热重载新增 critical 建议重启） |
| `isolation` | string | `shared` | `shared` \| `per_profile` | `shared`：符合实例键的配置跨 Profile 复用同一进程/连接；`per_profile`：每个 Profile 独立实例/进程（计入 `max_processes`） |
| `call_timeout` | duration | `60s` | > 0 | 该上游单次 `tools/call` 超时；超时下游收到 JSON-RPC 1010（`call_tool` 为固定 `isError` 文本） |
| `list_timeout` | duration | 继承 `tools.list_timeout` | > 0 | 该上游 `tools/list` 等待超时 |
| `startup_timeout` | duration | 继承 `process.startup_timeout` | > 0 | 该上游启动/初始化超时 |
| `max_concurrency` | int | `0` | ≥ 0；0=不限 | 该实例并发上限（含 `tools/list`）；`1` 表示串行化该上游全部请求 |
| `max_tools` | int | 继承 `tools.max_tools_per_upstream` | > 0 | 该上游工具数量上限 |

### 9.2 `transport: stdio` 专属字段

| 字段 | 类型 | 默认 | 必填/校验 | 作用 / 使用建议 |
|---|---|---|---|---|
| `command` | string | — | 必填；不能为空 | 可执行命令。按环境 `PATH`（Windows 按 `PATHEXT` 查找 `.cmd/.bat/.exe`）解析；Windows `.cmd/.bat` 经 `cmd.exe /d /s /c` 启动；命令解析后的真实路径（含符号链接解析）进入实例复用键。**路径形式命令（如 `/opt/node/bin/npx`、`C:\\tools\\nodejs\\npx.cmd`）的所在目录（以及符号链接链上的目标目录）会自动追加到子进程 `PATH` 末尾**（已存在不重复；保留显式 `env.PATH` 顺序，显式空 `PATH` 不注入；仅当宿主 `PATH` 中无同名解释器时才会选中它）；相对路径按 mcp-hub 进程当前工作目录解析（不是上游 `cwd`）。裸命令名（如 `npx`）仍需服务 PATH 可解析，或显式设置 `env.PATH` |
| `args` | []string | `[]` | 字符串数组（保序） | 传给命令的参数（不经过 shell 解析；受信配置） |
| `cwd` | string | 继承 `process.default_cwd` | 路径 | 子进程工作目录（绝对路径规范化后进入实例复用键） |
| `env` | map[string]string | `{}` | 键名 `^[A-Za-z_][A-Za-z0-9_]*$`；值支持 `${ENV:NAME}` / `${FILE:path}` | 追加/覆盖子进程环境变量；显式值优先于白名单同名项（Windows 下变量名大小写不敏感合并，显式 `env.PATH` 不会被继承的 `Path` 覆盖）；禁止 NUL。服务场景（systemd / Windows SCM）若 PATH 精简，建议显式设置 `PATH: "/opt/node/bin:${ENV:PATH}"`（Linux）或 `PATH: "C:\\tools\\nodejs;${ENV:PATH}"`（Windows）；路径形式 `command` 会自动追加其所在目录及符号链接链上的目标目录到 PATH 末尾（rc.4+ 兜底），参见 `docs/deployment.md` |
| `env_allow` | []string | `[]` | 每个变量名合法；宿主不存在则校验失败 | 额外从宿主机继承的环境变量名（逐项，不支持通配） |
| `idle_timeout` | duration | 继承 `process.idle_timeout` | ≥ 0；0 不回收 | 该上游空闲回收时间 |
| `keep_alive` | bool | `false` | bool | `true` 时永不空闲回收（直到网关停止或上游被删除；仍计入 `max_processes`） |

> 同一个 `transport: stdio` 上游若使用 `url`/`headers`/`allow_private` 会报字段冲突错误。

### 9.3 `transport: streamable_http` / `sse` 专属字段

| 字段 | 类型 | 默认 | 必填/校验 | 作用 / 使用建议 |
|---|---|---|---|---|
| `url` | string | — | 必填；必须 `http://` 或 `https://`；禁止 userinfo；必须有 host；端口合法（默认 80/443）；不允许 fragment | 上游 MCP endpoint（`streamable_http`）或旧版 SSE GET 入口（`sse`） |
| `headers` | map[string]string | `{}` | Header 名合法；值支持 `${ENV:NAME}` / `${FILE:path}`；值禁止 CR/LF/NUL；`Host` 被忽略 | 附加到发往配置 URL 同源请求的上游请求头（跨源重定向不携带）；`Authorization`/API Key 等建议用 `${ENV:...}` 引用 |
| `allow_private` | bool | `false` | 仅 `streamable_http`/`sse` 可用；`stdio` 写此项报错 | 显式允许该上游解析到回环/RFC1918/ULA/CGNAT/`198.18.0.0/15`（见 §7.1）；云元数据/链路本地等永不因它放行 |

> `transport: sse` 的 `endpoint` 事件返回的 POST 地址必须与配置 `url` 同源，否则连接失败（SSRF 防护）。
> 同一个 `transport: streamable_http|sse` 上游若使用 `command`/`args`/`cwd`/`env`/`env_allow`/`idle_timeout`/`keep_alive` 会报字段冲突错误。

### 9.4 实例复用与进程池规则（跨上游影响）

- **基础实例键** = SHA-256(transport + 规范化启动配置 + scope)：stdio 包含解析后的 command 绝对路径、args、cwd、最终 env（白名单+显式 env）哈希、`shutdown_grace_period`、`max_stderr_bytes`、scope；HTTP/SSE 包含规范化 URL、headers 哈希、allow_private、`security.ssrf`/`security.http` 策略摘要、scope。**不包含** Profile/Token、`call_timeout`、`critical` 及共享策略字段。
- 启动配置完全相同的多个上游条目会复用同一实例/进程并合并工具订阅（各自按自己的 `name` 暴露工具）；`isolation: per_profile` 时按 Profile 复制实例。
- 为避免共享实例时策略互相覆盖：同一基础键下，若后续条目的**实例级策略**（`list_timeout`、`startup_timeout`、`idle_timeout`、`keep_alive`、`max_concurrency`、`max_tools`）与首个条目不同，会自动为它使用附加策略摘要的独立实例键；策略相同则继续共享。`call_timeout` 和 `critical` 始终由条目自身生效，不参与实例键。
- 热重载语义：
  - 条目级 `call_timeout`/`critical`、共享策略（单个条目或同策略条目）热重载原地更新，不重建进程；
  - 启动配置变化（命令/args/cwd/env/URL/headers/scope）创建新实例并排空旧实例；
  - HTTP/SSE 的 `security.ssrf`/`security.http` 或 stdio 的 `shutdown_grace_period`/`max_stderr_bytes` 变化会改变基础键，因此相关实例会重建（新策略/新参数由新实例使用，旧实例排空后停止）；
  - `tools.max_schema_bytes`/`max_description_bytes`/`max_tools_per_upstream` 修改后，已缓存工具元数据在下次工具列表刷新或重连时按新限制重新发布。

---

## 10. 热重载（SIGHUP）字段生效范围

- **触发**：`kill -HUP <pid>` / `systemctl reload mcp-hub`（Linux）。Windows 无 SIGHUP，修改后重启服务。
- **热重载流程**：读取文件 → 严格解析 → 完整校验 + 解析敏感引用 → 构建不可变快照 → 原子替换 → 后台对账（复用/新增/排空删除上游、同步工具注册表）。
- 解析/校验失败：保留旧配置继续服务，记录 `config reload failed`（含字段/行号）与 `mcp_hub_config_reload_total{result="error"}`。

| 配置项 | 热重载是否生效 | 说明 |
|---|---|---|
| `auth.*`、`profiles.*`（权限/折叠/限流） | ✅ 立即生效（新请求） | 新请求入口读取新快照；Token/Profile 变更会按 auth 失效/排空规则处理旧版会话 |
| `tools.validate_arguments`、`tools.list_ttl`、`tools.list_timeout`、`tools.search_default_limit`、`tools.search_max_limit`、`tools.max_call_result_bytes`、`tools.max_find_*`、`tools.always_load_vendor_meta` | ✅ 立即生效（新请求） | 入口/搜索/路由读取新快照；`find_tools` 的 `limit` schema 随 `search_*` 同步更新；既有 2026-07-28 下游会话可能按 `tools.list_ttl` 缓存旧 `tools/list` 结果，需缓存过期或重新拉取（新会话立即看到新 schema） |
| `tools.max_schema_bytes`、`tools.max_description_bytes`、`tools.max_tools_per_upstream` | ⚠️ 下次工具列表刷新/重连生效 | 已发布到注册表的工具元数据不会立即重新裁剪；新列表/重连时按新限制发布 |
| `process.idle_timeout`、`process.startup_timeout`、`process.max_processes` | ✅ 立即生效 | 实例策略原地更新/进程槽上限立即更新（`default_cwd`/`env_whitelist` 变化会使相关 stdio 实例键变化并重建） |
| `process.shutdown_grace_period`、`process.max_stderr_bytes` | ✅ 新请求使用新实例（重建相关 stdio 实例） | 两者进入 stdio 基础实例键；旧实例排空后停止，后续启动的进程使用新参数 |
| `security.ssrf.*`、`security.http.*` | ✅ 新请求使用新实例（重建 HTTP/SSE 实例） | 策略进入 HTTP/SSE 基础实例键；旧连接排空后关闭，后续请求按新安全/连接池策略建立连接 |
| `security.reload.*` | ✅ 立即生效 | 用于后续 auth/上游变更的排空/取消行为 |
| `observability.log.level` | ✅ 立即生效 | 主日志动态级别；SDK 日志跟随 writer 与 error/warn 级别 |
| `observability.log.format` / `log.max_field_bytes` | ❌ 需重启 | logger handler 在启动时创建 |
| `server.max_request_body_bytes` | ✅ 立即生效 | `dualHandler` 按当前快照执行读取上限 |
| `server.max_concurrent_requests` | ✅ 立即生效 | 重建 POST 并发信号量（在用旧信号量的请求正常完成） |
| `server.listen` | ❌ 需重启（`--listen` 覆盖保持） | 不重新监听端口 |
| `server.mcp_path` | ✅ 新请求立即生效 | 路由每请求读取当前快照；修改后客户端需同步切换路径 |
| `server.max_header_bytes`、`server.read_header_timeout`、`server.read_timeout`、`server.write_timeout`、`server.idle_timeout`、`server.shutdown_timeout`、`server.session_timeout` | ❌ 需重启 | 由 `http.Server`/SDK handler 创建时固化（`session_timeout` 仅在 auth 变更重建 handler 时随之更新） |
| `server.allowed_hosts`/`allowed_origins`、`server.allow_remote` | ✅ 新请求立即生效 | 中间件读取当前快照；`allow_remote` 仅影响配置校验 |
| `upstreams[]` 增删改 | ✅ 立即生效 | 删除/改键/策略冲突隔离上游排空后停止；新增/复用按实例键管理 |
| `observability.metrics.enabled` / `require_auth` | ✅ 立即生效 | `/metrics` 请求时读取快照 |
| `critical: true` 新增/切换 | ⚠️ 建议重启 | 预暖仅在 `serve` 启动时触发；`/readyz` 本身读取当前快照 |

> Token 撤销/删除/修改、Profile 修改/删除会立即对下一请求生效；仅新增无关 Token/Profile 不会注销既有旧版会话（`authNeedsInvalidation`）。旧版 GET SSE 长流在 auth 变更后最多保留 `auth_drain_timeout` 并最终随连接关闭。

---

## 11. 常见配置示例片段

### 11.1 本地免鉴权 + Context7（可复制到本地 `mcp-hub.yaml`；仓库不跟踪该文件）

```yaml
version: 1
server:
  listen: "127.0.0.1:8080"
auth:
  enabled: false
profiles:
  default:
    allow_upstreams: ["context7"]
    allow_tools: ["*"]
upstreams:
  - name: context7
    transport: streamable_http
    url: "https://mcp.context7.com/mcp"
    allow_private: true   # 直连公网可改为 false；适配 fake-IP/TUN 代理
```

### 11.2 对外服务（非回环 + Token + Profile 最小权限）

```yaml
version: 1
server:
  listen: "0.0.0.0:8080"          # 1) 实际绑定到对外地址
  allow_remote: true              # 2) 安全确认闸门（需配合 auth+token）
  allowed_hosts: ["hub.example.com"] # 4) Host 白名单（0.0.0.0 必填）
  allowed_origins: ["https://app.example.com"]
auth:
  enabled: true
  tokens:
    - name: readonly-agent
      profile: readonly
      token_hash: "sha256:<token generate 输出的哈希>"
profiles:
  readonly:
    allow_upstreams: ["context7", "filesystem"]
    allow_tools: ["context7__*", "filesystem__read_*", "filesystem__list_*"]
    deny_tools: ["filesystem__write_file", "filesystem__delete_*"]
    collapse:
      enabled: false
    max_concurrency: 4
    rate_limit:
      requests_per_minute: 60
upstreams:
  - name: context7
    transport: streamable_http
    url: "https://mcp.context7.com/mcp"
  - name: filesystem
    transport: stdio
    command: "npx"
    args: ["-y", "@modelcontextprotocol/server-filesystem", "/srv/shared-docs"]
    env:
      npm_config_cache: "${ENV:NPM_CONFIG_CACHE}"
```

### 11.3 本地 stdio + API Key 引用 + Windows 路径

```yaml
upstreams:
  - name: filesystem
    transport: stdio
    command: 'C:\tools\nodejs\npx.cmd'      # Windows .cmd 自动经 cmd.exe 启动
    args: ["-y", "@modelcontextprotocol/server-filesystem", 'C:\Users\me\docs']
    cwd: 'C:\Users\me'
    env:
      npm_config_cache: "${ENV:NPM_CONFIG_CACHE}"
    keep_alive: false
    idle_timeout: 10m
  - name: remote-http
    transport: streamable_http
    url: "https://mcp.example.com/mcp"
    headers:
      Authorization: "Bearer ${ENV:REMOTE_MCP_TOKEN}"
    allow_private: false
```

### 11.4 使用 `${FILE:...}` 注入凭据

```yaml
upstreams:
  - name: remote
    transport: streamable_http
    url: "https://mcp.example.com/mcp"
    headers:
      Authorization: "Bearer ${FILE:/etc/mcp-hub/remote-token}"
```

文件权限建议 `0600`，内容为单行 Token（末尾换行会被去掉）。

---

## 12. 校验错误与自查清单

- 常用 `check-config` 错误：`version missing/unsupported`、`unknown field`、`duplicate key`、`invalid name`、`duplicate name`、`unknown profile`、`invalid token_hash`、`server.listen: non-loopback ... requires ...`、`upstreams[].url: scheme must be http or https`、`upstreams[].command: required for stdio transport`、`env_whitelist: invalid env var name`、`unresolved reference ${ENV:...}`。
- 自检清单：
  1. `version: 1` 且无未知字段；
  2. 对外提供服务（四者必须同时满足）→ `server.listen` 改为非回环地址（如 `0.0.0.0:8080`）+ `allow_remote: true` + `auth.enabled: true` 与有效 Token + 正确 `allowed_hosts`；`allow_remote` 本身不会改变监听地址；
  3. 已为客户端生成 Token 明文并把 `token_hash` 写入配置；
  4. Profile 的 `allow_upstreams`/`allow_tools` 覆盖目标上游与工具（注意显式 `[]` 语义）；
  5. stdio 上游命令/参数正确，`cwd` 与可写 `HOME`/缓存权限满足；Windows 路径与 `.cmd` 注意；
  6. HTTP 上游若为内网/localhost/fake-IP 环境需显式 `allow_private: true`；凭据用 `${ENV:}`/`${FILE:}`；
  7. 对外服务前检查 `allowed_hosts`/`allowed_origins`、`/metrics` 鉴权、日志轮转；
  8. 修改后先 `check-config`，再 `SIGHUP`（或 Windows 重启服务）。
