# ATTRIBUTION

状态：阶段 4 交付版（依赖与许可证已按实际 `go.mod` / 构建二进制依赖复核）
更新日期：2026-12-30
构建环境：Go 1.27.5 linux/amd64（`go.mod` 最低要求 Go 1.25.0）

## 1. 本项目许可

mcp-hub 采用 **MIT License**，完整条款见项目根目录 `LICENSE`（Copyright (c) 2026 mcp-hub contributors）。

## 2. 参考项目与规范

| 来源 | 版本 / 位置 | 许可证 | 使用方式 | 是否复制代码 |
|---|---|---|---|---|
| [`yetone/magpie`](https://github.com/yetone/magpie) | `main` @ `c5a2a5633718896e02cb6cf312ad4ef825cf29bb`（2026-12-30） | MIT License，Copyright (c) 2026 yetone | 借鉴 MCP Router、工具命名、按需折叠、工具搜索、进程池/空闲回收、进程组清理等设计思路；详见 `docs/spec/magpie-reference.md` | **否**（仅思路借鉴；无任何 magpie 源码被复制。若后续复用须保留 MIT 声明并登记） |
| [Model Context Protocol 规范](https://github.com/modelcontextprotocol/modelcontextprotocol) | `main` @ `b01915d4bbce59b39f65a36a89282f40e72921a4`（2026-12-29），规范版本 2026-07-28 及 2025-11-25/2025-06-18/2025-03-26/2024-11-05 | MCP 项目许可证处于 MIT → Apache-2.0 过渡：新代码/规范贡献 Apache-2.0，文档贡献（规范除外）CC-BY-4.0，未重许可的原 MIT 贡献保持 MIT | 作为协议行为的规范性依据；设计文档/README 中的协议描述为转述与总结，不整段复制规范文本 | 否 |

> magpie 的 LICENSE 文件已核对（MIT，Copyright (c) 2026 yetone）。MCP 规范仓库与 go-sdk 仓库的 LICENSE 处于过渡状态，阶段 4 打包前已再次核对模块内 `LICENSE` 与依赖模块许可证头（见下表）。

## 3. 直接依赖（实际 `go.mod`）

| Go Module | 版本 | 许可证（已核对模块 LICENSE 文件） | 用途 |
|---|---|---|---|
| `github.com/modelcontextprotocol/go-sdk` | `v1.9.1` | MCP 项目许可证（MIT / Apache-2.0 过渡，模块内 `LICENSE`；文档 CC-BY-4.0） | MCP 协议实现：Server/Client、Streamable HTTP（stateless/stateful handler 与客户端）、Legacy SSE 客户端、`jsonrpc` 消息编解码、Bearer 认证中间件 |
| `github.com/google/jsonschema-go` | `v0.4.3` | MIT License，Copyright (c) 2025 JSON Schema Go Project Authors | 工具参数 JSON Schema 校验（2020-12，按契约跳过非 2020-12 与外部 `$ref`） |
| `gopkg.in/yaml.v3` | `v3.0.1` | MIT / Apache-2.0 双许可（模块内 LICENSE 同时包含两份许可） | 配置 YAML 严格解析（已知字段校验） |
| `github.com/prometheus/client_golang` | `v1.23.2` | Apache License 2.0 | `/metrics` Prometheus 指标暴露 |
| `golang.org/x/sys` | `v0.41.0` | BSD-3-Clause（Copyright 2009 The Go Authors） | Windows Job Object 进程树管理（`windows` 包）与 Windows 服务 SCM 安装/运行（`windows/svc`） |

## 4. 进入生产二进制的传递依赖（`go list -deps ./cmd/mcp-hub` 实测）

| Go Module | 版本 | 许可证（已核对模块 LICENSE 头） | 传递来源 |
|---|---|---|---|
| `github.com/beorn7/perks` | `v1.0.1` | MIT-style（Copyright (C) 2013 Blake Mizerany） | prometheus/client_golang |
| `github.com/cespare/xxhash/v2` | `v2.3.0` | MIT License（Copyright (c) 2016 Caleb Spare） | prometheus/client_golang |
| `github.com/munnerz/goautoneg` | `v0.0.0-20191010083416-a7dc8b61c822` | BSD-3-Clause style（Copyright (c) 2011 Open Knowledge Foundation Ltd.） | prometheus/client_golang |
| `github.com/prometheus/client_model` | `v0.6.2` | Apache License 2.0 | prometheus/client_golang |
| `github.com/prometheus/common` | `v0.66.1` | Apache License 2.0 | prometheus/client_golang |
| `github.com/prometheus/procfs` | `v0.16.1` | Apache License 2.0 | prometheus/client_golang |
| `github.com/segmentio/asm` | `v1.1.3` | MIT License（Copyright (c) 2021 Segment） | go-sdk（segmentio/encoding） |
| `github.com/segmentio/encoding` | `v0.5.4` | MIT License（Copyright (c) 2019 Segment.io, Inc.） | go-sdk internal JSON |
| `github.com/yosida95/uritemplate/v3` | `v3.0.2` | BSD-3-Clause style（Copyright (C) 2016 Kohei YOSHIDA） | go-sdk 资源模板 |
| `go.yaml.in/yaml/v2` | `v2.4.2` | Apache-2.0 / MIT（yaml 移植许可） | prometheus/common |
| `golang.org/x/oauth2` | `v0.35.0` | BSD-3-Clause（Copyright 2009 The Go Authors） | go-sdk auth |
| `golang.org/x/sync` | `v0.20.0` | BSD-3-Clause（Copyright 2009 The Go Authors） | go-sdk `errgroup` |
| `golang.org/x/time` | `v0.15.0` | BSD-3-Clause（Copyright 2009 The Go Authors） | go-sdk rate limiter |
| `google.golang.org/protobuf` | `v1.36.8` | BSD-3-Clause（Copyright (c) 2018 The Go Authors） | prometheus/client_model |

`go.mod` 中 `github.com/kr/text v0.2.0`（MIT，gopkg.in/yaml.v3 间接）以及 `go.sum` 中仅用于 go-sdk 测试/工具链的模块（如 `github.com/google/go-cmp`、`github.com/golang-jwt/jwt/v5`、`golang.org/x/tools` 等）未进入 `cmd/mcp-hub` 生产二进制；其许可证均为 MIT/BSD/Apache-2.0 等宽松许可。

> 所有进入生产二进制的依赖均为 MIT / BSD / Apache-2.0 类宽松许可，与 mcp-hub 的 MIT 许可兼容；未引入强 copyleft 依赖。

## 5. 明确不使用的依赖/组件

- 不依赖 Redis、MySQL、PostgreSQL 等外部数据库。
- 不依赖 Kubernetes 客户端或 Operator SDK。
- 不引入 GUI/Web 前端框架、Electron/Tauri/WebView。
- 不引入 Cobra/Viper 等大型 CLI/配置框架（CLI 用标准库 `flag`，配置用 `yaml.v3` 严格解析）。
- 不引入 OAuth 登录、订阅/计费、LLM provider SDK、文件监听（fsnotify）依赖（热重载用 SIGHUP）。

## 6. 文档与规范引用

- MCP 规范中的协议版本号、方法名（`tools/list`、`tools/call`、`server/discover`、`subscriptions/listen` 等）、错误码（`-32020`/`-32021`/`-32022`）、`_meta` 保留键均来自上述规范提交。
- magpie 相关函数名、文件名与行号引用均来自提交 `c5a2a5633718896e02cb6cf312ad4ef825cf29bb`，仅作设计对照，不构成代码复制。
- 测试与验收中未复制任何第三方代码片段；`examples/mock-upstream`、`examples/smoke-client` 与 `tests/` 均为本项目原创。
