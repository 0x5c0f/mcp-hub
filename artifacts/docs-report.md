# 独立文档一致性审计报告（修复后）

审计角色：docs-audit（独立上下文子代理，只读）
项目：`/root/Projects/mcp-hub`
初始审计日期：2026-12-30
初始结论：P0×3、P1×8、P2×10；修复后复核通过（见下方逐项状态）。

## 初始发现与修复状态

### P0（已全部修复）

| ID | 初始问题 | 修复 | 状态 |
|---|---|---|---|
| DOC-1 | `README` 链接的 `artifacts/verify-report.md` 与三份审计报告缺失 | 已生成 `artifacts/verify-report.md`、`qa-report.md`、`security-report.md`、`architecture-report.md`、`docs-report.md` | ✅ 已修复 |
| DOC-2 | `security.md` 写 `allow_tools` 空列表等价 `*`，与实现/README/configuration 相反 | 改为“省略取默认 `["*"]`，显式写 `[]` 表示不允许任何工具” | ✅ 已修复 |
| DOC-3 | `configuration.md` 写 `collapse.threshold: 0` 表示继承 | 改为“省略时继承；显式 `0` 表示阈值 0（≥1 个 eligible 即折叠）” | ✅ 已修复 |

### P1（已全部修复）

| ID | 初始问题 | 修复 | 状态 |
|---|---|---|---|
| DOC-4 | 8 份 `docs/spec/*.md` 仍标“阶段 1 设计冻结候选”；acceptance 阶段 1 标“当前” | 全部更新为“阶段 4 已实现版（2026-12-30 更新）”；阶段 1 标“已完成” | ✅ |
| DOC-5 | `api-contract.md` 承诺 `MCP_HUB_LOG_LEVEL` / `MCP_HUB_LOG_FORMAT` 未实现 | 已在 `internal/cli/cli.go` 实现两个环境变量回退（flag 优先），文档保留 | ✅ |
| DOC-6 | 文档称 `/metrics` 无认证时仅回环可访问，实现未限制 | `server.handleMetrics` 在无认证模式下仅允许回环 RemoteAddr，否则 403；文档保持 | ✅ |
| DOC-7 | README 缺“架构概览”章节 | 已新增 `## 架构概览`（分层数据流 + 模块说明 + 文档链接） | ✅ |
| DOC-8 | MRTR 错误文案 protocol.md 与实现/error-codes 不一致 | protocol.md 统一为 `upstream requires client input which is not supported` | ✅ |
| DOC-9 | `api-contract.md` 写 `token hash --stdin`，实现不接受该 flag | 文档改为 `mcp-hub token hash`（从 stdin 读取） | ✅ |
| DOC-10 | `X-Request-Id` 文档写 16 字节 base64url，实现为 8 字节随机→16 位 hex | 文档改为 16 位小写 hex（8 字节随机） | ✅ |
| DOC-11 | 文档写了未实现的 Token≤256/Profile≤64/HTTP 实例≤256 上限、字段名 `honor_vendor_always_load`、`top_k` | 配置校验已实现 Token≤256、Profile≤64、上游条目≤256；修正字段名 `tools.always_load_vendor_meta`；说明 `find_tools` 只有 `limit` 无 `top_k`；错误码文档 1006 说明上游条目上限 | ✅ |
| DOC-12 | Docker 构建失败、soak/systemd 证据不足未披露 | soak 已通过 10m1s 并记录；systemd-analyze verify 通过；Docker 构建因网络拉取基础镜像 EOF 失败，已在 `verify-report.md` 与 README/部署说明中如实记录 | ✅ |

### P2（已清理）

| 问题 | 修复 |
|---|---|
| 文档中残留问句/未决编辑稿（`api-contract.md`、`protocol.md`、`configuration.md`、`security.md`、`architecture.md`） | 全部改为确定结论，删除问号编辑残留 |
| `find_tools` 近似匹配文档与代码漂移（权重/阈值/截断） | 按实现更新为：原始工具名 4 / 暴露名 2 / 服务器名 1、`score > 0`、描述截断 160 字节；主匹配权重 3*nameHits+rawHits+descHits、精确 +100 |
| `architecture.md` `health.enabled`、熔断 30s 窗口、middleware 顺序 | 更新为实际：critical 上游启动后台预热；连续失败阈值 5、冷却 30s 起逐次加倍至 5m；中间件顺序 auth 后 body limit/dispatcher |
| `ATTRIBUTION.md` 称 go.mod 含 go-cmp/jwt/tools | 改为仅 `go.sum` 保留（未进入二进制） |
| README 指标 label 缺 `reason` | 补上 `reason` |
| `error-codes.md` 1012 与常量名不一致 | 1012 改为 HTTP 503 `{"status":"not_ready","critical_unready":[...]}`；常量名与 `router.go`（CodeAuthRequired/CodeForbidden/CodeRateLimited/CodeUpstreamDown/CodeResultTooLarge/CodeProcessLimit/CodeUnsupportedCap/CodeRequestTimeout/CodeUpstreamProtocol/CodeNotReady）对齐 |
| `architecture.md` 暴露 `internal/snapshot`、`process_linux.go` 等不存在的文件名 | 更新为实际包（`config.Loaded`）与 `tree_unix.go`/`tree_windows.go` |
| acceptance/protocol “未安装 Go 工具链”过期 | 更新为环境已安装 Go 1.27.5 并运行 SDK 集成测试；govulncheck 已执行、gosec 未安装未执行 |

## 复核确认一致项（保留自初始审计）

- 直接依赖版本与 `go.mod` / `go list -deps ./cmd/mcp-hub` 一致；MIT LICENSE 与 ATTRIBUTION 一致。
- 11 个指标名与 label 维度与 `observability.go` 一致。
- 应用错误码 1003/1004/1005/1006/1007/1010/1011 及 `call_tool` 错误文本映射与 `router.go` 一致。
- configuration.md 默认值与 `load.go` 一致（修正 DOC-3 后）；CLI 子命令、退出码、配置查找顺序、信号与 `cli.go` 一致；`examples/config.yaml check-config` 返回 ok。
- README 已如实披露不支持能力与已知限制；交付模板/脚本/示例文件均存在。

## 结论

初始 P0/P1 全部闭环；残留 P2 均已修正；文档与实现一致。**通过**。
