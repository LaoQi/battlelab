package shell

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/LaoQi/battlelab/vbash"
)

// ShellRuntimeConfig 是 ShellRuntime 的构造参数：一次给足 shell 解析、工作区、环境与终端所有权。
type ShellRuntimeConfig struct {
	Shell       string
	Home        string
	Workspace   func() string
	Console     Console
	Programs    []string
	Environ     func() []string
	Interactive bool
}

// ShellRuntime 收拢接入 shell 的仪式与顺序：Resolve、内置解释器的 subreaper 与进程围栏、旁路执行的上下文、
// 引号规则、环境段与退出收割。构造一次，前台只读它的方法。
type ShellRuntime struct {
	cfg   ShellRuntimeConfig
	inv   Invocation
	fence *vbash.Fence
	once  sync.Once
}

// NewShellRuntime 解析 shell 入口；仅当 Interactive 为真且配置指向内置解释器时才接 subreaper 与围栏。
func NewShellRuntime(cfg ShellRuntimeConfig) (*ShellRuntime, error) {
	inv, err := Resolve(cfg.Shell)
	if err != nil {
		return nil, err
	}
	r := &ShellRuntime{cfg: cfg, inv: inv}
	if cfg.Interactive && IsBuiltin(cfg.Shell) {
		vbash.EnableSubreaper()
		r.fence = vbash.NewFence()
	}
	return r, nil
}

// Config 把运行时的构造参数交给 shell.New（或经门面交给标准工具集），围栏已带上。
func (r *ShellRuntime) Config() Config {
	return Config{
		Override:  r.cfg.Shell,
		Home:      r.cfg.Home,
		Workspace: r.cfg.Workspace,
		Console:   r.cfg.Console,
		Programs:  r.cfg.Programs,
		Environ:   r.cfg.Environ,
		Fence:     r.fence,
	}
}

// Runner 返回旁路执行入口：工作区与环境每次现取，stdio 接空设备，不借用终端。
func (r *ShellRuntime) Runner() func(context.Context, string) error {
	return func(ctx context.Context, script string) error {
		dir := ""
		if r.cfg.Workspace != nil {
			dir = r.cfg.Workspace()
		}
		if dir == "" {
			dir, _ = os.Getwd()
		}
		var env []string
		if r.cfg.Environ != nil {
			env = r.cfg.Environ()
		}
		return r.inv.Run(ctx, script, RunOptions{
			Dir:    dir,
			Home:   r.cfg.Home,
			Env:    env,
			Stdout: io.Discard,
			Stderr: io.Discard,
			Fence:  r.fence,
		})
	}
}

// Quote 把 s 包成该 shell 的字面量。
func (r *ShellRuntime) Quote(s string) string { return r.inv.Quote(s) }

// ShellName 返回实际使用的 shell 名（内置解释器为 vbash）。
func (r *ShellRuntime) ShellName() string { return r.inv.Name }

// EnvLines 返回环境段里描述执行契约的两行。
func (r *ShellRuntime) EnvLines() []string {
	return []string{
		fmt.Sprintf(MsgEnvTimeoutFmt, TimeoutSec, InteractiveTimeoutSec, TimeoutLimit),
		fmt.Sprintf(MsgEnvOutputFmt, MaxOutput/1000),
	}
}

// Close 回收进程围栏；可重复调用。
func (r *ShellRuntime) Close() {
	r.once.Do(func() {
		if r.fence != nil {
			r.fence.Reap()
		}
	})
}
