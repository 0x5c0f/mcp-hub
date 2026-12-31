# 架构设计

状态：阶段 4 已实现版（2026-12-30 更新）
更新日期：2026-12-30
依赖文档：`protocol.md`（协议行为）、`configuration.md`（配置）、`security.md`（安全）、`api-contract.md`、`error-codes.md`

## 1. 定位与范围

mcp-hub 是模块化单体 Go 程序：对外是 MCP Server（Streamable HTTP，单一 `/mcp` 端点），对内是 MCP Client，聚合多个上游 MCP Server。首版能力：**Tools**（发现、聚合、命名、折叠、调用、Profile 权限）；Resources/Prompts 首版不实现（不声明能力、方法集中拒绝 `-32601`）；不含 LLM 路由/计费/订阅/Agent 配置修改/GUI/外置数据库（任务书 §0.2）。

## 2. 逻辑架构

```
MCP Client (2026-07-28 stateless 或 旧版有状态)
   │  HTTP POST/GET/DELETE /mcp
   ▼
┌───────────────────────────────────────────────────────────────┐
│ server (net/http)                                             │
│  中间件: request-id → access-log/metrics → body-limit →       │
│          host/origin 校验 → bearer auth(Token→Profile) →      │
│          global concurrency → /mcp 分流器 → SDK handlers      │
│  内置端点: /healthz /readyz /metrics                          │
└───────────────┬───────────────────────────────────────────────┘
                ▼
┌───────────────────────────────────────────────────────────────┐
│ profile / registry / discovery / router                       │
│  Profile: Token→Profile 授权、可见工具集、折叠决策            │
│  Registry: 暴露名 ↔ (upstream, raw tool)，工具定义缓存        │
│  Router: tools/call、call_tool、find_tools 的最终调用路径     │
└───────────────┬───────────────────────────────────────────────┘
                ▼
┌───────────────────────────────────────────────────────────────┐
│ upstream manager（状态机、熔断、并发限制、重连、工具发现）     │
│   └── instance pool（实例键 → 共享运行时对象）                │
└───────┬───────────────┬───────────────┬───────────────────────┘
        ▼               ▼               ▼
  process (stdio)  transport/http  transport/sse ── SSRF-safe http.Client
        │               │               │
        ▼               ▼               ▼
   上游 MCP Server（stdio 子进程） / Streamable HTTP / Legacy HTTP+SSE
```

### 2.1 模块与职责（`internal/` 下，按实际复杂度合并，不机械建目录）

| 包 | 职责 | 关键不变量 |
|---|---|---|
| `cmd/mcp-hub` + `internal/cli` | CLI 子命令（`serve`/`check-config`/`token generate`/`token hash`/`version`）、信号处理（SIGTERM/SIGINT/SIGHUP） | 不引入 CLI 框架，使用标准库 `flag` |
| `internal/config` | YAML 严格解析、默认值、校验、敏感引用解析、快照构建 | 校验先于任何副作用；错误不含敏感值 |
| `internal/config`（`Loaded` 快照） | 不可变配置快照（配置、Profile 表、Token 哈希表、敏感引用解析结果）；`atomic.Pointer[config.Loaded]` 读取（管理/上游派生状态由 `upstream.Manager` 维护） | 请求入口读一次快照并放入 context，后续认证/权限使用同一快照 |
| `internal/server` | HTTP 中间件链、双 era 分流器、`*mcp.Server` 每 Profile 管理、健康检查、请求 ID、并发信号量 | 不直接把请求透传给上游；每一步经过授权 |
| `internal/auth` | Token 哈希校验、`auth.RequireBearerToken` 适配、Profile 上下文绑定、auth-drain 连接登记 | 常量时间比较；错误不泄漏 Token 存在性 |
| `internal/profile` | Profile 类型、工具可见性/折叠计算（纯函数，可单测） | 权限判定无副作用、与工具运行时解耦 |
| `internal/registry` | 暴露名生成与冲突消解、工具定义缓存、按 Profile 视图、变更通知 | 映射表显式；确定性排序；命名不依赖 Profile |
| `internal/discovery` | 搜索评分、模糊候选、分页 cursor 编解码 | 模糊只返回候选；不自动执行/修正参数 |
| `internal/router` | `tools/call`/`call_tool`/`find_tools` handler、权限复核、Schema 校验、错误映射、结果大小检查 | 每次调用都重新查当前快照的 Profile 可见性 |
| `internal/upstream` | 上游条目运行时、状态机、熔断、重连、工具发现调度、实例池协调 | 单上游故障不影响其他上游；不重试 `tools/call` |
| `internal/transport` | `stdio` 自实现 `mcp.Transport`/`mcp.Connection`；HTTP client 工厂（SSRF 安全）；Legacy SSE 上游适配（封装 SDK `SSEClientTransport`） | 三种传输互不混用；stdio stdout 脏数据即协议错误 |
| `internal/process` | POSIX 子进程组、管道、stderr 环形缓冲、优雅终止、平台隔离（build tags） | 进程组清理；白名单 env；不继承 `os.Environ` |
| `internal/observability` | slog 日志构造与脱敏、Prometheus 注册、指标 label 约束、健康检查数据源 | 禁止高基数/敏感 label |

模块之间通过小接口交互；`profile`/`registry`/`discovery` 尽量为纯函数/无锁快照读取，I/O 集中在 `upstream`、`transport`、`process`、`server`。

## 3. 核心数据模型

### 3.1 `Snapshot`（不可变）

```go
type Snapshot struct {
    Version    uint64           // 递增代
    Config     *Config
    Tokens     map[string]TokenEntry   // name → {hash, profile, disabled}
    Profiles   map[string]*Profile     // 已解析权限/折叠设置
    Upstreams  []*UpstreamEntry        // 顺序即配置顺序（命名稳定性依赖）
    InstKeys   map[string]InstanceSpec // upstream name → 派生实例键（含解析后的命令/参数/env 摘要/URL/headers 摘要/isolation scope）
    Log, Metric settings
}

type UpstreamEntry struct {
    Name      string
    Config    UpstreamConfig        // 已解析敏感引用（只在内存）
    InstKey   string                // 哈希；isolation=per_profile 时含 profile 名（见 §5.1）
    Scope     string                // "shared" 或 "profile:<name>"
}
```

### 3.2 工具注册表

```go
type ToolKey struct{ Upstream, RawTool string }

type ToolDef struct {
    Key         ToolKey
    ExposedName string
    Original    *mcp.Tool // 来自上游的完整定义（含 inputSchema/outputSchema/annotations/icons/title/description）
    UpstreamSeq int       // 配置顺序
    FetchedAt   time.Time
    Validator   Validator // 懒编译的 schema 校验器（可 nil）
}

type Registry struct {
    // 不可变视图（每次重建生成新 *ToolView，用 atomic.Pointer 发布）
}
```

- 全局 `ToolView`：`byExposed map[string]ToolDef`、`byKey map[ToolKey]ToolDef`、`names []string`（已排序）。
- 维护：上游实例刷新 `tools/list` 后调用 `registry.ReplaceUpstream(name, defs)`（加锁/单写者）；每次变更递增 `registryGen`，随后对受影响的 Profile 服务器执行 `syncProfileTools(profile)`（AddTool/RemoveTool）以触发 `list_changed` 通知。
- 上游列表刷新失败：保留旧定义并标记 `Stale=true`（超过 `2*list_ttl` 后 `tools/list` 仍返回旧定义但指标 `upstream_status` 标 Degraded；不主动删除工具以免下游已发现工具突然消失；上游恢复后刷新）。
- 注册表命名计算基于“所有 `enabled` 上游的完整工具定义”，与 Profile 无关；某上游暂时不可用且从未成功列出工具 → 该上游无工具（不影响命名）。

### 3.3 运行时对象

```go
type Instance struct {
    Key      string
    Spec     InstanceSpec   // 规范化启动配置（不含明文敏感值，仅摘要/引用 ID；实际启动参数保存在受控字段）
    // 状态机
    mu       sync.Mutex
    state    UpstreamState
    stateAt  time.Time
    ready    chan struct{}  // 正在初始化时的等待通道
    initErr  error
    session  *mcp.ClientSession
    tools    []*mcp.Tool
    toolsAt  time.Time
    stale    bool
    // 资源
    proc     *process.Tree  // stdio
    httpCl   *http.Client   // http/sse（SSRF）
    sseTrans mcp.Transport
    // 并发
    sem      chan struct{}  // max_concurrency (nil 不限)
    refs     int            // 使用引用计数（upstream entry 归属 + 在途调用）
    busy     int
    idleTimer *time.Timer
    // 熔断
    breaker  Breaker
    // 订阅
    listChangedCancel context.CancelFunc / 回调注销
}
```

一个 `UpstreamEntry` 引用一个 `Instance`（按 `InstKey`+scope 从池中获取/创建）；池 `map[poolKey]*Instance`，`poolKey = InstKey + "|" + Scope`。`isolation=per_profile` 时每个 Profile 一个 instance，条目在 Profile 层面展开（无 Profile 视角的全局视图不可用；Profile 数是有限的，上限 64）。

## 4. 上游状态机与韧性

### 4.1 状态

```
Uninitialized ──(首次需要: tools/list 或 tools/call 或健康预热)──▶ Initializing
Initializing ──成功(握手+首次 tools/list 成功)──▶ Ready
Initializing ──失败──▶ Failed
Ready ──(连接/进程异常断开 或 连续 infra 失败≥阈值)──▶ Degraded
Ready/Degraded ──(重连/重启成功且重新 list 成功)──▶ Ready
Degraded ──(重连失败 或 熔断开路)──▶ Failed
Failed ──(冷却结束 / 下一次请求触发重试)──▶ Initializing
Ready/Degraded/Failed ──(热重载删除/禁用、网关关闭)──▶ Stopping
Stopping ──(在途排空+进程/连接终止完成)──▶ Stopped
```

- **Uninitialized**：已配置未启动。启动是懒加载（首次 `tools/list` 触发的上游工具发现，或 `tools/call` 重连触发）；配置为 `critical: true` 的上游在 `serve` 启动后由后台预热逻辑主动初始化，以支持 `/readyz`。
- **Initializing**：单个实例只允许一次初始化；并发调用者等待 `ready` chan（或各自 ctx 取消，等待者取消不影响初始化继续——初始化使用独立 ctx，超时由 `startup_timeout` 控制）。失败后 `initErr` 保留，`ready` 关闭；后续触发按冷却策略重试（指数退避 1s→2s→4s→…上限 60s；首版固定退避参数，写入实现常量）。
- **Ready**：会话可用、工具列表新鲜。
- **Degraded**：会话可用但最近一次列表刷新失败（使用 stale 缓存）或调用出现间歇 infra 错误；仍可服务。
- **Failed**：初始化失败、进程退出且重连失败、或熔断 Open。新请求快速失败：`tools/call` 返回错误码 `1004 UPSTREAM_UNAVAILABLE`；`tools/list` 返回缓存工具（stale）或省略该上游，不失败整个请求。
- **Stopping/Stopped**：停止接收新请求，等待 `refs==0`（在途调用），在宽限内终止进程/连接（`process.shutdown_grace_period` 用于进程；HTTP 连接关闭）。热重载删除或网关关闭时进入；`Stopped` 的实例从池中移除。

状态转换条件、并发初始化、失败恢复、断连恢复、正在执行请求时的关闭策略均在实现与测试中覆盖（任务书 §3.1）。

### 4.2 熔断器（每实例）

- 状态：Closed、Open、Half-Open（任务书 §8）。
- 计数对象：**基础设施失败**——初始化/连接失败、传输错误、`context deadline exceeded`（超时）、上游协议错误（非法 JSON-RPC）；**不计入**：工具级 `isError` 结果、参数校验失败、下游取消（`context.Canceled`）、权限拒绝、工具不存在。
- 参数（内部常量，后续可配置）：`failure_threshold=5`（连续基础设施失败计数，无时间窗口）、`open_cooldown` 初值 30s 并逐次加倍（上限 5m）、`half_open_max_probes=1`。
- Closed：失败计数达阈值 → Open（记录 `mcp_hub_circuit_breaker_state` 变化与日志）。Open：快速失败 `1004`，期间不发起上游连接；冷却结束 → Half-Open。Half-Open：放行一个探针（幂等操作：`initialize`/`tools/list` 或一次真实 `tools/call` 调用者本身；探针失败 → Open 且冷却加倍（上限 5m）；成功 → Closed 并清零失败计数/冷却）。若 Half-Open 期间收到普通 `tools/call`，它作为探针被放行。
- 熔断针对“上游实例整体”；工具自身持续返回 isError 不触发熔断（上游可达）。

### 4.3 重试策略（幂等性）

允许自动重试（最多 2 次，带退避，受总超时约束）：建立会话（`discover`/`initialize`）、`tools/list`、`resources/list`、`prompts/list`、重订阅。**禁止**重试 `tools/call`（唯一例外：SDK 客户端对 2026-07-28 上游 `CodeHeaderMismatch` 的协议级头修正重试，见 `protocol.md` §6.2）。`tools/call` 超时/断流 → 直接返回错误 `1010`/`1004`，由客户端决定是否重试。

### 4.4 健康检查

- `/healthz`：进程存活即可 200 `{"status":"ok"}`（HTTP server 可响应）。
- `/readyz`：基础服务能力 = 配置已加载 + HTTP server 在监听。若存在 `critical: true` 的上游且其状态不在 `Ready`/`Degraded`（即 `Uninitialized`/`Initializing` 超过 `startup_timeout`、`Failed`、`Stopping`/`Stopped`）→ 503 Not Ready；非关键上游不可用不影响整体 Ready（任务书 §8/§10.3）。预热：`/readyz` 首次检查不触发上游初始化（避免就绪检查阻塞）；critical 上游在首次需要前可能处于 `Uninitialized`——约定：若配置了 critical 上游，网关启动后后台异步触发其初始化（仅 critical 上游预热），`/readyz` 在预热完成前返回 503（最长 `startup_timeout`）。返回 JSON 只含 `status`、`critical_unready` 上游名列表（无敏感信息）。
- `/metrics`：见 `security.md` 6.2。

## 5. stdio 子进程与实例池设计

### 5.1 实例键（规范化）

实例键 = SHA-256( 规范 JSON ) 的十六进制，输入包含以下字段（按固定顺序，规范化 JSON）：

| 字段 | stdio | streamable_http / sse |
|---|---|---|
| `transport` | `"stdio"` | `"streamable_http"` / `"sse"` |
| `command` | `exec.LookPath` 解析后的绝对路径（失败保留原值+`resolved:false`） | — |
| `args` | 原序数组 | — |
| `cwd` | 解析后绝对路径（`filepath.Abs`+`EvalSymlinks` 若存在；失败用 Abs） | — |
| `env` | 最终子进程环境（白名单+env_allow+env 展开）经排序后的 `K=V` 列表的整体哈希（不作为可读字段保存；键中只放该哈希） | — |
| `url` | — | 规范化 URL（scheme 小写、host 小写、去默认端口、去 fragment；**不含 query 明文**：query 排序后哈希；userinfo 校验阶段已拒绝） |
| `headersHash` | — | 展开后 headers 规范化排序哈希 |
| `allowPrivate` | — | bool（影响 SSRF 策略，必须进入键） |
| `scope` | `shared` 或 `profile:<name>`（仅 `isolation=per_profile`） | 同左 |
| `securityPolicyHash` | — | `security.ssrf.*` + `security.http.*` 策略摘要（影响 HTTP 客户端/SSRF 策略） |
| `processPolicyHash` | `shutdown_grace_period` + `max_stderr_bytes`（实际写入为 `grace`/`max_stderr` 字段） | — |

- **不包含**：Profile（除非 `isolation=per_profile` 的 scope）、Token、上游 `name`（允许不同上游条目共享同一实例键）、条目级 `call_timeout`/`critical`、折叠/权限等策略字段。
- 复用边界：两个上游条目基础实例键相同 → 共享同一 `Instance`（同一进程与 `ClientSession`、同一工具列表缓存）；各条目仍按自己的 `name` 暴露工具（前缀不同）并各自计入 `tools/list`。这满足任务书“相同启动配置的进程复用”且不错误共享不同安全上下文的进程（env/cwd/uid/scope 不同 → 键不同）。
- 键中包含 `allowPrivate`/headers 摘要/env 摘要/security 策略摘要，保证凭据或安全策略不同不会复用同一实例。
- **实例级策略冲突隔离**：`list_timeout`、`startup_timeout`、`idle_timeout`、`keep_alive`、`max_concurrency`、`max_tools` 若在同一基础键的多个条目间不同，首个条目保留基础键，后续不同策略条目使用附加策略摘要的派生实例键（同策略条目仍共享），避免共享实例时后写覆盖先写。`call_timeout`/`critical` 始终由 `RuntimeEntry` 按条目读取，不需要进入实例键。
- 热重载：`security.ssrf.*`/`security.http.*` 改变 HTTP/SSE 基础键；`process.shutdown_grace_period`/`max_stderr_bytes` 改变 stdio 基础键，因此这些修改会重建相关实例；共享策略字段单条目/同策略时可通过 `updatePolicy` 原地更新。

### 5.2 并发初始化去重

`Instance.acquire(ctx)`：
1. 加锁；若 `state==Ready` 且连接存活 → `refs++/busy++` 返回。
2. 若 `state==Initializing` → 取 `ready` chan，解锁，`select { <-ready; <-ctx.Done() }`；成功后重试第 1 步；失败返回 `initErr`（若因冷却返回 `ErrCircuitOpen`→1004）。
3. 若 `state==Failed/Stopped/Uninitialized` 且冷却已过 → 置 `Initializing`，创建 `ready` chan，解锁后启动 `initialize()`（独立 `context.WithTimeout(background, startup_timeout)`，不随首个调用者取消）；其他并发调用走第 2 步。
4. `initialize()`：stdio 启动进程 → SDK `Client.Connect`（新自实现 Transport）→ 首次 `tools/list` 全量分页 → 成功发布 `session`/`tools` 到注册表 → 置 `Ready`，关闭 `ready`；任何失败关闭 `ready`、置 `Failed`、记录错误并按冷却退避。
- 等价于 `singleflight`；不引入额外依赖（若 `golang.org/x/sync/singleflight` 已被 go-sdk 传递引入可直接使用，但实现以上状态机已包含去重，避免重复抽象）。

### 5.3 并发请求与串行化

- 默认上游允许并发（`max_concurrency=0`）：同一 `ClientSession` 上多个 `CallTool` 并发由 SDK/jsonrpc2 按 ID 关联。
- `max_concurrency=1`：实例内信号量（容量 1），所有需要上游的操作（含 `tools/list` 刷新与 `tools/call`）在信号量内执行；等待时响应 ctx 取消。`tools/list` 在总 `list_timeout` 内等待；若信号量满且等待超时 → 使用缓存/省略该上游。
- 请求 ID 关联：每个下游请求独立调用 `session.CallTool(invokeCtx, params)`，SDK 为每次调用分配独立上游 JSON-RPC ID 并关联响应；不使用下游请求 ID 作为上游 ID，不需要手工翻译表。
- 取消：下游取消 → `invokeCtx` 取消 → SDK 取消对应上游调用（stdio 发 `notifications/cancelled`；HTTP 关闭对应响应流/取消 POST）；仅影响该调用，不影响同一实例其他并发调用。
- 客户端断开：HTTP 请求 ctx 取消/旧版会话断流 → 同上。

### 5.4 空闲回收、进程上限与 LRU

- 空闲定义：`busy==0` 且无订阅需求；`keep_alive=false` 的条目/实例按最小 `idle_timeout`（`process.idle_timeout` 默认 10m，可被上游覆盖）启动定时器；新请求取消定时器。到点：加锁复核 `busy==0` → 置 `Stopping`，执行优雅终止，置 `Stopped` 并从池移除（下次使用重新初始化，状态从 `Uninitialized` 开始）。
- `keep_alive=true`：不回收直到网关停止/热重载删除（计入 `max_processes`）。
- `max_processes`（默认 50）：全局 stdio 活跃进程计数（含 `Initializing` 与 `per_profile` 副本）。需要启动新进程且已达上限时：
  1. 驱逐“最久未使用且 `busy==0` 且 `keep_alive=false` 且非 `Initializing`”的实例（关闭并等待终止，释放配额）；驱逐过程同步完成（上限 `shutdown_grace_period` 内）避免超卖；
  2. 无可用驱逐对象 → 返回错误码 `1006 PROCESS_LIMIT_EXCEEDED`（`tools/list` 场景：省略该上游并使用缓存，记录 `WARN` 与指标；`tools/call` 返回 1006）。
- 无法保证同时启动竞争的严格顺序时，使用池互斥锁串行化“配额检查+预留”，预留失败回滚。
- HTTP 实例不占 `max_processes`，但每实例 `HTTPClient` 连接池受 `security.http.*` 限制；配置校验限制上游条目 ≤256 个（`per_profile` 时按 Profile 展开，Profile ≤64）。

### 5.5 stdio 进程实现要点（`internal/process` + `internal/transport`）

- **自实现 `mcp.Transport`**，不使用 `mcp.CommandTransport`（其 `Close` 只关闭 stdin + 向直接子进程 `SIGTERM`/`Kill`，无进程组/孙进程清理；且 `StdoutPipe` 在 `Wait` 时关闭读端有丢最后响应风险——magpie `library/mcp_check.go:929-934` 记录过同类问题 #5652）。
- `StartTree`：`exec.CommandContext` 不用（避免默认杀进程组语义不可控）；使用 `exec.Cmd` + `SysProcAttr{Setpgid:true}`（Linux/POSIX，文件 `_unix.go`）；`cmd.Env` 只含白名单+显式 env+env_allow（不允许 `os.Environ()` 透传）；`cmd.Dir=cwd`；stdout/stderr 使用 `os.Pipe()` 自建（stdout 管道读端由我们管理）。
- 读循环：`bufio.Reader` 按行读取（上限 `max_frame_bytes` 默认 16 MiB）；`jsonrpc.DecodeMessage`（SDK 导出）解码；解码失败/非 JSON/空行之外的多余内容 → 记录协议错误、停止该上游（关闭进程并置 `Failed`），**不跳过**继续读。`stderr` 独立 goroutine 写入有界环形缓冲（`process.max_stderr_bytes`），仅用于内部诊断，不写入日志也不转发客户端（避免上游 stderr 泄漏敏感内容）。
- 写：编码 `jsonrpc.EncodeMessage` + `\n`，写入互斥保护；写失败 → 关闭连接，触发状态机。
- 终止序列（`Tree.Stop(grace)`）：关闭 stdin → 等待 `grace`（`shutdown_grace_period` 默认 5s）内 `cmd.Wait` 返回 → 否则 `syscall.Kill(-pgid, SIGTERM)` → 再等 `grace`（总上限 2×grace）→ 仍存活 `syscall.Kill(-pgid, SIGKILL)` → `cmd.Wait()`（带超时兜底，避免永久阻塞）→ 回收 PID。`Wait` 返回后如组内仍有残留（通过 kill(-pgid, 0) 检查）再发 SIGKILL 清理孙进程。幂等，可并发调用。
- `Connection.Close` 可并发且必须能打断 `Read`（关闭管道读端/写端；`Read` 返回错误）。`SessionID()` 返回空字符串（stdio 无会话 ID，SDK 用途仅提示）。
- `Read` 保留 ctx 取消：使用 `SetReadDeadline` 不可用于 pipe，因此在 `ctx.Done()` 时由 `Close()` 打断读（包装 goroutine 监听 ctx 并关闭 pipe）；`Close` 幂等。
- 平台：`internal/process/tree_unix.go`（build tag `unix`，POSIX 进程组）与 `internal/process/tree_windows.go`（`process.Start` 返回 `ErrUnsupported`；Windows 使用 Job Object 管理进程树（`tree_windows.go`））。构建 `CGO_ENABLED=0`，已交叉构建 `linux/amd64`、`linux/arm64`。
- 上游初始化超时/关闭竞态：`initialize()` 的 ctx 超时后调用 `Stop`；若期间启动刚完成，统一在锁内处理（`stopped` 标志 → 立即终止新连接/进程），不泄漏。

### 5.6 HTTP/SSE 上游连接管理

- 统一 `http.Client` 工厂（`transport/http.go`）：`Transport{Proxy:nil, DialContext: ssrfDialer(resolver, policy), TLSHandshakeTimeout, ResponseHeaderTimeout, MaxConnsPerHost, MaxIdleConns, IdleConnTimeout, ForceAttemptHTTP2:true, TLSClientConfig: 默认系统根证书 (不跳过校验)}`；`CheckRedirect` 按 `security.md` 4.5。每个上游/实例一个 `http.Client`（共享连接池）。
- `StreamableClientTransport{Endpoint: url, HTTPClient: client, MaxRetries: 2, MaxEventSize: 8 MiB}`（经 SDK v1.9.1 实测）；会话失效（404）由 SDK 客户端处理；非 SSE JSON 响应体由传输层限制在 64 MiB 内、响应头上限 1 MiB；断线/请求失败映射 infra 错误 → 状态机 Degraded/Failed 与熔断。
- `SSEClientTransport{Endpoint: url, HTTPClient: client}`：独立适配器；处理 `endpoint` 事件并校验同源（`security.md` 4.5）；连接关闭/失败 → infra 错误；无自动重连（由状态机按冷却重建）。
- 连接/初始化/请求超时：`startup_timeout`、`list_timeout`、`call_timeout`、`ssrf.dial_timeout`、`ssrf.tls_handshake_timeout`、`http.response_header_timeout` 分别控制。
- SSE/长流响应不设整体读超时（`http.Client.Timeout=0`），取消由 ctx/Close 控制。

## 6. 请求处理流程（tools/call）

```
HTTP 请求 → 中间件（request-id, log/metrics, body limit, host/origin, auth→ctx{snapshot, token, profile}, concurrency）
→ SDK handler（协议校验、stateless/stateful 会话）
→ Profile 的 *mcp.Server tool handler（低层 ToolHandler）
   1. 从 ctx 取快照（只读这一次；stateful 旧会话也使用当前快照而非会话创建时快照）
   2. 取 name（暴露名）：
      - 名字是 find_tools → discovery.HandleFind（按当前 Profile 可见工具）
      - 名字是 call_tool → 解析 {server,tool | name, arguments} → 归一化为 ToolKey
      - 否则：name → ToolKey（registry 映射）；若折叠开启且该工具不是 always_load 且不是 find/call → 按未知工具 -32602
   3. 权限复核（最终调用路径）：当前快照 Profile 计算可见集，校验 ToolKey 可见（upstream 允许 + allow_tools + deny_tools + upstream enabled）；
      不可见或不存在 → 统一 -32602 unknown tool（日志/指标内部区分 denied/unknown）
   4. 取工具定义：优先当前 registry（可能先触发该上游 ensureTools，受 list_timeout 限制）；若工具当前不存在于上游缓存（即使历史上曾存在）→ 按未知工具拒绝（-32602），不尝试调用已消失工具。
   5. Schema 校验（protocol.md §9）：失败 → -32602
   6. Profile 并发信号量（max_concurrency）与 rate limit（若配置）→ 拒绝返回 1003
   7. 实例 acquire（状态机/熔断/进程池）→ 失败 1004/1006/1010
   8. ctx timeout = min(upstream.call_timeout, 剩余请求预算)；调用 session.CallTool(invokeCtx, {Name: rawTool, Arguments: args})（不重试）
   9. 错误映射：ctx 取消（下游取消→无响应/按 SDK）；超时→1010；传输/连接错误→1004；上游 JSON-RPC error→1011（不向客户端透传上游原始文本，仅记录内部）；上游 isError 结果→原样返回。
   10. 结果检查：序列化大小 > tools.max_call_result_bytes → 1005；否则原样返回 CallToolResult（`_meta` 过滤见 protocol.md §8）。
```

- 熔断/状态更新与指标记录在各步骤用 defer 统一写入。
- 中间件实际顺序：request-id → Host/Origin 校验 → `/mcp` 路径下 Bearer 认证（Token→Profile）→ 并发信号量 → 分流器读取并限制请求体 → SDK handler → 接收中间件（tools/list 触发上游工具发现、指标/日志）→ router。
- `call_tool` 与 `tools/call` 走同一个 `router.Invoke(ctx, ToolKey, args)`，确保权限与校验路径单一（任务书 §5.3 不允许间接绕过）。
- `find_tools`：`discovery.Find(ctx, profile, query/server/cursor/limit)`；基于 registry 当前工具（若某上游缓存缺失则用现有缓存/stale）→ 可见集 → 折叠不影响搜索结果（`find_tools` 可搜索全部可见工具，含 always）→ 评分排序 → 分页返回。绝无上游调用、无自动执行。

## 7. 配置热重载与并发一致性

### 7.1 快照与读取

- `Snapshot` 不可变，发布方式 `atomic.Pointer[Snapshot]`（`snapshot.Load()` 在请求入口一次）。
- HTTP 中间件把快照指针、认证结果（Token+Profile）共同存入 `context`；handler/授权/工具列表全部从 ctx 取同一快照。
- Profile 对应的 `*mcp.Server` 实例按 Profile 名长期存在（`map[profileName]*mcp.Server`），不随快照重建（保持旧版会话与 `subscriptions/listen` 连续性）；其工具定义在快照切换后由 `syncProfileTools` 增量 `AddTool/RemoveTools` 更新（触发 SDK 去抖 `list_changed`，10ms 延迟）。工具 handler 内部绑定 profile 名并在调用时读当前快照，因此权限/可见性立即按新快照生效。
- 若新快照删除了某 Profile：其 `*mcp.Server` 从 map 移除；旧版会话的后续请求由 auth 中间件因 Token 无绑定 Profile 直接 401；如有残留会话由 auth-drain 连接关闭兜底。
- 注册表：全局 `ToolView` 与快照代版本绑定（`view.Gen == snapshot.Version` 或在请求路径上从快照读取的 registry 视图），确保不会出现“新配置 + 旧工具索引”错配：实际做法是快照内嵌指针到不可变 `ToolView`（由上次已知上游工具缓存+当前配置命名计算），上游实时刷新产生的 `ToolView` 更新独立递增 `registryGen`；权限始终来自快照 Profile。

### 7.2 重载流程

```
SIGHUP → 串行化 reload 锁（重复信号合并；重载过程中再收到 SIGHUP 标记 pending 完成后重跑）
 1. 读取配置文件（大小上限 4 MiB）
 2. YAML 严格解析（未知字段/重复键报错）
 3. 完整校验（configuration.md §5）＋解析敏感引用
 4. 构建新 Snapshot（含派生 InstKey、Profile 表、Token 表）并预热 Profile 服务器计算工具视图（使用现有上游缓存）
 5. 失败 → 记录错误 + config_reload{result="error"}，保留旧快照，结束
 6. 成功 → 更新 auth 校验（auth 变化则按 security.md §3.4 启动 auth-drain）+ syncProfileTools（受影响 Profile）
 7. 原子替换 atomic.Pointer（顺序：先让新请求看到新快照，再对账资源）
 8. 后台对账（goroutine，受 shutdown 管理）：
    - 对每个新上游条目：解析池键；若池中已有同键实例 → 复用（refs 更新）；否则新建条目（uninitialized，懒加载）
    - 对旧条目：refs--；若 refs==0 且实例无新条目引用 → 从池移除，标记 Stopping，等待在途 busy 归零（上限 reload.upstream_drain_timeout 默认 30s，超时取消在途 ctx 后终止）→ 关闭进程/连接 → Stopped
    - 条目级 `call_timeout`/`critical` 及同策略共享字段变化 → 原地更新条目运行时策略（不重建进程）；
      多个相同基础键条目出现不同实例级策略（list/startup/idle timeout、keep_alive、max_concurrency、max_tools）→ 后续条目使用附加策略摘要的派生键，独立实例；security.ssrf/security.http 或 process.shutdown_grace_period/max_stderr_bytes 变化 → 基础键变化，重建相关实例
 9. 记录 config_reload{result="ok"} + 日志（不含敏感值）
```

- 删除/禁用的上游：新快照路由中已不存在 → 新 `tools/list` 不再包含、`tools/call` 返回未知工具；在途调用按排空策略完成或超时取消（默认完成）。
- 不重复创建子进程：对账用 `poolKey` 去重；并发 reload 串行化；`ensureInstance` 在池锁内检查已有实例。
- 数据竞争：所有可变运行时状态由 `Instance.mu`/`Registry.mu` 保护；快照与工具视图不可变；`go test -race` 门禁。
- 配置与工具索引不一致：工具视图计算在构建新快照时基于“当前上游缓存”生成，同时把受影响使用该上游缓存的 Profile 标为需要 sync；reload 后立即对账刷新。若某上游在重载期间正在 `tools/list` 刷新，其新结果写入 registry 并触发受影响 Profile 的 sync（幂等）。

### 7.3 关闭流程（SIGTERM/SIGINT）

1. 第二次信号 → 立即 `os.Exit(1)`（强制）。
2. 停止接受新连接：`http.Server.Shutdown(ctx, shutdown_timeout)`；`Shutdown` 期间 `/mcp` 不可用；在途 HTTP 请求继续（`RegisterOnShutdown`/连接跟踪用于 auth-drain 与 SSE 长流关闭）。
3. 到达 `shutdown_timeout` 后强制 `http.Server.Close()` 并取消在途 ctx。
4. 停止所有实例：`Stopping`，关闭上游会话/进程（stdio 按 5.5 终止序列），等待全部完成或总宽限上限。
5. 关闭指标/日志刷新，退出码 0。

## 8. 可观测性接入点

- 请求中间件：`mcp_hub_requests_total{profile,method,result}`、`mcp_hub_request_duration_seconds{profile,method}`、`mcp_hub_active_requests`（全局与 Profile）。
- 上游：`mcp_hub_upstream_status{upstream,transport,state}`（Gauge set 为枚举数值或通过 `*_upstream_status` 0/1 系列；实现阶段定：用带 `state` label 的 gauge 需清理旧状态，选择 `mcp_hub_upstream_status{upstream,transport,state="ready"}` 0/1 + `mcp_hub_upstream_errors_total{upstream,transport,reason}` + `mcp_hub_circuit_breaker_state{upstream,state}` 0/1，避免 label 变化产生陈旧序列）、`mcp_hub_active_processes`、`mcp_hub_tools_total{upstream,state="ready|stale"}`。
- 日志事件：启动参数摘要（不含敏感）、配置重载成功/失败（字段路径）、上游状态转换、上游协议错误（截断）、权限拒绝（内部记录 tool/upstream/profile/reason）、熔断状态变化、进程终止结果。
- 每个 HTTP 请求日志：`request_id`、`profile`、`method`、`duration_ms`、`result`、`error_code`（不含参数/响应体）。

## 9. 错误处理原则

- 协议层错误由 SDK 生成（-32700/-32600/-32601/-32602/-32603 与 -32020/-32021/-32022）；应用错误码见 `error-codes.md`（1001–1011 等），均以 JSON-RPC `error` 返回（HTTP 200，除头/版本/鉴权/流控等有明确 HTTP 状态语义的以外），不假定客户端能理解 `data` 细节，`message` 简短固定英文。
- 错误响应绝不包含：Token/哈希、上游 URL 凭据、上游原始错误文本（只记录在服务端日志，且脱敏截断）、内部文件路径。`data` 仅允许非敏感结构化字段（如 `request_id`、`retry_after_seconds`、`reason` 枚举）。
- 工具级错误（上游工具返回 `isError: true` 的 `CallToolResult`）原样透传作为 Tool 结果，不转换为 JSON-RPC 错误（MCP 规范约定）；网关自身的调用失败（权限/参数/超时/上游不可用）返回 JSON-RPC error；`call_tool` 内部调用失败按 `api-contract.md` §4.2 处理（返回 `isError: true` Tool 结果还是 JSON-RPC error：见该文档）。

## 10. 目录布局（建议，阶段 2 按实际调整）

```
mcp-hub/
├── cmd/mcp-hub/main.go
├── internal/
│   ├── cli/           # 子命令与 flag
│   ├── config/        # 解析/校验/引用/snapshot
│   ├── auth/          # token 校验、auth-drain 登记
│   ├── profile/       # 权限与折叠计算（纯函数）
│   ├── registry/      # 命名、工具视图、缓存
│   ├── discovery/     # find_tools 搜索
│   ├── router/        # Invoke/find/call 处理、schema 校验
│   ├── upstream/      # 状态机、熔断、实例池、发现调度（含 breaker/backoff）
│   ├── transport/     # stdio 自定义 Transport、SSRF HTTP 工厂、sse
│   ├── process/       # tree_unix.go tree_windows.go 等
│   ├── observability/ # logging、metrics（health 在 server）
│   └── server/        # HTTP 中间件、双 era 分流、profile MCP Server、go-sdk 组装
├── docs/spec/…
├── docs/ATTRIBUTION.md
├── examples/          # 配置示例（含 mock 上游示例脚本）
├── scripts/           # 构建/验收脚本
├── artifacts/         # verify-report.md 等验收产物（阶段 4）
└── go.mod / go.sum / Makefile / README.md / LICENSE
```

实际实现按上述职责划分，`discovery` 独立成包；熔断/退避实现于 `upstream` 内，避免为抽象而抽象（任务书 §16.11）。

## 11. 关键决策记录（ADR 摘要）

| # | 决策 | 依据 | 被否决方案 |
|---|---|---|---|
| D1 | 下游同时支持 2026-07-28 无状态与 ≤2025-11-25 有状态的双 era 门面 | 规范 `basic/versioning.mdx` dual-era 矩阵；SDK 两种 handler 互斥行为（`mcp/streamable.go` `serveStateless`/`serveStateful`、文档 Stateless 必选） | 只做现代（旧客户端失效）；只做有状态（2026-07-28 被 SDK 拒） |
| D2 | 上游每种传输用 SDK 客户端；stdio 自实现 `mcp.Transport` | `mcp/cmd.go` `Close` 无进程组、`StdoutPipe` 丢包风险；`mcp/transport.go` `Transport`/`Connection` 公开小接口；magpie `mcp_check.go:929` #5652 | 包装 `mcp.CommandTransport`（不满足 §3.2 进程组/孙进程清理） |
| D3 | 每实例单 `ClientSession`，共享实例键，默认 `isolation: shared` | 规范无状态/多路复用声明（`2026-07-28/basic/index.mdx` Statelessness）；magpie `hubKey` 把运行态/凭据入键、调用者不入键 | 每 Profile 独立进程（违背复用要求、进程数爆炸）；每下游独立连接（连接爆炸，旧版上游 session 语义冲突） |
| D4 | 折叠开启时直接 `tools/call` 被折叠工具一律按未知拒绝；`call_tool` 是唯一入口 | 任务书 §4.2/§12.2“工具隐藏后直接调用被拒”；magpie `hubToolNamed` 允许未列出工具属其特定兼容策略，不采纳 | 模仿 magpie 允许直接调用（无法通过“隐藏后直接调用”验收用例） |
| D5 | `call_tool` 规范参数 `{server, tool, arguments}`，兼容 `{name, arguments}` | 任务书 §4.2 建议契约；magpie 用 `{name, arguments}` 仅作为兼容别名 | 仅 `{name}`（不符合任务书建议契约）；仅 `{server,tool}`（与 find_tools 返回的 name 字段衔接弱） |
| D6 | 参数校验用 `jsonschema-go`（2020-12），无法确定语义时跳过并记录 | 规范 `basic/index.mdx` JSON Schema Usage（2020-12 默认、禁止网络 `$ref`、组合关键字资源限制）；go-sdk `tool.go` 低层 `ToolHandler` 不校验 | 手写校验器；强校验所有草案（draft-07 等不支持会误拒）；自动解引用 `$ref`（违反规范） |
| D7 | 配置格式 YAML + `version: 1` + 严格解析；热重载 SIGHUP + 不可变快照 | 任务书 §7/§7.1；`yaml.v3` 支持 `KnownFields` | TOML（需要新依赖且嵌套灵活度低）；Viper（大框架）；HTTP 管理 API（非目标） |
| D8 | Token 只存 SHA-256 哈希 + `token generate` CLI；默认仅回环 + Origin/Host 自建中间件 + SDK LocalhostProtection 兜底 | 任务书 §5.2；规范 Security & Endpoint；SDK `LocalhostProtection` 仅回环场景生效（`streamable.go:366-370`） | 明文 Token 存配置；靠隐藏 `tools/list` 做权限；只用 SDK `CrossOriginProtection`（已 Deprecated 且只覆盖部分） |
| D9 | SSRF：全局默认禁私网/回环，`allow_private` 上游级显式放行（链路本地/元数据永不放行）；解析后固定 IP 拨号；`Proxy:nil`；重定向逐跳校验 | 任务书 §6.2；netip 规范化；magpie `mcp_check.go:163-172` 对 SSE endpoint 同源检查的借鉴 | 正则匹配 URL 字符串；`ProxyFromEnvironment`；全局 CIDR 放宽（误配放大） |
| D10 | MRTR/采样/根目录/诱导：首版不转发，明确错误 `1007`；声明空客户端能力 | 任务书 §2.3/§9“不支持必须明确拒绝”；SDK `client.go` `discover`、规范 MRTR |
| D11 | 只做 Tools；Resources/Prompts 首版不实现、不声明能力、方法统一返回 -32601 | 任务书 §2.3/§9 第一版优先 Tools | 同时实现全部（牺牲协议正确性） |
| D12 | 2024-11-05 下游仅随 SDK best-effort；不提供对外 Legacy SSE 服务端；上游支持 Legacy SSE 适配器 | 规范 deprecated 注册表（HTTP+SSE 已废弃，SEP-2596）；任务书要求上游 Legacy SSE | 对外也提供 SSE 门面（已废弃且增加状态复杂度） |
| D13 | 不使用 `EventStore`（断点续传）、不启用 ping keepalive、不配置上游 OAuth/代理/mTLS | SDK #580 内存风险；规范 2026-07-28 移除 Last-Event-ID 与 ping；任务书非目标最小化依赖 | 内存 EventStore（可被滥用耗尽内存） |
| D14 | Linux 一等支持（systemd/POSIX 进程组）；Windows 通过 Job Object 支持 stdio 与 SCM 服务；macOS 未纳入验收门禁 | 需求增补：Windows 支持与系统服务安装 | 继续排除 Windows |
| D15 | 配置变更并发初始化/重载串行化，基础实例键只含启动/安全上下文；同基础键条目实例级策略冲突时附加策略摘要派生键，保留单条目/同策略原地更新 | 任务书 §7.1；避免无谓进程重启，同时避免共享实例策略互相覆盖 | 任何配置变化都重启进程（抖动）；策略固定归属后写覆盖先写（错误共享） |
