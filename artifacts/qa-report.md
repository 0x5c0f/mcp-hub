# 独立 QA / Adversarial 验收报告（修复后）

验收角色：qa-functional（独立上下文子代理，黑盒/契约视角，只读；探测文件位于 /tmp/qa）
项目：`/root/Projects/mcp-hub`
初始验收日期：2026-12-30
初始结论：P0×1、P1×3、P2×6；本次修复后（见下）全部 P0/P1 闭环。

## 初始通过项（摘要）

- 双 era 基础：modern `server/discover`（`supportedVersions` 含 2026-07-28、仅 tools 能力、`ttlMs:60000`/`cacheScope:public`）；legacy `initialize` 仅 `tools.listChanged`、`ping {}`、DELETE 204、GET SSE 200。
- 不支持方法：modern `resources/*`/`prompts/*`/`completion`/`logging/setLevel` → HTTP 404 + `-32601`；legacy → HTTP 200 + `-32601`；缺 `Mcp-Method`/`Mcp-Name` 或头体不匹配 400 `-32020`；缺 `_meta` 400 `-32602`。
- 命名：`x/y`/`x-y`/`x y` → `x-y`/`x-y_2`/`x-y_3`；64 字节截断+后缀仍合法；确定性；跨 Profile 一致。
- 折叠/搜索：n=10 不折叠、11 折叠；always_load 边界正确；`find_tools` 默认 5/最大 50、分页不重不漏、空查询、无命中 suggestions 且上游调用 0、隐藏/拒绝工具不泄漏、超限自动减页、单条超限 1005。
- `call_tool`：两种参数形态、互斥/非对象 -32602、越权/未知统一 `tool not found or not permitted`、Schema/超时/过大固定文本、不模糊纠正。
- 参数校验：required/类型/整数/嵌套生效；draft-07 与外部 `$ref` 跳过；`validate_arguments:false` 放行；不注入 default；超大 schema 被剔除。
- 结果/元数据：上游自定义 result `_meta` 丢弃、traceparent/baggage/io.* 保留；tool `_meta` 不透传；`title/icons/annotations/outputSchema` 透传；>max_call_result_bytes 1005。
- 权限：`allow_upstreams:[]`/`allow_tools:[]` 隐藏全部；deny 优先；跨 Profile/折叠隐藏统一 -32602；跨 Token 会话 403；无 Token 401；撤销 Token 下请求 401。
- 热重载（真二进制）：非法 YAML SIGHUP 保留旧配置并计数 `reload_total{result="error"}=1`；合法重载复用同一子进程 PID；删除上游时在途 slow 调用排空完成(200, 1.16s)后进程消失；SIGTERM 退出码 0。
- stdio 异常：6 路并发 tools/list 只启动 1 进程；20 并发回显不串；取消仅目标上游感知，同进程其他调用成功；stderr 洪泛不影响；crash → 1004 且下次自动重启成功；忽略 SIGTERM 关闭后进程消失。
- HTTP/SSRF：429/500/断流均仅发 1 次（无重试）返回 1011，后续恢复；超时 1010 且上游 ctx 取消；list 失败保留缓存；loopback/`::ffff:127.0.0.1`/十进制 IP 默认 hit=0、`allow_private:true` 正常；metadata/重定向环被拦；SSE 跨源 endpoint otherHits=0。
- CLI/配置：`check-config` 缺 version/未知字段/重复键/远程闸门/非法名/URL/duration/hash/引用/glob 均退出 2；token generate/hash/version/--json/缺文件正常。

## 发现问题与修复闭环

| ID | 级别 | 问题（初始证据） | 修复 | 回归验证 |
|---|---|---|---|---|
| QA-1 | **P0** | 上游 `tools/list` 返回 `inputSchema` 根缺少 `type:"object"` 时，`registry.SetTools` 未校验根类型，`syncProfiles→srv.AddTool` panic `input schema must have type "object"`，initialize goroutine 未 recover 导致整个网关进程崩溃退出（exit 2） | 1) `internal/registry/registry.go::SetTools` 解析 InputSchema 根 JSON，`type != "object"`/非对象直接丢弃并计入 dropped（WARN）；2) `Server.syncProfiles` 对 `AddTool`/`RemoveTools` 加 recover 兜底并记录 WARN/ERROR，不再可能因单个恶意工具定义崩溃 | `internal/registry/registry_test.go::TestMalformedInputSchemaDropped`（bad_missing_type/bad_type 被丢弃，good 保留）；全量 `go test -race` 通过 |
| QA-2 | P1 | Profile `max_concurrency` 满时第二个调用阻塞排队等待而非按契约立即返回 1003；请求可无限堆积 | `router.profileLimiter.acquire` 并发信号量改为非阻塞（`select default`），满时立即返回失败；`invoke` 映射 `CodeRateLimited=1003`（`retry_after_seconds:1`），速率限制逻辑保留 | `tests/qa_regression_test.go::TestProfileConcurrencyRejectsImmediately`（并发 1、第一个 slow 500ms，第二个 <300ms 返回 JSON-RPC 1003）；全量 race 通过 |
| QA-3 | P1 | 热重载任意 auth 变化（如新增无关 Token B）即重建 SDK handler，导致所有旧版有状态会话 404 被迫重连 | 新增 `authNeedsInvalidation(old,new)`：仅在 auth.enabled 切换、**既有 Token** 被删除/修改（hash/profile/disabled）、或**既有 Profile** 被修改/删除时重建 handler 与 auth-drain；仅新增 Token/Profile 不清会话。`currentRequestContext` 仍按当前 Token 身份重绑 Profile 作纵深防御 | `tests/security_regression_test.go`（改绑/deny 收紧 → 旧会话 404）；新增 `tests/qa_regression_test.go::TestUnrelatedTokenReloadKeepsLegacySession`（新增 Token B 后旧会话仍 200 返回工具） |
| QA-4 | P1 | 未调用 `tools/list` 前直接 `tools/call` 合法工具名失败（返回 `-32602 unknown tool`） | 1) `observeMiddleware` 在 `tools/list` 与 `tools/call` 进入 SDK handler 前均调用 `EnsureAllForProfile` 触发懒发现，使工具在 SDK `getServerTool` 查表前已注册；2) `router.Call`/`handleCallTool` 未命中时再触发一次 `EnsureAllForProfile` 并重新求值（兜底） | `tests/qa_regression_test.go::TestDirectCallWithoutList`（新连接直接 `mock__echo` 成功） |
| QA-5 | P2 | 旧版 `tools/list` 响应也包含 2026-07-28 专属 `ttlMs`/`cacheScope` | 根因：SDK v1.9.1 `Cacheable` 字段无 `omitempty`，所有版本序列化；旧版客户端可忽略额外字段。已在 `docs/spec/protocol.md §7` 明确记录该 SDK 行为与取值语义，不改变缓存逻辑 | 文档对齐（QA 报告记录） |
| QA-6a | P2 | modern 2026-07-28 `-32602` 返回 HTTP 400（unknown tool、limit 越界等），与旧契约“统一 200”不符 | 确认符合 SDK/SEP-2575（InvalidParams→400）；更新 `docs/spec/api-contract.md §5` 与 `docs/spec/error-codes.md §4` 按协议版本区分 HTTP 状态（现代 -32602→400、-32601→404；应用码 1003–1011 仍 200；旧版 200） | 文档对齐 |
| QA-6b | P2 | GET/DELETE 携带 `Mcp-Protocol-Version: 2026-07-28` 被路由到 stateful 返回 400，契约要求 405 | `dualHandler`：GET/DELETE 收到 `>=2026-07-28` 版本头路由到 `stateless` handler（SDK 返回 405 + `Allow: POST`） | `tests/qa_regression_test.go::TestDualEraRawStatusFixes`（modern GET → 405） |
| QA-6c | P2 | Modern POST 携带残留 `Mcp-Session-Id` 被路由到 stateful 返回 404，而规范要求无状态服务器忽略会话头 | `dualHandler` 路由顺序调整：先判断版本头/body `_meta` 为 modern → 一律走 stateless（忽略 `Mcp-Session-Id`）；旧版才按会话路由 | 同 `TestDualEraRawStatusFixes`（modern POST + stale session id 不再 404） |
| QA-6d | P2 | 未支持版本头返回纯文本 400 无 -32022；旧版 initialize 未支持版本协商为 2025-11-25 与文档表述不符 | 1) `dualHandler` 对所有带 `Mcp-Protocol-Version` 且不在支持列表的请求返回 HTTP 400 + JSON-RPC `-32022`（`data.supported` 5 版本 + `requested`）；2) `protocol.md §1.1` 明确旧版 initialize 按旧版协商语义返回最新旧版版本，客户端应自行断开 | 同 `TestDualEraRawStatusFixes`（`2026-07-27` → 400 + `-32022` + `supported`） |
| QA-6e | P2 | 热重载调大 `max_request_body_bytes`（1024→65536）后 3.1KB 请求仍 413（SDK handler 在创建时固化旧上限）且纯文本 | SDK handler 的 `MaxRequestBodyBytes` 设为足够大的常量，实际请求体限额由 `dualHandler` 在读取时（`http.MaxBytesReader`）按**当前快照**执行并返回 JSON 413；热重载立即生效 | `tests/qa_regression_test.go::TestReloadBodyLimitIncrease`（reload 前 413，reload 后不再 413） |
| QA-6f | P2 | `server.session_timeout: 0s` 无配置警告（文档要求警告） | `config.buildLoaded` 增加 warning：`server.session_timeout is 0; idle legacy sessions will never expire` | `internal/config/config_test.go::TestSessionTimeoutZeroWarning` |

## 未覆盖/遗留（初始 QA 报告，保持披露）

- QA 自身未跑 10 分钟 Soak（另由验收流程运行并记录于 `verify-report.md`）；Docker/systemd 由验收流程执行并记录（Docker 因网络拉取失败已披露）。
- 未独立重写 DNS rebinding resolver 注入探测（复用 `internal/transport/ssrf_test.go` 逻辑并全量通过）；>64MiB 上游响应、超长 stdio 帧、初始化 JSON-RPC error、`max_processes=1` 返回 1006、`keep_alive`、MRTR 1007 由现有测试覆盖（未独立探测）。
- 测试数据清理：QA 探测仅在 `/tmp/qa*` 创建临时文件，相关进程已停止，未写入项目目录。

## 修复后复核（独立 QA 子代理 resume，2026-12-30）

- 复核结果：QA-1~QA-6 均闭环，未发现新 P0/P1。实测：恶意 schema 上游不再崩溃且被丢弃；Profile 并发满第二个调用 **1.17ms 返回 1003**（原 701ms 排队成功）；新增无关 Token 后旧版会话 **200**（原 404），撤销 Token 后下一请求 401；未 list 直接调用成功返回 `echo`；modern GET/DELETE 均 405 `Allow: POST`，stale `Mcp-Session-Id` 走 stateless，`2026-07-27/29` 返回 400 JSON `-32022` 含 `data.supported`，body limit 提升后 3.1KB 请求 200（原 413）；`TestSessionTimeoutZeroWarning` 存在；`go test ./...` 全绿。
- 新增/既有回归：`TestMalformedInputSchemaDropped`、`TestProfileConcurrencyRejectsImmediately`、`TestDirectCallWithoutList`、`TestUnrelatedTokenReloadKeepsLegacySession`、`TestDualEraRawStatusFixes`、`TestReloadBodyLimitIncrease`、`TestSessionTimeoutZeroWarning`、`TestLegacySessionInvalidatedOnProfileReload`、`TestLegacySessionInvalidatedOnDenyReload`、`TestGetSSEStreamsDoNotBlockPostConcurrency` 均通过；全量 `go test -race -count=1 ./...` 退出 0。
- **结论：P0=0，未解决 P1=0；P2 全部修复或文档对齐。可发布。**
