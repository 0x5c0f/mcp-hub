# 独立架构与范围审计报告（修复后）

审计角色：architect（独立上下文子代理，只读）
项目：`/root/Projects/mcp-hub`
初始审计日期：2026-12-30
初始结论：P0×1、P1×2、P2×7；修复后复审（见末尾）。

## 初始发现与修复闭环

| ID | 级别 | 问题 | 修复 | 状态 |
|---|---|---|---|---|
| ARCH-1 | P0 | `artifacts/verify-report.md` 与 qa/security/architecture 报告缺失，README 悬空引用 | 已生成 `artifacts/verify-report.md`、`qa-report.md`、`security-report.md`、`architecture-report.md`、`docs-report.md`；README 链接有效 | ✅ |
| ARCH-2 | P1 | `Instance.spec` 可变策略字段在 `updatePolicy` 锁内写、多处锁外读（潜在 data race） | 所有可变策略字段（StartupTimeout/ListTimeout/MaxTools/Vals/sem）改为锁内快照 getter（`startupTimeout/listTimeout/maxTools/values/semaphore`）；`publishTools` 锁内读取 limits；`initialize/refresh/onToolListChanged` 使用快照值；新增 `tests/reload_race_test.go::TestConcurrentReloadAndCalls`（6 worker 并发 list/call + 30 次 reload，`-race` 通过） | ✅ |
| ARCH-3 | P1 | `drainAndStop` 按 `inst.key` 直接删除，可能误删热重载后同 key 新实例导致进程泄漏 | 改为 `if m.instances[inst.key] == inst { delete(...) }` | ✅ |
| ARCH-4 | P1 | soak/systemd/docker 证据不足且未披露 | 10m1s soak 已通过并输出 `SOAK SUMMARY`（iterations=25973, goroutines 21→21, fds 16→16）；最终代码再次 10m soak 结果见 verify-report；`systemd-analyze verify` 退出 0（空输出）；Docker 构建因网络拉取基础镜像 EOF 失败，已在 verify-report/README/部署说明如实披露为未执行/环境失败 | ✅ |
| ARCH-5 | P2 | `magpie-reference.md` 配置键名 `honor_vendor_always_load` 与实现不符 | 已改为 `tools.always_load_vendor_meta` | ✅ |
| ARCH-6 | P2 | protocol.md 与 error-codes/router MRTR 文案不一致 | protocol.md 改为 `upstream requires client input which is not supported` | ✅ |
| ARCH-7 | P2 | 参数 Schema 校验每次重复解析、无缓存、与文档“预编译缓存”不符 | `router` 增加按 schema SHA-256 的校验器缓存（上限 4096，超出清空）；节点>10000 或解析失败缓存为 skip；protocol.md §9 按实际更新 | ✅ |
| ARCH-8 | P2 | `max_concurrency` 未覆盖 `tools/list`，与文档不符 | 新增 `listAllSerialized`（在 ensureReady 后取实例信号量）；`CallTool` 信号量移到 ensureReady 之后（避免同容量 1 时初始化自锁）；文档语义保持“所有上游请求串行化” | ✅ |
| ARCH-9 | P2 | 文档仍留设计态措辞/悬空引用（`internal/snapshot`、`process_linux.go`、`health.enabled`、未安装 Go、阶段 1 状态） | 已更新 architecture.md、protocol.md、acceptance-criteria.md、全部 docs/spec 状态行为阶段 4 已实现版 | ✅ |
| ARCH-10 | P2 | ATTRIBUTION 对 go.mod 内容描述失实；死代码（`hasSlot`/`lastUsedAt`/`Manager.Entry`/空循环）；`headersSent` 占位 | ATTRIBUTION 已改为 go.sum 表述；清理死代码与空循环；`rootHandler` 使用 `trackingWriter` 精确判断是否已写响应头，panic 恢复不再二次写头 | ✅ |

## 范围与规范核查（保留自初始审计）

- 未引入非目标功能（LLM/计费/订阅/额度池/syncMCP/GUI/外置 DB/K8s）；4 个直接依赖有明确用途；无循环依赖；协议层完全复用 SDK；双 era 分流/能力声明/缓存提示/`filterResultMeta` 与文档一致；锁序无死锁；指标 label 有界；日志脱敏。MIT LICENSE 与 ATTRIBUTION 完整，无 copyleft；项目内无 magpie 代码复制迹象（本环境未提供 magpie 源，未独立复核其源码）。

## 修复后复审（独立架构子代理 resume，2026-12-30）

- 实测：`gofmt -l .` 空、`go vet ./...` 退出 0、`go test -race -count=1 ./...` 全部通过（含 `TestConcurrentReloadAndCalls`）。
- 逐项：ARCH-2 ✅（spec 读取全部锁内/getter，无残留竞态）；ARCH-3 ✅（条件删除）；ARCH-7 ✅（校验器缓存 SHA-256，发布无竞态）；ARCH-8 ✅（无锁序反转/无死锁）；ARCH-5/6/9/10 ✅；`trackingWriter` ✅；ARCH-1/4 需在 verify-report 与审计报告落盘后闭环（现已补齐）。
- 复审新增 P2（已记录为可接受设计，不阻断）：ARCH-11 校验器缓存超限整表清空（可后续改 LRU/按代际失效）；ARCH-12 `max_concurrency=1` 且调用在途时 init 等 sem 受 startup_timeout 约束（有缓存时 EnsureAll 跳过；已记录限制）。
- 复审结论：**代码层可发布**；文档闭环后判定通过。

## 结论

初始 P0/P1/P2 全部闭环；范围严格符合任务书非目标。**可发布**。
