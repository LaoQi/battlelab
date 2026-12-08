package vbash

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Runner struct {
	Env       *Env
	IO        *IO
	ShellName string
	Ctx       context.Context
	Verbose   bool
	Exec      Handler

	ConfigureCmd func(*exec.Cmd, CmdState)
	CancelCmd    func(*exec.Cmd) error

	expn          *expansion
	jobs          *jobTable
	fence         *Fence
	bg            bool
	inPipe        bool
	ErrExit       bool
	warnedFd      bool
	subStatus     int
	funcs         map[string]*funcDef
	funcDepth     int
	condDepth     int
	exemptErrExit bool
	loopNest      int
	PipeFail      bool
	XTrace        bool
	// NoClobber 是 `set -C`（noclobber）：`> 已存在文件` 失败，`>|` 与 `>>` 不受限。
	NoClobber  bool
	noArgvHost bool

	// procSubs 是本帧（一条简单命令）登记的进程替换实体，runCommand 的 defer 收摊；
	// rootProcSubs 是脚本级实体（`exec > >(...)` 把 fd 留给 shell 的情形）。
	procSubs       []*procSub
	rootProcSubs   []*procSub
	procSubPersist bool

	// jobID 是本 runner 当前所在作业（一条管道）的 id，由 runPipeline 分配。
	// 只用于让宿主把同一条管道的各段归进同一个进程组，不参与退出码、
	// 作业表或 `$!` 语义。
	jobID uint32
}

// CmdState 描述一条外部命令相对终端的处境，随 ConfigureCmd 一起交给实现方。
// 由解释器判定（它才知道这条命令是前台作业还是后台作业），
// 调用方不必（也无法）从子进程的 fd 反推。
type CmdState struct {
	// Background 报告该命令是 & 起的后台作业。
	Background bool
	// InPipeline 报告该命令是管道的非末尾段（stdout 已被接到下一段）。
	InPipeline bool
}

// Background 报告当前 runner 是否处在 `&` 起的后台作业里。
// Handler 实现用它决定是否让命令取得终端。
func (r *Runner) Background() bool { return r.bg }

// jobSeq 给每次 runPipeline 发一个进程内唯一的作业 id。
// 包级而非 Runner 级：一条管道各段是各自 branch 出来的 runner，
// 靠包级序号才能拿到同一个 id。
var jobSeq atomic.Uint32

func nextJobID() uint32 { return jobSeq.Add(1) }

// JobID 报告本 runner 当前所在作业（一条管道）的 id。
//
// 同一条管道的各段拿到同一个 id，宿主据此把它们归进同一个进程组；
// 子 shell、命令替换、进程替换、后台分支各自进 runPipeline，拿自己的新 id。
// 尚未进过 runPipeline 的 runner（例如 `&` 直接起的那条简单命令）返回 0，
// 宿主按「各自建组」的退化路径处理。
func (r *Runner) JobID() uint32 { return r.jobID }

// Handler 接管外部命令的执行（调用方据此把命令交给会话宿主等独立进程）。
//
// hostPath 是**已解析好的宿主形态绝对路径**：解释器已经按 shell 的 `$PATH`
// 与工作目录查过一遍，实现方据此直接 exec，不必（也不该）自己再查一次——
// `exec.Command` 的 PATH 查找读的是进程环境，与解释器 `$PATH` 无关。
// argv 保持原样（`argv[0]` 是用户写的名字），子进程看到的 `$0` 才与 bash 一致。
type Handler func(ctx context.Context, r *Runner, hostPath string, argv []string, io *IO) (int, error)

type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

func Run(ctx context.Context, src string, cfg Config) (ExecResult, error) {
	list, err := Parse(src)
	if err != nil {
		return ExecResult{ExitCode: 2}, err
	}
	r := NewRunner(ctx, cfg)
	code, runErr := r.RunList(list)
	res := ExecResult{ExitCode: code}
	if b, ok := cfg.Stdout.(interface{ String() string }); ok && b != nil {
		res.Stdout = b.String()
	}
	if b, ok := cfg.Stderr.(interface{ String() string }); ok && b != nil {
		res.Stderr = b.String()
	}
	return res, runErr
}

type Config struct {
	Dir          string
	Home         string
	Env          []string
	Args         []string
	Arg0         string
	Stdout       io.Writer
	Stderr       io.Writer
	Stdin        io.Reader
	ShellName    string
	Handler      Handler
	ConfigureCmd func(*exec.Cmd, CmdState)
	CancelCmd    func(*exec.Cmd) error
	Fence        *Fence
	// NoArgvHost 关闭 argv 的宿主形态转换（F2 回退开关）。
	// 零值 false = 开启转换：/d/x 等内部路径会翻成宿主形态再交给外部程序。
	NoArgvHost bool
}

func NewRunner(ctx context.Context, cfg Config) *Runner {
	if ctx == nil {
		ctx = context.Background()
	}
	env := NewEnv()
	env.home = plat.FromHost(cfg.Home)
	env.dir = plat.FromHost(cfg.Dir)
	env.arg0 = cfg.Arg0
	if env.arg0 == "" {
		env.arg0 = "bash"
	}
	if len(cfg.Args) > 0 {
		env.SetArgs(cfg.Args)
	}
	for _, kv := range cfg.Env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			env.SetExported(kv[:i], internalVar(kv[:i], kv[i+1:]))
		}
	}
	name := cfg.ShellName
	if name == "" {
		name = defaultShellName
	}
	r := &Runner{
		Env:          env,
		Ctx:          ctx,
		ShellName:    name,
		Exec:         cfg.Handler,
		ConfigureCmd: cfg.ConfigureCmd,
		CancelCmd:    cfg.CancelCmd,
		fence:        cfg.Fence,
		noArgvHost:   cfg.NoArgvHost,
	}
	out := cfg.Stdout
	errw := cfg.Stderr
	in := cfg.Stdin
	if in == nil {
		// 未给 stdin 视作空输入（读即 EOF，等价 /dev/null），而不是 nil reader：
		// nil 会被 IO.bufferedInput 包成非 nil 的 *bufio.Reader，read 内建随后就读空指针 panic。
		in = emptyReader()
	}
	r.IO = &IO{In: in, Out: out, Err: errw}
	r.expn = &expansion{env: env, runs: r, io: r.IO}
	return r
}

func (r *Runner) unbound(name string) error {
	return r.unboundAt(name, Pos{})
}

func (r *Runner) unboundAt(name string, pos Pos) error {
	r.diagf(r.IO.Err, pos, "%s: unbound variable", name)
	return ExitRequest{Code: 127}
}

func (r *Runner) warnUnsupported(feature string, pos Pos) {
	r.diagf(r.IO.Err, pos, "%s: %s: unsupported by vbash", feature, "not implemented")
}

// printWarnings 输出词法阶段收集的提示（只提示，不改变语义）。
// errw 为 nil 时不输出（Config 允许不给 Stderr）。
func (r *Runner) printWarnings(list *List, errw io.Writer) {
	if list == nil || errw == nil {
		return
	}
	for _, wn := range list.Warnings {
		fmt.Fprintf(errw, "%s: line %d: 警告: %s\n", r.name(), r.lineOf(wn.Pos), wn.Msg)
	}
}
func (r *Runner) RunList(list *List) (int, error) {
	r.initJobs()
	r.printWarnings(list, r.IO.Err)
	defer func() {
		// 兜底：`cmd &` 这类不走 runCommand 帧的路径可能留下帧级实体，
		// 脚本结束时一并收摊，避免 goroutine 与 FIFO 名字泄漏。
		r.flushProcSubs()
		r.flushRootProcSubs()
	}()
	code, err := r.runList(list, r.IO)
	var exitReq ExitRequest
	if err != nil && asExit(err, &exitReq) {
		return exitReq.Code, nil
	}
	return code, err
}

func (r *Runner) branch(env *Env, io *IO) *Runner {
	sub := &Runner{
		Env:          env,
		IO:           io,
		ShellName:    r.ShellName,
		Ctx:          r.Ctx,
		Exec:         r.Exec,
		ConfigureCmd: r.ConfigureCmd,
		CancelCmd:    r.CancelCmd,
		fence:        r.fence,
		bg:           r.bg,
		inPipe:       r.inPipe,
	}
	sub.expn = &expansion{env: env, runs: sub, io: io}
	sub.funcDepth = r.funcDepth
	sub.funcs = copyFuncs(r.funcs)
	return sub
}

func copyFuncs(funcs map[string]*funcDef) map[string]*funcDef {
	if len(funcs) == 0 {
		return nil
	}
	out := make(map[string]*funcDef, len(funcs))
	for name, fn := range funcs {
		out[name] = fn
	}
	return out
}

func (r *Runner) runList(list *List, io *IO) (int, error) {
	code := r.Env.Status()
	for _, item := range list.Items {
		if err := r.Ctx.Err(); err != nil {
			return r.Env.Status(), err
		}
		var c int
		var err error
		if item.Sep == OpAmp {
			c, err = r.runBackground(item.AndOr, io)
			code = 0
		} else {
			c, err = r.runAndOr(item.AndOr, io)
			code = c
		}
		if err != nil {
			return code, err
		}
		if item.Sep != OpAmp && len(item.AndOr.Pipes) == 1 {
			if e := r.checkErrExit(); e != nil {
				return code, e
			}
		}
	}
	r.Env.SetStatus(code)
	return code, nil
}

func (r *Runner) runAndOr(and *AndOr, io *IO) (int, error) {
	code := 0
	var err error
	skip := false
	chain := len(and.Pipes) > 1
	lastOp := OpNone
	if chain {
		lastOp = and.Pipes[len(and.Pipes)-2].Op
	}
	reached := false
	for i, p := range and.Pipes {
		if i > 0 {
			switch and.Pipes[i-1].Op {
			case OpAnd:
				skip = code != 0
			case OpOr:
				skip = code == 0
			default:
				skip = false
			}
		}
		if skip {
			continue
		}
		if chain {
			r.condDepth++
		}
		code, err = r.runPipeline(p.Pipeline, io)
		if chain {
			r.condDepth--
		}
		if err != nil {
			return code, err
		}
		r.Env.SetStatus(code)
		reached = i == len(and.Pipes)-1
	}
	if chain && reached && code != 0 && r.ErrExit && r.condDepth == 0 {
		if lastOp != OpOr {
			return code, ExitRequest{Code: code}
		}
	}
	return code, nil
}

func (r *Runner) runPipeline(pl *Pipeline, io *IO) (int, error) {
	// 一个作业 = 一条管道：整条管道共用一个 id。
	id := nextJobID()
	r.jobID = id
	if !pl.Timed {
		return r.runPipelineBody(pl, io, id)
	}
	start := time.Now()
	user0, sys0 := rusageNow()
	code, err := r.runPipelineBody(pl, io, id)
	user1, sys1 := rusageNow()
	r.reportTime(pl, io.Err, time.Since(start), user1-user0, sys1-sys0)
	return code, err
}

func (r *Runner) runPipelineBody(pl *Pipeline, io *IO, id uint32) (int, error) {
	if len(pl.Commands) == 0 {
		code := 0
		if pl.Bang {
			code = btoi(code == 0)
		}
		r.Env.SetStatus(code)
		return code, nil
	}
	if len(pl.Commands) == 1 {
		code, err := r.runCommand(pl.Commands[0], io)
		if pl.Bang && err == nil {
			code = btoi(code == 0)
			r.Env.SetStatus(code)
		}
		return code, err
	}
	type result struct {
		code int
		err  error
	}
	results := make([]result, len(pl.Commands))
	var wg sync.WaitGroup
	in := io.In
	var pending *os.File
	base := r.Env.Clone()
	for i, cmd := range pl.Commands {
		last := i == len(pl.Commands)-1
		branch := r.branch(base.Clone(), io)
		branch.jobID = id // 每段同一个作业 id；branch() 本身不复制它
		// 非末尾段处在管道中间：只有末尾段才是「面对终端」的前台命令。
		branch.inPipe = !last
		childIO := io.clone()
		childIO.In = in
		consumed := pending
		if !last {
			pr, pw, err := os.Pipe()
			if err != nil {
				if consumed != nil {
					consumed.Close()
				}
				wg.Wait()
				return 1, err
			}
			childIO.Out = pw
			pending = pr
			in = pr
			wg.Add(1)
			idx := i
			go func() {
				defer wg.Done()
				defer func() {
					pw.Close()
					if consumed != nil {
						consumed.Close()
					}
				}()
				code, runErr := branch.runCommand(cmd, childIO)
				results[idx] = result{code: code, err: runErr}
			}()
			continue
		}
		code, runErr := branch.runCommand(cmd, childIO)
		if consumed != nil {
			consumed.Close()
		}
		results[i] = result{code: code, err: runErr}
	}
	wg.Wait()
	for _, res := range results {
		if res.err != nil {
			r.Env.SetStatus(results[len(results)-1].code)
			return results[len(results)-1].code, res.err
		}
	}
	code := results[len(results)-1].code
	if r.PipeFail {
		for _, res := range results {
			if res.code != 0 {
				code = res.code
				break
			}
		}
	}
	if pl.Bang {
		code = btoi(code == 0)
	}
	r.Env.SetStatus(code)
	return code, nil
}

func (r *Runner) runCommand(cmd *Command, io *IO) (int, error) {
	// 进程替换实体活到**本条简单命令**结束：帧内登记、帧内收摊，嵌套命令各管各的
	// （`while read ...; do ...; done < <(cmd)` 的 producer 必须撑过整个循环体）。
	outerSubs := r.procSubs
	r.procSubs = nil
	defer func() {
		r.flushProcSubs()
		r.procSubs = outerSubs
	}()
	if cmd.Compound != nil {
		io2, cleanup, err := r.applyRedirects(cmd, io)
		if err != nil {
			if errors.Is(err, errRedirectFailed) {
				r.Env.SetStatus(1)
				return 1, nil
			}
			return 1, err
		}
		if cleanup != nil {
			defer cleanup()
		}
		return r.runCompound(cmd.Compound, io2)
	}
	if cmd.Func != nil {
		r.registerFunc(cmd.Func)
		r.Env.SetStatus(0)
		return 0, nil
	}
	if cmd.Group != nil {
		io2, gcleanup, err := r.applyRedirects(cmd, io)
		if err != nil {
			if errors.Is(err, errRedirectFailed) {
				r.Env.SetStatus(1)
				return 1, nil
			}
			return 1, err
		}
		if gcleanup != nil {
			defer gcleanup()
		}
		var code int
		var gerr error
		if cmd.GroupKind == GroupSubshell {
			code, gerr = r.runSubshell(cmd.Group, io2)
		} else {
			code, gerr = r.runBraceGroup(cmd.Group, io2)
		}
		r.Env.SetStatus(code)
		return code, gerr
	}
	if isExecCommand(cmd) {
		return r.runExec(cmd, io)
	}
	io, cleanup, err := r.applyRedirects(cmd, io)
	if err != nil {
		if errors.Is(err, errRedirectFailed) {
			r.Env.SetStatus(1)
			return 1, nil
		}
		return 1, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	if len(cmd.Words) == 0 {
		status := 0
		for _, a := range cmd.Assigns {
			code, err := r.assign(a, io)
			if err != nil {
				return 1, err
			}
			if code >= 0 {
				status = code
			}
		}
		r.Env.SetStatus(status)
		return status, nil
	}
	argv, err := r.expn.expandWords(cmd.Words)
	if err != nil {
		return 1, err
	}
	if len(argv) == 0 {
		r.Env.SetStatus(0)
		return 0, nil
	}
	assignments := make([]Assign, 0, len(cmd.Assigns))
	for _, a := range cmd.Assigns {
		assignments = append(assignments, a)
	}
	if len(assignments) > 0 {
		saved := savePrefixVars(r.Env, assignments)
		defer restorePrefixVars(r.Env, saved)
		for _, a := range assignments {
			value, err := r.expn.expandToString(a.Value)
			if err != nil {
				return 1, err
			}
			r.Env.SetExported(a.Name, value)
		}
		code, err := r.dispatch(argv, io, cmd.Pos)
		r.Env.SetStatus(code)
		return code, err
	}
	code, err := r.dispatch(argv, io, cmd.Pos)
	r.Env.SetStatus(code)
	return code, err
}

func (r *Runner) dispatch(argv []string, io *IO, pos Pos) (int, error) {
	name := argv[0]
	if code, ok, err := r.callFunc(name, argv, io, pos); ok {
		return code, err
	}
	if canBuiltin(name) {
		code, handled, err := r.runBuiltin(name, argv, io, pos)
		if handled {
			return code, err
		}
	}
	return r.runExternal(argv, io, pos)
}

func (r *Runner) assign(a Assign, io *IO) (int, error) {
	hasSub := false
	for _, seg := range a.Value.Segments {
		if seg.Kind == SegCmdSub {
			hasSub = true
		}
	}
	r.subStatus = -1
	value, err := r.expn.expandToString(a.Value)
	if err != nil {
		return 1, err
	}
	status := -1
	if hasSub && r.subStatus >= 0 {
		status = r.subStatus
	}
	r.Env.Set(a.Name, value, false)
	if status >= 0 {
		r.Env.SetStatus(status)
	}
	return status, nil
}

func (r *Runner) commandSubstitution(seg Segment) (string, error) {
	if seg.FileSub != "" {
		return r.readFileInto(seg.FileSub)
	}
	// 子脚本一律在解析期备好（seg.Sub）；执行期再解析源码是不变量被破坏。
	if seg.Sub == nil {
		return "", runtimeErrf(seg.Pos, "内部错误：命令替换段未经解析：%s", seg.Text)
	}
	var out strings.Builder
	subIO := &IO{In: r.IO.In, Out: &out, Err: r.IO.Err}
	sub := r.branch(r.Env.Clone(), subIO)
	code, err := sub.runList(seg.Sub, subIO)
	if err != nil {
		var exitReq ExitRequest
		if !errors.As(err, &exitReq) {
			return "", err
		}
	}
	r.subStatus = code
	return strings.TrimRight(out.String(), "\n"), nil
}

func (r *Runner) expandToString(w Word) (string, error) {
	fields, err := r.expn.expand(w)
	if err != nil {
		return "", err
	}
	return strings.Join(fields, " "), nil
}

func (r *Runner) warnHeredoc(errw io.Writer, h UnterminatedHeredoc) {
	if errw == nil {
		return
	}
	fmt.Fprintf(errw, "%s: line %d: warning: here-document at line %d delimited by end-of-file (wanted `%s')\n",
		r.name(), h.EndLine, h.Line, h.Wanted)
}

func RunScript(ctx context.Context, src string, cfg Config) (int, error) {
	r := NewRunner(ctx, cfg)
	if strings.TrimSpace(src) == "" {
		return 0, nil
	}
	lx := newLexer(src)
	p := &parser{lex: lx}
	list, err := p.parseSource()
	if err != nil {
		r.reportSyntaxError(err, src)
		return 2, err
	}
	for _, h := range lx.unterminatedHeredocs() {
		r.warnHeredoc(r.IO.Err, h)
	}
	return r.RunList(list)
}

func (r *Runner) reportSyntaxError(err error, src string) {
	var se *SyntaxError
	if !errors.As(err, &se) {
		return
	}
	if se.EOF {
		r.eofDiag(r.IO.Err, se.Msg)
		return
	}
	// Verbatim：Msg 自带完整文案（算术/参数展开的解析期错误），不套 unexpected token 模板。
	if se.Verbatim {
		r.diagf(r.IO.Err, se.Pos, "%s", se.Msg)
		return
	}
	token := se.Token
	if token == "" {
		token = se.Msg
	}
	r.syntaxDiag(r.IO.Err, se.Pos, token, firstLine(src))
}

func firstLine(src string) string {
	if i := strings.IndexByte(src, '\n'); i >= 0 {
		return src[:i]
	}
	return src
}

func (r *Runner) readFileInto(name string) (string, error) {
	// 绝对路径一律走内部→宿主转换：Windows 上内部形式 /d/work/a.txt 不是合法宿主路径。
	// 没有工作目录（Dir 为空）时相对路径仍按进程 cwd 解析——与 glob 的既有约定一致，
	// 也保留「Dir 为空即用调用方 cwd」的旧语义。
	path := name
	if r.Env.Dir() != "" || strings.HasPrefix(plat.FromHost(name), "/") {
		path = r.hostPath(name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		r.diagf(r.IO.Err, Pos{}, "%s: %s", name, errText(err))
		return "", nil
	}
	return strings.TrimRight(string(data), "\n"), nil
}
