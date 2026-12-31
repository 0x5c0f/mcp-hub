# 发布、打包与推送计划（GitHub Actions）

仓库：<https://github.com/0x5c0f/mcp-hub>
本文件约定：**打包/发布只由推送 tag 触发**（不因 push branch 自动发布），并说明 tag 规则、产物、静态链接保证与首次推送步骤。

## 1. 分支与工作流

| 文件 | 触发 | 作用 |
|---|---|---|
| `.github/workflows/ci.yml` | `push` / `pull_request`（任意分支/tag） | 质量门禁：`gofmt`、`go vet`（Linux + Windows）、`go test -race ./...`、Windows 交叉构建、`scripts/build.sh`、`scripts/smoke.sh` |
| `.github/workflows/release.yml` | 仅 `push` tag `v*` | 校验 tag 格式 → 构建静态二进制 → 打包 → 冒烟 → 创建 GitHub Release/Prerelease |
| `.github/workflows/release.yml` 中的 `prepare` job | 仅 tag | 校验：只有 `vX.Y.Z` 或 `vX.Y.Z-rc.N` 被视为发布 tag；其他 tag 允许推送，但标记 `valid=false`，`build`/`publish` 跳过，工作流不报错、不产生 Release |

> 正常情况下只需要维护 `main` 分支；功能分支/PR 可正常触发 CI，但不产生 release。**推送 tag 是唯一发布开关。**

## 2. Tag 规则

| Tag 形式 | GitHub Release 类型 | 说明 |
|---|---|---|
| `vX.Y.Z-rc.N`（如 `v0.2.0-rc.1`） | **Pre-release** | 推送预发布版本；`prerelease=true`、`make_latest=false`（不覆盖 Latest） |
| `vX.Y.Z`（如 `v0.2.0`） | **正式 Release** | 推送正式版本；`prerelease=false`、`make_latest=true` |
| 其他任意 tag（如 `v1.0`、`v1.2.3-beta.1`、`test`） | 不发布 | 允许推送；`prepare` 输出 notice 并设 `valid=false`，`build`/`publish` 自动跳过，不构建/不产生 Release（工作流整体成功） |

说明：
- 版本号去掉前缀 `v` 作为二进制版本（通过 `-X github.com/0x5c0f/mcp-hub/internal/cli.Version=<version>` 注入）、包版本与产物文件名。
- 预发布版本在 Debian 包中写作 `0.2.0~rc.1-1`（保证升级排序低于正式版），RPM 写作 `0.2.0-0.rc.1`。
- 当前**仅支持 `-rc.N` 预发布后缀**；其他 tag（含 alpha/beta 或非 `vX.Y.Z` 形式）允许推送但不会产生 Release；如未来需要 alpha/beta 发布，可在 `release.yml` 的 `prepare` 步骤与 `scripts/package-release.sh` 扩展。

> **升级提示（v0.2.1-rc.4 起）**：仓库不再跟踪根目录 `mcp-hub.yaml`，并将其加入 `.gitignore`；从旧版本 `git pull` 时工作区中被跟踪的旧 `mcp-hub.yaml` 会被删除，如本地有修改请先备份到其他路径；之后可用 `mcp-hub init` 重新生成本地配置。

## 3. 发布产物（每次 tag）

`scripts/package-release.sh <version>` 生成到 `release/`：

| 产物 | 目标平台 / 包管理器 | 内容 |
|---|---|---|
| `mcp-hub_<ver>_linux_amd64.tar.gz`、`linux_arm64.tar.gz` | 所有 Linux 发行版 | 静态 `mcp-hub`、`mcp-hub.service`、`config.yaml.example`、`README.md`、`LICENSE` |
| `mcp-hub_<ver>_linux_amd64.deb`、`linux_arm64.deb` | Debian / Ubuntu 系列 | 同上安装到 `/usr/bin/mcp-hub`、`/usr/lib/systemd/system/mcp-hub.service`、`/etc/mcp-hub/config.yaml.example`、`/usr/share/doc/mcp-hub/*` |
| `mcp-hub_<ver>_linux_amd64.rpm`、`linux_arm64.rpm` | RHEL / CentOS / Rocky / Alma / Fedora / openEuler | 同上（arch 映射为 `x86_64`/`aarch64`） |
| `mcp-hub_<ver>_windows_amd64.zip`、`windows_arm64.zip` | Windows 10+ | `mcp-hub.exe`、`config.yaml.example`、`README.md`、`LICENSE` |
| `SHA256SUMS` | 所有 | 相对文件名 SHA-256，工作流内执行 `sha256sum -c` 自检 |

## 4. 静态链接与 Linux 发行版兼容

- 所有 Go 二进制均使用 `CGO_ENABLED=0` 构建，**纯静态链接**、无 glibc 依赖；工作流在打包前强制检查 `file dist/mcp-hub-linux-* | grep 'statically linked'`，`ldd` 应为 `not a dynamic executable`。
- 因此同一个二进制可运行在主流 Debian 系（Debian/Ubuntu/Deepin/UOS 等）与 RHEL 系（RHEL/CentOS/Rocky/Alma/Fedora/openEuler 等），不受 glibc 版本差异影响；唯一要求是内核架构匹配（amd64/arm64）。
- `.deb`/`.rpm` 仅作为安装封装（`dpkg`/`rpm` 只负责落盘文件），包本身**不声明**外部动态库依赖。
- 运行时依赖（按需）：需要 stdio 上游（`npx`/`uvx` 等）时由系统提供 Node/Python 与网络；纯 HTTP/SSE 上游无额外依赖；systemd 用于 `service install`/unit（也可直接前台运行）。

## 5. 工作流步骤（release.yml）

1. `prepare`：校验 tag 格式，解析 `version`/`prerelease`。
2. `build`：
   - `actions/checkout` + `actions/setup-go`（Go 1.25.x）
   - 安装固定版本 `nfpm v2.49.2`（仅用于生成 `.deb`/`.rpm`）
   - 质量门禁：`gofmt -l` 为空、`go vet`、`GOOS=windows go vet`、`go test -race -count=1 ./...`
   - `VERSION=<version> ./scripts/build.sh`（linux amd64/arm64 + windows amd64/arm64 exe + 宿主二进制），并校验 Linux 二进制为静态链接
   - `PATH=/usr/local/bin:$PATH ./scripts/package-release.sh <version> "$GITHUB_WORKSPACE/release"`，校验 `SHA256SUMS`
   - `VERSION=<version> ./scripts/smoke.sh`（真实二进制冒烟）
   - 上传 `release/*` artifacts
3. `publish`：使用 `softprops/action-gh-release@v2` 创建 Release（`prerelease` 由 tag 是否有 `-rc.N` 决定；`make_latest` 仅正式版为 true；附件为全部 release 文件）。

## 6. 推送计划（首次与后续发版）

### 6.1 首次推送

```bash
cd /root/Projects/mcp-hub
git init -b main
git add .
git commit -m "feat: initial mcp-hub implementation, docs and release workflows"
git remote add origin https://github.com/0x5c0f/mcp-hub.git
git push -u origin main          # 触发 ci.yml（不会触发 release.yml）
```

### 6.2 预发布验证（推荐先推 rc）

```bash
git tag -a v0.2.0-rc.1 -m "mcp-hub v0.2.0-rc.1"
git push origin v0.2.0-rc.1     # 触发 release.yml → GitHub Pre-release
```

在 GitHub Actions/Releases 页面确认：
- `prepare` 通过，`build` 四项（Linux/Windows amd64/arm64）全部通过；
- Release 标记为 **Pre-release**，Latest 未变化；
- 附件 9 项 + `SHA256SUMS` 齐全；下载 `mcp-hub_0.2.0-rc.1_linux_amd64.deb` 可安装并运行 `mcp-hub version`。

### 6.3 正式发布

验证 rc 无误后：

```bash
git tag -a v0.2.0 -m "mcp-hub v0.2.0"
git push origin v0.2.0          # 触发 release.yml → 正式 Release（Latest）
```

### 6.4 后续版本

1. 在 `main` 上合并/提交代码并等待 CI 绿；
2. 需要冒烟可先打 `vX.Y.(Z+1)-rc.1`（预发布不占 Latest）；
3. 稳定后打 `vX.Y.(Z+1)` 正式 tag；
4. 不建议对已推送 tag 强推/移动（会重复触发 release，可能覆盖已有资产）；如需撤回：
   - 在 GitHub UI 删除 Release 与 tag（或 `git push origin :refs/tags/<tag>`），Actions 不会自动删除 release，需要手动清理。

### 6.5 本地复现打包（不上传）

```bash
VERSION=0.2.0 ./scripts/build.sh
PATH="$(go env GOPATH)/bin:$PATH" NFPM=nfpm ./scripts/package-release.sh 0.2.0 release
(cd release && sha256sum -c SHA256SUMS)
# 或通过 Docker 验证（有 Docker 环境）
docker build --build-arg VERSION=0.2.0 -t mcp-hub:0.2.0 .
```

> 本环境已用 `nfpm v2.49.2` 实测：`0.2.0` 与 `0.2.0-rc.1` 均成功生成 `.deb`/`.rpm`/`.tar.gz`/`.zip`/`SHA256SUMS`，并验证 `.deb` 版本分别为 `0.2.0-1`、`0.2.0~rc.1-1`，Linux 二进制 `file` 为 `statically linked`。

## 7. 发布前检查清单

- [ ] `main` 上 CI（`ci.yml`）全绿（gofmt/vet/race test/Windows build/smoke）
- [ ] 版本号与 README/docs/命令行版本一致（tag 注入版本）
- [ ] Linux 二进制为静态链接（工作流强制检查）
- [ ] rc 预发布验证通过后再推正式 tag
- [ ] 确认 Release 的 Prerelease/Latest 标记、附件列表与 SHA256SUMS
- [ ] 更新 README 中指向最新版本的安装示例（如需要）

## 8. 本次实际发布验证记录（2026-12-31）

已在仓库 <https://github.com/0x5c0f/mcp-hub> 完成真实推送与 Actions 验证：

| 步骤 | 结果 |
|---|---|
| `git push -u origin main` | `main` 推送成功，`ci.yml` 运行成功（run `52920297987`，约 2m36s，全步骤绿） |
| 推送 `v0.2.0-rc.1` | `release.yml` 运行成功（run `52920693213`，prepare/build/publish 全部绿）：创建 `mcp-hub v0.2.0-rc.1` **Pre-release**（`prerelease=true`，未更新 Latest），9 个附件（8 个平台包 + `SHA256SUMS`）；下载其中 `linux_amd64.tar.gz` 并按 `SHA256SUMS` 校验通过 |
| 推送 `v0.2.0` | `release.yml` 运行成功（run `52921019907`）：创建 `mcp-hub v0.2.0` **最新正式 Release**（`prerelease=false`，`releases/latest` 指向 v0.2.0），9 个附件齐全 |
| 推送非发布 tag `v0.2.0-beta.1`（测试后已删除） | `release.yml` run `52921366217`：`prepare` 成功返回 `valid=false`，`build` 与 `publish` 自动跳过，工作流成功结束，**未创建 Release**；确认“其他 tag 允许但不产生 release” |
| Release 页面 | <https://github.com/0x5c0f/mcp-hub/releases> |
| 推送 `v0.2.1-rc.1`（配置项审计修复后的预发布） | `release.yml` run `52926449528` 成功：创建 `mcp-hub v0.2.1-rc.1` **Pre-release**（`prerelease=true`，Latest 仍为 `v0.2.0`），9 个附件齐全；下载 `linux_amd64.tar.gz` 按 `SHA256SUMS` 校验通过，二进制 `version` 输出 `0.2.1-rc.1` 且 `file` 为静态链接；`.deb` 版本为 `0.2.1~rc.1-1` |
| 推送 `v0.2.1-rc.2`（DEBUG 日志增强后的预发布） | `release.yml` run `52933419234` 成功：创建 `mcp-hub v0.2.1-rc.2` **Pre-release**（`prerelease=true`，Latest 仍为 `v0.2.0`），9 个附件齐全；下载 `linux_amd64.tar.gz` 按 `SHA256SUMS` 校验通过，二进制 `version` 输出 `0.2.1-rc.2` 且 `file` 为静态链接 |
| 推送 `v0.2.1-rc.3`（全面复核整改后的预发布） | `release.yml` run `52938516432` 成功：创建 `mcp-hub v0.2.1-rc.3` **Pre-release**（`prerelease=true`，Latest 仍为 `v0.2.0`），9 个附件齐全；下载 `linux_amd64.tar.gz` 按 `SHA256SUMS` 校验通过，二进制 `version` 输出 `0.2.1-rc.3` 且 `file` 为静态链接 |
| 推送 `v0.2.1-rc.4`（stdio 路径命令自动补齐 PATH + 移除跟踪 `mcp-hub.yaml`） | `release.yml` run `52959907472` 成功：创建 `mcp-hub v0.2.1-rc.4` **Pre-release**（`prerelease=true`，Latest 仍为 `v0.2.0`），9 个附件齐全；下载 `linux_amd64.tar.gz` 按 `SHA256SUMS` 校验通过，二进制 `version` 输出 `0.2.1-rc.4` 且 `file` 为静态链接 |
| 推送 `v0.2.1-rc.5`（复核整改：符号链接命令目录 + Windows `PATH`/`Path` 合并） | `release.yml` run `52965756247` 成功：创建 `mcp-hub v0.2.1-rc.5` **Pre-release**（`prerelease=true`，Latest 仍为 `v0.2.0`），9 个附件齐全；下载 `linux_amd64.tar.gz` 按 `SHA256SUMS` 校验通过，二进制 `version` 输出 `0.2.1-rc.5` |
| 推送 `v0.2.1`（正式版） | `release.yml` run `52973344417` 成功：创建 `mcp-hub v0.2.1` **Latest 正式 Release**（`prerelease=false`，`releases/latest` 指向 `v0.2.1`），9 个附件齐全；下载 `linux_amd64.tar.gz` 按 `SHA256SUMS` 校验通过，二进制 `version` 输出 `0.2.1` 且 `file` 为静态链接 |
