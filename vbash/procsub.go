package vbash

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// 进程替换 `<(...)` / `>(...)`。
//
// 实现走 bash 在没有 /dev/fd 时的同一条降级路线：`mkfifo` 造一个**命名管道**，
// 把路径交给消费者，内层命令在独立 goroutine 里读写这条 FIFO。于是：
//
//   - 不落盘、不引入「临时文件」这个对象，消费者看到的始终是管道（与 bash 相同，
//     同样不可 seek）；
//   - 任何按名字 open 的外部程序都能消费（`diff`/`comm`/`md5sum -c`/`tar` 都是这一类），
//     而解释器自己执行的消费者（`read x < <(...)`、`exec > >(...)`）走的是同一条路，
//     没有第二条代码分支；
//   - 与 bash 的差别只剩「名字长什么样」：bash 是 `/dev/fd/N`（fd 的别名），
//     我们是一个真实存在的 FIFO 路径。
//
// 平台分叉是**显式**的：`plat.Mkfifo == nil` 的平台（Windows 没有 FIFO）直接报
// UnsupportedError，不做普通文件之类的替代——bash 自己也只有 FIFO 与 /dev/fd 两条路。
//
// 内层与解释器并发：Env/funcs 的克隆必须在启动 goroutine 之前做完（见 startProcSub）。
// 内层写 stdout/stderr 时也与主 goroutine 并发，调用方需保证 Out/Err 并发安全
// （`tools/shell` 已用 `SyncWriter` 包好）。

const (
	// procSubPoll 是等待对端打开 FIFO 的重试间隔。
	procSubPoll = 5 * time.Millisecond
	// procSubDone 是收摊时等待内层 goroutine 自行退出的上限。
	procSubDone = 500 * time.Millisecond
)

var procSubSeq atomic.Uint64

// procSub 是一次进程替换的执行期实体。
//
// 寿命：登记在**当前简单命令**的帧上（`runCommand` 的 defer 收摊），
// `exec > >(...)` 这种把 fd 留给 shell 的写法登记在脚本级，脚本结束时收摊。
type procSub struct {
	path   string
	out    bool // true = `>(...)`：消费者写、内层读
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	// outw/errw 是展开那一刻的 stdout/stderr：内层与之并发写，调用方需保证并发安全。
	outw io.Writer
	errw io.Writer

	mu     sync.Mutex
	writer *os.File // `>(...)`：保护写端，避免内层在消费者写入之前就读到 EOF
	// shellw 是 shell 自己持有的写端（`exec > >(...)` 把 fd 留给了 shell）：
	// 它不归 redirectCleanup 管，不在这里关掉，内层就永远等不到 EOF，
	// 收摊只能靠超时 + cancel 硬杀（既慢又可能丢内层还没写出的数据）。
	shellw *os.File
}

// procSubstitution 是展开期入口：造 FIFO、起内层、登记到当前帧。
func (r *Runner) procSubstitution(seg Segment) (string, error) {
	if plat.Mkfifo == nil {
		construct := "进程替换 '<(...)'"
		if seg.ProcOut {
			construct = "进程替换 '>(...)'"
		}
		return "", unsupported(construct, "本平台不支持（没有命名管道）：改用 $( ... ) 与临时文件", seg.Pos)
	}
	if seg.Sub == nil {
		return "", runtimeErrf(seg.Pos, "内部错误：进程替换段未经解析：%s", seg.Text)
	}
	path, err := makeFifoPath()
	if err != nil {
		return "", runtimeErrf(seg.Pos, "进程替换：%s", errText(err))
	}
	// 内层的 stdout/stderr 取**展开这一刻**的 IO，与 bash 的 fork 时机一致：
	// `exec > >(tee log)` 的重定向在目标展开之后才生效，内层继承到的必须是旧的
	// stdout，否则 tee 会写回自己读的那条 FIFO（实测无限回灌）。
	ps := r.startProcSub(seg, path, r.IO.Out, r.IO.Err)
	if r.procSubPersist {
		r.rootProcSubs = append(r.rootProcSubs, ps)
	} else {
		r.procSubs = append(r.procSubs, ps)
	}
	return plat.FromHost(path), nil
}

// makeFifoPath 在系统临时目录里造一个唯一命名的 FIFO（权限 0600）。
func makeFifoPath() (string, error) {
	dir := os.TempDir()
	for range 32 {
		name := filepath.Join(dir, "vbash-ps-"+itoa(os.Getpid())+"-"+itoa(int(procSubSeq.Add(1))))
		err := plat.Mkfifo(name, 0o600)
		if err == nil {
			return name, nil
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return "", err
	}
	return "", errors.New("无法创建命名管道")
}

// startProcSub 起内层 goroutine。
//
// Env/funcs 的克隆在**调用方** goroutine 里同步做完：内层与解释器主 goroutine
// 并发，之后再读 r.Env/r.funcs 就是数据竞争。
func (r *Runner) startProcSub(seg Segment, path string, out io.Writer, errw io.Writer) *procSub {
	ctx, cancel := context.WithCancel(r.Ctx)
	ps := &procSub{
		path:   path,
		out:    seg.ProcOut,
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
		outw:   out,
		errw:   errw,
	}
	sub := r.branch(r.Env.Clone(), nil)
	script := seg.Sub
	go func() {
		defer close(ps.done)
		if ps.out {
			ps.runWritingConsumer(sub, script)
			return
		}
		ps.runReadingConsumer(sub, script)
	}()
	return ps
}

// runReadingConsumer 服务 `<(...)`：内层命令写 FIFO，消费者按名字读。
func (ps *procSub) runReadingConsumer(sub *Runner, script *List) {
	f, err := fifoOpenWrite(ps.ctx, ps.path)
	if err != nil {
		// 没人读（`echo <(cmd)`）或已取消：静默收场——bash 在这里也没有诊断，
		// 只有内层自己被打断（SIGPIPE）的痕迹。
		return
	}
	defer f.Close()
	io := &IO{In: emptyReader(), Out: f, Err: ps.errw}
	sub.Ctx = ps.ctx
	sub.IO = io
	sub.expn.io = io
	_, _ = sub.runList(script, io)
}

// runWritingConsumer 服务 `>(...)`：消费者按名字写，内层命令读。
func (ps *procSub) runWritingConsumer(sub *Runner, script *List) {
	f, err := fifoOpenRead(ps.path)
	if err != nil {
		return
	}
	defer f.Close()
	// 保护写端：消费者还没打开写端时（外部进程要等我们把它启动起来），内层不能先看到
	// EOF。它由收摊时的 close 关掉，那一刻内层才读到 EOF——与 bash「fd 留到命令结束」同构。
	if w, err := fifoOpenWrite(ps.ctx, ps.path); err == nil {
		ps.setWriter(w)
	}
	io := &IO{In: f, Out: ps.outw, Err: ps.errw}
	sub.Ctx = ps.ctx
	sub.IO = io
	sub.expn.io = io
	_, _ = sub.runList(script, io)
	ps.closeWriter()
}

func (ps *procSub) setWriter(f *os.File) {
	ps.mu.Lock()
	ps.writer = f
	ps.mu.Unlock()
}

// adoptShellWriter 登记 shell 自己持有的写端（由 applyExecRedirects 在重定向装配后调用）。
func (ps *procSub) adoptShellWriter(f *os.File) {
	ps.mu.Lock()
	ps.shellw = f
	ps.mu.Unlock()
}

func (ps *procSub) closeShellWriter() {
	ps.mu.Lock()
	f := ps.shellw
	ps.shellw = nil
	ps.mu.Unlock()
	if f != nil {
		f.Close()
	}
}

func (ps *procSub) closeWriter() {
	ps.mu.Lock()
	w := ps.writer
	ps.writer = nil
	ps.mu.Unlock()
	if w != nil {
		w.Close()
	}
}

// close 收摊：取消内层、删掉名字、等它退出（有上限，不拖住外层命令）。
func (ps *procSub) close() {
	if ps == nil {
		return
	}
	if ps.out {
		// 先放掉保护写端：消费者已经结束，内层此刻才该看到干净的 EOF。
		// **不能**先 cancel：内层可能还没 start，一 cancel 它连命令都起不来
		// （实测过：`echo hi > >(cat)` 会静默丢输出）。
		ps.closeWriter()
		ps.closeShellWriter()
		if !ps.waitDone() {
			// 内层还在跑（消费者早退，或内层本身就是长命令）：取消收场，不等它。
			// **不要**在这里关内层的读端：它可能正被内层当 stdin 交给子进程，
			// os/exec 的 Cmd.Start 会调 Fd()，跨 goroutine 关 *os.File 是数据竞争
			// （CPU 压力下 -race 能稳定撞出）。读端由内层 goroutine 自己的 defer 关。
			ps.cancel()
		}
		os.Remove(ps.path)
		return
	}
	// `<(...)`：取消 + 删名字。仍在轮询 open 的内层下一步就拿到 ENOENT 而退出；
	// 已经在写的内层下一次写就是 EPIPE（bash 那边是 SIGPIPE），同样收场。
	ps.cancel()
	os.Remove(ps.path)
	ps.waitDone()
}

func (ps *procSub) waitDone() bool {
	select {
	case <-ps.done:
		return true
	case <-time.After(procSubDone):
		return false
	}
}

// flushProcSubs 收摊当前帧登记的实体（由 runCommand 的 defer 调用）。
func (r *Runner) flushProcSubs() {
	subs := r.procSubs
	r.procSubs = nil
	for _, ps := range subs {
		ps.close()
	}
}

// flushRootProcSubs 收摊脚本级实体（`exec > >(...)` 这类把 fd 留给 shell 的写法）。
func (r *Runner) flushRootProcSubs() {
	subs := r.rootProcSubs
	r.rootProcSubs = nil
	for _, ps := range subs {
		ps.close()
	}
}
