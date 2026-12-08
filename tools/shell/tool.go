package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/LaoQi/battlelab/tools/types"
	"github.com/LaoQi/battlelab/vbash"
)

type Config struct {
	Override  string
	LookPath  func(string) (string, error)
	Home      string
	Workspace func() string
	Console   Console
	Programs  []string
	Environ   func() []string
	Fence     *vbash.Fence
}

type request struct {
	Command     string
	TimeoutSec  int
	Interactive bool
	Cwd         string
}

type runArgs struct {
	Command     string `json:"command"`
	Timeout     int    `json:"timeout"`
	Cwd         string `json:"cwd"`
	Interactive bool   `json:"interactive"`
}

func parseRunArgs(raw string) (runArgs, error) {
	var args runArgs
	err := json.Unmarshal([]byte(raw), &args)
	return args, err
}

type Tool struct {
	profile   *profile
	programs  []string
	workspace func() string
	home      string
	console   Console
	environ   func() []string
	fence     *vbash.Fence
	ttyMu     sync.Mutex
}

func New(cfg Config) (*Tool, error) {
	lookPath := cfg.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	p, err := resolveProfile(cfg.Override, lookPath)
	if err != nil {
		return nil, err
	}
	programs := cfg.Programs
	if programs == nil {
		programs = probePrograms(platform.Programs, lookPath)
	}
	if p.Builtin && cfg.Environ == nil {
		return nil, errors.New(MsgVbashEnvironFmt)
	}
	return &Tool{
		profile:   p,
		programs:  programs,
		workspace: cfg.Workspace,
		home:      cfg.Home,
		console:   cfg.Console,
		environ:   cfg.Environ,
		fence:     cfg.Fence,
	}, nil
}

func (t *Tool) Name() string { return "run_shell" }

func (t *Tool) Definition() types.ToolDef {
	return toolDef(t.Name(), t.toolDesc(), runShellParams())
}

func (t *Tool) Interactive(argsJSON string) bool {
	args, err := parseRunArgs(argsJSON)
	return err == nil && args.Interactive
}

func (t *Tool) Invoke(ctx context.Context, argsJSON string) types.ToolResult {
	args, err := parseRunArgs(argsJSON)
	if err != nil {
		return types.ToolResult{Text: fmt.Sprintf(types.MsgParseArgs, err)}
	}
	res := t.run(ctx, request{
		Command:     args.Command,
		TimeoutSec:  args.Timeout,
		Interactive: args.Interactive,
		Cwd:         args.Cwd,
	})
	return types.ToolResult{Text: res.String(), Output: res.output()}
}

func (r *Result) output() *types.Output {
	out := &types.Output{
		ExitCode:    r.ExitCode,
		Duration:    r.Duration,
		Interrupted: r.Interrupted,
		NotStarted:  r.NotStarted,
		TimedOut:    r.TimedOut,
		Err:         r.Err,
	}
	if len(r.Stdout) > 0 {
		out.Streams = append(out.Streams, types.Stream{Chunks: r.Stdout})
	}
	if len(r.Stderr) > 0 {
		out.Streams = append(out.Streams, types.Stream{Stderr: true, Chunks: r.Stderr})
	}
	return out
}

func (t *Tool) run(ctx context.Context, req request) *Result {
	timeoutSec := effectiveTimeout(req.TimeoutSec, req.Interactive)
	explicit := req.Cwd != ""
	dir, err := t.resolveCwd(req.Cwd)
	if err != nil {
		return &Result{Command: req.Command, Err: err.Error()}
	}
	if !explicit {
		dir = t.workspaceDir()
	}
	t.ttyMu.Lock()
	defer t.ttyMu.Unlock()
	if t.console == nil {
		t.console = nullConsole{}
	}
	if t.profile.Builtin {
		// vbash 只有一条执行路径：外部命令一律经会话宿主，interactive 只影响
		// 输出是否泵到真实终端（宿主自己持有虚拟 pty，不需要向调用方借终端）。
		return defaultCwd(t.runVbash(ctx, req.Command, timeoutSec, dir, req.Interactive), explicit)
	}
	if req.Interactive {
		if res, ok := runFull(ctx, t.console, req.Command, timeoutSec, t.profile, dir); ok {
			return defaultCwd(res, explicit)
		}
		return &Result{Command: req.Command, Err: ErrNoLend.Error()}
	}
	return defaultCwd(runForeground(ctx, t.console, req.Command, timeoutSec, t.profile, dir, req.Interactive), explicit)
}

func defaultCwd(res *Result, explicit bool) *Result {
	if !explicit {
		res.Cwd = ""
		return res
	}
	// 与 vbash 的 pwd 同形态（正斜杠）：Windows 上 C:/a/b，POSIX 不变。
	res.Cwd = filepath.ToSlash(res.Cwd)
	return res
}

func (t *Tool) workspaceDir() string {
	if t.workspace == nil {
		return ""
	}
	return t.workspace()
}

func (t *Tool) resolveCwd(cwd string) (string, error) {
	if cwd == "" {
		return "", nil
	}
	dir := cwd
	// vbash 宣传的形态（/d/...）在 Windows 上既非绝对路径也 Stat 不到，先翻宿主形态。
	if t.profile.Builtin {
		if h, ok := vbash.HostPathArg(dir); ok {
			dir = h
		}
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		if t.home == "" {
			return "", fmt.Errorf(MsgBadCwd, cwd)
		}
		if dir == "~" {
			dir = t.home
		} else {
			dir = filepath.Join(t.home, dir[2:])
		}
	}
	if !filepath.IsAbs(dir) {
		ws := t.workspaceDir()
		if ws == "" {
			return "", fmt.Errorf(MsgBadCwd, cwd)
		}
		dir = filepath.Join(ws, dir)
	}
	dir = filepath.Clean(dir)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf(MsgBadCwd, cwd)
	}
	return dir, nil
}

func (t *Tool) toolDesc() string {
	if t.profile.Builtin {
		return vbashDesc(platform) + describeVbash(platform, t.programs)
	}
	return describeShell(platform, t.profile, t.programs)
}

func vbashDesc(plat shellPlatform) string {
	list := MsgVbashUnsupported
	if plat.GOOS == "windows" {
		list += "/" + MsgVbashUnsupportedWindows
	}
	return fmt.Sprintf(MsgVbashDescFmt, list)
}

func (t *Tool) environList() []string {
	if t.environ == nil {
		return nil
	}
	return t.environ()
}

func describeShell(plat shellPlatform, p *profile, programs []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "在 %s %s 中执行命令（%s），返回 stdout/stderr/退出码。", plat.GOOS, p.Name, shellSyntaxHint(p.Kind))
	b.WriteString("默认在当前工作区下执行，无需 cd 进入项目；需要其它目录时用 cwd 参数，不必写 cd 前缀。")
	b.WriteString(plat.Capabilities(p))
	b.WriteString("读文件、搜索、文本处理等系统操作都用它。")
	if len(programs) > 0 {
		b.WriteString("可用程序: " + strings.Join(programs, ", "))
	}
	return b.String()
}

func describeVbash(plat shellPlatform, programs []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "在 %s 内置 bash 解释器中执行命令（shell 语法），返回 stdout/stderr/退出码。", plat.GOOS)
	b.WriteString("默认在当前工作区下执行，无需 cd 进入项目；需要其它目录时用 cwd 参数，不必写 cd 前缀。")
	b.WriteString("命令按 bash 写法书写：路径统一用 / 分隔")
	if plat.GOOS == "windows" {
		b.WriteString("，盘符写作 /c/ 形式（c:/ 亦可），反斜杠只作转义符")
		b.WriteString("；pwd 与 $PWD 显示 C:/... 形态，/c/... 与 /tmp 作为参数传给外部程序时自动转成宿主形态")
	}
	b.WriteString("。")
	b.WriteString("读文件、搜索、文本处理等系统操作都用它。")
	if len(programs) > 0 {
		b.WriteString("可用程序: " + strings.Join(programs, ", "))
	}
	return b.String()
}

func shellSyntaxHint(kind Kind) string {
	switch kind {
	case KindPowerShell:
		return "PowerShell 语法"
	case KindCmd:
		return "cmd 语法"
	default:
		return "shell 语法"
	}
}

func runShellParams() string {
	return fmt.Sprintf(`{"type":"object","properties":{"command":{"type":"string","description":"要执行的命令"},"cwd":{"type":"string","description":"命令执行目录，默认当前工作区"},"timeout":{"type":"integer","description":"超时秒数，默认 %d（interactive 时 %d），最大 %d"},"interactive":{"type":"boolean","description":"命令需要用户在终端应答（sudo/ssh/gpg/read 等交互提示）时置 true，否则命令拿不到终端、无法应答"}},"required":["command"]}`,
		TimeoutSec, InteractiveTimeoutSec, TimeoutLimit)
}

func toolDef(name, desc, params string) types.ToolDef {
	return types.ToolDef{Type: "function", Function: types.ToolFunction{
		Name:        name,
		Description: desc,
		Parameters:  json.RawMessage(params),
	}}
}
