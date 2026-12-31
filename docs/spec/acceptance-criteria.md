# 验收标准、测试策略与子代理验收契约

状态：阶段 4 已实现版（2026-12-30 更新）
更新日期：2026-12-30
依据：任务书 §11（多角色子代理开发与独立验收）、§12（测试与验收门禁）、§14（分阶段开发与交付）、§15（最终交付）

## 1. 验收原则（硬性）

1. 主实现 Agent 不得充当最终验收官；QA、Security、Architecture 必须由**独立上下文的子代理**执行（本环境使用 `Agent` 工具启动 `qa-functional`、`security-audit`、`architect`、`docs-audit`/`devops-audit` 等独立 agent；若某角色无对应类型，用 `general-purpose` 独立上下文并只读，报告注明）。
2. 若宿主环境不支持原生子代理，必须使用独立工作区/独立会话模拟并在报告中明确标注降级，不得伪装成真正独立审计。
3. Builder 不得修改验收门禁脚本/断言、不得替 Tester 编写最终断言、不得修改已冻结 API 契约、不得降低测试标准。
4. 禁止伪造测试/审计/构建结果；未执行的工具/项目如实记录原因。
5. 敏感信息泄漏测试只报告泄漏数量与位置，不在普通日志或测试报告中输出真实敏感值。
6. 问题分级：P0（阻断发布）、P1（高危/主要功能缺陷）、P2（一般/改进）。任意 P0 未清零不得宣告完成；未解决 P1 必须披露。修复最多三轮（审计→修复→重跑受影响模块与回归→复审）；三轮后仍存在 P0/P1 则项目状态为“未通过”，写入 `artifacts/verify-report.md` 并停止。
7. 每个阶段结束提供：实际完成情况、验证结果（命令+退出码+输出摘要）、遗留问题、下一阶段计划。

## 2. 阶段门禁

| 阶段 | 交付 | 门禁 |
|---|---|---|
| 阶段 1（已完成） | `docs/spec/*` 8 份 + `docs/ATTRIBUTION.md` + `docs/spec/magpie-reference.md` | 设计内部一致性自检通过；协议可行性/安全边界/过度设计检查；关键风险与未决问题清单；**停止等待用户确认**，不写 Go 业务代码 |
| 阶段 2 | Go MVP：MCP Server（双 era）、三种上游 transport、上游管理器、stdio 进程池、注册表/聚合/命名/折叠、`find_tools`/`call_tool`、Token/Profile、基础权限、基础超时、优雅停机 | 单元+集成测试通过；`gofmt -l .` 空；`go vet ./...` 通过；`go test -race -count=1 ./...` 通过；不依赖阶段 3 功能 |
| 阶段 3 | 熔断、重连、SSRF 防护、日志脱敏、热重载、Prometheus、健康检查、资源限制、Docker、systemd 模板、部署说明；Resources/Prompts 按阶段 1 冻结范围（首版不实现，不声明能力，统一拒绝 -32601） | 阶段 2 门禁 + 热重载/熔断/SSRF/脱敏测试；配置校验测试；部署模板冒烟 |
| 阶段 4 | 独立 QA / Security / Architecture 审计、验收矩阵、修复闭环（≤3 轮）、`artifacts/verify-report.md`、README、LICENSE、配置示例、Dockerfile、systemd 模板、构建脚本 | 第 4 节全部门禁通过；P0=0；P1 已披露或清零；报告含原始命令与退出码 |

> 阶段 1 结束后不得自行进入阶段 2，需用户确认（用户已授权我们自行判定后续决策，但阶段顺序仍按任务书执行：本轮完成阶段 1 文档并停下；阶段 2 的开工前需按用户授权继续时再推进，或由用户确认）。

## 3. 测试策略分层

1. **单元测试**（纯函数优先）：配置解析/校验、敏感引用、工具命名（清洗/截断/冲突/确定性）、折叠判定、Profile 可见性、搜索评分/近似、cursor 编解码、错误映射、状态机转换、熔断器状态转换、SSRF IP 判定（表驱动，含 IPv4/IPv6 映射/zone/十进制等形式）、实例键计算稳定性（相同配置复用、不同 env/cwd/scope 不复用）、日志脱敏、Token 哈希/常量时间比较。
2. **集成测试**（进程内 + 真实上游）：用 Go 编写的 Mock MCP 上游（stdio 可执行 mock 通过 `go test` 构建为测试二进制或 shell 驱动；HTTP/SSE 用 httptest + SDK 搭的 mock 上游）覆盖：
   - SDK Server/Client 双 era 组合：2026-07-28 stateless 与 2025-11-25 有状态（initialize/GET/DELETE/session 超时/Token 绑定）。
   - 上游三种 transport：stdio（正常/慢启动/并发初始化去重/多下游共享/取消不串扰/空闲回收/进程退出重连）、streamable_http（JSON 响应、SSE 响应、会话 404 重建、x-mcp-header）、sse（endpoint 事件、同源校验、断流）。
   - 工具聚合：命名冲突、折叠阈值边界（=threshold 不折叠，>threshold 折叠）、always_load、`find_tools` 分页/Top-K/空查询/无命中建议/中英文查询/不自动执行、`call_tool` 两种参数形态/参数校验/权限复核/结果过大/固定错误文本。
   - 权限：无 Token、无效 Token、禁用 Token、跨 Profile 调用、未授权工具、折叠隐藏后直接调用、`call_tool` 越权、`find_tools` 不泄漏不可见工具、Profile 裁剪后 `tools/list`。
   - 热重载：合法/非法配置、原子替换、删除上游后新请求拒绝、在途请求排空、Profile 权限撤销下一请求生效、Token 撤销、auth-drain、无重复子进程、无配置与索引不一致。
   - 熔断/超时：阈值、Open 快速失败 1004、冷却 Half-Open 探针、成功恢复 Closed、超时 1010、不重试 `tools/call`（除 SDK CodeHeaderMismatch 协议例外需专门用例验证）。
3. **黑盒 E2E**（编译后的真实二进制）：MCP initialize（分别 2026-07-28 与 2025-11-25）→ tools/list → tools/call → /healthz → /readyz → /metrics → SIGTERM 优雅退出；stdio 上游用 mock 二进制；HTTP 上游用 mock 服务；`check-config`、`token generate` 冒烟。
4. **异常/恶意 Mock 上游矩阵**（任务书 §12.2 全覆盖，逐项列在 `acceptance-criteria.md` 第 5 节并在测试代码中有对应用例）：
   - stdio：慢启动、初始化失败、stdout 脏数据、stderr 大量输出、提前崩溃、忽略 SIGTERM（必须 SIGKILL）、需 SIGKILL、孙进程残留（进程组清理）、并发初始化、并发请求、请求取消、多客户端同时使用同一进程。
   - HTTP：429、500、连接超时、请求超时、响应断流、SSE 异常关闭、非法 Origin、非法协议版本、Session 异常、SSRF 靶标拦截（127.0.0.1/私网/169.254.169.254/IPv6 映射/公网域名解析到私网）、重定向绕过（到私网/跨 source 降级/userinfo）、DNS 解析变化（可注入 resolver 轮换）、超大响应、`allow_private` 放行与元数据始终拦截。
   - 权限：无 Token、无效 Token、已撤销（热重载删除/禁用）Token、跨 Profile、工具未授权、工具隐藏后直接调用、折叠工具绕过权限（call_tool 尝试 target 越权）、高危工具越权。
5. **Soak / Leak Test**（任务书 §12.4）：大量启动关闭、空闲回收、异常退出、并发请求、连接断开、热重载、网关优雅关闭；观察子进程数、进程组数、FD 数、goroutine 数（`runtime.NumGoroutine`/pprof 可选）、内存、HTTP 连接数；给出执行时长、规模、初始值、最终值、异常情况；持续时间不少于 10 分钟且规模可复现，不凭短测宣称无泄漏。
6. **部署冒烟**：真实二进制（非 `go run`）按 §12.5 流程；`CGO_ENABLED=0` 构建 `linux/amd64` 与 `linux/arm64` 验证；systemd 模板 `ExecStart=... serve` 语法检查（systemd-analyze verify 若可用）；Dockerfile 构建若环境有 docker 则执行并记录，无则标注未执行。

## 4. 静态检查与竞态门禁（任务书 §12.1）

每次阶段交付前必须执行并记录原始输出/退出码：

```
gofmt -l .
go vet ./...
go test -race -count=1 ./...
```

- `gofmt -l .` 必须为空；若不为空视为失败。
- 环境可用时执行 `govulncheck ./...` 或 `gosec ./...`（优先 govulncheck）。验收环境已执行 `govulncheck ./...`（0 个被调用漏洞）；`gosec` 未安装、未执行，已在 `artifacts/verify-report.md` 如实记录。
- 额外建议：`go build -trimpath -ldflags "-s -w -X main.version=..." ./cmd/mcp-hub` 交叉编译 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64|arm64`。
- Go 工具链要求：SDK v1.9.1 `go.mod` 要求 `go 1.25.0`，工程 `go.mod` 使用 `go 1.25.0`。实现/验收环境已安装 Go 1.27.5（`go version` 见 `artifacts/verify-report.md`）；阶段 2 起已实际运行 SDK 集成测试。`govulncheck` 已在验收环境安装并执行（gosec 未安装、未执行）。

## 5. 异常 Mock 上游矩阵明细（每项对应测试名与预期）

| 类别 | 用例 | 预期 |
|---|---|---|
| stdio | 慢启动（>startup_timeout 与 <startup_timeout 两档） | 超时 → 1004/Failed；未超时 → Ready |
| stdio | 初始化返回 JSON-RPC error | Failed，错误码 1011/1004；其他上游正常 |
| stdio | stdout 输出非 JSON 脏数据 | 不跳过；上游标记协议错误（1011/1004），进程终止，其他上游不受影响 |
| stdio | stderr 大量输出 | 不阻塞、不 OOM（环形缓冲上限）、不转发客户端、日志采样限速 |
| stdio | 启动后立即退出 | Failed，`tools/call` 1004；无 goroutine 泄漏 |
| stdio | 忽略 SIGTERM | 宽限期后 SIGKILL 清理，进程与进程组消失 |
| stdio | 启动子进程（孙进程） | 结束时整个进程组被清理，无残留（`kill(-pgid,0)` 检测） |
| stdio | 并发初始化 | 仅启动 1 个进程（计数断言）；其余请求等待并复用 |
| stdio | 并发请求 | 正确按 ID 关联，无串响应 |
| stdio | 下游取消（2026-07-28 断流 / 旧版 notifications/cancelled） | 仅目标上游调用取消；同进程其他并发调用完成；无未读响应堆积 |
| stdio | 多客户端共用同进程 | 各自响应互不串扰；各自权限生效 |
| stdio | 空闲回收 → 再次调用 | 进程在 idle_timeout 后退出；再次调用重新启动；`keep_alive` 不回收 |
| stdio | 超过 max_processes | 驱逐 LRU 空闲实例或返回 1006；计数不超限 |
| HTTP | 429 / 500 | 视为上游基础设施错误（工具调用返回 1011/1004；列表刷新失败用缓存/Degraded）；不重试 tools/call |
| HTTP | 连接超时 / 请求超时 | 1010 / 1004；ctx 取消正确传播 |
| HTTP | 响应断流 / SSE 异常关闭 | 在途调用失败（不重放）；会话重建；状态机恢复 |
| HTTP | 非法 Origin / Host | 403，不进入 MCP handler |
| HTTP | 非法协议版本 | 400 + `-32022` unsupported 或旧版错误（按版本） |
| HTTP | Session 异常（无效/过期/他人会话） | SDK：404/403；Token 不匹配 403；无跨会话数据 |
| HTTP | SSRF 靶标（127.0.0.1、10/172/192、169.254.169.254、fd00:ec2::254、::ffff:127.0.0.1、0.0.0.0、组播） | 默认全部 1004/1011 拒绝且不发包；`allow_private` 仅放行私网+回环，元数据仍拒绝 |
| HTTP | 重定向到私网 / https→http / 超跳数 / userinfo | 拒绝，错误码 1004/1011，审计日志显示 SSRF 拦截原因 |
| HTTP | DNS 解析变化（可注入 resolver 先公网后私网） | 每次拨号都校验并固定 IP；解析到私网即拒绝（防 rebinding） |
| HTTP | 超大响应 | 结果超过 `max_call_result_bytes` → 1005；`tools/list` 超大 schema/工具数受上限截断 |
| 权限 | 无/无效/禁用/已删除 Token | 401 `unauthorized`，无 Token 存在性差异（消息/时序按设计，状态一致） |
| 权限 | 跨 Profile 调用 | `-32602 unknown tool`（不可见=不存在）；日志 `denied` |
| 权限 | 工具未授权 | 同上 |
| 权限 | 工具隐藏后直接调用（折叠） | `-32602 unknown tool`（内部 `collapsed_hidden`） |
| 权限 | `call_tool` 指向未授权/不存在工具 | Tool 结果 `isError:true` 文本 `tool not found or not permitted`，无差异 |
| 权限 | 高危工具越权（代码执行类 mock） | 不经 Profile 允许绝不可见不可调；折叠/搜索不绕过 |
| 配置 | 非法 YAML/未知字段/缺 version/非法引用/非回环无鉴权 | `check-config` 退出 2；`serve` 拒绝启动；热重载失败保留旧配置 |
| 日志 | 敏感信息泄漏扫描（日志/指标/错误响应/`/readyz`） | Token 明文/哈希、Authorization、env 值、工具参数/响应体不出现；报告只给数量与位置 |
| 资源 | 竞态/泄漏 | `go test -race` 零报告；Soak 后 goroutine/FD/进程数不持续单向增长 |

## 6. 子代理角色契约（任务书 §11）

### 6.1 Builder（主实现 Agent）

- 只读取冻结后的 `docs/spec/*` 与 `docs/ATTRIBUTION.md`；按规格实现并编写基础单元测试。
- 不得修改验收门禁脚本、不得替 Tester 编写最终断言、不得擅自修改冻结契约、不得通过降低测试标准掩盖问题。
- 修复审计发现的 P0/P1，记录每轮改动文件与测试结果。

### 6.2 QA / Adversarial Tester（独立上下文子代理）

- 输入：`docs/spec/*`、`docs/ATTRIBUTION.md`、`/mcp` HTTP 契约、配置 Schema、CLI 契约、错误码；**不依赖内部实现细节**（可读源码仅用于定位复现，但断言以契约为准）。
- 独立编写：Mock 上游（至少 stdio 与 HTTP/SSE 各一）、单元/集成/MCP 协议/黑盒 E2E/异常场景测试，放在 `tests/`（与 `internal/` 分离，避免 Builder 改动影响）或独立测试包。
- 重点验证任务书 §11.2 列举项：请求响应关联、多客户端并发、跨 Profile 隔离、工具折叠、上游异常、热重载、请求取消、进程生命周期。
- 输出：`artifacts/qa-report.md`（命令、退出码、失败清单、覆盖面、未执行项）。

### 6.3 Security & Boundary Auditor（独立只读子代理）

- 审计任务书 §11.3 全项：Token 鉴权绕过、Profile 越权、未授权工具暴露、SSRF、DNS Rebinding、HTTP 重定向绕过、环境变量泄漏、路径穿越（配置引用 FILE 路径、cwd、stdio 参数不要求 shell 注入点）、日志敏感信息泄漏、请求体资源耗尽、恶意工具描述/参数 Schema、热重载竞态、跨会话数据泄漏、子进程逃逸、请求取消导致其他请求中断。
- 每项必须提供**可复现证据**（命令、请求、响应/日志位置），不只理论风险。
- 输出：`artifacts/security-report.md`，含 P0/P1/P2 列表与复现步骤；敏感值用占位符。

### 6.4 Architecture & Scope Auditor（独立只读子代理）

- 审计任务书 §11.4 全项：是否引入 LLM 网关/订阅/额度池/syncMCP/GUI、不必要外部依赖、过度设计、goroutine 泄漏、死锁、资源泄漏、模块耦合、协议违反、许可证（MIT 合规、`docs/ATTRIBUTION.md` 完整）、范围是否未经允许扩大。
- 输出：`artifacts/architecture-report.md`。

### 6.5 审计闭环与报告

- `artifacts/verify-report.md` 汇总：测试环境（OS、Go 版本、构建参数）、原始执行命令、退出码、关键原始输出、测试摘要、失败项目、未执行项目及原因、四个子代理审计结论、三轮修复闭环记录（问题 ID→级别→修复提交/文件→回归结果）、最终状态（通过/未通过）。
- 审计轮次上限 3；每轮只对受影响模块+回归集重跑后复审；已知未解 P1 必须显式披露。

## 7. 文档与交付验收（阶段 4）

- README.md：项目定位、核心功能、架构概览、环境要求（Go ≥1.25、Linux、`CGO_ENABLED=0`）、安装与构建、配置方式、上游接入示例（stdio/streamable_http/sse）、MCP Client 接入方式（2026-07-28 与旧版）、Token/Profile 使用、工具折叠机制、常见问题、安全注意事项、**当前支持与不支持的能力**（仅 Tools；Resources/Prompts/MRTR 转发/采样/根目录/日志/进度等不支持；2024-11-05 仅随 SDK）。不得宣称未实现/未验证功能可用。
- 交付清单（任务书 §15）：完整 Go 源码、可独立构建静态二进制、完整配置示例、README、架构/协议/安全/部署文档、单元/集成/黑盒测试、子代理审计报告、`artifacts/verify-report.md`、MIT LICENSE、`docs/ATTRIBUTION.md`、Dockerfile、systemd 模板、构建脚本（`scripts/` 或 Makefile）。
- 阶段 4 发布前再次核对上游许可证状态（MCP 规范/go-sdk MIT→Apache-2.0 过渡）并更新 `THIRD_PARTY_NOTICES`（若有）。

## 8. 阶段 1 设计自检清单（历史记录，阶段 4 最终验证见 artifacts/verify-report.md）

| 检查项 | 结果 |
|---|---|
| 设计内部一致性（配置字段 ↔ 协议 ↔ 安全 ↔ 错误码 ↔ 契约） | 已逐项对照，字段名/错误码/路径统一（详见本轮自检记录） |
| 协议支持可行性（以规范 2026-07-28 + SDK v1.9.1 源码为依据） | 双 era 门面、Stateless 必选、上游 Connect 回退、subscriptions/listen 均核对源码；未运行 SDK 测试（环境无 Go）标注为阶段 2 验证项 |
| 安全边界检查（任务书 §5/§6/§10 全项） | 已覆盖并在 `security.md` 标注已知限制（旧版 GET SSE 撤销窗口、无代理/OAuth 等） |
| 过度设计检查 | 模块化单体、仅 3 个直接第三方依赖（go-sdk/jsonschema-go/yaml.v3）+ 阶段 3 Prometheus；无 CLI/配置框架；纯函数分层；ADR 记录被否决方案 |
| 关键风险与未决问题 | 见对话最终报告（1–3 个待用户问题 + 阶段 2 待实测假设清单） |
