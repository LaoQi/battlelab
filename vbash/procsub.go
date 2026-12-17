package vbash

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

type procSub struct {
	path       string
	out        bool
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	refs       atomic.Int64
	writer     *os.File
	stopParent func() bool
}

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
	ps, err := r.startProcSub(seg, path)
	if err != nil {
		os.Remove(path)
		return "", runtimeErrf(seg.Pos, "进程替换：%s", errText(err))
	}
	r.procSubs = append(r.procSubs, ps)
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

func (r *Runner) startProcSub(seg Segment, path string) (*procSub, error) {
	ctx, cancel := context.WithCancel(backgroundCtx(r.Ctx))
	ps := &procSub{path: path, out: seg.ProcOut, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	ps.stopParent = context.AfterFunc(r.Ctx, cancel)
	ps.refs.Store(1)
	var read *os.File
	if ps.out {
		var err error
		read, err = fifoOpenRead(path)
		if err != nil {
			ps.stopParent()
			cancel()
			return nil, err
		}
		ps.writer, err = fifoOpenWrite(ctx, path)
		if err != nil {
			read.Close()
			ps.stopParent()
			cancel()
			return nil, err
		}
	}
	sub := r.branch(r.Env.Clone(), r.IO.clone())
	sub.Ctx = ctx
	if read != nil {
		sub.IO.withFile(0, read, true, false, nil)
		sub.IO.stdinBound = true
	} else {
		sub.IO.withReader(0, emptyReader())
		sub.IO.stdinBound = false
		sub.IO.withWriter(1, nil)
	}
	go func() {
		defer close(ps.done)
		defer ps.cancel()
		defer ps.stopParent()
		_, _ = sub.runScope(func() (int, error) {
			if !ps.out {
				f, err := fifoOpenWrite(ctx, path)
				if err != nil {
					return 1, err
				}
				sub.IO.withFile(1, f, false, true, nil)
			}
			return sub.runList(seg.Sub)
		})
	}()
	return ps, nil
}

func (r *Runner) procSubForPath(path string) *procSub {
	for _, ps := range r.procSubs {
		if ps.path == path {
			return ps
		}
	}
	return nil
}

func (r *Runner) openRedirect(target string, flags int) (*os.File, error) {
	path := r.hostPath(target)
	if ps := r.procSubForPath(path); ps != nil && ps.out && flags&os.O_WRONLY != 0 {
		if f := ps.writer; f != nil {
			ps.writer = nil
			return f, nil
		}
		return fifoOpenWrite(ps.ctx, path)
	}
	return os.OpenFile(path, flags, 0o666)
}

func (ps *procSub) drop() bool {
	return ps.refs.Add(-1) == 0
}

func (ps *procSub) finish() {
	if ps.writer != nil {
		ps.writer.Close()
	}
	if ps.out {
		ps.waitDone()
	}
	ps.cancel()
	os.Remove(ps.path)
	if !ps.out {
		ps.waitDone()
	}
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
	releaseProcSubs(subs)
}

func releaseProcSubs(subs []*procSub) {
	for _, ps := range subs {
		ps.stopParent()
		if ps.drop() {
			ps.finish()
		}
	}
}
