# 部署说明

mcp-hub 是单机自托管单体程序：一个静态二进制 + 一个 YAML 配置文件。首版不依赖数据库、Redis 或 Kubernetes。

## 1. 二进制部署（systemd）

```sh
# 1. 创建系统用户与目录
useradd --system --home-dir /var/lib/mcp-hub --shell /usr/sbin/nologin mcp-hub
install -d -o mcp-hub -g mcp-hub /etc/mcp-hub /var/lib/mcp-hub

# 2. 安装二进制（以下三种方式任选其一）
# 方式 A：从 GitHub Releases 下载静态二进制 tar.gz（或 .deb/.rpm，见 docs/RELEASE.md）
#   tar -xzf mcp-hub_<version>_linux_amd64.tar.gz && sudo install -m 0755 mcp-hub /usr/local/bin/mcp-hub
# 方式 B：本地构建（CGO_ENABLED=0 纯 Go 静态链接，不依赖 glibc）
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/0x5c0f/mcp-hub/internal/cli.Version=$(date +%Y%m%d)" \
  -o dist/mcp-hub ./cmd/mcp-hub
install -m 0755 dist/mcp-hub /usr/local/bin/mcp-hub

# 3. 复制示例配置（默认仅回环监听、auth.enabled=false，本机可直接使用）
install -m 0640 -o root -g mcp-hub examples/config.yaml /etc/mcp-hub/config.yaml
$EDITOR /etc/mcp-hub/config.yaml
#    如需鉴权或对外提供服务：先执行 `mcp-hub token generate --name server --profile default`，
#    再按配置注释同时设置 auth.enabled: true + token_hash、server.listen 为非回环地址、
#    server.allow_remote: true、server.allowed_hosts（0.0.0.0 时必填）
mcp-hub check-config --config /etc/mcp-hub/config.yaml

# 5. 安装 systemd 服务
cp deploy/mcp-hub.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now mcp-hub
systemctl status mcp-hub
journalctl -u mcp-hub -f
```

- 配置改动后：`mcp-hub check-config --config /etc/mcp-hub/config.yaml && systemctl reload mcp-hub`（发送 SIGHUP，热重载）。
- **Linux systemd 下的 Node/npx PATH**：systemd 默认 `PATH` 通常为 `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`，不包含 fnm/nvm/用户级 Node 目录；若 `command` 写成 `npx` 裸命令或路径形式脚本的 shebang 为 `#!/usr/bin/env node`，服务启动时会找不到 `node`（典型报错 `exec: "npx": executable file not found in $PATH` 或 `env: 'node': No such file or directory`）。自 `v0.2.1-rc.4` 起（`rc.5` 完善符号链接与 Windows `PATH`/`Path` 大小写边界），当 `command` 为路径形式（如 `/opt/node/bin/npx` 或指向它的符号链接）时，mcp-hub 会把命令所在目录及符号链接链上的目标目录**追加**到子进程 `PATH` 末尾（仅当宿主 `PATH` 中尚无同名解释器时才会选中该目录；显式 `env.PATH` 顺序优先，已存在不重复，显式空 `PATH` 不注入）；相对路径按 mcp-hub 进程当前工作目录解析。使用裸命令 `npx` 或旧版本时，请在对应 stdio 上游显式配置：
  ```yaml
  env:
    PATH: "/opt/node/bin:${ENV:PATH}"
  ```
  或把 Node 安装目录加入 systemd unit 的 `Environment=PATH=...`（或系统 `/etc/environment`）后 `systemctl daemon-reload && systemctl restart mcp-hub`。同时确保服务用户对 Node/包缓存目录有读/写权限。
- 停止：`systemctl stop mcp-hub`（SIGTERM，优雅停机）。
- 服务模板已包含 `NoNewPrivileges`、`PrivateTmp`、`ProtectSystem=strict` 等加固项；如 stdio 上游需要写更多目录，按需调整 `ReadWritePaths`。`ProtectHome=read-only` 下 `npx` 无法写 `~/.npm`，此时为上游显式配置可写的 `npm_config_cache`（如 `/var/lib/mcp-hub/npm-cache`）并加入 `ReadWritePaths`。

### 发行版兼容性（Debian 系 / RHEL 系）

- 二进制使用 `CGO_ENABLED=0` 编译，是**完全静态链接**的纯 Go 程序（`file` 显示 `statically linked`，`ldd` 为 not a dynamic executable），不依赖 glibc 版本，因此不区分 Debian 系与 RHEL 系。
- 提供的包：`.deb`（Debian/Ubuntu，`amd64`/`arm64`）、`.rpm`（RHEL/CentOS/Rocky/Alma/Fedora/openEuler，`amd64`→`x86_64`、`arm64`→`aarch64`）、通用 `.tar.gz`。所有包均不声明外部动态库依赖。
- 包里文件：`/usr/bin/mcp-hub`、`/usr/lib/systemd/system/mcp-hub.service`、`/etc/mcp-hub/config.yaml.example`、`/usr/share/doc/mcp-hub/{README.md,LICENSE}`；不会自动覆盖 `/etc/mcp-hub/config.yaml` 或启用服务。
- 发布/推送 tag 计划与 GitHub Actions 说明见 [`docs/RELEASE.md`](RELEASE.md)。

## 2. Docker

```sh
docker build --build-arg VERSION=0.2.0 -t mcp-hub:0.2.0 .
docker run --rm --name mcp-hub \
  -p 127.0.0.1:8080:8080 \
  -v /etc/mcp-hub/config.yaml:/etc/mcp-hub/config.yaml:ro \
  mcp-hub:0.2.0
```

容器注意事项：

- 镜像运行于 distroless 非 root 用户，无 shell、无 Node/Python。**stdio 上游**（如 `npx`）在该镜像内不可用；如需要请在 Dockerfile 的最终阶段换用带对应运行时的基础镜像（如 `debian:bookworm-slim`）并安装依赖。
- 镜像默认以 `serve --config /etc/mcp-hub/config.yaml --listen 0.0.0.0:8080` 启动，因此挂载的配置必须显式配置：
  - `server.allow_remote: true`
  - `server.allowed_hosts`: 实际访问的 Host（如 `localhost`、`hub.example.com`）
  - `auth.enabled: true` 与至少一个有效 Token（否则启动校验会拒绝非回环监听）。
- 挂载配置时注意文件权限（distroless nonroot 用户 UID 65532 需可读配置，建议宿主机配置 `chmod 644`）；`${FILE:...}` 引用的文件也需挂载进容器。
- 已实测（2026-12-31，启用 TUN 网络后）：`docker build --build-arg VERSION=0.2.0 -t mcp-hub:test .` 构建成功；挂载上述配置运行后 `/healthz`、`/readyz` 200，`/metrics` 无 Token 401 / 有 Token 200，`tools/list` 经容器内上游成功返回 `context7__query-docs`、`context7__resolve-library-id`，`docker stop` 退出码 0。
- 健康检查可使用 `wget`/`curl` 的外部探针访问 `/healthz` 或 `/readyz`（distroless 内无工具）。

## 3. Windows 支持与系统服务

- 构建：`VERSION=0.2.0 ./scripts/build.sh` 会产出 `dist/mcp-hub-windows-amd64.exe`、`dist/mcp-hub-windows-arm64.exe`（`CGO_ENABLED=0` 静态 exe）。
- 运行（控制台）：`mcp-hub-windows-amd64.exe init` 生成配置 → 编辑 → `mcp-hub-windows-amd64.exe check-config` → `mcp-hub-windows-amd64.exe serve --config mcp-hub.yaml [--listen 127.0.0.1:8080]`，`Ctrl+C` 优雅退出。
- 安装为 Windows 系统服务（管理员终端）：

```powershell
mcp-hub-windows-amd64.exe service install --config C:\mcp-hub\mcp-hub.yaml --listen 127.0.0.1:8080
# 可选：--name <服务名> --log-file C:\mcp-hub\mcp-hub.log --no-start
# Windows 服务默认以 LocalSystem 运行，已配置 2s/5s 重启恢复策略；--log-file 默认写配置同目录 mcp-hub.log，需自行轮转/清理
sc query mcp-hub
mcp-hub-windows-amd64.exe service uninstall --name mcp-hub
```

- 服务模式下日志写入 `--log-file`（默认配置文件同目录 `mcp-hub.log`）；Windows 没有 `SIGHUP`，配置修改后重启服务：`sc stop mcp-hub && sc start mcp-hub`（或卸载/重装）。
- `stdio` 上游（如 `command: C:\tools\nodejs\npx.cmd`, `args: ["-y", "@modelcontextprotocol/server-filesystem", "C:\data"]`）通过 Windows Job Object 管理子进程树；`.cmd/.bat` 自动经 `cmd.exe /d /s /c` 启动，服务停止时 `TerminateJobObject` 清理所有子进程（实测停止服务后 mcp-hub/ cmd / npx / node 进程全部退出）。配置 `cwd`/`args` 使用 Windows 路径与盘符。
- **Windows 服务下的 Node/npx PATH（重要）**：SCM 服务以 `LocalSystem` 或其他服务账户运行时，其 `PATH` 通常不包含用户级 Node.js 安装目录（例如 `C:\tools\nodejs`）。`npx.cmd`/npm 生成的 `.bin` 包装脚本会回退执行 `node`，若 `PATH` 中找不到 `node`，上游进程会立即以 `exit status 1` 退出（常见 stderr：`'"node"' 不是内部或外部命令`）。
  - 自 `v0.2.1-rc.4` 起（`rc.5` 完善符号链接与 `PATH`/`Path` 大小写归一）：当 `command` 写成路径（如 `C:\tools\nodejs\npx.cmd` 或 `/opt/node/bin/npx`）时，mcp-hub 会把命令所在目录及符号链接链上的目标目录**追加**到子进程 `PATH` 末尾（保留显式 `env.PATH` 顺序；已存在则不重复；显式空 `PATH` 不注入；仅当宿主 `PATH` 中尚无同名解释器时才会选中命令目录）；环境变量名在 Windows 下大小写不敏感合并（显式 `env.PATH` 不会被继承的 `Path` 覆盖）。相对路径按 mcp-hub 进程当前工作目录解析。
  - 仍建议在服务场景显式补齐 `PATH`（兼容旧版本且语义更清晰）：
  ```yaml
  upstreams:
    - name: playwright
      transport: stdio
      command: 'C:\tools\nodejs\npx.cmd'
      args: ["-y", "@playwright/mcp@latest"]
      env:
        PATH: "C:\\tools\\nodejs;${ENV:PATH}"
  ```
  - 若 `command` 只写裸命令名（如 `npx`），请把 Node 目录加入服务/系统 `PATH`（或改用 `command` 绝对路径 + 上面的 `env.PATH` 写法）后重启服务。
  - 该问题只影响 stdio 上游；远程 `streamable_http` 上游（如 Context7）不依赖本地 Node，仍可正常调用。
- 环境变量白名单：Windows 默认继承 `Path`/`SystemRoot`/`ComSpec`/`PATHEXT`/`USERPROFILE`/`APPDATA`/`LOCALAPPDATA`/`ProgramFiles`/`TEMP` 等（大小写不敏感）；如需其他变量用上游 `env_allow` 或 `env`。

## 4. Linux service 命令

```sh
# 推荐先创建用户（自动建立同名组或使用已有组；安装器会读取 passwd 的 primary gid）
sudo useradd --system --user-group --home-dir /var/lib/mcp-hub --shell /usr/sbin/nologin mcp-hub
sudo ./dist/mcp-hub service install --config /etc/mcp-hub/config.yaml --user mcp-hub --listen 127.0.0.1:8080
# 仅预览 unit：加 --dry-run；写入但不启动：--no-start；自定义路径：--unit-dir ./units
# 如确需以 root 运行：必须显式加 --allow-root（默认拒绝安装 root 服务）
sudo ./dist/mcp-hub service uninstall --name mcp-hub
```

- 安装前会用与 `check-config` 相同的规则校验配置（含 `--listen` 远程访问闸门），并校验 `--user` 必须存在；`--name` 仅允许字母/数字/`_`/`.`/`-` 且禁止 `..`（uninstall 同样校验，防路径穿越）。
- 生成的 unit 自动写入 `User=<user>`、`Group=<primary group>`、`Environment=HOME=<服务用户 home>`（实测 systemd 系统服务下 `npx` 启动必需，且 `--user nobody` 会得到 `/nonexistent`），并使用 `NoNewPrivileges=true`、`PrivateTmp=true`、`ProtectSystem=full` 等加固项；仓库 `deploy/mcp-hub.service` 是另一份更严格（`ProtectSystem=strict`/`ProtectHome=read-only`/`ReadWritePaths`）的示例模板，可按需手动使用。
- 因 `PrivateTmp=true`：**配置文件与 stdio 上游允许访问的数据目录不要放在 `/tmp` 或 `/var/tmp`**（服务内不可见；默认系统 unit 安装时会直接拒绝 `/tmp` 配置路径，`--dry-run` 与自定义 `--unit-dir` 会给出警告），请使用 `/etc/mcp-hub/`、`/var/lib/mcp-hub/` 等持久路径。
- `--log-file` 无内置轮转：示例 logrotate 配置（`/etc/logrotate.d/mcp-hub`）：

```
/var/log/mcp-hub.log {
  weekly
  rotate 8
  compress
  missingok
  notifempty
  copytruncate
}
```
- 已实测：`service install`（自动 daemon-reload + enable --now）→ `/healthz`/`/readyz` → 3 个真实 MCP 上游（Context7 + npx filesystem + npx everything）43 工具 → `systemctl reload`（SIGHUP 配置重载）→ `service uninstall` 停止并移除 unit。

## 5. 反向代理（nginx / Caddy 等）

推荐 `server.listen: 127.0.0.1:8080`，由同机反向代理终止 TLS 后转发：

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;   # 注意：mcp-hub 不信任该头做同源判断
    proxy_buffering off;                           # SSE / subscriptions/listen 必要
    proxy_read_timeout 3600s;
}
```

- 把对外域名写入 `server.allowed_hosts`（如 `["hub.example.com"]`）。
- 浏览器客户端如果来自其它 Origin，把 `https://<origin>` 加入 `server.allowed_origins`；若与入口同源则无需配置。
- `Mcp-Session-Id`、`Authorization`、`Mcp-*` 请求头需原样透传（nginx 默认透传）。`X-Request-Id` 由 mcp-hub 生成。
- 代理到 `127.0.0.1` 上游时所需的 SSRF 例外属于**上游方向**，与下游代理无关。

## 6. 安全基线

- 默认只监听 `127.0.0.1`。
- 生产部署务必启用鉴权，Token 只通过 `Authorization: Bearer` 传递，配置文件只保存 `token_hash`。
- `/metrics` 默认要求有效 Token；`/healthz`、`/readyz` 不要求鉴权且不返回敏感信息。
- 上游 HTTP 默认拒绝回环/私网/链路本地/云元数据；确需本地 HTTP 上游时按上游配置 `allow_private: true`（链路本地与元数据永不放行）。
- 日志不记录 Token、Authorization、环境变量值、工具参数/结果、上游原始错误文本；`--log-level debug` 会输出更多内部诊断（类型/计数），但同样遵守脱敏规则。

## 7. 升级与回滚

- 原地替换二进制并重启（`systemctl restart mcp-hub`）；配置 `version: 1` 保持兼容。
- 新配置先 `check-config` 再部署；`SIGHUP` 热重载解析/校验失败会保留旧配置继续服务。
- 移除上游后该上游进程/连接在其在途请求排空后被终止（`security.reload.upstream_drain_timeout` 上限）。
