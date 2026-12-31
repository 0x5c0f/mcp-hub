# 独立安全与边界审计报告（修复后）

审计角色：security-audit（独立上下文子代理，只读）
项目：`/root/Projects/mcp-hub`
初始审计日期：2026-12-30
初始结论：P0×1、P1×2、P2×4；修复与回归测试后复审（见末尾）。

## 初始发现与修复闭环

### P0

| ID | 问题 | 证据（初始） | 修复 | 回归测试 |
|---|---|---|---|---|
| SEC-1 | 旧版有状态会话在热重载后沿用会话创建时的 `*mcp.Server` 与连接上下文（含旧 Profile/旧快照）；Token 改绑 Profile 或收紧 `deny_tools` 后旧 `Mcp-Session-Id` 仍可列/调旧权限工具；Token 轮换同名可接管旧会话 | 初始审计用真实二进制实测 `ta` 从 `pa` 改绑 `pb` 后旧会话仍 `tools/list → mock__echo`、`tools/call → echo:stale`；`auth_drain_timeout=1s` 后旧 session id 仍被接受 | 1) `Server.stateless/stateful` 改为 `atomic.Pointer`；`Reload` 在 `authFingerprint`（tokens 哈希/Profile 集合）变化时重建两个 SDK handler，使旧 `Mcp-Session-Id` 不可达（404）；2) `toolHandler` 调用 `currentRequestContext`，用当前快照 + 当前 Token 身份重新绑定 Profile（纵深防御，旧上下文即使被复用也只按新权限执行）；3) 原有 auth-drain 仍按宽限期关闭旧连接 | 新增 `tests/security_regression_test.go::TestLegacySessionInvalidatedOnProfileReload`（改绑后旧会话 404、新会话仅见 pb 工具）、`TestLegacySessionInvalidatedOnDenyReload`（deny_tools 收紧后旧会话 404、新会话工具被隐藏）；`go test -race` 通过 |

### P1

| ID | 问题 | 证据（初始） | 修复 | 回归测试 |
|---|---|---|---|---|
| SEC-2 | stdio 子进程在解析后 env 为空时 `exec.Cmd.Env == nil`，Go 语义为继承宿主机全部环境变量（含 AWS/SSH/PI 等敏感变量） | 初始审计配置 `process.env_whitelist: ["DEFINITELY_NOT_SET_XYZ"]` 并注入 `SECRET_HOST_TOKEN=leakme`，子进程 `/usr/bin/env` 输出宿主机全部环境 | `internal/process/tree_unix.go`：`spec.Env == nil` 时强制 `[]string{}`；`internal/upstream/key.go` `buildSpec` 始终初始化非 nil `sp.Env = make([]string,0,...)` | 新增 `internal/process/process_test.go::TestTreeEmptyEnvDoesNotInherit`（`/usr/bin/env` 不含 `SECRET_HOST_TOKEN_XYZ`/`leakme`）；原 `config_test.go` 保留 |
| SEC-3 | 旧版 GET SSE 长流占用全局 POST 并发信号量；低权限 Token 可开满会话使全站 `429`（跨 Profile DoS） | 初始审计 `max_concurrent_requests: 2`，Token A 开 2 条 GET 后 Token B 的 `POST tools/list` 返回 429 `limit_concurrency` | `dualHandler` 中：GET/DELETE 与 `2026-07-28 subscriptions/listen`（按 body probe 识别现代版本）使用独立 `sseSem`（容量 256，超限 429 `reason=limit_sse_streams`），不再占用 POST 并发信号量；其余 POST 仍受 `server.max_concurrent_requests` 限制 | 新增 `tests/security_regression_test.go::TestGetSSEStreamsDoNotBlockPostConcurrency`（两条 GET 流存在时 POST tools/list 仍 200 返回工具） |

### P2

| ID | 问题 | 修复 | 回归测试 |
|---|---|---|---|
| SEC-4 | SSRF 未封禁 TEST-NET-1/2/3、192.88.99.0/24、fec0::/10、NAT64 64:ff9b::/96 等保留/转换网段 | `internal/transport/ssrf.go` `alwaysBlockedPrefixes` 追加 `192.0.2.0/24`、`198.51.100.0/24`、`203.0.113.0/24`、`192.88.99.0/24`、`fec0::/10`、`64:ff9b::/96`、`64:ff9b:1::/48`；`security.md` 同步 | `internal/transport/ssrf_test.go::TestCheckAddr` 增加上述地址断言（默认与 `allow_private` 均拒绝） |
| SEC-5 | 工具 `Title`/`Annotations`/`Icons`/`Meta` 无大小上限，恶意上游可放大内存与下游响应 | `internal/registry/registry.go::SetTools`：`Title` 截断至 `max_description_bytes`；`Annotations` 序列化 > `max_description_bytes*4` 丢弃；`Icons` 最多 16 个且源+MIME 总计 ≤64 KiB；`Meta` 仅保留 `anthropic/alwaysLoad`/`antigravity/alwaysLoad` 布尔键 | 新增 `internal/registry/registry_test.go::TestMetadataBounds` |
| SEC-6 | `security.md` `allow_tools: []` 语义与实现相反 | 文档改为“省略取默认 `["*"]`，显式 `[]` 表示不允许任何工具”，与 configuration/README/实现一致 | — |
| SEC-7 | `/readyz` 返回 `critical_unready` 上游名（security.md 原写“仅状态与计数”）；SDK logger 输出 `session_id` 字段 | 1) security.md 明确 `/readyz` 可含 critical 上游名列表（不含配置细节/地址/错误）；2) `observability.NewSDKLogger` 过滤 `session_id`/`session` 属性，server 与 upstream 传递给 go-sdk 的 Logger 改用该 logger；测试输出/日志不再出现 session_id | 既有 `TestLogsRedactSecrets` 保持；日志人工核对无 session_id |

### 审计提及的加固/未验证项处理

- `${FILE:...}` 读取：`internal/config/load.go::readRefFile` 改为 `os.Open` + `f.Stat` + `io.LimitReader(max+1)`，对 `/proc` 等 `size=0` 伪文件也强制 64 KiB 上限，减少 TOCTOU/无界读取风险。
- 上游 JSON 响应体：`internal/transport/upstream.go` 对 `application/json` 响应加 64 MiB 上限（+1 off-by-one 修正），SSE 事件由 SDK `MaxEventSize=8 MiB` 限制；并设置 `MaxResponseHeaderBytes=1 MiB`。
- 未在本轮构造的极端场景（上游 stdin 背压阻塞、并发 cancel 共享上游）：保留在“未执行/局限”披露，不宣称已验证。

## 修复后复审（独立安全子代理 resume，2026-12-30）

- 实测：`go test -race -count=1 ./tests -run 'TestLegacySessionInvalidated|TestGetSSEStreams'` PASS；`go vet ./...` 通过；`go test -race -count=1 ./internal/... ./tests/` 全部通过无竞态；`TestTreeEmptyEnvDoesNotInherit`、`TestCheckAddr`/SSRF、`TestMetadataBounds` 通过。
- 逐项：SEC-1 ✅（旧会话 404 + currentRequestContext fail-closed）；SEC-2 ✅（空 env 不继承）；SEC-3 ✅（GET/DELETE/subscriptions/listen 走 sseSem 256）；SEC-4 ✅（保留网段拦截）；SEC-5 ✅（元数据边界）；SEC-6 ✅（文档一致）；SEC-7 ✅（SDK logger 去除 session_id；/readyz 文档对齐；metrics 无认证仅回环）。
- 复审附加 P2 硬化建议（已顺手修复）：Meta 白名单值限定为 bool；Icons 字节统计改为对整体 icon JSON 序列化计长（≤64KiB 总量/≤16 个）。
- 复审结论：**可发布**（无新增 P0/P1）。

## 结论

初始 P0/P1 全部修复并有回归测试；P2 已修复/文档对齐；无未闭环 P0。可发布（残留限制见 README 安全注意事项与 `verify-report.md` 未执行项）。
