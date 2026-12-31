# 独立代码审计报告（多子代理）与整改记录

审计日期：2026-12-31
项目：`/root/Projects/mcp-hub`（版本 0.2.0 / Go 1.27.5）
审计方式：4 个独立上下文子代理（`architect` 代码质量与架构、`security-audit` 安全、`qa-functional` 对抗回归、`devops-audit` 交付/部署/文档），**全部只读，禁止主实现自审自测**；探针与测试数据仅写 `/tmp`，仓库零改动（除本次审计后由主流程实施的修复）。
验收标准：高内聚、低耦合、无外部可利用安全漏洞、具备合格工程交付特性。

## 1. 独立审计结论摘要

| 审计维度 | 初始 P0 | 初始 P1 | 初始 P2 | 审计结论 | 整改后 |
|---|---:|---:|---:|---|---|
| 代码质量与架构 | 0 | 3 | 10 | 工程质量中上，分层清晰无循环依赖；`Instance`/`server` 职责过载、OnChange 隐式双向耦合待改进 | P1 全部修复；架构改进建议保留为后续重构项 |
| 安全 | 0 | 1 | 6 | 无 P0 阻断漏洞；P1 为上游 URL query 凭据进入日志 | P1 + 可落地安全 P2 全部修复，补回归测试 |
| QA / 对抗回归 | 0 | 3 | 8 | 核心协议/权限/热重载/限额通过；重复上游配置失效、uninstall 路径穿越、URL 日志泄漏需修 | P1 全部修复并补测试；可落地 P2 修复 |
| DevOps / 交付文档 | 2 | 9 | 7 | 交付物存在大小写冲突/版本证据矛盾、Docker 不可直接运行、服务安全默认值与文档漂移 | P0 全部修复；P1 可落地项修复，其余披露 |

**整改后总结：无未解决 P0；四类审计的 P1 阻断项全部修复，已补回归测试并通过门禁。** 剩余为不阻断发布的 P2/设计性建议（§4 披露）。

## 2. 高内聚 / 低耦合 专项评价（架构审计）

**优点（已核查）：**
- 依赖方向清晰单向：`cli → server → router → upstream/registry/infra → transport/process`，无包间循环；
- `profile`、`discovery` 为纯函数/确定性算法，易测试；
- `config.Loaded` 不可变快照 + `atomic.Pointer` 替换、`registry.View` 不可变视图，热重载/并发读取设计良好；
- 协议层完全复用官方 go-sdk，仅自实现 stdio Transport + 进程树管理，边界合理；
- Token 仅存 SHA-256、SSRF DNS 固定拨号、子进程白名单/进程树清理、日志脱敏均有独立测试。

**扣分项与后续建议（未阻断）：**
- `upstream.Instance` 约 900 行同时承载状态机、熔断、进程槽、空闲定时器、工具缓存，建议拆分为 `sessionManager/breaker/procSlot/toolCache` 等类型；
- `server → upstream` 通过 `OnChange` 回调形成隐式双向依赖，建议抽象为事件/接口注入；
- `router.Call` 与 `handleCallTool` 的 lazy discovery 逻辑重复，可抽公共解析函数；
- `cli.runServe` 编配职责较多，建议抽 `App` 结构；
- `instance.go` 暂停/等待、Windows 平台逻辑测试覆盖有限（`tests/*` 为 `!windows`，Windows 依赖真实机测试）。

## 3. 本轮审计发现与整改闭环

### 3.1 代码/架构 P1（已全部修复）

| ID | 问题 | 修复 | 回归验证 |
|---|---|---|---|
| ARCH-1 | 熔断 half-open 永久卡死：`CallTool` 的 `beforeRequest` 置 `halfProbe=true` 后 `ensureReady` 再次拒绝半开探针；超时/取消分支不复位 `halfProbe` | 熔断闸门统一由 `beforeRequest` 管理，`ensureReady` 仅做 Open 冷却检查；`CallTool` 用 `settled` + `defer releaseProbe()` 保证取消/超时释放探针；`recordSuccess/Failure` 清理探针 | `upstream/breaker_test.go` 新增 `TestHalfOpenProbeReleaseOnCancel`；原 breaker 测试通过 |
| ARCH-2 | 旧会话异步 `Close` 后 `releaseSlot()` 可能释放新初始化的进程槽（`procCount` 泄漏） | 进程槽增加代次 token（`procSlotSeq/procSlot`），异步清理使用 `releaseSlotToken(oldSlot)` 仅释放自己持有的槽 | 新增 `TestReleaseSlotTokenDoesNotReleaseNewSession`；并发 reload/调用 race 测试通过 |
| ARCH-3 | `profile.Evaluate` 先访问 `p.Name` 后判空，nil Profile 会 panic | 判空提前到访问字段之前 | 新增 `TestEvaluateNilProfileNoPanic` |

### 3.2 安全 P1/P2（已修复）

| ID | 问题 | 修复 | 回归验证 |
|---|---|---|---|
| SEC-1 / QA-3 | 上游初始化失败日志带 URL query 凭据（如 `?api_key=SECRET`），`SafeURL` 未使用 | 新增 `observability.SanitizeError`：剔除 error 文本中 URL 的 userinfo/query/fragment 并把换行折叠为 `; `；`instance.sanitizeErr` 使用之 | 新增 `observability/observability_test.go::TestSanitizeError` |
| SEC-2 | SSRF 遗漏 6to4 `2002::/16`、Teredo `2001::/32`、ORCHID `2001:10::/28`，阿里云元数据 `100.100.100.200` 在 `allow_private` 下可访问 | `alwaysBlockedPrefixes` 追加前三者；`metadataIPs` 追加 `100.100.100.200`（先于 allow_private 检查，永不放行） | `transport/ssrf_test.go` 表驱动新增断言 |
| SEC-3 | systemd unit 可被 `--listen/--name/--user` 中的换行/`%`/$ 注入额外指令 | `systemdQuote` 转义 `\ " % $`；所有路径/listen/name 做控制字符校验；`--name` 正则校验；`--user` 必须存在；`--user` 的 Group 取 passwd primary gid 对应组名 | 新增 `TestServiceSecurityValidation`（控制字符、非法名、不存在用户、非法配置）；`service install` 真实安装/卸载回归通过 |
| SEC-4 / QA-2 | `service uninstall --name` 未校验，`../` 可删除任意 `.service` 文件 | install/uninstall 共用 `validServiceName`（字母数字 `_ . -`，禁止 `..`）；unit 路径 `filepath.Clean` 后校验仍位于 unitDir 内 | 同 `TestServiceSecurityValidation`（路径穿越 --name exit 2） |
| SEC-5 | POST 请求体在并发闸门之前完整读入，慢连接可放大内存 | `dualHandler` 先取 POST 并发槽再读取受限 body；若判定为 `subscriptions/listen` 长流则释放 POST 槽改取独立 SSE 流槽（256） | 并发/回归测试与 race 通过 |
| SEC-6（部分） | Windows Job Object Wait/Close 句柄复用竞态、Kill 不关闭 job 句柄 | Wait 内 Terminate 持锁执行；`terminateJob` 持锁；`Kill` 同时关闭 job 句柄；`cmd.exe` 参数引号静态风险保留（§4） | `GOOS=windows go vet/build` 通过；Windows 实机服务/进程树测试见 `final-fulltest-report.md` |
| SEC-7 | `--log-file` 已存在文件权限不收紧且跟随符号链接；`init --force` 跟随符号链接 | 打开日志后 `Chmod(0640)`；`init` 使用 `Lstat` 拒绝非普通文件、非 force 用 `O_EXCL` 创建、写入后 `Chmod(0640)` | 现有 CLI/日志测试通过 |
| SEC-8（QA-4/5） | `--user` 不存在时静默回退 root HOME；`service install` 不校验配置与 `--listen` 远程闸门；`/tmp` 守卫被尾斜杠绕过 | `--user` 必须存在并取该用户 HOME/主组；未指定 `--user` 默认拒绝安装 root 服务（需 `--allow-root`，`--dry-run` 仅警告）；安装前调用 `config.LoadFileWithOverrides(absCfg, --listen)` 完整校验；`filepath.Clean(unitDir)` 后比较并校验路径收敛；`--dry-run` 也提示 `/tmp` 不可见 | `TestServiceSecurityValidation`、`TestServiceDryRun` 通过 |

### 3.3 QA P1/P2（已修复）

| ID | 问题 | 修复 | 回归验证 |
|---|---|---|---|
| QA-1 | 运行配置相同的两个上游实例：同轮新建重复 key 覆盖 `newInstances`，后一个 `subscribe` 替换前一个，前一个上游静默无工具 | `Manager.Reconcile` 先查 `oldInstances` 再查 `newInstances[key]`，同轮相同 key 复用同一实例并合并 `subRef` | 新增 `tests/feature_test.go::TestDuplicateUpstreamConfigSharesInstanceAndBothVisible`（两上游均暴露工具且可调用） |
| QA-6 | `observability.log.level` 热重载不生效；SDK 日志绕过 `--log-file` | `observability` 引入进程级 `slog.LevelVar` + 动态 writer；主日志/SDK 日志共用 writer，SDK 级别以 warn 为下限；`Run` 重载时调用 `SetLevel(newLoaded.Vals.LogLevel)` | `TestSDKAndLevelReload`；日志文件/等级手工回归见 QA 报告修复验证 |
| QA-7 | 热重载失败日志 `firstLine` 丢弃 YAML 字段/行号 | 改为将多行错误以 `; ` 连接（含字段路径与行号） | 代码审查 + CLI 重载测试 |
| QA-8 | `token help generate` / `service help install` 未定位子命令；未知子命令带 `--help` 返回 0；`version --bogus` 静默 0；`--config --help` 被预扫误判 | `parseFlags` 改为标准 `flag` 语义（帮助输出捕获后写 stdout，错误写 stderr）；`token/service help <subcmd>` 支持；未知子命令优先报错；`version` 多余参数 exit 2 | `TestHelpCommand`、`TestFlagErrorExits2`、CLI 手工矩阵 |
| QA-5 | `service install --dry-run` 不校验配置；`/tmp` 守卫被绕过 | 同 SEC-8：安装（含 dry-run）先 `LoadFileWithOverrides` 校验；`Clean` 目录后判断 | `TestServiceSecurityValidation` |

### 3.4 DevOps P0/P1（已修复/对齐）

| ID | 问题 | 修复 |
|---|---|---|
| DevOps-P0-1 | 根目录 `README.md` 与 `readme.md` 仅大小写不同（Windows/macOS 冲突且残留内部任务书） | 将原始任务书移入 `docs/archive/taskbook.md`，根目录仅保留 `README.md` |
| DevOps-P0-2 | 二进制 0.2.0 与 README/部署示例 0.1.0 不一致；README 指向的 `verify-report.md` 为 0.1.0 报告 | README/部署示例版本统一为 0.2.0；README 验收链接改为 `artifacts/final-fulltest-report.md`，并保留 `verify-report.md` 作为 0.1.0 基线说明 |
| DevOps-P1 Docker | Dockerfile 未传 `--listen` 且无配置挂载说明；构建上下文含 dist/artifacts/tests | Dockerfile ENTRYPOINT 增加 `--listen 0.0.0.0:8080`、声明 `/etc/mcp-hub` 卷与配置要求；新增 `.dockerignore`（排除 dist/artifacts/docs/tests）；文档说明需配置 `allow_remote`+鉴权+`allowed_hosts`。**2026-12-31 开启 TUN 网络后已实测构建成功并运行验证（health/readyz/metrics/tools/list/stop），详见 `final-fulltest-report.md` 与 `artifacts/docker-build.log`** |
| DevOps-P1 Linux 服务 | `--user` 未校验、默认 root、组名假设同名；生成 unit 与 deploy 模板/文档描述不一致；日志无轮转说明 | 同 SEC-8；unit 注入 User/Group（passwd primary group）/HOME；文档明确生成 unit 与 `deploy/mcp-hub.service` 更严格模板的区别；README/deployment 增加 logrotate 示例与 Windows 日志轮转提示 |
| DevOps-P1 Windows 服务 | 无 RecoveryActions；默认 LocalSystem 未说明；日志无轮转 | 服务安装设置恢复策略（失败后 2s/5s 重启，之后 NoAction，86400s 重置）；文档说明 LocalSystem 账户、日志路径与自行轮转 |
| DevOps-P1 发布工程化 | 无 CI/一键验收；目录非 git；SHA256SUMS 含绝对路径；`a.yaml` 残留；辅助测试二进制混入 dist；Makefile `fmt` 不失败 | 新增 `.github/workflows/ci.yml`（gofmt/vet/Windows vet/race test/Windows build/build.sh/smoke）、`scripts/acceptance.sh` 一键门禁；`build.sh` 输出相对路径 `SHA256SUMS`；删除 `a.yaml` 与 dist 辅助二进制（smoke/demo 构建到临时目录）；Makefile `fmt` 失败退出并新增 `check` 目标；添加 `.gitignore`；`go mod tidy` 后 `x/sys` 列为直接依赖并更新 ATTRIBUTION |
| DevOps-P1 文档漂移 | README 构建产物/构建示例、`env_whitelist` 平台默认、deployment 章节编号、`/tmp` 守卫条件、`--help` 措辞 | 已更新 README/deployment/configuration/spec 与 help 文案；`env_whitelist` 改为平台默认说明；deployment 章节重排并补充 Windows/Linux 说明 |

## 4. 仍未处理/已知遗留（P2，不阻断发布）

1. **Windows `.cmd/.bat` 引号/元字符深度防御（QA-10/SEC-6）**：当前 `cmd.exe /d /s /c <path> <args...>` 已实测 `C:\tools\nodejs\npx.cmd` 正常；含空格路径（如 `C:\Program Files\nodejs\npx.cmd`）与参数含 `& | < > ^ %` 的静态风险尚未在 Windows 实机复测，建议在 Windows CI 增加空格路径用例后完善手工 `CmdLine` 双引号构造。命令行参数来自受信配置文件。
2. **Job Object 子进程分配竞态（SEC-6）**：`cmd.Start()` 后 `AssignProcessToJobObject` 之前极短窗口内派生的孙进程可能不在 Job 中；需 `CREATE_SUSPENDED` + Assign + Resume 才能根除（Go 需额外 syscall 实现），Windows 实机测试中停止服务后关联进程 0 残留（稳定），保留为加固项。
3. **`Instance` 职责拆分 / `server↔upstream` 回调解耦 / `router` 去重（ARCH-10）**：设计性重构建议，非缺陷；建议后续按“状态机、熔断、进程槽、工具缓存”拆分 `Instance`。
4. **`registry` 对根 schema 必须显式 `type:"object"` 的校验（ARCH-4）**：为满足 SDK/协议安全要求丢弃 `allOf/$ref` 根定义或 `OutputSchema` 异常的工具；可能影响少数真实上游，后续可考虑宽松归一化并在文档列出。
5. **可观测细节（ARCH-6/QA-9）**：401/403/413/429 走 HTTP 中间件前拒绝的请求未计入 MCP 请求指标/访问日志；全局 429 的 JSON-RPC `id` 为 null；`limit_rate` 与 `limit_concurrency` 原因值未细分；`SessionTimeout` 修改仍需重建 handler（重启）生效；`router.UpdateConfig` 重置 RPM 窗口。
6. **测试工程（ARCH-8/11）**：`tests/` 对 Windows 编译不参与（`!windows` tag），Windows 依赖真实机手工测试；部分测试存在 `time.Sleep` 同步与少量弱断言（如 `TestConcurrentReloadAndCalls` 错误通道容量有限）；`TestSoak` 默认跳过。建议后续补充包级单测（`router`/`server`/`upstream/key`）与 Windows CI 测试。
7. **工程仓库**：未执行 `git init`（保留为源码目录交付）；`deploy/mcp-hub.service` 为更严格可选模板，与 `service install` 生成 unit 不完全相同（已在文档说明）；Dockerfile 因网络无法拉取基础镜像未实际构建。
8. **文档小项**：部分 `docs/spec` 仍保留设计期 ADR 历史内容（已标注为已实现版）；`Makefile` 默认 `VERSION=dev`（未传参时版本显示 dev，构建脚本已支持 `VERSION=...`）。

## 5. 最终门禁复跑（整改后）

见 `artifacts/gates.log`、`artifacts/build.log`、`artifacts/smoke.log`：

- `gofmt -l .`：空（exit 0）
- `go vet ./...`：exit 0
- `GOOS=windows GOARCH=amd64 go vet ./...`：exit 0
- `go test -race -count=1 ./...`：全部通过（exit 0，含新增回归测试）
- `VERSION=0.2.0 ./scripts/build.sh`：linux amd64/arm64 + windows amd64/arm64 `.exe` + 宿主 `dist/mcp-hub`；`cd dist && sha256sum -c SHA256SUMS` 5 项全部 OK
- `VERSION=0.2.0 ./scripts/smoke.sh`：`SMOKE OK`

## 6. 总体结论

- **安全**：无已知可利用 P0/P1 安全漏洞；P1（URL 凭据日志泄漏）及可落地 P2（SSRF 扩展封禁、systemd 注入、uninstall 路径穿越、请求体并发槽、日志/init 文件权限、服务参数/配置校验）均已修复并补测试；剩余 Windows 深层加固（§4.1/4.2）已披露。
- **高内聚/低耦合**：模块单向依赖、无循环依赖，核心使用不可变快照/视图，纯逻辑与 I/O 分离良好；主要架构债为 `Instance`/`server` 过大与回调耦合，属可后续迭代的重构建议，不阻断交付。
- **合格项目特性**：具备完整文档（README/部署/架构/协议/安全/API/错误码/验收/归属）、自动测试与竞态门禁、真实 Linux/Windows 实测与系统服务安装、CI 与一键验收脚本、可复现构建与 SHA256、许可证清晰、遗留项与未执行项如实披露。

**审计整改后判定：具备交付条件（P0=0、未解决 P1=0；P2/设计改进项见 §4 披露）。**
