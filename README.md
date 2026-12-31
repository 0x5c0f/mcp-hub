# mcp-hub

[![CI](https://github.com/0x5c0f/mcp-hub/actions/workflows/ci.yml/badge.svg)](https://github.com/0x5c0f/mcp-hub/actions/workflows/ci.yml)
[![Release](https://github.com/0x5c0f/mcp-hub/actions/workflows/release.yml/badge.svg)](https://github.com/0x5c0f/mcp-hub/actions/workflows/release.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

仓库：<https://github.com/0x5c0f/mcp-hub>

独立、自托管的 MCP（Model Context Protocol）聚合网关。`mcp-hub` 对外是一个标准 MCP Server（Streamable HTTP 单入口 `/mcp`），对内是 MCP Client，把多个上游 MCP Server 的工具聚合为一个命名空间，并提供 Token → Profile 权限隔离、工具按需折叠、SSRF 防护、配置热重载、Prometheus 指标与健康检查。

- 只做 MCP 聚合网关：**不包含** LLM 路由、订阅/额度池、Agent 配置文件自动修改（`syncMCP` 类）、GUI/Web 管理台、外部数据库依赖。
- 当前支持 **Tools**（列表、搜索/折叠、调用、权限裁剪、变更通知）。
- 许可证：MIT（见 `LICENSE`）；参考与依赖归属见 `docs/ATTRIBUTION.md`。

## 核心功能

1. **统一入口**：Streamable HTTP `/mcp`，同时支持 `2026-07-28`（无状态 per-request `_meta`）与旧版 `2025-11-25` / `2025-06-18` / `2025-03-26`（有状态 `initialize` + `Mcp-Session-Id`）。
2. **三种上游传输**：`stdio`（子进程+进程组管理+复用小池）、`streamable_http`、`sse`（Legacy HTTP+SSE，已废弃但支持）。
3. **工具命名与聚合**：暴露名为 `<server>__<tool>`（清洗、64 字节上限、冲突加 `_2`/`_3`、确定性）。工具列表变更（上游 `list_changed`）与热重载会同步到下游。
4. **工具折叠**：Profile 可见工具超过阈值（默认 10）时，普通工具折叠为 `find_tools` + `call_tool`；支持 `always_load`、按 Profile 关闭折叠、搜索/分页/Top-K/模糊候选提示（绝不自动执行）。
5. **Token → Profile 权限隔离**：Token 只存 SHA-256 哈希；Profile 可限制上游、工具允许/拒绝、折叠、常驻工具、并发与速率。每次 `tools/call`/`call_tool` 在最终路径重新校验权限，不依赖隐藏 `tools/list`。
6. **安全**：Host/Origin 校验、请求体/并发限制、SSRF（默认禁回环/私网/链路本地/云元数据、DNS 固定拨号、重定向逐跳校验、不继承代理环境变量）、stdio 环境变量白名单、进程组清理、日志/指标脱敏。
7. **韧性与可观测性**：上游状态机、并发初始化去重、空闲回收、`max_processes` LRU 驱逐、熔断（Closed/Open/Half-Open）、热重载（SIGHUP + 不可变快照）、Prometheus 指标、`/healthz` `/readyz` `/metrics`。
8. **配置热重载**：SIGHUP 原子替换；解析/校验失败保留旧配置；上游实例按运行配置哈希复用；被删上游排空后终止。

详细设计文档见 `docs/spec/`（architecture / protocol / configuration / security / api-contract / error-codes / acceptance-criteria / magpie-reference）。

## 环境要求

- Go **≥ 1.25**（`go.mod` 为 `go 1.25.0`；SDK v1.9.1 要求）。本项目在 Go 1.27.5 上构建与测试。
- 生产构建使用 `CGO_ENABLED=0` 纯 Go **静态链接**（不依赖 glibc/pthread 等动态库），同一二进制可运行于 Debian/Ubuntu、RHEL/CentOS/Rocky/Alma/Fedora/openEuler 等主流 Linux 发行版（按架构 kernel/ABI 满足即可），同时构建 `amd64` 与 `arm64`。
- 支持 **Linux（systemd）** 与 **Windows 10+**；macOS 使用 POSIX 实现但未纳入验收门禁。
  - Windows：可打包为 `.exe`（`dist/mcp-hub-windows-amd64.exe`）；`stdio` 上游通过 **Job Object** 管理进程树（关闭 stdin → 宽限期 → TerminateJobObject），`.cmd/.bat`（如 `npx.cmd`）自动通过 `cmd.exe /c` 启动；支持安装/卸载为 Windows 系统服务（SCM）。
  - 注意：Windows 没有 `SIGHUP`，配置热重载需重启服务（`mcp-hub service uninstall/install` 或 `sc stop/start`，服务名为 `mcp-hub`）。
- 无外部数据库/缓存依赖。

## 安装与构建

### 从 GitHub Releases 安装

每次推送符合规则的 tag 会由 GitHub Actions 自动构建并发布：

| 平台 | 产物 | 说明 |
|---|---|---|
| Linux 通用 | `mcp-hub_<version>_linux_{amd64,arm64}.tar.gz` | 含静态二进制 `mcp-hub`、systemd unit、配置模板、README、LICENSE |
| Debian/Ubuntu | `mcp-hub_<version>_linux_{amd64,arm64}.deb` | 静态二进制安装到 `/usr/bin/mcp-hub`，含 `/usr/lib/systemd/system/mcp-hub.service` 与 `/etc/mcp-hub/config.yaml.example` |
| RHEL 系列 | `mcp-hub_<version>_linux_{amd64,arm64}.rpm` | 适用于 RHEL/CentOS/Rocky/Alma/Fedora/openEuler（x86_64/aarch64） |
| Windows | `mcp-hub_<version>_windows_{amd64,arm64}.zip` | 含 `mcp-hub.exe`、配置模板、README、LICENSE |
| 校验 | `SHA256SUMS` | 所有产物的 SHA-256 |

```sh
# Debian / Ubuntu
sudo dpkg -i mcp-hub_<version>_linux_amd64.deb
# RHEL / Rocky / Alma / Fedora / openEuler
sudo rpm -ivh mcp-hub_<version>_linux_amd64.rpm
# 通用 tarball
tar -xzf mcp-hub_<version>_linux_amd64.tar.gz
sudo install -m 0755 mcp-hub /usr/local/bin/mcp-hub
# Windows：解压 zip，运行 mcp-hub.exe
```

> 以上包只安装二进制/示例配置/systemd unit，**不会**覆盖 `/etc/mcp-hub/config.yaml` 或自动启用服务；安装后请从 `config.yaml.example` 生成配置并执行 `sudo mcp-hub service install --config /etc/mcp-hub/config.yaml --user mcp-hub`（或手动 `systemctl enable --now mcp-hub`）。
> 发布 tag 规则与推送计划见 [`docs/RELEASE.md`](docs/RELEASE.md)。

### 从源码 / Go 安装

```sh
git clone https://github.com/0x5c0f/mcp-hub.git && cd mcp-hub
go install github.com/0x5c0f/mcp-hub/cmd/mcp-hub@latest   # 或使用 make build
```

```sh
make build              # CGO_ENABLED=0 → dist/mcp-hub（当前平台）
make build-all          # 构建 linux/amd64、linux/arm64、windows/amd64(.exe)、windows/arm64(.exe) 与宿主 mcp-hub → dist/
./scripts/smoke.sh      # 编译真实二进制并做端到端冒烟（辅助 mock 客户端构建到临时目录）
./scripts/acceptance.sh # 一键门禁：gofmt + vet(Linux/Windows) + test -race + build + smoke
./scripts/package-release.sh 0.2.0   # 本地生成 tar.gz/zip/deb/rpm/SHA256SUMS 到 release/（需要 nfpm）
```

手动构建：

```sh
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X github.com/0x5c0f/mcp-hub/internal/cli.Version=0.2.0" \
  -o dist/mcp-hub ./cmd/mcp-hub
```

CLI：

```
mcp-hub serve [--config /etc/mcp-hub/config.yaml] [--listen 127.0.0.1:8080] [--log-level info] [--log-format json] [--log-file /var/log/mcp-hub.log]
mcp-hub check-config [--config /etc/mcp-hub/config.yaml] [--listen 127.0.0.1:8080] [--json]
mcp-hub init [--output ./mcp-hub.yaml] [--force]      # 生成完整规范配置模板
mcp-hub token generate --name laptop --profile default
mcp-hub token hash < token.txt
mcp-hub service install [--name mcp-hub] [--config <path>] [--listen host:port] [--user <user>] [--unit-dir <dir>] [--log-file <path>] [--dry-run] [--no-start]
mcp-hub service uninstall [--name mcp-hub] [--unit-dir <dir>]
mcp-hub version
```

- 帮助：`mcp-hub --help` / `mcp-hub help` 查看命令列表与说明；`mcp-hub help <命令>`、`mcp-hub help token generate` 或 `<命令> --help` 查看对应子命令的完整选项与退出码说明。
- 配置查找顺序：`--config` > `MCP_HUB_CONFIG` > `./mcp-hub.yaml`。
- 监听覆盖：`--listen host:port`（或环境变量 `MCP_HUB_LISTEN`）优先于配置文件 `server.listen`；覆盖后仍会完整执行远程访问闸门校验（非回环需 `allow_remote`+鉴权+Token），并在 `SIGHUP` 热重载后保持生效。`check-config --listen` 可预检。
- `init`：生成完整、规范、可直接 `check-config` 通过的配置模板（包含全部配置段、远程 Context7 示例与本地 **stdio npx** 示例）。
- 退出码：`0` 成功；`1` 运行时错误；`2` 配置/用法错误。
- 信号：Linux `SIGHUP` 热重载、`SIGTERM`/`SIGINT` 优雅关闭（第二次终止信号强制退出）；Windows 控制台 `Ctrl+C` 优雅关闭，热重载需重启服务。

## 快速开始（模板与示例）

> 仓库**不再提交根目录 `mcp-hub.yaml`**：它是运行时配置（默认查找路径 `./mcp-hub.yaml`），已加入 `.gitignore`。从旧版本升级时，`git pull` 会删除原先被跟踪的根目录 `mcp-hub.yaml`；如本地配置有改动请先备份到别处。首次使用任选一种方式生成本地配置：

```sh
./dist/mcp-hub init --output ./mcp-hub.yaml      # 完整模板（预置 Context7 示例 + 本地 stdio 示例）
# 或：cp docs/config-template.yaml ./mcp-hub.yaml # 全额字段模板（预置 Context7 示例）
# 或：cp examples/config.yaml ./mcp-hub.yaml      # 精简示例（filesystem/local-http；不含 Context7）
./dist/mcp-hub check-config --config ./mcp-hub.yaml
./dist/mcp-hub serve --config ./mcp-hub.yaml     # 省略 --config 时默认读取 ./mcp-hub.yaml
```

`init` / `docs/config-template.yaml` 预置 **Context7** 远程上游（`https://mcp.context7.com/mcp`，Streamable HTTP）：

- 默认监听 `127.0.0.1:8080`，MCP 端点 `http://127.0.0.1:8080/mcp`；模板默认 `auth.enabled: false`（仅限本机使用；对外暴露前务必按注释启用鉴权与 Token）。
- 启动后首次 `tools/list` 会懒加载 Context7 上游，暴露 `context7__query-docs` 与 `context7__resolve-library-id` 两个工具（`examples/config.yaml` 则是本地 filesystem + 本地 HTTP 示例，不含 Context7）。
- 可选 API Key：`export CONTEXT7_API_KEY=...` 后取消本地模板中 `CONTEXT7_API_KEY: "${ENV:CONTEXT7_API_KEY}"` 注释以提高速率限制。
- 若本机 DNS 使用 fake-IP/TUN 代理（公网域名解析到 `198.18.0.0/15`），模板中已设 `allow_private: true`；直连公网环境可改为 `false`。
- 修改配置后 `kill -HUP $(pidof mcp-hub)` 热重载。

## 配置方式

- **完整配置参考（推荐查验）**：[`docs/configuration-reference.md`](docs/configuration-reference.md) — 逐项解释每个可配置项的类型、默认值、校验规则、作用、热重载行为与示例
- **全额 YAML 模板（所有字段，可直接 `check-config`）**：[`docs/config-template.yaml`](docs/config-template.yaml)
- 设计期 Schema 说明：[`docs/spec/configuration.md`](docs/spec/configuration.md)
- 可直接运行的精简示例：[`examples/config.yaml`](examples/config.yaml)（复制为本地 `./mcp-hub.yaml` 后使用；仓库不跟踪 `mcp-hub.yaml`）

最小流程：

```sh
# 1. 生成 Token 与哈希（明文 Token 只显示一次）
mcp-hub token generate --name laptop --profile default
#   token: mcphub_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
#   token_hash: "sha256:...."

# 2. 生成并编辑本地配置（mcp-hub init --output ./mcp-hub.yaml，或复制 config-template/示例）
# 3. 校验并启动
mcp-hub check-config --config ./mcp-hub.yaml
mcp-hub serve --config ./mcp-hub.yaml
```

关键配置要点：

- 默认监听 `127.0.0.1:8080`，MCP 路径 `/mcp`。
- 对外提供服务必须同时满足四件事：`server.listen` 为**非回环地址**（如 `0.0.0.0:8080`）、`server.allow_remote: true`、`auth.enabled: true` + 至少一个未禁用 Token、`server.allowed_hosts`（`0.0.0.0` 时必填）。`allow_remote` 只是安全确认开关，不会改变 `listen`；省略前两项之一导致校验失败或只监听本机（后者会有 warning）。
- 敏感值可在上游 `env`/`headers` 中用 `${ENV:NAME}` 或 `${FILE:path}` 引用；配置中**不存**明文上游 Token（Token 本身也只存 `token_hash`）。
- `server.allowed_hosts` 默认按监听地址派生；反向代理或对外域名需显式加入。浏览器请求带 `Origin` 时必须同源或在 `server.allowed_origins` 中（`null` 拒绝）；无 `Origin` 的非浏览器 MCP 客户端可正常通过（仍需 Token）。
- 上游 HTTP 默认禁止访问回环/私网/链路本地/云元数据；本地/内网上游需显式 `allow_private: true`（链路本地与云元数据永不放行）。
- 工具列表缓存 TTL 由 `tools.list_ttl` 控制；2026-07-28 下游收到 `ttlMs` 与 `cacheScope: "private"`。

## 上游 MCP Server 接入示例

### stdio

```yaml
upstreams:
  - name: filesystem
    transport: stdio
    command: npx
    args: ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]
    env:
      npm_config_cache: "${ENV:NPM_CONFIG_CACHE}"
    idle_timeout: 10m
    call_timeout: 60s
    startup_timeout: 30s
    critical: false
    isolation: shared
```

- 默认只传递白名单环境变量（`PATH`/`HOME`/`LANG`/`LC_ALL`/`TZ`/`TMPDIR`/`TERM`/`USER`/`LOGNAME`）；需要额外继承时用 `env_allow` 逐项列出，或直接写 `env`。
- 相同启动配置（命令绝对路径、参数、cwd、最终 env 哈希、isolation scope；HTTP/SSE 还含 URL/headers/security 策略摘要）的实例会复用同一子进程/连接；若相同启动配置条目的实例级策略（`list_timeout`/`startup_timeout`/`idle_timeout`/`keep_alive`/`max_concurrency`/`max_tools`）不同，会自动使用带策略摘要的独立实例键避免互相覆盖；`idle_timeout` 后回收（`keep_alive: true` 不回收）；`process.max_processes` 达上限时驱逐最久空闲实例。
- 子进程以独立进程组运行，关闭时先关 stdin，宽限期（`process.shutdown_grace_period`）后 SIGTERM，再宽限后 SIGKILL。

### Streamable HTTP

```yaml
upstreams:
  - name: remote
    transport: streamable_http
    url: "https://mcp.example.com/mcp"
    headers:
      Authorization: "Bearer ${ENV:REMOTE_MCP_TOKEN}"
    call_timeout: 60s
    critical: true
  - name: local-http
    transport: streamable_http
    url: "http://127.0.0.1:3000/mcp"
    allow_private: true
```

上游协议版本由 SDK 自动协商（先 `server/discover`，不识别现代错误时回退 `initialize`）。

### Legacy HTTP+SSE（已废弃，兼容旧上游）

```yaml
upstreams:
  - name: legacy
    transport: sse
    url: "http://127.0.0.1:3001/sse"
    allow_private: true
```

`endpoint` 事件返回的 POST 地址必须与配置 URL 同源，否则连接失败（SSRF 防护）。

## 架构概览

```
MCP Client
  │  Streamable HTTP /mcp（2026-07-28 无状态 或 旧版有状态会话）
  ▼
server（中间件：request-id → Host/Origin → Bearer Token→Profile → 全局并发 → 双 era 分流器）
  │
  ▼
router / profile / registry / discovery（权限复核、折叠、find_tools、call_tool、Schema 校验）
  │
  ▼
upstream manager（状态机、实例池、并发信号量、熔断、工具缓存、list_changed）
  ├── stdio（自实现进程组感知 Transport + 环境变量白名单 + 空闲回收/驱逐）
  ├── streamable_http（SDK 客户端 + SSRF 安全 HTTP 客户端）
  └── sse（SDK Legacy SSE 客户端，endpoint 同源校验）
  ▼
上游 MCP Servers
```

- 单一 Go 模块/单体进程，无微服务与外部数据库；模块职责与数据模型见 [`docs/spec/architecture.md`](docs/spec/architecture.md)。
- 配置通过 `atomic.Pointer` 快照 + SIGHUP 原子替换；上游实例按规范化运行配置哈希复用；Prometheus 指标与结构化日志集中在 `internal/observability` 与 `internal/server`。

## MCP Client 接入方式

`mcp-hub` 只提供标准 Streamable HTTP 入口 `http://<listen>/mcp`，客户端需带 `Authorization: Bearer <token>`。不同客户端配置格式不同，通用字段：

```json
{
  "mcpServers": {
    "mcp-hub": {
      "type": "http",
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer mcphub_..."
      }
    }
  }
}
```

- 现代客户端（支持 `2026-07-28`）：无需会话，每个 POST 自带协议版本与能力元数据；需要工具变更通知时使用 `subscriptions/listen`（SDK 客户端在注册 `ToolListChangedHandler` 时自动订阅）。
- 旧版客户端（`2025-11-25` / `2025-06-18` / `2025-03-26`）：走 `initialize` + `Mcp-Session-Id`，会话与会话创建时的 Token 绑定；`SIGHUP` 热重载后 Token 撤销在下一请求立即生效。
- 2024-11-05 仅由底层 SDK 在旧版握手下 best-effort 接受（无对外 Legacy SSE 服务端端点；重装客户端请使用支持 Streamable HTTP 的版本）。

## Token / Profile 使用方法

```yaml
auth:
  enabled: true
  tokens:
    - name: laptop
      profile: readonly
      token_hash: "sha256:..."
profiles:
  readonly:
    allow_upstreams: ["filesystem", "docs"]
    allow_tools: ["filesystem__read_*", "docs__*"]
    deny_tools: ["filesystem__write_*"]
    collapse:
      enabled: false
    always_load: ["docs__search"]
    max_concurrency: 4
    rate_limit:
      requests_per_minute: 120
```

- Token 与 Profile 一一绑定；`allow_upstreams` 省略默认 `["*"]`，显式写 `[]` 表示什么都不允许；`allow_tools` 同理（通配仅支持 `*`）。
- `deny_tools` 优先级最高。
- 权限在每次 `tools/call` / `call_tool` 执行前按当前配置快照重新校验；未授权与不存在的工具返回相同的 `-32602 unknown tool`，不泄漏存在性。
- 撤销 Token：删除条目或设 `disabled: true` 后 `SIGHUP`；下一请求立即 401。旧版客户端已打开的独立 GET SSE 长流会在 `security.reload.auth_drain_timeout`（默认 30s）后随连接排空强制关闭（`cancel_inflight_on_auth_change: true` 可立即关闭并取消在途调用）。

## 工具折叠机制

- 每个 Profile 计算可见工具（权限过滤后）：
  - `always_load` 命中（或开启 `tools.always_load_vendor_meta: true` 时上游 `_meta` 中 `anthropic/alwaysLoad`/`antigravity/alwaysLoad` 为 true）的工具始终直接暴露、不参与折叠计数；该 `_meta` 是厂商私有扩展，非 MCP 标准，默认关闭。
  - 其余 `eligible` 数量 **大于** 阈值（默认 10）且 `collapse.enabled` 为 true 时折叠：`tools/list` 只暴露 `find_tools`、`call_tool` 以及 always_load 工具。
- 折叠开启时，直接 `tools/call` 被折叠工具返回 `-32602 unknown tool`（必须通过 `call_tool`）；`call_tool` 仍做完整权限复核与参数校验，不是权限绕过。
- `find_tools` 参数：`query`、`server`、`limit`（默认 `tools.search_default_limit`=5，最大 `tools.search_max_limit`=50，工具 schema 随配置动态更新）、`cursor`；返回 `structuredContent`（同时作为 JSON 文本 `content`）：`{tools:[{name,server,tool,description,inputSchema,outputSchema?,annotations?,always_load?}], total, nextCursor?, suggestions?}`。模糊匹配只给 `suggestions` 候选，绝不自动选择或修正参数执行。
- `call_tool` 参数：规范形态 `{server, tool, arguments}`，兼容 `{name, arguments}`（二者不可混用）。目标工具不存在/未授权返回 `isError: true` 文本 `tool not found or not permitted`；内部执行失败映射固定英文文本（见 `docs/spec/error-codes.md`）。

## 部署

### systemd

模板见 [`deploy/mcp-hub.service`](deploy/mcp-hub.service)：

```sh
useradd --system --home-dir /var/lib/mcp-hub --shell /usr/sbin/nologin mcp-hub
install -d -o mcp-hub -g mcp-hub /etc/mcp-hub /var/lib/mcp-hub
# 示例配置默认仅回环监听、auth.enabled=false（本机免 Token）；对外部署请按注释同时启用 auth/listen/allow_remote/allowed_hosts
install -m 0640 -o root -g mcp-hub examples/config.yaml /etc/mcp-hub/config.yaml
install -m 0755 dist/mcp-hub /usr/local/bin/mcp-hub
cp deploy/mcp-hub.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now mcp-hub
systemctl reload mcp-hub   # SIGHUP 热重载
journalctl -u mcp-hub -f
```

### Windows 系统服务与 Linux service 命令

Linux（systemd，需 root 写 `/etc/systemd/system`）：

```sh
sudo ./dist/mcp-hub service install --config /etc/mcp-hub/config.yaml --user mcp-hub --listen 127.0.0.1:8080
# 或仅生成/查看：--dry-run / --unit-dir ./units --no-start
sudo ./dist/mcp-hub service uninstall --name mcp-hub
```

Windows（以管理员身份在 PowerShell/CMD 运行；先构建或获取 `dist\mcp-hub-windows-amd64.exe`）：

```powershell
.\mcp-hub-windows-amd64.exe service install --config C:\mcp-hub\mcp-hub.yaml --listen 127.0.0.1:8080
# 默认日志文件：配置文件同目录的 mcp-hub.log；可用 --log-file 指定
sc query mcp-hub
.\mcp-hub-windows-amd64.exe service uninstall --name mcp-hub
```

### Docker

```sh
docker build --build-arg VERSION=0.2.0 -t mcp-hub:0.2.0 .
docker run --rm -p 127.0.0.1:8080:8080 \
  -v /etc/mcp-hub/config.yaml:/etc/mcp-hub/config.yaml:ro \
  mcp-hub:0.2.0
```

> 容器内默认以 `--listen 0.0.0.0:8080` 启动，因此挂载的配置必须设置 `server.allow_remote: true`、`auth.enabled: true` + Token、`server.allowed_hosts`（如 `["localhost","127.0.0.1"]`）；distroless 镜像不含 Node/Python，仅适合 HTTP/SSE 上游，stdio 上游需使用带对应运行时的自定义镜像。

容器内默认 distroless 无 shell、无 Node，适合纯 HTTP/SSE 上游；如容器内需要 `stdio`（例如 `npx`）上游，请以本项目二进制为基础扩展镜像并安装 Node/Python 等运行时，同时注意容器内监听需改为 `0.0.0.0` 且配置 `allow_remote: true`、非空 Token 与 `allowed_hosts`。详见 [`docs/deployment.md`](docs/deployment.md)。

### 反向代理

TLS 终止/反向代理场景：

- `server.listen` 可保持回环，由代理转发到 `127.0.0.1:8080`；
- 把对外 Host 写入 `server.allowed_hosts`；
- 如浏览器来源需要，把 `https://<对外域名>` 加入 `server.allowed_origins`（同源判断使用请求 Host/TLS，不信任 `X-Forwarded-Proto`）；
- 代理需关闭对 SSE 的响应缓冲（规范建议 `X-Accel-Buffering: no`，SDK 已返回该头）。

## 可观测性

- 日志：结构化 JSON（或 `text`），字段含 `request_id`、`profile`、`method`、`duration_ms`、`result`、`error_code`；`tools/call` 额外带 `tool`/`error_reason` 等安全元数据。DEBUG（`observability.log.level: debug` 或 `--log-level debug`）额外输出：HTTP 访问摘要（状态/字节/耗时）、上游状态流转与初始化/工具刷新耗时、进程启动退出/reclaim、熔断器状态、`find_tools`/`call_tool`/`tool call start|complete`（上游/工具名/耗时/结果字节数）。**不记录** Token/哈希、Authorization、环境变量、工具参数与结果内容、上游原始 stderr；上游错误文本经 `SanitizeError` 去除 URL userinfo/query 并截断。HTTP/MCP/工具调用/ensure 事件带 `request_id`（上游状态/进程生命周期事件为实例级，通常无 `request_id`）。响应头带 `X-Request-Id`。SIGHUP 热重载会更新日志级别（`observability.log.level`）。
- 日志轮转：内置不自动切割 `--log-file` / Windows 服务 `mcp-hub.log`；Linux 请使用 logrotate（见 `docs/deployment.md`），Windows 请使用任务计划或外部日志采集轮转，避免磁盘占满。
- 指标（`/metrics`，默认需要 Token，`observability.metrics.require_auth`）：`mcp_hub_requests_total`、`mcp_hub_request_duration_seconds`、`mcp_hub_upstream_status`、`mcp_hub_upstream_errors_total`、`mcp_hub_active_processes`、`mcp_hub_active_requests`、`mcp_hub_tools_total`、`mcp_hub_circuit_breaker_state`，另有 `mcp_hub_config_reload_total`、`mcp_hub_process_starts_total`、`mcp_hub_tool_calls_total`。Label 仅含受控维度（profile/upstream/transport/method/result/state/reason），不使用 Token 或 request_id。
- 健康检查：
  - `/healthz`：进程 HTTP 服务可响应即 200（无需认证）。
  - `/readyz`：有 `critical: true` 上游时，全部 critical 上游处于 Ready/Degraded 才 200，否则 503 并列出 `critical_unready`；非关键上游不可用不影响整体就绪。为保证就绪判定，`serve` 启动后会后台预热 critical 上游。
  - `/metrics`：见上。

## 当前支持与不支持的能力

| 能力 | 状态 | 说明 |
|---|---|---|
| Tools（`tools/list`、`tools/call`、`find_tools`、`call_tool`） | ✅ 支持 | 含折叠、权限、参数 Schema 校验、变更通知（`subscriptions/listen` 与旧版通知） |
| Streamable HTTP 下游（2026-07-28 无状态 + 2025-11-25/06-18/03-26 有状态） | ✅ 支持 | 单 `/mcp` 端点自动分流；2024-11-05 仅随 SDK 旧版握手 best-effort |
| 上游 `stdio` / `streamable_http` / `sse` | ✅ 支持 | stdio 在 Linux/macOS（POSIX 进程组）与 Windows（Job Object 进程树，`.cmd/.bat` 经 `cmd.exe /c`）均支持；`npx` 等本地命令直接配置 `transport: stdio` + `command: npx` |
| Resources、Prompts、Completion | ❌ 不支持 | 不声明能力；调用返回 JSON-RPC `-32601`（2026-07-28 HTTP 404） |
| Sampling、Roots、Elicitation | ❌ 不支持 | 不声明客户端能力；上游要求输入（MRTR `input_required`）时返回错误码 `1007`，不静默吞掉 |
| Logging / `logging/setLevel` | ❌ 不支持 | 不声明能力，返回 `-32601` |
| 进度通知（`notifications/progress`）与上游日志转发 | ❌ 不支持 | 不透传 `progressToken`；客户端 `_meta` 的 `traceparent` 等也不转发（首版限制） |
| 上游 OAuth 登录、HTTP 代理、mTLS 客户端证书 | ❌ 不支持 | 上游凭据使用静态 `headers`/`env` 引用 |
| 对外 Legacy HTTP+SSE 服务端 / GUI / 管理 HTTP API / LLM 路由 / 计费 / 客户端配置改写 | ❌ 不支持 | 明确非目标 |
| 配置热重载 | ✅ Linux SIGHUP | 不可变快照原子替换；`auth.*`、`profiles.*`、`tools.*`、`process.*`、`security.*`、`server.max_request_body_bytes`、`server.allowed_hosts`/`allowed_origins`、`observability.metrics.*` 等按 §10 语义生效；`server.listen`、`server.max_header_bytes`/`read_timeout` 等 HTTP Server 启动参数、`server.session_timeout`、`observability.log.format`/`max_field_bytes` 及 critical 预暖需重启；Security/进程级等待参数变更会重建相关上游实例；Windows 需重启服务 |
| Windows | ✅ 支持（Windows 10+） | 交叉构建 `dist/mcp-hub-windows-amd64.exe`（及 arm64）；stdio 上游使用 Job Object 清理进程树；支持 `service install/uninstall` 安装为 SCM 系统服务；无 SIGHUP 热重载 |
| 系统服务安装 | ✅ Linux systemd / Windows SCM | `mcp-hub service install|uninstall`（详见部署文档）；macOS 暂不支持 |

## 常见问题

**Q：客户端连不上 / 401？**
检查是否配置了 `Authorization: Bearer <token>`，Token 是否在 `auth.tokens` 中有对应 `token_hash`（用 `mcp-hub token hash` 校验），以及该条目是否 `disabled`。401 响应统一为 `{"error":"unauthorized"}`，不区分 Token 是否存在。

**Q：为什么 `tools/list` 只有 `find_tools`/`call_tool`？**
Profile 可见工具数超过折叠阈值（默认 10）。用 `find_tools` 搜索，用 `call_tool` 调用；或在 Profile 设置 `collapse.enabled: false` / 提高阈值 / 配置 `always_load`。

**Q：为什么本地 HTTP 上游工具列不出来？**
默认 SSRF 策略禁止回环/私网地址；请为该上游显式添加 `allow_private: true`（云元数据/链路本地地址始终禁止）。

**Q：`/readyz` 返回 503？**
检查 `critical: true` 的上游是否初始化失败（如 URL 不可达、SSRF 被拒、stdio 启动超时）。查看日志中 `upstream initialisation failed`（只含分类/截断信息，不含敏感值），非关键上游失败不会让 `/readyz` 变 503。

**Q：如何热重载？**
修改配置 → `mcp-hub check-config --config ...` → `kill -HUP <pid>`（systemd：`systemctl reload mcp-hub`）。配置解析/校验失败会保留旧配置并在日志记录 `config reload failed`。

**Q：stdio 上游 `npx` 起不来？**
`mcp-hub` 支持本地 stdio 上游（`transport: stdio`、`command: npx`、`args: [...]`，Linux/macOS/Windows 均可），默认环境变量白名单只含 `PATH`/`HOME` 等（Windows 额外包含 `SystemRoot`/`USERPROFILE`/`APPDATA`/`PATHEXT` 等）；`npx` 需要 `PATH` 与可写 `HOME`（Windows `USERPROFILE`/`LOCALAPPDATA`）或显式设置 `npm_config_cache`；作为系统服务运行时请确保服务账户可读配置/写 npm 缓存。容器镜像若为 distroless 则没有 Node/npm。

## 安全注意事项

- `auth.enabled: false` 只允许回环监听；非回环必须显式 `allow_remote: true` + 鉴权 + 至少一个有效 Token。
- 不要把 Token 放入 URL 查询参数；Token 只在 `Authorization: Bearer` 中传递，配置只存哈希。
- `server.allowed_hosts` / `server.allowed_origins` 在反向代理/对外暴露时必须显式配置；无 TLS 的反向代理请自行承担链路风险。
- 上游 HTTP 默认禁止访问内网/元数据；`allow_private: true` 会放行该上游访问回环/私网/CGNAT（仍禁止链路本地与云元数据）。不要把不可信上游配置为 `allow_private: true`。
- 上游 `stdio` 进程以 mcp-hub 运行用户权限执行；建议使用 systemd 非特权用户/`DynamicUser` 或容器用户隔离，并按需收缩 `ReadWritePaths`。默认不继承宿主机全部环境变量。
- 上游工具描述、参数 Schema、`icons`、结果内容均来自外部，客户端应视为不可信输入（本网关按 `docs/spec/protocol.md` 做长度/大小截断与有界校验，但不做内容安全审查）。
- 已知限制：旧版有状态客户端已打开的 GET SSE 流在 Token 撤销后存在最多 `auth_drain_timeout`（默认 30s）的窗口，随后连接被强制关闭；`server.session_timeout` 默认 30m 兜底。

## 测试与验证

```sh
gofmt -l .                     # 必须为空
go vet ./...
go test -race -count=1 ./...
./scripts/smoke.sh             # 真实二进制端到端冒烟
```

- 单元/集成/黑盒测试位于 `internal/*/*_test.go` 与 `tests/`；测试覆盖配置校验、命名/折叠/搜索、SSRF、Token、stdio 进程组/优雅终止/慢启动/脏输出、HTTP/SSE/有状态上游、双 era 下游、权限隔离、热重载撤销 Token 与上游增删、工具 `list_changed` 传播、`max_processes` 驱逐、结果大小限制、错误码、日志脱敏、指标等。
- 验收报告：0.2.0 最终全量验收（Linux/Windows、3 个真实 MCP 服务、真实 AI Agent、系统服务）见 [`artifacts/final-fulltest-report.md`](artifacts/final-fulltest-report.md)；0.1.0 基线门禁报告见 [`artifacts/verify-report.md`](artifacts/verify-report.md)。
- 依赖与参考项目许可见 [`docs/ATTRIBUTION.md`](docs/ATTRIBUTION.md)；magpie 借鉴/剔除清单见 [`docs/spec/magpie-reference.md`](docs/spec/magpie-reference.md)。

## 许可证

MIT，见 [`LICENSE`](LICENSE)。
