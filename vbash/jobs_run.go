package vbash

import "context"

func (r *Runner) runBackground(and *AndOr) {
	r.initJobs()
	io := r.IO.clone()
	if r.backgroundLocal {
		for fd := range io.defaultInput {
			io.withReader(fd, emptyReader())
		}
	}
	if !io.stdinBound {
		io.withReader(0, emptyReader())
	}
	sub := r.branch(r.Env.Clone(), io)
	sub.bg = true
	sub.initJobs()
	j := &job{done: make(chan struct{})}
	var ready chan int
	if backgroundPIDCandidate(r, and) {
		ready = make(chan int, 1)
		if pid, ok := r.jobs.lastPid(); ok {
			sub.jobs.prevPID = pid
		}
	} else {
		sub.Ctx = context.WithoutCancel(r.Ctx)
	}
	go func() {
		if ready != nil {
			sub.backgroundPID = func(pid int) { ready <- pid }
			defer close(ready)
		}
		code, _ := sub.runScope(func() (int, error) { return sub.runAndOr(and) })
		j.finish(code)
	}()
	if ready != nil {
		j.pid = <-ready
	}
	r.jobs.add(j)
}

func backgroundPIDCandidate(r *Runner, and *AndOr) bool {
	if len(and.Pipes) != 1 {
		return false
	}
	pl := and.Pipes[0].Pipeline
	if pl == nil || pl.Bang || pl.Timed || len(pl.Commands) != 1 {
		return false
	}
	cmd := pl.Commands[0]
	if cmd.Compound != nil || cmd.Func != nil || cmd.Group != nil || len(cmd.Words) == 0 || isExecCommand(cmd) {
		return false
	}
	name, _ := cmd.Words[0].literal()
	return !canBuiltin(name) && r.funcs[name] == nil
}

func backgroundCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithoutCancel(ctx)
}
