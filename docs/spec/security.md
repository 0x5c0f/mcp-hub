# 安全设计

状态：阶段 4 已实现版（2026-12-30 更新）
更新日期：2026-12-30
相关文档：`configuration.md`（字段定义）、`protocol.md`（协议行为）、`error-codes.md`（错误响应）

## 1. 威胁模型与安全目标

假设宿主机与配置文件由管理员控制；上游 MCP Server 与外部 MCP Client 均视为**不可信输入**。安全目标：

1. **认证与授权**：未授权请求无法访问 `/mcp`；不同 Token（Profile）之间的工具可见性与调用权限严格隔离，权限在最终调用路径强制执行。
2. **入口防护**：防 DNS rebinding、跨站浏览器请求、请求体/头/并发资源耗尽、跨会话数据泄漏。
3. **SSRF 防护**：HTTP 上游地址与重定向、Legacy SSE `endpoint` 事件均不得被利用探测/访问内网或云元数据。
4. **子进程隔离**：不泄漏宿主机敏感环境变量；进程组可清理；stderr 不泄露敏感内容到日志/客户端。
5. **敏感信息**：Token、Authorization、敏感 env/header、工具参数与响应内容、上游原始错误内容默认不落日志/指标。
6. **配置热重载**：撤销对下一个请求立即生效；不存在半更新配置；被删除上游不再接受新请求。

## 2. 入口 HTTP 防护

### 2.1 监听与远程访问闸门

- 默认 `server.listen: 127.0.0.1:8080`。
- 启动校验（`check-config` 与 `serve` 共用）：
  - **`listen` 是实际绑定地址；`allow_remote` 只是非回环监听的安全确认开关，不会把回环地址变成对外地址。**
- 若 `listen` 非回环地址（不是 `127.0.0.0/8`、`::1`、`localhost`）：
    - 必须 `server.allow_remote: true`；
    - 必须 `auth.enabled: true` 且至少存在一个未禁用且 `token_hash` 合法的 Token；
    - 否则拒绝启动，退出码非 0，错误信息可读。
  - `auth.enabled: false` 只允许监听回环地址，并在启动日志输出 `WARN`。
- HTTP 服务器参数：`ReadHeaderTimeout=10s`、`ReadTimeout=30s`、`WriteTimeout=0`（SSE 长流必须无写超时，请求级超时由上游 `call_timeout` 与 `shutdown_timeout` 控制）、`IdleTimeout=120s`、`MaxHeaderBytes=64 KiB`（可配置）。

### 2.2 Host 与 Origin 校验（自建中间件 + SDK 兜底）

1. **Host 白名单**：`server.allowed_hosts` 默认由 `listen` 派生：回环监听时包含 `localhost`、`127.0.0.1`、`[::1]` 以及 `listen` 中的主机；具体非回环主机名/IP 的 `listen` 为空时自动派生该主机；`listen` 为 `0.0.0.0` 或 `::` 时必须显式配置（留空校验失败）。只接受精确主机名/IP，不支持通配符 `*`，禁止空白、scheme/path；比较前去掉端口、统一小写；不匹配返回 HTTP 403。反向代理场景必须把对外域名加入 `allowed_hosts`，默认不信任 `X-Forwarded-*`。
2. **Origin 校验**：规范要求“存在但非法的 Origin 必须返回 403”（`specification/2026-07-28/basic/transports/streamable-http.mdx` Security & Endpoint），同时非浏览器 MCP 客户端通常**不带 Origin**，不能一律拒绝。
   - 请求无 `Origin`：放行（仍必须通过 Token 认证），按非浏览器客户端处理。
   - 请求带 `Origin`：`null` 或无法解析 → 403；与请求自身同源（scheme 由 `r.TLS` 判断，host 取请求 Host）→ 放行；在 `server.allowed_origins` 精确列表（如 `https://app.example.com`，不带路径）中 → 放行；否则 403。
   - 不使用 `User-Agent`/`Sec-Fetch-*` 推断浏览器来源（可伪造，magpie `hubFromPage` 的做法不借鉴）。
3. 保留 SDK `StreamableHTTPOptions.DisableLocalhostProtection=false` 作为回环监听下的 Host 兜底；自建中间件在 SDK 之前执行。
4. 认证放在 Origin/Host 校验之后、MCP handler 之前。所有 HTTP 状态码与 JSON-RPC 错误映射见 `error-codes.md`。

### 2.3 请求资源限制

| 限制 | 配置项 | 默认值 | 超限行为 |
|---|---|---|---|
| 请求体大小 | `server.max_request_body_bytes` | 1 MiB | HTTP 413（由 `dualHandler` 用 `http.MaxBytesReader` 按当前快照执行；SDK 内部上限设为极大值避免双重截断） |
| Header 大小 | `server.max_header_bytes` | 64 KiB | net/http 431/连接关闭 |
| 全局并发请求（POST 非流式） | `server.max_concurrent_requests` | 256 | 立即返回 HTTP 429 + `Retry-After: 1`（JSON-RPC 请求附 JSON-RPC error code 1003） |
| SSE 长流连接 | 内部上限（固定 256） | 256 | 旧版 GET/DELETE 与现代 `subscriptions/listen` 使用独立流上限，**不占用** POST 并发额度；超限返回 429（reason=`limit_sse_streams`） |
| Profile 工具调用并发 | `profiles.<p>.max_concurrency` | 8 | JSON-RPC error code 1003 |
| Profile 速率 | `profiles.<p>.rate_limit.requests_per_minute` | 0（关闭） | JSON-RPC error code 1003 |
| 工具结果大小 | `tools.max_call_result_bytes` | 4 MiB | JSON-RPC error code 1005（不截断结果，避免数据失真） |
| `find_tools` 查询 | `tools.max_find_query_bytes`=2048 字节、`tools.max_find_keys`=64 个关键词（可配置） | 2048 / 64 | 截断查询；不做无限扫描 |
| 上游工具数 | `tools.max_tools_per_upstream` / 上游 `max_tools` | 1000 | 超出部分忽略并记录 `WARN` 与指标 |
| 工具 Schema 大小 | `tools.max_schema_bytes` | 256 KiB | 超过上限的工具在 `tools/list` 与 `find_tools` 中省略并记录 `WARN`（见 `api-contract.md`） |

- 限制必须在读取阶段生效（`http.MaxBytesReader` / `io.LimitReader`），不能先读入内存再判断。
- POST 并发信号量在进入 MCP handler 前获取；SSE 长流（旧版 GET/DELETE 与 2026-07-28 `subscriptions/listen`）使用独立的流上限（256），不占用 POST/工具调用并发额度。

## 3. Token 认证与 Profile 授权

### 3.1 Token 生成与存储

- 格式：`mcphub_` + `base64url(32 字节 crypto/rand)`（无 padding，共 50 字符），高熵随机。
- 配置文件**只保存哈希**：`token_hash: "sha256:<64 位小写 hex>"`（对 Token 字符串 UTF-8 字节做 SHA-256）。配置不接受明文 Token 字段。
- 生成命令：`mcp-hub token generate --name <name> --profile <profile>` 在 stdout 一次性输出：
  - `token: mcphub_...`（仅此一次，不落盘、不写日志）
  - 可直接粘贴的 `token_hash: "sha256:..."` 配置片段
- 校验：对每个未禁用 Token 计算 SHA-256，并用 `subtle.ConstantTimeCompare` 逐一比较（配置校验限制 Token 数量上限 256，线性比较可接受且避免哈希表查找时序差异）；查找失败统一返回无效。
- 日志、错误信息、指标、`/healthz` 等任何输出不得包含 Token 明文、哈希或 Authorization 头内容。

### 3.2 HTTP 认证中间件

- 使用 SDK `auth.RequireBearerToken`（`AllowMissingExpiration: true`，静态 Token 无 `exp`；不设置 `ResourceMetadataURL`/`Scopes`），使 `TokenInfo` 进入请求上下文并可被 SDK 的有状态会话绑定使用。
- 验证函数从**当前请求上下文绑定的配置快照**读取 Token 表：
  - 成功：`TokenInfo{UserID: token.ID, Extra: {"profile": profileName}}`；`token.ID` 是配置条目的稳定标识（`name`，要求全局唯一）。`UserID` 必须使用 Token 条目 ID 而不是 Profile 名，避免 Profile 改名导致已有会话失效。
  - 失败（缺失、格式错误、未知、已禁用、哈希不匹配）：统一 401，响应体 `unauthorized`，`WWW-Authenticate: Bearer`（不带 `error` 细节），不区分 Token 是否存在。
- 认证后的中间件把 `*profile.Profile` 与 `tokenID` 放入上下文；后续授权只读上下文，不再访问全局配置。
- `auth.enabled: false`（仅回环）：跳过 Token 校验，使用配置中的 `profiles.default`（若未定义则使用内置默认 Profile：允许所有上游/工具、折叠默认开启）。

### 3.3 Profile 权限模型

```
Token (name, token_hash, profile, disabled)
  └── Profile (allow_upstreams, allow_tools, deny_tools, collapse, always_load,
               max_concurrency, rate_limit)
        └── Upstream (name, transport, ...)
              └── Tool (原始 tool name → 暴露名 <server>__<tool>)
```

- `allow_upstreams`：精确上游名或 `*`；未列出即不可见。
- `allow_tools`：对**暴露名**做通配匹配（仅 `*` 通配符，如 `github__*`、`*`）；省略该字段取默认 `["*"]`，显式写 `[]` 表示不允许任何工具（仍受 `allow_upstreams` 限制）。
- `deny_tools`：优先级最高，命中即拒绝。
- 可见工具 = 上游可用工具 ∩ allow_upstreams ∩ allow_tools − deny_tools − 上游自身禁用的工具。
- `tools/list` 只列出可见工具（折叠后按折叠规则）；但**权限不依赖隐藏**：每次 `tools/call` 与 `call_tool` 都在最终执行路径用当前快照的 Profile 重新计算可见性并校验。
- 未授权与不存在的工具返回统一错误（`-32602` + 相同消息形态），不泄漏工具是否存在。只有“已授权但因折叠未直接暴露”的错误可以提示使用 `call_tool`（折叠不是安全边界）。
- 高危工具不单独设机制，完全由 Profile 裁剪（任务书 5.3）：未授权 Profile 不可见、不可调用；折叠、`find_tools`、模糊候选均不绕过权限检查。

### 3.4 有状态会话绑定与撤销

- 旧版 Streamable HTTP（≤2025-11-25）的 `Mcp-Session-Id` 由 SDK `StreamableHTTPHandler` 管理；会话创建时记录 `TokenInfo.UserID`（Token 条目 ID）。同一会话后续请求若携带不同 Token 或无效 Token → 401/403（SDK `lookupSession` 用户不匹配返回 403）。
- 每个 HTTP 请求都经过认证中间件；热重载后下一请求使用新快照：Token 被删除/禁用 → 下一请求 401；Token 改绑 Profile → 下一请求按新 Profile 授权。
- **已知限制（SDK 无公开会话关闭 API）**：Token 撤销后，旧版客户端已打开的独立 `GET` SSE 长流不会因单次请求认证被主动断开。设计对策：
  - `StreamableHTTPOptions.SessionTimeout` 默认 30 分钟（可配置），空闲会话自动关闭；
  - 热重载的会话失效判据（`authNeedsInvalidation`）：仅当 `auth.enabled` 切换、**既有 Token** 被删除或修改（hash/profile/disabled）、或**既有 Profile** 被修改/删除时，重建 SDK stateless/stateful handler（旧 `Mcp-Session-Id` 立即不可达，返回 404）并进入 auth-drain；仅新增 Token/Profile 不会注销既有旧版会话。auth-drain 期间新请求立即按新配置处理；在途 `tools/call` 在 `security.reload.auth_drain_timeout`（默认 30s）内允许完成（`cancel_inflight_on_auth_change: true` 则立即取消），随后网关强制关闭当时已存在的客户端 HTTP 连接（含旧 GET 流），确保被撤销 Token 不再收到通知。该策略写入 README 与验收报告。
- 2026-07-28 无状态模式下每个 POST 独立认证，不存在会话撤销问题。

## 4. SSRF 防护

适用于所有 HTTP 上游（`transport: streamable_http` 与 `transport: sse`），通过统一的自定义 `http.Client` 注入 SDK `StreamableClientTransport.HTTPClient` 与 `SSEClientTransport.HTTPClient`。

### 4.1 URL 校验

配置加载与拨号时校验：

- 仅允许 `http` 与 `https` scheme；拒绝 `user:pass@host`（userinfo）；必须有 host 与合法端口（默认 80/443）。
- 不解析环境变量代理：`http.Transport.Proxy = nil`（不调用 `http.ProxyFromEnvironment`）；首版不支持配置代理。
- 域名不在此阶段做正则判断，统一在拨号时解析后校验 IP。

### 4.2 IP 校验（`net/netip`）

解析后的每个地址先 `Unmap()` 再判断；下列地址默认**全部拒绝**：

- 回环：`127.0.0.0/8`、`::1`
- 私网/内网：`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、`fc00::/7`（ULA，含 AWS IPv6 元数据 `fd00:ec2::254`）
- 链路本地与云元数据：`169.254.0.0/16`（含 `169.254.169.254`）、`fe80::/10`
- 共享地址空间：`100.64.0.0/10`；基准测试/fake-IP 网段：`198.18.0.0/15`（默认拒绝；`allow_private: true` 时放行，用于显式信任的代理/TUN fake-IP 环境）
- 未指定/广播/组播/保留：`0.0.0.0/8`、`240.0.0.0/4`、`224.0.0.0/4`、`::/128`、`ff00::/8`、`2001:db8::/32`、`192.0.2.0/24`（TEST-NET-1）、`198.51.100.0/24`（TEST-NET-2）、`203.0.113.0/24`（TEST-NET-3）、`192.88.99.0/24`、`fec0::/10`、`64:ff9b::/96` 与 `64:ff9b:1::/48`（NAT64）、`2002::/16`（6to4）、`2001::/32`（Teredo）、`2001:10::/28`（ORCHID）、`192.0.0.0/24`、`100::/64` 等文档/保留网段；云元数据额外永久封禁 `169.254.169.254`、`fd00:ec2::254`、`100.100.100.200`（阿里云）
- IPv4-mapped IPv6（`::ffff:0:0/96`）经 `Unmap` 后按 IPv4 规则处理；IPv6 zone（`%eth0`）拒绝；十进制/八进制/十六进制 IP 由系统解析器规范化后进入同一 IP 校验。

### 4.3 DNS 固定与拨号

- `DialContext` 内通过可注入的 `Resolver` 接口解析 host：
  1. 解析出全部 A/AAAA 地址；
  2. **所有**地址逐一调用 IP 校验；只要有一个被禁止即拒绝（避免多记录/轮询绕过，也防 DNS rebinding）；
  3. 选择允许的地址之一直接拨号 `ip:port`（Host 头与 TLS SNI 仍为原域名），校验与连接使用同一解析结果，不再二次解析。
- 拨号超时 10s、TLS 握手超时 10s（`security.ssrf` 可配置）。
- 连接池：`MaxConnsPerHost=20`、`MaxIdleConns=100`、`IdleConnTimeout=90s`、`ResponseHeaderTimeout=30s`（SSE 流式响应不设总读超时，由请求上下文取消/流关闭控制）。

### 4.4 本地/内网上游的显式放行

任务书默认封 localhost/私网，但本地 MCP HTTP 上游是常见用法。放行规则必须精确、上游级、可审计：

- 每个 HTTP 上游可选 `allow_private: true`（默认 `false`）。
- 生效范围：仅该上游配置的 URL host:port；该上游解析到的地址允许回环、RFC1918、ULA、CGNAT、`198.18.0.0/15`（fake-IP/基准网段）等类别，并同样固定解析结果拨号。
- **始终禁止**：链路本地与云元数据（`169.254.0.0/16`、`fe80::/10`、`fd00:ec2::254`）、组播、未指定地址、非 HTTP(S) scheme、userinfo、IPv6 zone。即使 `allow_private: true` 也不放行。
- 放行生效时记录 `WARN` 级结构化日志（上游名、transport、host、端口；每个实例只记录一次），不含 headers/env。

### 4.5 重定向与 Legacy SSE endpoint

- 自定义 `http.Client.CheckRedirect`：
  - 最多 `security.ssrf.max_redirects` 跳（默认 5）；
  - 每一跳重新执行完整 URL + 解析 + IP 校验（含 `allow_private` 判定）；
  - 禁止 https → http 降级；跨源重定向剥离 `Authorization` 等敏感头（Go 默认行为基础上显式清除）；
  - 拒绝 `Location` 含 userinfo 或非 http(s) scheme；
- Legacy HTTP+SSE 的 `endpoint` 事件给出的 POST 地址：
  - 解析后必须与配置 URL **同源**（scheme+host+port 一致），并再次执行 URL/IP 校验；否则视为协议错误并关闭上游连接（防止恶意 SSE 服务端把网关 POST 重定向到内网）。
- 所有上游响应体大小受 `tools.max_call_result_bytes`（工具结果）与 `tools.max_schema_bytes`（schema）约束；工具列表分页最多 50 页、最多 `max_tools_per_upstream` 个工具。

## 5. 上游 stdio 子进程安全

### 5.1 环境变量

- 默认**不继承** `os.Environ()`。只传递白名单（`process.env_whitelist` 默认）：
  `PATH`、`HOME`、`LANG`、`LC_ALL`、`TZ`、`TMPDIR`、`TERM`、`USER`、`LOGNAME`。
- `npx` 场景：`PATH`/`HOME` 足以让 npm/npx 找到命令与缓存；如需自定义缓存，在 `env` 中显式配置 `npm_config_cache`。不传递 `NODE_OPTIONS`、`HTTP_PROXY`、`HTTPS_PROXY` 等变量。
- 上游 `env` 显式键值覆盖白名单同名变量；上游 `env_allow` 可额外继承宿主机指定变量名（逐个显式列出，不允许通配）。
- 若 `command` 为路径形式（包含 `/` 或 `\`），mcp-hub 会把该命令所在目录及符号链接链上的目标目录追加到子进程 `PATH` 末尾（若尚未存在）：目的是让 `npx`/`.cmd` shim 能找到同目录的 `node` 等解释器，兼容 systemd/Windows 服务精简 PATH；不覆盖显式 `env.PATH` 的先后顺序，显式空 `PATH` 不注入，也不对其他环境变量做扩权。相对路径按 mcp-hub 进程当前工作目录解析。Windows 下 `PATH`/`Path` 等变量名按大小写不敏感合并，避免继承项覆盖显式 `env.PATH`。
- 敏感值引用：`${ENV:NAME}`（从 mcp-hub 进程环境读取）与 `${FILE:path}`（读取普通文件，最大 64 KiB，去掉单个末尾换行，拒绝 NUL 字节）。仅允许出现在 `upstreams[].env` 与 `upstreams[].headers` 的值中；解析失败导致配置校验失败；解析结果只存在于内存快照，不写日志/指标；展开值不做二次展开。
- 进程启动时 `cmd.Dir` 使用上游 `cwd`，默认 `process.default_cwd`，若为空则使用 `$HOME`（无 HOME 时用 mcp-hub 当前目录）。
- 实例复用键包含解析后的最终 env 的 SHA-256 摘要（不是明文）、command 绝对路径、args、cwd、uid/gid/隔离参数等，确保不同安全上下文不会错误共享进程。

### 5.2 进程生命周期

- POSIX：`SysProcAttr{Setpgid: true}`，子进程独立进程组；stdout 用自有 `os.Pipe()` 读取（不复用 `exec.StdoutPipe`，避免 `Wait` 关闭读端导致最后一个响应丢失）。
- 终止顺序：关闭 stdin → 等待 `process.shutdown_grace_period`（默认 5s）内自然退出 → `kill(-pgid, SIGTERM)` → 再等宽限期上限 → `kill(-pgid, SIGKILL)`，最后等待并回收（`waitpid`），避免僵尸进程与孙进程残留。忽略 SIGTERM 的测试上游必须在宽限期后被 SIGKILL 清理。
- stdout 仅作为协议帧（换行分隔 JSON-RPC）。非法 JSON、超长帧（固定上限 16 MiB，当前不提供配置项）、尾随脏数据 → 视为协议错误，记录错误并终止/标记上游异常，**不跳过非法数据继续解析**。
- stderr：独立 goroutine 读取到有界环形缓冲（`process.max_stderr_bytes` 默认 64 KiB），仅用于内部诊断；当前**不**写入日志、**不**转发给 MCP 客户端，避免上游 stderr 中的凭据/用户数据泄漏。
- 支持 Linux（一等，systemd）与 Windows 10+（Job Object 进程树、`.cmd/.bat` 经 `cmd.exe /c`、SCM 服务）；macOS 使用 POSIX 实现但未纳入验收门禁。

## 6. 日志、指标与错误脱敏

### 6.1 日志（slog 结构化）

允许字段：所有字段只能是**有界元数据**（名称、受控枚举、计数、字节数、耗时、状态、端口、主机名等，字符串值受 `log.max_field_bytes` 截断）。当前字段清单：

- 基础/HTTP：`ts`、`level`、`msg`、`request_id`（每 HTTP 请求随机生成，响应头 `X-Request-Id`）、`http_method`、`http_path`（仅路径，不含 query）、`http_status`、`response_bytes`、`duration_ms`
- MCP/工具：`profile`、`method`（受控枚举）、`result`、`reason`/`error_reason`、`error_code`、`error`（经 `SanitizeError` 去除 URL userinfo/query、折叠换行并截断）、`tool`/`raw_tool`（暴露名/上游原名，不含参数）、`server`、`is_error`、`tools_count`、`has_next_cursor`、`arguments_bytes`、`query_bytes`、`name`、`limit`、`returned`、`total`、`suggestions`、`result_bytes`、`trigger`、`client`/`client_version`/`protocol_version`
- 上游/进程：`upstream`、`transport`、`host`、`port`、`from`/`to`、`previous`、`failures`、`retry_after_ms`、`connect_ms`、`list_ms`、`tools`、`pid`、`to_state`、`reason`、`busy`、`drain_timeout_ms`、`requester`、`victim`
- 调度/配置：`entries`、`instances`、`created`、`reused`、`drained`、`max_processes`、`targets`、`refresh`、`count`、`attempt`、`warning`、`version`、`listen`、`mcp_path`、`auth_enabled`

DEBUG 模式额外记录 HTTP 访问摘要（跳过成功的 `/healthz`/`/readyz`/`/metrics` GET）、上游状态流转/初始化耗时/工具刷新/熔断器、`find_tools`/`call_tool`/`tool call start|complete`、stdio 进程启动退出等流程元数据。上游状态/进程生命周期事件通常是实例级、不含 `request_id`；HTTP/MCP 请求与工具调用/ensure 事件通过 `request_id` 关联。

传给 go-sdk 的 SDK logger 会先滤除 `session_id` 等会话标识字段，再按同一截断规则输出，且固定只输出 WARN 及以上；同时过滤一种已知无害噪声：`WARN` 级单行、以 `calling notifications/` 开头、以 `undelivered message: stream not connected or already closed` 结尾的短生命周期 stateless 流已关闭投递警告（多错误合并或真实投递失败仍会输出）。

禁止记录：

- `Authorization` 头、Token 明文或哈希、上游 `headers` 值、环境变量值；
- 工具调用参数与工具响应内容（含 `structuredContent`/`content`）；
- 上游原始响应体、上游原始 stderr（stderr 只进有界环形缓冲，不写日志）；
- 上游 URL 中的 userinfo 与 query（URL 记录时去掉 query，`http_path` 不含 query）。

`error_reason` 只取受控枚举（如 `schema_invalid`、`upstream_timeout`、`circuit_open`、`invalid_params`、`unknown_tool`）；`error` 字段仅允许经 `SanitizeError` 处理后的内部错误文本（去除 URL userinfo/query、折叠换行并受 `max_field_bytes` 截断），不透传未处理的上游原始错误体/响应体。`max_field_bytes` 默认 512，超出截断。

### 6.2 Prometheus

- 固定指标名（任务书第 10.2 节）：`mcp_hub_requests_total`、`mcp_hub_request_duration_seconds`、`mcp_hub_upstream_status`、`mcp_hub_upstream_errors_total`、`mcp_hub_active_processes`、`mcp_hub_active_requests`、`mcp_hub_tools_total`、`mcp_hub_circuit_breaker_state`。
- Label 仅限有界维度：`profile`（配置中的 Profile 名，数量受控）、`upstream`（配置名）、`method`（标准 MCP 方法或 `other`）、`result`（`ok`/`error`/`denied`/`timeout`/`cancelled`）、`transport`（`stdio`/`streamable_http`/`sse`）。
- 禁止 `token`、`request_id`、`session_id`、原始 URL、错误文本作为 Label。
- `/metrics`：`observability.metrics.require_auth` 默认 `true`；`auth.enabled=true` 时要求任意有效 Token（同为 401 语义）；`auth.enabled=false` 时仅回环可访问。`/healthz`、`/readyz` 不要求认证且不返回敏感信息（仅状态与 critical 上游名称列表，不含配置细节/地址/错误文本）。

## 7. 热重载安全

见 `architecture.md` 第 8 节。安全相关硬约束：

- 配置快照不可变，`atomic.Pointer` 原子替换；解析/校验失败保留旧配置并记录错误事件（不暴露敏感值）。
- 每个请求在入口读取一次快照并在整个请求生命周期使用它；Token 校验、Profile、工具列表、`call_tool` 权限均来自同一快照，绝不出现“新索引 + 旧权限”或半个配置。
- 被删除/修改实例键的上游：立即从新快照路由表中移除（新请求不可达）；在途请求按 `backend` 引用计数排空后终止进程/连接。
- 权限撤销对新请求即时生效；auth-drain 策略见 3.4。

## 8. 已知限制与需在文档披露项

1. 旧版有状态会话已有 GET SSE 长流的撤销窗口（3.4 的对策是连接排空关闭；`SessionTimeout` 默认 30 分钟兜底）。
2. 首版不支持上游 OAuth 登录、代理、mTLS 客户端证书；上游凭据仅静态 `headers`/`env` 引用。
3. `allow_private: true` 是上游级显式信任；不提供全局 CIDR 放行以避免误配放大。
4. Windows 子进程通过 Job Object 清理（`tree_windows.go`）；Linux 进程组清理为一等路径。
5. 工具参数校验依赖 `github.com/google/jsonschema-go`（仅 2020-12）；上游 schema 声明其他草案或含外部 `$ref` 时不做网络解析，按 `api-contract.md` 的降级规则处理。
6. 日志/审计默认不记录工具参数与结果；如后续需要审计，必须走独立的 opt-in 审计通道（不在首版范围）。
7. 上述“已知限制”必须同步写入最终 README 的“安全注意事项/当前限制”章节，不得在 README 宣称已支持。
