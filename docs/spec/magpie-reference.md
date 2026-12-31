# magpie 参考实现分析

状态：阶段 4 已实现版（2026-12-30 更新）
调研日期：2026-12-30
调研对象：[`yetone/magpie`](https://github.com/yetone/magpie)，`main` 分支提交 `c5a2a5633718896e02cb6cf312ad4ef825cf29bb`（2026-12-30T10:57:41Z）
许可证：MIT License，Copyright (c) 2026 yetone（已核对仓库 `LICENSE` 原文）

> 说明：本文件只记录设计思路借鉴与剔除清单，**mcp-hub 不复制 magpie 源码**。若后续阶段出现任何直接复用（函数级或片段级），必须先在本文件与 `docs/ATTRIBUTION.md` 中登记文件位置、许可证与版权声明。

## 1. 调研方法

1. 通过 GitHub API 获取仓库源码归档并解包到临时目录，静态阅读 Go 源码（未执行 magpie 二进制）。
2. 围绕任务书第 13 节列出的方向定位实现：
   - MCP Router / Hub 入口：`internal/gateway/hub_mcp.go`
   - 按需工具暴露：`internal/gateway/hub_ondemand.go`
   - 工具命名辅助：`internal/gateway/tools_mcp.go`
   - 上游进程/连接管理：`internal/library/mcp_hub.go`
   - 上游启动与健康检查：`internal/library/mcp_check.go`
   - 进程树清理：`internal/proc/tree.go`
3. 只读核对行号以源码文件为准（行号仅供复核，提交变更后可能漂移）。

## 2. 借鉴清单

| # | 主题 | magpie 实现位置（提交 `c5a2a56`） | 借鉴到的设计思路 | mcp-hub 的再设计（与 magpie 的差异） | 是否直接复用代码 |
|---|---|---|---|---|---|
| 1 | 单一 MCP Hub 入口 | `internal/gateway/hub_mcp.go:677`（`hubMCP`）、`:1136`（`hubMCPCall`） | 把多个上游服务器聚合成一个 MCP Server，对外只暴露一个入口 | 使用官方 `modelcontextprotocol/go-sdk` 实现对外 MCP Server，并同时支持 2026-07-28 无状态与旧版有状态会话；magpie 为手写 JSON-RPC over HTTP 实现 | 否 |
| 2 | 工具命名 `<server>__<tool>` | `hub_mcp.go:712`（`hubSep`）、`:716`（`hubNamed`）；`hub_ondemand.go:335`（`HubToolName`）；`tools_mcp.go:121`（`unsafeToolChars`）、`:152`（`cutName`）、`:170`（`givenNames.free`） | `__` 分隔、非法字符替换为 `-`、限制 64 字节（兼容部分客户端上限）、重名追加 `_2`/`_3` | 名称规则写入 `api-contract.md`：server 名在配置阶段先校验；暴露名截断到 64 字节并保留 `server__` 前缀；碰撞后缀确定化；保留名 `find_tools`/`call_tool` 不含 `__`，与上游工具名空间天然分离；反向映射使用显式表而不是解析字符串 | 否 |
| 3 | 按需工具折叠 | `hub_ondemand.go:279`（`hubFindSay`）、`:289`（`hubOnDemandSpecs`）、`:790`（`hubFind`）、`:827`（`hubCallArgs`）、`:899`（`hubCallByName`）；阈值常量在 `hub_ondemand.go` 顶部 `hubOnDemandOver = 10`；`hubFindFull=5`、`hubFindMore=15` | 可见工具超过阈值时只暴露 `find_tools` + `call_tool`；`find_tools` 描述的由来说明工具集合；`call_tool` 校验名称并给出近似建议 | 遵循任务书建议契约，`call_tool` 的规范参数为 `{server, tool, arguments}`（同时兼容 `{name, arguments}`，二者不可混用）；`find_tools` 增加 cursor 分页与 `limit`（无 `top_k` 字段）；折叠开启时直接调用被折叠工具按未暴露处理（拒绝），不像 magpie 在 `hubToolNamed`（`:1288`）里回退允许未列出工具 | 否 |
| 4 | 工具搜索与纠错 | `hub_ondemand.go:372-643`（分词/停用词/词干/匹配评分 `hubMatchOf`/`clears`/`score`/`hubMatches`）、`:652-703`（`hubNear`） | 名称与描述加权匹配、要求 2/3 关键词命中、非 ASCII 文本特殊处理、错误名称给出近似候选；查询截断上限防止 DoS（`hubQueryMax=2048`、`hubKeysMost=64`、`hubNameMax=256`） | 独立实现确定性评分函数并写入契约；保留“模糊匹配只返回候选、绝不自动选择或修正后执行”的红线；查询长度/词数上限保留 | 否 |
| 5 | `_meta` 常驻工具 | `hub_ondemand.go:315-334`：`anthropic/alwaysLoad`、`antigravity/alwaysLoad` 与 `hubAlwaysLoaded` | 上游可通过私有 `_meta` 标记始终暴露的工具 | MCP 2026-07-28 规范没有 `alwaysLoad` 标准字段；mcp-hub 以 Profile 的 `always_load` 配置为主要机制，私有 `_meta` 仅在显式配置 `tools.always_load_vendor_meta: true` 时才作为补充，并在文档中标注为厂商扩展 | 否 |
| 6 | 上游进程池与空闲回收 | `internal/library/mcp_hub.go:832-856`（`hubPool`/`hubPrune`）、`:902-1110`（`backend` 结构、`connect`/`start`/`use`/`done`/`stop`）、`:80` 附近 `hubIdle = 10m` | 每个上游按需启动、初始化去重（`ready` chan）、引用计数、空闲 10 分钟回收、`KeepAlive` 例外、上游编辑后换 key 重启、工具列表缓存与单飞刷新（`:1088-1167`） | 改造为通用实例键：对最终运行配置（transport/command 绝对路径/args/cwd/解析后的 env 摘要/运行用户/isolation 等）取哈希，跨上游同一配置可复用；magpie 按 `Server` 名称做池键且复用键只含配置差异（`:858` `hubKey`）；mcp-hub 增加全局 `max_processes` + 空闲 LRU 驱逐 + 在途排空，空闲时间默认 10 分钟可配置 | 否 |
| 7 | 传输适配 | `internal/library/mcp_hub.go:1298`（`dialHub`）、`:1543`（`dialStdio`）、`:1602`（`dialSSE`）、`:1700`（`dialHTTP`）、`:1368-1535`（waiter/`streamConn`） | 为 stdio / SSE / Streamable HTTP 分别实现连接与请求关联；SSE 需处理 `endpoint` 事件；HTTP 处理 session 失效重建（`:1721+`） | mcp-hub 使用 go-sdk 的 `StreamableClientTransport`、`SSEClientTransport`；仅自定义 stdio `mcp.Transport`（借用 `jsonrpc.EncodeMessage/DecodeMessage` 编解码）以支持进程组、优雅终止和 stderr 隔离。magpie 自写的 JSON-RPC 解析与 waiter 不借鉴 | 否 |
| 8 | 进程树/进程组清理 | `internal/proc/tree.go`（`StartTree`/`Wait`/`Kill`/`Stop`） | 子进程放入独立进程组，先温和终止再强杀，`Wait` 后清理残留子树 | mcp-hub 在 POSIX 用 `Setpgid` + `kill(-pgid, SIGTERM)` → 宽限期（默认 5s）→ `SIGKILL`，并用自有 `os.Pipe` 读取 stdout（避免 `StdoutPipe`+`Wait` 丢最后响应竞态，magpie `mcp_check.go:929-934` 注释 #5652 记录过同类问题）；Windows 使用 Job Object 管理进程树 | 否 |
| 9 | 工具列表缓存与变更通知 | `internal/library/mcp_hub.go:1088-1167`（单飞 `tools`）、`:1474-1489`（`notifications/tools/list_changed` 处理）、`:1179-1204`（全量分页 `listAll`） | 同一上游并发 `tools/list` 合并为一次请求；监听上游 `list_changed` 并失效缓存；分页上限 `maxToolPages` | mcp-hub 用 `ClientOptions.ToolListChangedHandler` 驱动注册表失效，配合 TTL 缓存与重连后重新发现；向所有受影响的 Profile 下游扇出变更；上游重列失败时保留上次成功列表并标记 stale，单上游故障不影响其他上游 | 否 |
| 10 | 调用路径上的权限复核 | `internal/gateway/hub_mcp.go:1350-1453`（`hubMCPRun`，先 `MCPAllows` 再执行）、`hub_mcp.go:240-330`（`HubVisitor`） | 无论工具通过 `tools/call` 还是 `call_tool` 找到，最终执行前都再次检查权限 | mcp-hub 权限模型为 Token→Profile（上游/工具 allow/deny、折叠、并发限制），检查写入最终调用路径；错误统一，不泄漏未授权工具是否存在；不引入 magpie 的 gateway key/账号/模型额度语义 | 否 |
| 11 | 环境变量处理 | `internal/library/mcp_check.go:854-948`（`startServer`，直接 `cmd.Env = os.Environ()` 再叠加/展开变量，`:859` `expandAll`） | 支持 `env` 中 `${NAME}` 变量引用（我们需要更安全的引用机制） | **反面参考**：mcp-hub 禁止无条件继承 `os.Environ()`，默认白名单（`PATH`/`HOME`/`LANG` 等），额外继承需显式 `env_allow`；敏感值支持 `${ENV:NAME}` / `${FILE:path}`，解析结果不落日志，仅以哈希进入实例键 | 否 |
| 12 | 工具名冲突与截断工具函数 | `internal/gateway/tools_mcp.go:152-190` | UTF-8 安全截断、重名后缀 `_2` 起、名称有界 | 独立实现相同语义（写入契约与测试），不复制函数 | 否 |

## 3. 明确剔除/不借鉴的功能

以下 magpie 功能与任务书第 0.2 节非目标冲突，或超出 mcp-hub 范围，全部剔除：

| 类别 | magpie 相关位置/目录 | 处理 |
|---|---|---|
| LLM 路由、Provider 池、模型选择 | `internal/provider`、`internal/gateway` 的 LLM relay、`internal/catalog`、`internal/budget`、`internal/gwbudget` | 不引入；mcp-hub 不解析/转发任何 LLM API |
| Token 计费、订阅、额度池 | `internal/access`、`internal/budget`、`internal/usage`、`provider/planquota.go` | 不引入；mcp-hub 的 Token 只做认证与 Profile 绑定 |
| Agent 配置文件自动发现/修改/同步（`syncMCP` 类） | `internal/agent`、`internal/agentplug`、`internal/library` 的 agent 配置同步、`internal/claudecode`/`codexcat`/`opencode*` 等 | 不引入；mcp-hub 只提供标准 MCP HTTP 入口，不改写任何客户端配置 |
| GUI / Web 管理台 / TUI / 桌面集成 | `internal/gui`、`site`、`internal/cli` 的交互界面、桌面相关目录 | 不引入；仅提供 CLI 与配置文件 |
| 自有 MCP 服务器与业务工具 | `internal/gateway/memory_mcp.go`、`image_mcp.go`、`browser.go`、`mailbox_mcp.go`、`read_video_mcp.go`、`search_mcp.go`、`hub_code.go`（`run_code`）、`tools_mcp.go`（插件工具） | 不引入；mcp-hub 只做上游聚合 |
| Library / 技能 / 提示词 / 远程 hub | `internal/library` 其余部分、`internal/skills`、`internal/davsync`、`internal/backup`、`internal/remote_hub*`、`internal/mcpauth` OAuth 登录 | 不引入；上游凭据只支持配置中的静态 headers/env 引用 |
| 插件宿主与代码执行 | `internal/plugin`、`internal/pluginrt`、`internal/coderun`、`internal/fasttools` | 不引入；不提供本地代码执行能力 |
| 多平台树杀/Windows 细节 | `internal/proc/*windows*`、WSL 集成 | Linux/POSIX 进程组与 Windows Job Object 分别实现；WSL 集成不引入 |
| 浏览器插件/扩展/代理商适配 | `internal/browserext`、`internal/browsermcp`、`internal/agentenv` 等 | 不引入 |

## 4. 许可证与复用声明

1. magpie 采用 MIT License（Copyright (c) 2026 yetone）。MIT 允许使用、修改、分发，但复制代码时须保留版权声明与许可声明。
2. **当前设计阶段没有复制任何 magpie 代码。** mcp-hub 仅借鉴公开可见的设计思路、协议契约形态与命名规则，并加入自己的改造（见第 2 节）。
3. 若实现阶段发现必须复用某段代码：须在该源文件头部注明来源文件与提交、保留 MIT 版权声明，并更新 `docs/ATTRIBUTION.md`，否则不得合入。
4. mcp-hub 自身计划采用 MIT License（见任务书第 15 节），LICENSE 文件在阶段 4 交付时补齐。

## 5. 调研局限与后续复核

- 本次为静态源码阅读，未编译/运行 magpie，也未验证其测试；其实现中的行为若与 MCP 规范冲突，以规范和 go-sdk 为准。
- magpie 迭代很快（本次提交即调研当日最新 `main`），阶段 2/3 若参考更多细节需重新核对提交号。
- 未逐行阅读大体量文件（如 `internal/library/mcp.go` 2732 行、`internal/library/mcp_check.go` 1838 行）；已阅读与 MCP Router、进程池、启动清理直接相关的片段，足够支撑本阶段设计。
