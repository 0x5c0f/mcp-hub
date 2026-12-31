# 最终全量测试报告（Linux + Windows + 真实 MCP + 真实 AI Agent + 系统服务）

测试日期：2026-12-31
被测版本：`0.2.0`（`dist/mcp-hub` / `dist/mcp-hub-windows-amd64.exe` 等）
结论：**全部要求通过**；测试过程中发现的 4 个兼容性/实现问题已修复并回归；遗留未执行项在 §5 披露。

## 1. 测试环境

| 环境 | 详情 |
|---|---|
| Linux（WSL2） | Ubuntu 24.04.3 LTS，linux/amd64，Go 1.27.5，systemd 运行中（`systemctl is-system-running = running`），Node v24.14.1 / npm 11.11.0，npx 位于 `/root/.local/share/fnm/node-versions/v24.14.1/installation/bin/npx` |
| Windows 物理机（SSH `31.6` → `192.168.31.6`） | Windows 11 IoT 企业版 LTSC（10.0.26100），x64，用户 `chenxiaodong`（管理员权限 `ADMIN=True`），Node v24.22.1 / npm 11.19.1（`C:\tools\nodejs\npx.cmd`） |
| 真实 AI Agent | `pi` 1.12.0 + 已配置的 `deepseek` provider（`deepseek/deepseek-flash`），禁用内置工具（`--no-builtin-tools`），仅允许调用 mcp-hub 暴露的 MCP 工具 |
| 真实 MCP 服务（3 个） | ① `context7`：远程 Streamable HTTP `https://mcp.context7.com/mcp`；② `filesystem`：本地 stdio `npx -y @modelcontextprotocol/server-filesystem <dir>`；③ `everything`：本地 stdio `npx -y @modelcontextprotocol/server-everything` |

## 2. Linux 测试结果

### 2.1 三个真实 MCP 服务聚合

- `check-config` 通过；`serve` 启动在 `127.0.0.1:18080`。
- Token 鉴权启用；`tools/list` 返回 **43 个工具**：
  - `context7__query-docs`、`context7__resolve-library-id`（2）
  - `filesystem__*`（18，含 read_text_file / list_directory / write_file 等）
  - `everything__*`（23，含 echo / get_sum / get_env 等）
- 首次 `tools/list` 触发两个 `npx` stdio 上游下载启动（约 21.7s），之后缓存命中。

### 2.2 真实 AI Agent 调用测试（Linux）

Agent（pi + deepseek-flash）在仅启用 MCP 工具、禁用内置工具的会话中执行任务：读本地文件、计算、查询 Context7 文档，实际输出：

```json
{"file_content":"hello-mcp-hub-test","sum":42,"context7_library_id":"/expressjs/express","context7_result_chars":2310,"errors":[]}
```

- mcp-hub 日志确认该 Agent 会话发起了 `initialize` → `tools/list` → **4 次 `tools/call`（全部 result=ok）**，覆盖 3 个真实 MCP 服务。
- 证据：`artifacts/final-fulltest/agent-linux-full.out`、`artifacts/final-fulltest/linux-hub.log`。

### 2.3 Linux systemd 服务安装与兼容性

```sh
./dist/mcp-hub service install --name mcp-hub-test --config /etc/mcp-hub/mcp-hub-fulltest.yaml --listen 127.0.0.1:18081
```

- install 自动写入 `/etc/systemd/system/mcp-hub-test.service`、`daemon-reload`、`enable --now`；`systemctl status` 为 `active (running)`，Main PID 命令行包含 `--listen 127.0.0.1:18081`（`--listen` 覆盖生效）。
- `/healthz` 200、`/readyz` 200；`tools/list` 返回 **43 个工具**（同上 3 个真实上游）。
- `systemctl reload mcp-hub-test`（SIGHUP）成功，日志出现 `config reloaded`，健康检查仍正常。
- `service uninstall --name mcp-hub-test`：服务 inactive、unit 文件移除、端口关闭。
- 兼容性问题与修复：
  1. systemd 系统服务默认无 `HOME`，`npx` 子进程失败 → unit 生成器自动注入 `Environment=HOME=<服务用户 home>`；
  2. unit 使用 `PrivateTmp=true`，放在 `/tmp` 的配置/stdin 数据目录在服务内不可见 → `service install` 默认系统 unit 拒绝 `/tmp` 配置路径，测试配置迁至 `/etc/mcp-hub/`、数据目录 `/var/lib/mcp-hub/`；文档已说明。

## 3. Windows 物理机测试结果

通过 SSH（`sshpass`，用户 `chenxiaodong`）上传 `dist/mcp-hub-windows-amd64.exe` 至 `C:\Users\chenxiaodong\mcp-hub-test\mcp-hub.exe` 执行以下测试。

### 3.1 基础兼容性 / CLI

- `mcp-hub.exe version` → `mcp-hub 0.2.0 (go go1.27.5, windows/amd64)`。
- `init --output init-template.yaml` 生成模板；`check-config` → `ok`。
- `check-config --config config.yaml --listen 127.0.0.1:18082` → `ok`（`--listen` 覆盖）。
- 发现并修复：Windows 默认环境变量白名单包含 `ProgramFiles(x86)`（不符合环境变量名校验）导致 `check-config` 失败 → 改为 `ProgramW6432` 并补充 Windows 变量白名单；修复后模板与配置校验通过。

### 3.2 本地 stdio（npx.cmd）+ 远程 Context7 + 真实 AI Agent（控制台模式）

配置 3 个真实 MCP 服务（Context7 + `C:\tools\nodejs\npx.cmd -y @modelcontextprotocol/server-filesystem C:\Users\chenxiaodong\mcp-hub-test\fs` + `npx.cmd -y @modelcontextprotocol/server-everything`），console 模式启动在 `127.0.0.1:18082`：

- `tools/list` 返回 **43 个工具**，3 个上游齐全（`context7`, `filesystem`, `everything`）——验证 Windows `.cmd` 经 `cmd.exe /d /s /c` 启动、Job Object 管理、路径与环境变量适配成功。
- 真实 AI Agent（Linux 侧 pi + deepseek-flash，经 SSH 端口转发连接 Windows 上的 mcp-hub）执行同样任务，实际输出：

```json
{"file_content":"\ufeffhello-windows-mcp","sum":42,"context7_library_id":"/expressjs/express","context7_result_chars":2043,"errors":[]}
```

- Windows hub 日志确认 5 次 `tools/call` 全部 ok（filesystem read、everything sum、context7 resolve/query 及额外一次）。
- Job Object 清理验证：停止 mcp-hub 前关联进程 12 个（mcp-hub.exe / cmd.exe / npx-cli node / mcp-server node）；强制结束 mcp-hub 后 2 秒，关联进程 **0 个**（仅剩系统无关 node 进程）。
- 证据：`artifacts/final-fulltest/win-hub-console.log`、`agent-win.out`、`win-tools.txt`、`artifacts/windows-test/console-hub.err`。

### 3.3 Windows 系统服务（SCM）安装 / 启动 / 停止 / 卸载

```powershell
mcp-hub.exe service install --name mcp-hub-test --config C:\...\config.yaml --listen 127.0.0.1:18083 --log-file C:\...\service.log
```

- 发现并修复：`runServe` 在检测 Windows 服务模式前已调用 `srv.Start()`，导致 `svc.Run` 内二次 bind 失败（服务立即 STOPPED，exit 1）→ 将服务模式检测提前到 `srv.Start()` 之前；修复后服务 `STATE: RUNNING`。
- 服务日志写入 `service.log`；经 SSH 隧道访问 `127.0.0.1:18083`：`/healthz` 200、`/readyz` 200；`tools/list` 返回 **43 个工具**（3 个真实上游，服务账户 LocalSystem 下 npx.cmd 正常）。
- 真实 AI Agent 再次针对 Windows **服务** 跑完整任务，实际输出：

```json
{"file_content":"hello-windows-mcp","sum":42,"context7_library_id":"/expressjs/express","context7_result_chars":1994,"errors":[]}
```

服务日志记录 **5 次 `tools/call` 全部 ok**。
- 服务生命周期：
  - `sc stop mcp-hub-test` → `STOPPED`；停止前关联进程 9 个（mcp-hub/cmd/node），停止后 **0 个**（Job Object 清理）；
  - `sc start mcp-hub-test` → `RUNNING`；
  - `mcp-hub.exe service uninstall --name mcp-hub-test` → 服务删除，`sc query` 不存在，端口不可达，关联进程 0。
- 证据：`artifacts/windows-test/service.log`、`artifacts/final-fulltest/agent-win-svc.out`、`win-svc-tools.txt`。

## 4. 回归测试与修复记录

最终代码复跑（`artifacts/gates.log`）：

- `gofmt -l .`：空（exit 0）
- `go vet ./...`：exit 0
- `GOOS=windows GOARCH=amd64 go vet ./...`：exit 0
- `go test -race -count=1 ./...`：全部通过（exit 0）
- `VERSION=0.2.0 ./scripts/build.sh`：产出 linux/amd64、linux/arm64、windows/amd64.exe、windows/arm64.exe
- `VERSION=0.2.0 ./scripts/smoke.sh`：`SMOKE OK`

本轮全量测试发现并修复的问题：

| # | 问题 | 修复 | 验证 |
|---|---|---|---|
| 1 | Windows 默认 env 白名单含 `ProgramFiles(x86)`，导致 `init` 生成模板 `check-config` 失败 | 移除该项，改用 `ProgramW6432` | Windows 上 `init` + `check-config` 通过 |
| 2 | Windows 服务模式下端口被 `runServe` 预先 `srv.Start()` 占用，服务启动二次 bind 失败 | 将 `tryRunAsService` 移到 `srv.Start()` 之前，由服务 Execute 内启动 | Windows 服务 RUNNING，43 工具，Agent 调用成功 |
| 3 | Linux systemd 服务缺 `HOME` 且 `PrivateTmp=true` 导致 `npx`/`/tmp` 数据目录不可用 | unit 注入 `Environment=HOME=...`；默认 unit 拒绝 `/tmp` 配置并文档说明 | systemd 服务 43 工具、reload、卸载全部通过 |
| 4 | `process.Tree.Stop` 在 SIGKILL 后立即返回，孙进程可能短暂为僵尸导致测试偶发失败 | POSIX `Stop` 增加 `waitGroupGone` 轮询至进程组消失（有界） | `go test -race` 通过；进程组清理测试稳定 |

## 5. 未执行 / 已知限制（如实披露）

- Windows **arm64** 仅交叉编译（产出 `.exe`），未在 arm64 设备实测；Windows amd64 已实机通过。
- Windows 控制台撤离时的 `Ctrl+C` 信号路径未通过 SSH 交互测试（服务模式 `sc stop` 已验证优雅关闭与 Job 清理）。
- Windows 本地 `pi` CLI 未配置模型 API 凭据，因此 Windows 侧真实 AI Agent 测试采用「WSL 侧真实 Agent 经 SSH 隧道调用 Windows 上的 mcp-hub」；Windows 上的 mcp-hub 本身为原生 exe，其真实 MCP 上游（远程 HTTP + 本地 npx.cmd stdio）与工具调用均为 Windows 侧执行。未将 API 密钥复制到 Windows 临时目录。
- macOS 未测试。
- 测试产生的 Linux systemd 服务、`/etc/mcp-hub/mcp-hub-fulltest.yaml`、`/var/lib/mcp-hub/fs-test`、Windows 服务 `mcp-hub-test` 与临时目录均已清理；Windows 测试日志已回收至 `artifacts/windows-test/`。


## 6. Docker 容器复测（2026-12-31，TUN 网络开启后）

此前因网络无法拉取基础镜像未完成，本次在用户开启 TUN 网络转发后复测通过：

- `docker build --build-arg VERSION=0.2.0 -t mcp-hub:test .` 成功（`artifacts/docker-build.log`），distroless 非 root 镜像；镜像内二进制随 `--build-arg VERSION` 注入版本（未传参默认 `dev`）。
- 运行配置：挂载 `/etc/mcp-hub/config.yaml:ro`（`listen: 127.0.0.1:8080`，容器内 `--listen 0.0.0.0:8080` 覆盖；`allow_remote: true`、`allowed_hosts: ["localhost","127.0.0.1"]`、`auth.enabled: true` + Token；Context7 上游 `allow_private: true`）。
- 实测结果：
  - `docker run -d ... -p 127.0.0.1:18084:8080` 容器 `running`；
  - `GET /healthz` → 200 `{"status":"ok"}`；`GET /readyz` → 200 `{"status":"ready"}`；
  - `GET /metrics` 无 Token → 401，有 Token → 200；
  - `POST /mcp`（2026-07-28，Bearer Token）`tools/list` → `['context7__query-docs','context7__resolve-library-id']`（容器内访问远程 Context7 成功）；
  - `docker stop -t 10` 退出码 0，容器 `exited exit=0`（优雅关闭）；
  - 容器日志为结构化 JSON，无 Token/敏感值。
- 注意：distroless 镜像不含 Node/Python，只适用于 HTTP/SSE 上游；stdio（如 `npx`）上游需基于带对应运行时的镜像扩展。
