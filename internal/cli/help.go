package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"strings"
)

// wantsHelp reports whether args explicitly request help before "--".
func wantsHelp(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return false
}

// parseFlags parses args, printing help to stdout on -h/--help (exit 0) and
// flag errors to stderr (exit 2). It uses flag.Parse semantics so values like
// `--config --help` are treated as a flag value (and fail later as a bad path).
func parseFlags(fs *flag.FlagSet, args []string, help func(io.Writer), stdout, stderr io.Writer) (done bool, code int) {
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	fs.Usage = func() { help(&buf) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = stdout.Write(buf.Bytes())
			return true, 0
		}
		_, _ = stderr.Write(buf.Bytes())
		if buf.Len() == 0 {
			fmt.Fprintln(stderr, err)
		}
		return true, 2
	}
	return false, 0
}

var serviceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func validServiceName(name string) bool {
	return serviceNameRe.MatchString(name) && !strings.Contains(name, "..")
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func printTopHelp(w io.Writer) {
	fmt.Fprintf(w, `mcp-hub %s — 独立自托管的 MCP 聚合网关（self-hosted MCP aggregation gateway）

将多个上游 MCP Server（stdio / Streamable HTTP / Legacy HTTP+SSE）聚合为一个
统一的 MCP Server，对外提供 Streamable HTTP 入口，并提供 Token→Profile 权限隔离、
工具折叠、配置热重载、SSRF 防护、Prometheus 指标与系统服务安装。

用法:
  mcp-hub <命令> [选项] [参数]
  mcp-hub help [命令]             查看命令帮助（等同 <命令> --help）

命令:
  serve         启动网关（默认读取 ./mcp-hub.yaml；提供 /mcp、/healthz、/readyz、/metrics）
  check-config  校验配置文件与监听覆盖（不启动服务、不连接上游）
  init          生成完整、规范、可直接 check-config 的默认配置模板
  token         管理访问 Token：generate 生成新 Token 与其哈希；hash 由 stdin 计算哈希
  service       安装/卸载系统级服务：Linux systemd，Windows SCM（install | uninstall）
  version       输出版本、Go 版本与运行平台
  help          显示本帮助或某个命令/子命令的帮助

常用环境变量:
  MCP_HUB_CONFIG        --config 未指定时的配置文件路径（默认 ./mcp-hub.yaml）
  MCP_HUB_LISTEN        --listen 未指定时的监听地址覆盖（host:port）
  MCP_HUB_LOG_LEVEL     serve 日志级别默认值（debug|info|warn|error）
  MCP_HUB_LOG_FORMAT    serve 日志格式默认值（json|text）

信号与退出:
  Linux:   SIGHUP 热重载配置；SIGTERM/SIGINT 优雅退出（第二次信号强制退出）
  Windows: Ctrl+C 优雅退出；无 SIGHUP，热重载需重启服务
  退出码:  0 成功；1 运行时错误；2 配置/用法错误

示例:
  mcp-hub init
  mcp-hub check-config --config ./mcp-hub.yaml
  mcp-hub serve --listen 127.0.0.1:8080
  mcp-hub token generate --name laptop --profile default
  mcp-hub service install --config /etc/mcp-hub/mcp-hub.yaml --user mcp-hub

运行 'mcp-hub help <命令>' 查看各命令的详细选项说明。
`, Version)
}

func printServeHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub serve — 启动 MCP 聚合网关

读取配置文件（可用 --config / MCP_HUB_CONFIG 指定，默认 ./mcp-hub.yaml），校验后启动：
  · MCP 入口: Streamable HTTP <server.mcp_path>（默认 /mcp），同时支持 2026-07-28 无状态
    与旧版（≤2025-11-25）有状态会话
  · 健康检查: /healthz（存活）、/readyz（critical 上游就绪）、/metrics（Prometheus）
  · 上游: 按需懒启动/初始化，工具变更自动同步；退出时优雅停止上游与子进程树

选项:
  --config <path>          配置文件路径（默认读取环境变量 MCP_HUB_CONFIG，否则 ./mcp-hub.yaml）
  --listen <host:port>     覆盖配置文件中的 server.listen（如 127.0.0.1:8080）；也可用环境变量
                           MCP_HUB_LISTEN。覆盖后仍执行完整配置校验（非回环需 allow_remote、
                           auth.enabled=true 且至少一个有效 Token）；SIGHUP 热重载后仍生效
  --log-level <level>      日志级别: debug | info | warn | error（覆盖配置；空则用 MCP_HUB_LOG_LEVEL/配置）
  --log-format <format>    日志格式: json | text（覆盖配置；空则用 MCP_HUB_LOG_FORMAT/配置）
  --log-file <path>        将日志追加写入文件（便于 Windows 服务；默认输出到 stderr）
  --service-name <name>    Windows 服务名（由 service install 自动传入；通常无需手动指定）
  -h, --help               显示本帮助并退出

说明:
  · SIGHUP 热重载配置：解析/校验失败保留旧配置；被删除上游排空后停止
  · Windows 服务模式下由 SCM 管理启动/停止，不启用 SIGHUP
  · 退出码: 0 成功关闭；1 运行时错误（如端口占用、启动失败）；2 配置/用法错误
`)
}

func printCheckConfigHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub check-config — 校验配置文件

仅加载并完整校验配置（不启动监听、不启动上游进程/连接），适合在部署或 SIGHUP 前预检。
成功打印 ok（或 --json 输出机器可读结果）。

选项:
  --config <path>          配置文件路径（默认 MCP_HUB_CONFIG 或 ./mcp-hub.yaml）
  --listen <host:port>     用该监听地址覆盖 server.listen 后再校验（校验远程访问闸门）
  --json                   以 JSON 输出结果，例如 {"ok":true,"upstreams":1,"profiles":1}
  -h, --help               显示本帮助并退出

退出码: 0 配置有效；2 配置无效或读取失败（错误打印到 stderr，字段路径可读、不回显敏感值）
`)
}

func printInitHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub init — 生成默认配置模板

生成一份完整、规范、可直接通过 check-config 的配置模板，包含所有配置段、默认值说明、
远程 Streamable HTTP（Context7）示例与本地 stdio（npx）示例等。

选项:
  --output <path>, -o <path>  输出文件路径（默认 ./mcp-hub.yaml）
  --force                     目标文件已存在时覆盖（默认拒绝覆盖）
  -h, --help                  显示本帮助并退出

退出码: 0 成功；1 写入失败；2 参数错误或目标已存在且未指定 --force
`)
}

func printTokenHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub token — 管理访问 Token

子命令:
  generate   生成新的随机 Token（mcphub_ + 32 字节随机数的 base64url）及配置用 SHA-256 哈希
  hash       从标准输入读取一行 Token，输出 sha256:<hex>

选项:
  mcp-hub token generate [--name <name>] [--profile <profile>]
  mcp-hub token hash < token.txt
  mcp-hub help token generate | token hash

说明: 配置文件中只保存 token_hash，不保存明文 Token；明文只在 generate 时输出一次。
`)
}

func printTokenGenerateHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub token generate — 生成随机访问 Token 与配置哈希

生成高熵随机 Token 并在标准输出打印两行（不写文件、不写日志）：
  token: mcphub_<43 字符 base64url>
  token_hash: "sha256:<64 位小写 hex>"

将 token_hash 放入配置 auth.tokens[].token_hash，并向客户端提供 token 明文。

选项:
  --name <name>        Token 条目名称（配置 auth.tokens[].name，满足命名规则）
  --profile <profile>  绑定的 Profile 名称
  -h, --help           显示本帮助并退出

退出码: 0 成功；2 参数缺失或命名非法
`)
}

func printTokenHashHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub token hash — 计算 Token 的配置哈希

从标准输入读取一行 Token（自动去除末尾换行），输出 sha256:<hex>，用于核对或手写配置。
不读取、不修改配置文件，不向日志输出 Token。

用法: mcp-hub token hash < token.txt
选项: -h, --help  显示本帮助并退出
`)
}

func printServiceHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub service — 安装/卸载系统级服务

子命令:
  install     安装并启动系统服务
  uninstall   停止并卸载系统服务

平台:
  Linux   写入 systemd unit（默认 /etc/systemd/system/<name>.service）并执行
          systemctl daemon-reload / enable --now；支持 --user、--unit-dir
  Windows 通过服务控制管理器（SCM）创建自动启动服务；服务运行时以 Windows 服务模式工作，
          支持 --display-name，日志默认写入配置文件同目录 mcp-hub.log（或 --log-file）

查看子命令详细选项:
  mcp-hub help service install
  mcp-hub help service uninstall
`)
}

func printServiceInstallHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub service install — 安装并启动系统级服务

Linux（systemd，需 root 写 /etc/systemd/system）:
  生成 unit 并执行 systemctl daemon-reload 与 systemctl enable --now <name>.service
Windows（管理员终端）:
  通过 SCM 创建自动启动服务并启动；服务以 --service-name 传入的服务名运行 svc.Run，
  日志写入 --log-file（默认配置文件同目录 mcp-hub.log）

通用选项:
  --name <name>        服务名（默认 mcp-hub）
  --config <path>      配置文件路径（默认 MCP_HUB_CONFIG 或 ./mcp-hub.yaml；会转为绝对路径；
                       Linux 默认 unit 使用 PrivateTmp=true，配置与 stdio 数据目录不要放 /tmp）
  --listen <host:port> 传给服务的 --listen 监听覆盖（host:port）
  --log-file <path>    服务日志文件（Windows 默认 <配置目录>/mcp-hub.log；Linux 可选）
  --dry-run            仅打印将生成的 unit/服务配置，不写入系统、不启动
  --no-start           写入/安装服务但不启动
  -h, --help           显示本帮助并退出
`)
	fmt.Fprintln(w)
	if runtime.GOOS == "linux" {
		fmt.Fprint(w, `Linux 专属选项:
  --user <user>        以该用户/组运行（User/Group，并注入 Environment=HOME=<home>；必须存在；
                       强烈建议用于 stdio/npx 上游）
  --allow-root         允许未指定 --user 时以 root 运行（默认拒绝安装 root 服务）
  --unit-dir <dir>     unit 输出目录（默认 /etc/systemd/system，可用于预览/测试）
`)
	} else if runtime.GOOS == "windows" {
		fmt.Fprint(w, `Windows 专属选项:
  --display-name <text>  服务显示名称（默认 "mcp-hub MCP Aggregation Gateway"）
`)
	}
	fmt.Fprint(w, `
退出码: 0 成功；1 安装/启动/权限失败；2 参数或配置路径错误
`)
}

func printServiceUninstallHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub service uninstall — 停止并卸载系统级服务

Linux:   systemctl disable --now <name>.service，删除 unit 文件并 daemon-reload
Windows: 停止服务（等待停止完成）并从 SCM 删除服务（需管理员权限）

选项:
  --name <name>      服务名（默认 mcp-hub）
`)
	if runtime.GOOS == "linux" {
		fmt.Fprint(w, `  --unit-dir <dir>   unit 目录（默认 /etc/systemd/system）
`)
	} else if runtime.GOOS == "windows" {
		fmt.Fprint(w, `  --dry-run          仅打印将执行的操作，不修改 SCM
`)
	}
	fmt.Fprint(w, `  -h, --help         显示本帮助并退出

退出码: 0 成功；1 停止/删除失败；2 参数错误
`)
}

func printVersionHelp(w io.Writer) {
	fmt.Fprint(w, `mcp-hub version — 输出版本信息

输出格式: mcp-hub <version> (go <go version>, <GOOS>/<GOARCH>)
选项: -h, --help  显示本帮助并退出
`)
}

// runHelpCommand handles `mcp-hub help [command [subcommand]]`.
func runHelpCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printTopHelp(stdout)
		return 0
	}
	cmd := args[0]
	switch cmd {
	case "serve":
		printServeHelp(stdout)
	case "check-config":
		printCheckConfigHelp(stdout)
	case "init":
		printInitHelp(stdout)
	case "token":
		if len(args) > 1 {
			switch args[1] {
			case "generate":
				printTokenGenerateHelp(stdout)
				return 0
			case "hash":
				printTokenHashHelp(stdout)
				return 0
			default:
				fmt.Fprintf(stderr, "unknown token subcommand: %s\n", args[1])
				return 2
			}
		}
		printTokenHelp(stdout)
	case "service":
		if len(args) > 1 {
			switch args[1] {
			case "install":
				printServiceInstallHelp(stdout)
				return 0
			case "uninstall":
				printServiceUninstallHelp(stdout)
				return 0
			default:
				fmt.Fprintf(stderr, "unknown service subcommand: %s\n", args[1])
				return 2
			}
		}
		printServiceHelp(stdout)
	case "version":
		printVersionHelp(stdout)
	case "help":
		printTopHelp(stdout)
	default:
		fmt.Fprintf(stderr, "unknown help topic: %s\n", cmd)
		fmt.Fprintln(stderr, "run 'mcp-hub help' for the command list")
		return 2
	}
	return 0
}
