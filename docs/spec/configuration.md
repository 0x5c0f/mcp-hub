# 配置 Schema 与热重载接口

状态：阶段 4 已实现版（2026-12-30 更新）
完整可查验模板与逐项说明：[`docs/configuration-reference.md`](../configuration-reference.md)、[`docs/config-template.yaml`](../config-template.yaml)
更新日期：2026-12-30

## 1. 格式与总体规则

- 配置文件格式：**YAML**（`gopkg.in/yaml.v3`，严格模式解析：未知字段报错，重复键报错）。
- 顶层必须包含 `version: 1`。`version` 缺失或不认识 → 配置校验失败，保留旧配置（热重载时）/ 拒绝启动。未来版本通过递增 `version` 实现结构不兼容演化。
- 字符串时长使用 Go duration 语法（`30s`、`10m`、`1h30m`）；字节数使用整数字节。
- 名称约束：
  - `upstreams[].name`：`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`，全局唯一；不允许包含 `__`（避免暴露名歧义）。
  - `profiles.<name>`、`auth.tokens[].name`：`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`。
  - Token `name` 全局唯一，用作 `TokenInfo.UserID`（令牌稳定 ID）。
- 每个字段的默认值在加载时填入；校验在任何资源（进程/连接/监听）创建之前完整完成；所有错误信息可读且指出字段路径，不回显敏感值。
- 启动时 `mcp-hub check-config --config <path>` 与 `serve` 使用同一校验器。

## 2. 完整字段定义

### 2.1 `server`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `listen` | string | `127.0.0.1:8080` | 监听地址；非回环地址需 `allow_remote: true` + `auth.enabled: true` + ≥1 个未禁用 Token |
| `mcp_path` | string | `/mcp` | MCP 入口路径：必须以 `/` 开头、非 `/`、不以 `/` 结尾，不含空白/控制字符/`?`/`#`/`%`，且非 `/healthz`、`/readyz`、`/metrics` |
| `allow_remote` | bool | `false` | 非回环监听的安全确认开关（不改变监听地址；`listen` 非回环时必须为 `true`；回环时设为 `true` 仅产生 warning） |
| `allowed_hosts` | []string | 派生值 | Host 头白名单（精确主机名/IP，不带端口，不支持 `*`）；默认含 `listen` 主机 + 回环时 `localhost`/`127.0.0.1`/`[::1]`；`listen` 为 `0.0.0.0`/`::` 时必须显式配置；反向代理需显式配置 |
| `allowed_origins` | []string | `[]` | 允许的浏览器 Origin 精确列表（仅 `http(s)://host[:port]`，不带路径/查询/userinfo，如 `https://app.example.com`）；同源自带放行 |
| `max_request_body_bytes` | int | `1048576` | 请求体上限；必须 > 0 |
| `max_header_bytes` | int | `65536` | HTTP Header 上限；必须 > 0 |
| `max_concurrent_requests` | int | `256` | 全局并发 HTTP 请求上限；必须 > 0 |
| `read_header_timeout` | duration | `10s` | net/http `ReadHeaderTimeout` |
| `read_timeout` | duration | `30s` | net/http `ReadTimeout`（读取请求） |
| `write_timeout` | duration | `0s` | `0` 表示不限制（SSE 长流必需）；如设置须覆盖最长响应流 |
| `idle_timeout` | duration | `120s` | HTTP keep-alive 空闲超时 |
| `shutdown_timeout` | duration | `30s` | SIGTERM 后优雅关闭总时限 |
| `session_timeout` | duration | `30m` | 旧版有状态 Streamable HTTP 会话空闲超时（SDK `StreamableHTTPOptions.SessionTimeout`） |

### 2.2 `auth`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `true` | 关闭时只允许监听回环地址 |
| `tokens` | list | `[]` | Token 条目列表；详见下表 |

`auth.tokens[]`：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `name` | string | 是 | Token 稳定 ID（唯一），用于日志/指标外的 `TokenInfo.UserID` |
| `profile` | string | 是 | 必须引用已定义的 `profiles` 条目（或内置 `default`，仅 `auth.enabled=false` 时） |
| `token_hash` | string | 是 | `sha256:` + 64 位小写 hex（对完整 Token 字符串做 SHA-256）；不接受明文 |
| `disabled` | bool | 否（默认 `false`） | `true` 时该 Token 立即失效（等效删除但保留条目） |

> `auth.enabled: true` 且无有效 Token 时：回环地址允许启动并输出 `WARN`（所有请求 401）；非回环地址拒绝启动。
> Token 生成：`mcp-hub token generate --name <name> --profile <profile>`，一次性输出明文 Token 与 `token_hash` 配置片段。

### 2.3 `profiles`（map，name → Profile）

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `allow_upstreams` | []string | `["*"]` | 精确上游名或 `*`；**省略字段**取默认 `["*"]`，**显式写 `[]`** 表示不允许任何上游（最小权限） |
| `allow_tools` | []string | `["*"]` | 对**暴露名**的 glob（仅支持 `*`）；省略取默认 `["*"]`，显式写 `[]` 表示不允许任何工具；仍受 `allow_upstreams` 约束 |
| `deny_tools` | []string | `[]` | 对暴露名的 glob；命中即拒绝，优先级最高 |
| `collapse.enabled` | bool | `true` | 是否允许折叠（关闭后始终直接暴露全部可见工具） |
| `collapse.threshold` | int | 省略时继承 `tools.collapse_threshold` | 本 Profile 的折叠阈值；必须 ≥ 0；**显式写 `0` 表示阈值 0**（≥1 个 eligible 工具即折叠），不是继承 |
| `always_load` | []string | `[]` | 始终直接暴露、不参与折叠计数、忽略折叠的工具暴露名 glob |
| `max_concurrency` | int | `8` | 本 Profile 并发 `tools/call`（含 `call_tool`）上限；`0` 表示仅受全局限制 |
| `rate_limit.requests_per_minute` | int | `0` | 本 Profile 每分钟工具调用上限；`0` 关闭；超限错误码 1003 |

- 折叠计数：`eligible = 可见工具 − always_load 命中工具`；当 `collapse.enabled=true` 且 `len(eligible) > threshold` 时折叠（暴露 `find_tools`、`call_tool` 与 always_load 工具），否则直接暴露全部可见工具。
- `auth.enabled=true` 时不存在内置 `default` Profile；Token 引用的 Profile 必须显式定义（校验错误）。
- `auth.enabled=false` 时若未定义 `profiles.default`，使用内置默认 Profile（上述所有默认值）。

### 2.4 `tools`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `collapse_threshold` | int | `10` | 默认折叠阈值（必须 ≥ 0） |
| `search_default_limit` | int | `5` | `find_tools` 默认返回完整定义的条数（Top-K）；同步写入 `find_tools` 输入 schema 的 `default` |
| `search_max_limit` | int | `50` | `find_tools` `limit` 上限；同步写入输入 schema 的 `maximum` |
| `always_load_vendor_meta` | bool | `false` | 是否额外识别上游私有 `_meta`：`anthropic/alwaysLoad`、`antigravity/alwaysLoad`（非 MCP 标准） |
| `validate_arguments` | bool | `true` | 对可解析的 inputSchema 做 JSON Schema 2020-12 参数校验 |
| `list_ttl` | duration | `5m` | 上游工具列表缓存 TTL（上游 `tools/list_changed` 通知可触发刷新；不读取上游 `ttlMs`） |
| `list_timeout` | duration | `30s` | `tools/list` 汇总时等待单上游列表的默认超时（可被上游覆盖） |
| `max_tools_per_upstream` | int | `1000` | 单上游工具数量上限（可被上游覆盖） |
| `max_schema_bytes` | int | `262144` | 单工具 inputSchema/outputSchema 字节上限 |
| `max_call_result_bytes` | int | `4194304` | 单次工具结果（序列化后）上限，超限返回错误码 1005 |
| `max_find_query_bytes` | int | `2048` | `find_tools` 查询截断上限 |
| `max_find_keys` | int | `64` | `find_tools` 关键词数量上限 |
| `max_description_bytes` | int | `8192` | 返回给客户端的工具描述/`find_tools` 描述截断上限（UTF-8 安全）；`annotations` 序列化后 > 该值×4 则丢弃 |

### 2.5 `process`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `idle_timeout` | duration | `10m` | stdio 进程/上游空闲回收时间（`0` 不回收；`keep_alive: true` 的上游永不回收） |
| `startup_timeout` | duration | `30s` | 默认上游启动+初始化超时（适用于 stdio 与 HTTP/SSE 全部上游；`tools/list` 由独立 `list_timeout` 约束） |
| `shutdown_grace_period` | duration | `5s` | 关闭 stdin 后自然退出等待；随后 SIGTERM→SIGKILL 的宽限期基准 |
| `max_processes` | int | `50` | 全局 stdio 进程上限（含 per_profile 隔离副本）；满时驱逐最久空闲实例，无空闲可驱逐则拒绝新启动（错误码 1006） |
| `default_cwd` | string | `""` | 上游未配置 `cwd` 时的默认工作目录；空表示 `$HOME`（无 HOME 用 mcp-hub 当前目录） |
| `env_whitelist` | []string | 平台默认白名单（Linux: `PATH,HOME,LANG,LC_ALL,TZ,TMPDIR,TERM,USER,LOGNAME`；Windows: `PATH,HOME,USERPROFILE,SystemRoot,SystemDrive,ComSpec,PATHEXT,APPDATA,LOCALAPPDATA,ProgramFiles,ProgramW6432,ProgramData,TEMP,TMP,LANG,TZ,USERNAME,NUMBER_OF_PROCESSORS,OS,PROCESSOR_ARCHITECTURE`） | 允许从宿主机继承的环境变量名；省略用平台默认，显式列表替换默认，不支持通配 |
| `max_stderr_bytes` | int | `65536` | 上游 stderr 环形缓冲上限 |

### 2.6 `security`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `ssrf.max_redirects` | int | `5` | HTTP 重定向上限；`0` 表示禁止重定向 |
| `ssrf.dial_timeout` | duration | `10s` | TCP 拨号超时 |
| `ssrf.tls_handshake_timeout` | duration | `10s` | TLS 握手超时 |
| `http.max_connections_per_host` | int | `20` | 每上游主机最大连接数 |
| `http.max_idle_connections` | int | `100` | 连接池最大空闲连接 |
| `http.idle_connection_timeout` | duration | `90s` | 空闲连接超时 |
| `http.response_header_timeout` | duration | `30s` | 非流式响应头超时 |
| `reload.auth_drain_timeout` | duration | `30s` | Token/Profile 变化热重载时的在途请求宽限与连接关闭等待 |
| `reload.upstream_drain_timeout` | duration | `30s` | 被删除/变更实例键的上游在途请求排空等待上限；超时后取消在途调用并终止进程/连接 |
| `reload.cancel_inflight_on_auth_change` | bool | `false` | `true` 时 auth 变化立即取消在途调用（默认允许在宽限内完成） |

- `ssrf.*` 与 `http.*` 进入 HTTP/SSE 实例基础键：热重载修改后相关 HTTP/SSE 实例重建并排空旧连接，后续请求使用新策略；stdio 不受影响。
- `process.shutdown_grace_period` / `process.max_stderr_bytes` 进入 stdio 实例基础键：热重载修改后相关 stdio 实例重建。

### 2.7 `observability`

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `log.level` | string | `info` | `debug`/`info`/`warn`/`error` |
| `log.format` | string | `json` | `json`/`text` |
| `log.max_field_bytes` | int | `512` | 单日志字段截断长度 |
| `metrics.enabled` | bool | `true` | 是否暴露 `/metrics` |
| `metrics.require_auth` | bool | `true` | `/metrics` 是否要求有效 Token（`auth.enabled=false` 时忽略并仅回环可读） |

### 2.8 `upstreams`（list）

通用字段：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `name` | string | 必填 | 唯一上游名（暴露名前缀） |
| `transport` | string | 必填 | `stdio` \| `streamable_http` \| `sse`（`sse` = Legacy HTTP+SSE，已废弃的上游传输） |
| `enabled` | bool | `true` | `false` 时不连接、不列工具（可热重载启用） |
| `critical` | bool | `false` | 仅影响 `/readyz`：为 `true` 且非 Ready 时整体 Not Ready |
| `isolation` | string | `shared` | `shared` \| `per_profile`；`per_profile` 对 Profile 复制实例/进程（HTTP 上游为独立会话）；计入 `max_processes` |
| `call_timeout` | duration | `60s` | 单次 `tools/call` 超时（含上游调用） |
| `list_timeout` | duration | 继承 `tools.list_timeout` | 该上游工具发现超时 |
| `startup_timeout` | duration | 继承 `process.startup_timeout` | 启动/初始化超时 |
| `max_concurrency` | int | `0` | 该实例并发请求上限；`0` 不限；`1` 表示串行化该上游请求 |
| `max_tools` | int | 继承 `tools.max_tools_per_upstream` | 该上游工具数上限 |

`transport: stdio` 专属：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `command` | string | 必填 | 可执行命令（解析为绝对路径后进入实例键；找不到时上游标记 Failed） |
| `args` | []string | `[]` | 参数（保序） |
| `cwd` | string | 继承 `process.default_cwd` | 工作目录（规范化 realpath 后进入实例键） |
| `env` | map[string]string | `{}` | 显式环境变量；值支持 `${ENV:NAME}`、`${FILE:path}` 引用；路径形式 `command` 所在目录及符号链接链上的目标目录（相对路径按 mcp-hub 进程 CWD）会自动追加到子进程 `PATH` 末尾（已存在不重复；显式空 `PATH` 不注入；裸命令名仍需 PATH 可解析）；Windows 变量名大小写不敏感合并 |
| `env_allow` | []string | `[]` | 额外继承的宿主机环境变量名（每个显式列出） |
| `idle_timeout` | duration | 继承 `process.idle_timeout` | 该上游空闲回收时间 |
| `keep_alive` | bool | `false` | `true` 时不做空闲回收（直到网关停止/热重载删除） |

`transport: streamable_http | sse` 专属：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `url` | string | 必填 | 上游 MCP endpoint；必须 `http://` 或 `https://`，禁止 userinfo |
| `headers` | map[string]string | `{}` | 上游请求头；值支持 `${ENV:NAME}`、`${FILE:path}`；`Host` 头被忽略（不允许覆盖）；`Authorization` 等敏感值不写日志 |
| `allow_private` | bool | `false` | 显式允许该上游访问回环/私网/CGNAT 地址（链路本地与云元数据始终禁止） |

- 对非对应 transport 的专属字段出现在配置中 → 校验错误（例如 stdio 上游写 `url`）。
- `transport: sse` 的 `endpoint` 事件必须与 `url` 同源，否则上游连接失败（SSRF 防护）。
- 首版不支持上游 OAuth、代理、mTLS；需要凭据的上游使用 `headers`/`env` 静态引用。

## 3. 敏感值引用

- 语法：值中的 `${ENV:NAME}` 读取 mcp-hub 进程环境变量 `NAME`；`${FILE:path}` 读取文件内容（普通文件，≤64 KiB，去掉单个末尾 `\n` 或 `\r\n`，含 NUL 则失败）；`path` 支持绝对路径，`~` 不展开。
- 仅允许在 `upstreams[].env` 与 `upstreams[].headers` 中使用；其他字段出现 `$` 引用语法按普通字符串处理（不展开）。
- 引用解析发生在配置校验阶段；变量缺失/文件不可读 → 校验失败并指出字段与引用名（不输出值）。
- 展开后的值：
  - 不进入日志、指标、错误消息、`/healthz`；
  - 不做递归展开（`${...}` 在展开结果中保持字面量）；
  - 参与实例键计算时仅使用规范化 JSON 的 SHA-256 摘要（截断展示为前 8 位 hex 作为实例键指纹）。

## 4. 配置示例（完整）

```yaml
version: 1

server:
  listen: "127.0.0.1:8080"
  mcp_path: "/mcp"
  allow_remote: false
  allowed_hosts: []
  allowed_origins: []
  max_request_body_bytes: 1048576
  max_header_bytes: 65536
  max_concurrent_requests: 256
  read_header_timeout: 10s
  read_timeout: 30s
  write_timeout: 0s
  idle_timeout: 120s
  shutdown_timeout: 30s
  session_timeout: 30m

auth:
  enabled: true
  tokens:
    - name: "dev-laptop"
      profile: "default"
      token_hash: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
      disabled: false

profiles:
  default:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
    deny_tools: []
    collapse:
      enabled: true
      threshold: 10
    always_load: []
    max_concurrency: 8
    rate_limit:
      requests_per_minute: 0
  readonly:
    allow_upstreams: ["filesystem", "docs"]
    allow_tools: ["filesystem__read_file", "filesystem__list_*", "docs__*"]
    deny_tools: ["filesystem__write_*", "filesystem__delete_*"]
    collapse:
      enabled: false
    always_load: []
    max_concurrency: 4
    rate_limit:
      requests_per_minute: 120

tools:
  collapse_threshold: 10
  search_default_limit: 5
  search_max_limit: 50
  always_load_vendor_meta: false
  validate_arguments: true
  list_ttl: 5m
  list_timeout: 30s
  max_tools_per_upstream: 1000
  max_schema_bytes: 262144
  max_call_result_bytes: 4194304
  max_find_query_bytes: 2048
  max_find_keys: 64
  max_description_bytes: 8192

process:
  idle_timeout: 10m
  startup_timeout: 30s
  shutdown_grace_period: 5s
  max_processes: 50
  default_cwd: ""
  env_whitelist: ["PATH", "HOME", "LANG", "LC_ALL", "TZ", "TMPDIR", "TERM", "USER", "LOGNAME"]
  max_stderr_bytes: 65536

security:
  ssrf:
    max_redirects: 5
    dial_timeout: 10s
    tls_handshake_timeout: 10s
  http:
    max_connections_per_host: 20
    max_idle_connections: 100
    idle_connection_timeout: 90s
    response_header_timeout: 30s
  reload:
    auth_drain_timeout: 30s
    upstream_drain_timeout: 30s
    cancel_inflight_on_auth_change: false

observability:
  log:
    level: info
    format: json
    max_field_bytes: 512
  metrics:
    enabled: true
    require_auth: true

upstreams:
  - name: filesystem
    transport: stdio
    command: npx
    args: ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]
    cwd: ""
    env:
      npm_config_cache: "${ENV:NPM_CONFIG_CACHE}"
    env_allow: []
    idle_timeout: 10m
    keep_alive: false
    startup_timeout: 30s
    list_timeout: 30s
    call_timeout: 60s
    critical: false
    isolation: shared
    max_concurrency: 0
  - name: remote-http
    transport: streamable_http
    url: "https://mcp.example.com/mcp"
    headers:
      Authorization: "Bearer ${ENV:REMOTE_MCP_TOKEN}"
    allow_private: false
    critical: true
    isolation: shared
    call_timeout: 60s
    max_concurrency: 0
  - name: local-sse
    transport: sse
    url: "http://127.0.0.1:3001/sse"
    allow_private: true
    call_timeout: 60s
```

## 5. 校验规则汇总（失败即拒绝）

1. `version == 1`；未知字段/未知枚举/类型错误/重复 YAML 键 → 失败。
2. 时长必须满足：
   - `> 0`：`tools.list_ttl`、`tools.list_timeout`、`upstreams[].call_timeout`、`upstreams[].list_timeout`（所有 transport）、`upstreams[].startup_timeout`（所有 transport）、`process.startup_timeout`、`process.shutdown_grace_period`、`security.ssrf.*` 三个时长、`security.http.*` 三个时长、`security.reload.*` 两个时长、`server.read_header_timeout`、`server.read_timeout`、`server.idle_timeout`、`server.shutdown_timeout`；
   - `>= 0`：`process.idle_timeout`（0 不回收）、`upstreams[].idle_timeout`（0 不回收）、`server.write_timeout`（0 不限，>0 警告）、`server.session_timeout`（0 不回收，需警告）。
3. `server.listen` 可解析为 host:port；`mcp_path` 合法（以 `/` 开头、非 `/`、不以 `/` 结尾、不含空白/控制字符/`?`/`#`/`%`）且不与内置路径冲突；`allowed_hosts` 为精确主机名/IP（无 `*`、空白、scheme/path），`allowed_origins` 为 `http(s)://host[:port]`（无路径/查询/userinfo）。
4. 非回环监听：`allow_remote=true`、`auth.enabled=true`、至少一个 `disabled=false` 且 `token_hash` 合法的 Token；否则失败。
5. `auth.enabled=false` 且 `listen` 非回环 → 失败；`auth.enabled=false`（回环）产生 warning：请求未鉴权、固定使用 `default` Profile，已配置 `auth.tokens` 被忽略。
6. `auth.tokens[].name` 唯一；`token_hash` 匹配 `^sha256:[0-9a-f]{64}$`；`profile` 必须存在（或 `auth.enabled=false` 时允许 `default` 回退）。
7. `upstreams[].name` 唯一且符合正则；transport 必填字段完整且无冲突字段；`allow_private` 仅 `streamable_http`/`sse` 可用；`isolation` 枚举合法。
8. 至少存在一个 `enabled` 上游不是必须条件（允许仅启动网关、工具列表为空）。
9. `profiles.*` 中 glob 只把 `*` 当作通配符，其他字符按字面量匹配；包含非法 UTF-8 或控制字符的 glob 拒绝并报错。
10. 所有 `${ENV:...}`/`${FILE:...}` 引用必须能解析；`env_whitelist`/`env_allow` 名必须匹配 `^[A-Za-z_][A-Za-z0-9_]*$`。
11. 未知/不支持的能力或字段一律报错，不做静默忽略。
12. Profile 字段区分「省略」与「显式空列表」：Go 实现使用 `*[]string` 或自定义 `UnmarshalYAML`/存在性标记，省略取默认值，显式 `[]` 表示空集（最小权限）。

## 6. 热重载接口

- 触发：向进程发送 `SIGHUP`（首版不引入文件监听依赖；也可通过 `mcp-hub serve --config <path>` 后 `kill -HUP <pid>`）。
- 流程（不可变快照）：加载文件 → YAML 严格解析 → 完整校验 → 解析敏感引用 → 构建 `Snapshot`（包含配置、Profile 表、Token 哈希表、派生上游实例键）→ `atomic.Pointer` 原子替换 → 后台对账（保留/新增/排空删除上游、更新注册表、按需发 `list_changed`）。
- 解析或校验失败：保留旧快照，记录错误日志事件与 `mcp_hub_config_reload_total{result="error"}` 指标，进程继续服务。
- 成功：记录 `mcp_hub_config_reload_total{result="ok"}`；请求从下一次读取快照起生效；在途请求使用进入时的旧快照完成（auth 变化另见 `security.md` 3.4）。
- 无 SIGHUP 自动重载；不提供 HTTP 管理接口/GUI（符合任务书非目标）。
