package shell

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/LaoQi/battlelab/tools/types"
	"github.com/LaoQi/battlelab/vbash"
)

const (
	MaxOutput             = 30000
	TimeoutSec            = 60
	InteractiveTimeoutSec = 300
	TimeoutLimit          = 900

	shellWaitDelay = 2 * time.Second

	shellKillGrace = 5 * time.Second
)

func waitBounded(wait func() error, expired <-chan struct{}, grace time.Duration) (err error, abandoned bool) {
	done := make(chan error, 1)
	go func() { done <- wait() }()
	select {
	case err = <-done:
		return err, false
	case <-expired:
	}
	select {
	case err = <-done:
		return err, false
	case <-time.After(grace):
		return nil, true
	}
}

type Kind int

const (
	KindPosix Kind = iota
	KindPowerShell
	KindCmd
)

type profile struct {
	Path      string
	Name      string
	Kind      Kind
	ExtraArgs []string
	Builtin   bool
}

const BuiltinShellName = "vbash"

func (p *profile) arg() string {
	switch p.Kind {
	case KindPowerShell:
		return "-Command"
	case KindCmd:
		return "/c"
	default:
		return "-c"
	}
}

func resolveProfile(override string, lookPath func(string) (string, error)) (*profile, error) {
	if isBuiltinShell(override) {
		return builtinProfile(), nil
	}
	if override != "" {
		p, err := lookPath(override)
		if err != nil {
			return nil, fmt.Errorf(MsgShellOverrideFmt, override)
		}
		return newProfile(p), nil
	}
	return firstAvailable(platform.Candidates, lookPath)
}

// IsBuiltin 判断 shell 配置值是否指向进程内解释器（而非磁盘上的 shell 程序）。
// 调用方用它决定是否启用解释器专属的原语（如进程围栏的 subreaper 接线）。
func IsBuiltin(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), BuiltinShellName)
}

func isBuiltinShell(name string) bool { return IsBuiltin(name) }

func builtinProfile() *profile {
	return &profile{Name: BuiltinShellName, Kind: KindPosix, Builtin: true}
}

// Invocation 是一次性旁路执行的 shell 入口（终端通知等）：Argv 为解释器路径 + 固定参数，
// Builtin 为真时 Argv 为空——命令由进程内解释器执行，不依赖宿主 shell；Kind 决定引号规则。
type Invocation struct {
	Argv    []string
	Name    string
	Kind    Kind
	Builtin bool
}

// Quote 把 s 包成该 shell 的字面量：值自带引号，调用方不必也不该再加外层引号。
func (inv Invocation) Quote(s string) string {
	switch inv.Kind {
	case KindPowerShell:
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	case KindCmd:
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	default:
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
}

// Resolve 按 run_shell 同一套解析（配置覆盖 > 平台探测）出 shell 入口，供环境段与通知命令等旁路复用。
func Resolve(override string) (Invocation, error) {
	return resolve(override, exec.LookPath)
}

func resolve(override string, lookPath func(string) (string, error)) (Invocation, error) {
	p, err := resolveProfile(override, lookPath)
	if err != nil {
		return Invocation{}, err
	}
	if p.Builtin {
		return Invocation{Name: p.Name, Kind: p.Kind, Builtin: true}, nil
	}
	argv := make([]string, 0, len(p.ExtraArgs)+2)
	argv = append(argv, p.Path)
	argv = append(argv, p.ExtraArgs...)
	argv = append(argv, p.arg())
	return Invocation{Argv: argv, Name: p.Name, Kind: p.Kind}, nil
}

func firstAvailable(candidates []string, lookPath func(string) (string, error)) (*profile, error) {
	for _, name := range candidates {
		if p, err := lookPath(name); err == nil {
			return newProfile(p), nil
		}
	}
	return nil, fmt.Errorf(MsgNoShellFmt, strings.Join(candidates, "/"))
}

func newProfile(path string) *profile {
	name := strings.ToLower(filepath.Base(strings.ReplaceAll(path, `\`, "/")))
	name = strings.TrimSuffix(name, ".exe")
	p := &profile{Path: path, Name: name}
	switch name {
	case "powershell", "pwsh":
		p.Kind = KindPowerShell
		p.ExtraArgs = []string{"-NoProfile", "-NonInteractive"}
	case "cmd":
		p.Kind = KindCmd
		p.ExtraArgs = []string{"/d", "/s"}
	default:
		p.Kind = KindPosix
	}
	return p
}

func probePrograms(names []string, lookPath func(string) (string, error)) []string {
	var found []string
	for _, name := range names {
		if _, err := lookPath(name); err == nil {
			found = append(found, name)
		}
	}
	return found
}

type Result struct {
	Command     string
	Cwd         string
	Stdout      []Chunk
	Stderr      []Chunk
	Err         string
	ExitCode    int
	TimedOut    bool
	Interrupted bool
	NotStarted  bool
	Duration    time.Duration
}

type Chunk = types.Chunk

func (r *Result) String() string {
	var b strings.Builder
	if r.Cwd != "" {
		fmt.Fprintf(&b, "cwd: %s\n", r.Cwd)
	}
	writeStream(&b, "stdout", r.Stdout)
	writeStream(&b, "stderr", r.Stderr)
	if r.Interrupted {
		if r.NotStarted {
			b.WriteString(MsgInterruptNotStarted + "\n")
		} else {
			b.WriteString(MsgInterruptRunning + "\n")
		}
	}
	if r.TimedOut {
		fmt.Fprintf(&b, MsgTimedOut+"\n")
	}
	if r.Err != "" {
		fmt.Fprintf(&b, MsgErrLine+"\n", r.Err)
	}
	if r.ExitCode != 0 {
		fmt.Fprintf(&b, "exit code: %d\n", r.ExitCode)
	}
	if b.Len() == 0 {
		return MsgNoOutput
	}
	return b.String()
}

func writeStream(sb *strings.Builder, label string, chunks []Chunk) {
	if len(chunks) == 0 {
		return
	}
	fmt.Fprintf(sb, "%s:\n%s\n", label, chunks[0].Data)
	if len(chunks) > 1 {
		fmt.Fprintf(sb, MsgTruncMiddle+"\n%s\n", label, chunks[1].Truncated, chunks[1].Data)
	} else if chunks[0].Truncated > 0 {
		fmt.Fprintf(sb, MsgTruncTail+"\n", label, chunks[0].Truncated)
	}
}

type streamCapture struct {
	mu       sync.Mutex
	chunks   *[]Chunk
	head     []byte
	tail     []byte
	written  int64
	middle   int64
	headDone bool
	sealed   bool
}

// runeBoundary 返回 b 尾部残缺多字节序列的首字节下标；b 尾部不是残缺序列时
// 返回 len(b)。窗口切点只能落在这个下标上，否则会把一个汉字/emoji 劈成两半。
// 尾部找不到序列首字节（二进制或已损坏的编码）时同样返回 len(b)：非法输入
// 保持旧的硬切行为，本函数不替它猜边界。
func runeBoundary(b []byte) int {
	for i := len(b) - 1; i >= 0 && i >= len(b)-(utf8.UTFMax-1); i-- {
		if !utf8.RuneStart(b[i]) {
			continue
		}
		if r, size := utf8.DecodeRune(b[i:]); r == utf8.RuneError && size == 1 {
			return i
		}
		return len(b)
	}
	return len(b)
}

// rollTail 在 tail 窗口满时丢弃前一半，返回实际丢弃的字节数。切点对齐 rune 边界
// （残缺序列整段留在窗口内），字节上限语义不变——只挪切点、不改容量。
func (c *streamCapture) rollTail() int {
	cut := MaxOutput / 2
	if seam := runeBoundary(c.tail[:cut]); seam < cut {
		cut = seam
	}
	if cut <= 0 {
		cut = MaxOutput / 2
	}
	c.tail = c.tail[cut:]
	return cut
}

func (c *streamCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if c.sealed {
		return n, nil
	}
	c.written += int64(n)
	for len(p) > 0 {
		if !c.headDone {
			space := MaxOutput - len(c.head)
			if space > len(p) {
				space = len(p)
			}
			c.head = append(c.head, p[:space]...)
			p = p[space:]
			if len(c.head) == MaxOutput {
				c.headDone = true
				if seam := runeBoundary(c.head); seam < len(c.head) {
					c.tail = append(c.tail, c.head[seam:]...)
					c.head = c.head[:seam]
				}
			}
			continue
		}
		if len(c.tail) == MaxOutput {
			c.middle += int64(c.rollTail())
		}
		space := MaxOutput - len(c.tail)
		if space > len(p) {
			space = len(p)
		}
		c.tail = append(c.tail, p[:space]...)
		p = p[space:]
	}
	return n, nil
}

func (c *streamCapture) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sealed {
		return
	}
	c.sealed = true
	if c.written == 0 {
		return
	}
	if c.middle == 0 && len(c.tail) > 0 {
		joined := make([]byte, 0, len(c.head)+len(c.tail))
		joined = append(joined, c.head...)
		joined = append(joined, c.tail...)
		*c.chunks = append(*c.chunks, Chunk{Data: toUTF8(joined)})
		return
	}
	*c.chunks = append(*c.chunks, Chunk{Data: toUTF8(c.head)})
	if len(c.tail) > 0 {
		*c.chunks = append(*c.chunks, Chunk{Data: toUTF8(c.tail), Truncated: c.middle})
	}
}

var decodeStream = platform.DecodeOutput

func toUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return decodeStream(b)
}

func shellArgs(p *profile, command string, interactive bool) []string {
	args := make([]string, 0, len(p.ExtraArgs)+2)
	for _, a := range p.ExtraArgs {
		if interactive && strings.EqualFold(a, "-NonInteractive") {
			continue
		}
		args = append(args, a)
	}
	args = append(args, p.arg(), command)
	return args
}

func runForeground(ctx context.Context, con Console, command string, timeoutSec int, p *profile, dir string, interactive bool) *Result {
	res := &Result{Command: command, Cwd: dir}
	lease, _ := con.LendStdin()
	if lease == nil {
		lease = nullLease{}
	}
	defer lease.Release()
	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, p.Path, shellArgs(p, command, interactive)...)
	cmd.Dir = dir
	platform.ConfigureGroup(cmd, vbash.CmdState{})
	cmd.Cancel = func() error { return platform.KillGroup(cmd) }
	cmd.WaitDelay = shellWaitDelay
	var stdout, stderr streamCapture
	stdout.chunks = &res.Stdout
	stderr.chunks = &res.Stderr
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if f := lease.Stdin(); f != nil {
		cmd.Stdin = f
	}
	if err := cmd.Start(); err != nil {
		switch {
		case ctx.Err() != nil:
			res.Interrupted = true
			res.NotStarted = true
		case runCtx.Err() == context.DeadlineExceeded:
			res.TimedOut = true
		default:
			res.Err = err.Error()
		}
		res.Duration = time.Since(start)
		return res
	}
	err, abandoned := waitBounded(cmd.Wait, runCtx.Done(), shellKillGrace)
	stdout.finish()
	stderr.finish()
	res.Duration = time.Since(start)

	switch {
	case abandoned:
		res.TimedOut = true
		res.Err = MsgAbandoned
	case err != nil && ctx.Err() != nil:
		res.Interrupted = true
	case err != nil && runCtx.Err() == context.DeadlineExceeded:
		res.TimedOut = true
	case err != nil:
		if code, ok := platform.ExitCode(err); ok {
			res.ExitCode = code
		} else {
			res.Err = err.Error()
		}
	}
	return res
}

func runFull(ctx context.Context, con Console, command string, timeoutSec int, p *profile, dir string) (*Result, bool) {
	res := &Result{Command: command, Cwd: dir}
	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, p.Path, shellArgs(p, command, true)...)
	cmd.Dir = dir
	cmd.Cancel = func() error { return platform.KillGroup(cmd) }
	cmd.WaitDelay = shellWaitDelay
	var capture streamCapture
	capture.chunks = &res.Stdout
	lease, err := con.LendFull(cmd, &capture)
	if err != nil || lease == nil {
		return nil, false
	}
	defer lease.Release()
	if err := cmd.Start(); err != nil {
		res.Duration = time.Since(start)
		switch {
		case ctx.Err() != nil:
			res.Interrupted = true
			res.NotStarted = true
		case runCtx.Err() == context.DeadlineExceeded:
			res.TimedOut = true
		default:
			res.Err = err.Error()
		}
		return res, true
	}
	err, abandoned := waitBounded(cmd.Wait, runCtx.Done(), shellKillGrace)
	lease.Release()
	capture.finish()
	res.Duration = time.Since(start)

	switch {
	case abandoned:
		res.TimedOut = true
		res.Err = MsgAbandoned
	case err != nil && ctx.Err() != nil:
		res.Interrupted = true
	case err != nil && runCtx.Err() == context.DeadlineExceeded:
		res.TimedOut = true
	case err != nil:
		if code, ok := platform.ExitCode(err); ok {
			res.ExitCode = code
		} else {
			res.Err = err.Error()
		}
	}
	return res, true
}

func effectiveTimeout(explicit int, interactive bool) int {
	if explicit <= 0 {
		if interactive {
			return InteractiveTimeoutSec
		}
		return TimeoutSec
	}
	if explicit > TimeoutLimit {
		return TimeoutLimit
	}
	return explicit
}
