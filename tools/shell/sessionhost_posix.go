//go:build linux || darwin

package shell

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/LaoQi/battlelab/ctty"
)

// hostPlatform 是宿主的平台实现：为命令准备终端与会话语义。
//
// POSIX 上宿主是**虚拟 pty 的会话首进程**，但**自己不是**该 pty 的前台进程组：
// 每个作业（一条管道）共用一个进程组，作业运行期该组就是终端前台组，宿主不在
// 其中 —— 这正是真实 bash 的模型（实测三段管道：各段 pgid 相同且 == tpgid，
// bash 自己不在组里）。前台组在作业结束后**不回收**：宿主只读写 master、不读
// tty，下一个作业直接覆盖即可。
type hostPlatform struct {
	dev    *os.File // 虚拟 pty slave（宿主持有，作为命令的 /dev/tty）
	master *os.File // 虚拟 pty master（输出经 frameTTY 送父进程，输入由 frameTTYIn 写入）
	out    *frameWriter
	mu     sync.Mutex
	// groups 是作业 id → 进程组记账。宿主进程的生命周期就是一次 run_shell，
	// 一次 run 内作业数量极少，故不清理。
	groups map[uint32]*jobGroup
}

// jobGroup 是一个作业（一条管道）在宿主侧的进程组记账。
type jobGroup struct {
	// pgid 是组长确定的进程组 id；0 表示组长没能把进程起起来。
	pgid int
	// leader 表示已有段认领组长（同一作业只有最先到达的段认领）。
	leader bool
	// ready 在组长确定结果（成功或失败）后 close，其余段据此决定是否入组。
	ready chan struct{}
	// frontSet 记录是否已有段把某个组设成过前台组：只在「各段自建组」的
	// 退化路径下用来避免互抢，正常路径（同组）重复设是幂等的。
	frontSet bool
}

// hostIgnoresStdinTTY 报告宿主是否忽略 reqPayload.stdinTTY、一律用管道接 stdin。
// POSIX 上为假：stdinTTY 的命令 stdin 直接接虚拟 tty，父进程没有可搬的字节源，
// 因此不该为它起 stdin 泵（见 sessionhost.go 的 run）。
const hostIgnoresStdinTTY = false

// hostLeaderWait 是非组长段等组长确定组 id 的上限。
//
// 必须**小于**父进程等 frameStart 的 hostReadyTimeout：超时的段退化为自建组后
// 还要来得及把 frameStart 报回去，否则父进程会把「等组长」误报成「宿主不可用」。
const hostLeaderWait = hostReadyTimeout / 2

// group 取（或建）该作业的进程组记账；job 为 0（解释器没给作业 id）时返回 nil，
// 调用方退化为「各自建组」。
func (hp *hostPlatform) group(job uint32) *jobGroup {
	if job == 0 {
		return nil
	}
	hp.mu.Lock()
	defer hp.mu.Unlock()
	g := hp.groups[job]
	if g == nil {
		g = &jobGroup{ready: make(chan struct{})}
		hp.groups[job] = g
	}
	return g
}

// claimLeader 报告本段是否认领到组长。
func (hp *hostPlatform) claimLeader(g *jobGroup) bool {
	hp.mu.Lock()
	defer hp.mu.Unlock()
	if g.leader {
		return false
	}
	g.leader = true
	return true
}

// settleLeader 由组长写入结果并放行其余段（只能由组长调用一次）。
func (hp *hostPlatform) settleLeader(g *jobGroup, pgid int) {
	hp.mu.Lock()
	g.pgid = pgid
	hp.mu.Unlock()
	close(g.ready)
}

// groupPGID 读组长确定的组 id（组长尚未 settle 时为 0）。
func (hp *hostPlatform) groupPGID(g *jobGroup) int {
	hp.mu.Lock()
	defer hp.mu.Unlock()
	return g.pgid
}

// frontFor 判定本段要不要把终端前台组设成自己所在的组。
//
// 正常路径下同作业各段同组，重复设是幂等的；退化路径（组长起不来或等待超时，
// 各段自建组）下只让第一个到的段设，避免又互相抢前台。
func (hp *hostPlatform) frontFor(g *jobGroup, pgid int) bool {
	if g == nil {
		return true // 没有作业 id：保持「每条前台命令各自设前台」的现状
	}
	hp.mu.Lock()
	defer hp.mu.Unlock()
	if !(g.pgid > 0 && g.pgid == pgid) && g.frontSet {
		return false
	}
	g.frontSet = true
	return true
}

// hostPlatformSetup 让当前进程成为新会话首进程，并接管一台自建虚拟 pty。
func hostPlatformSetup(out *frameWriter) (*hostPlatform, error) {
	master, slave, err := openHostPTY()
	if err != nil {
		return nil, err
	}
	if err := ctty.BecomeSessionLeader(slave); err != nil {
		master.Close()
		slave.Close()
		return nil, err
	}
	// 宿主管理前台组时会做终端操作（tcsetpgrp），必须忽略 SIGTTOU 否则自己被停住。
	ctty.IgnoreTTOU()
	// SIGTTIN 恢复默认处置：调用方启动时忽略了 SIGTTIN/SIGTTOU，exec 之后宿主与它
	// fork 出的命令都继承了这个 SIG_IGN——非前台进程组读终端于是不排队、直接 EIO
	// （实测交互程序因此原地重打提示、刷屏）。默认处置下这类读把进程**停住**，
	// 等它成为前台组后由 SIGCONT 唤醒，重试即合法前台读；`&` 后台作业读终端也
	// 因此与真实 bash 一致（被停住，而不是打不开）。
	ctty.DefaultTTIN()
	hp := &hostPlatform{dev: slave, master: master, out: out, groups: make(map[uint32]*jobGroup)}
	// 虚拟 tty 是命令的 /dev/tty：命令往它写的内容要送回父进程上屏。
	hp.startTTYPump()
	return hp, nil
}

// startTTYPump 把虚拟 tty master 上出现的字节转成 frameTTY 帧发给父进程。
// 父进程据此决定是否写真实终端（interactive）以及是否进工具结果。
func (hp *hostPlatform) startTTYPump() {
	if hp.master == nil || hp.out == nil {
		return
	}
	go func() {
		buf := make([]byte, hostOutChunk)
		for {
			n, err := hp.master.Read(buf)
			if n > 0 {
				if werr := hp.out.write(frameTTY, 0, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
}

// writeTTY 把父进程转发的按键写进虚拟 tty（命令的 /dev/tty 因此可应答）。
func (hp *hostPlatform) writeTTY(p []byte) {
	if hp.master == nil || len(p) == 0 {
		return
	}
	_, _ = hp.master.Write(p)
}

func (hp *hostPlatform) close() {
	if hp == nil {
		return
	}
	if hp.master != nil {
		hp.master.Close()
	}
	if hp.dev != nil {
		hp.dev.Close()
	}
}

// exec 在宿主里执行一条命令：把它放进**所属作业的进程组**（一个作业 = 一条管道，
// 各段同组），前台作业再把该组设为终端前台组。
func (hp *hostPlatform) exec(id uint32, req reqPayload, j *hostJob, out *frameWriter) int {
	if len(req.argv) == 0 {
		return 0
	}
	// 只 exec 解释器解析好的路径，不查 PATH：宿主的进程环境与解释器的 `$PATH` 无关。
	cmd := exec.Command(req.path, req.argv[1:]...)
	cmd.Args[0] = req.argv[0]
	cmd.Dir = req.cwd
	if len(req.env) > 0 {
		cmd.Env = req.env
	}
	// gpg/ssh 认 GPG_TTY/SSH_TTY：指向本宿主持有的虚拟 tty，否则它们会去问
	// agent 要终端，或者沿用从 tanya 继承来的旧值（那是真实终端，不该给命令）。
	if hp.dev != nil {
		cmd.Env = posixTTYEnv(cmd.Env, hp.dev)
	}
	// stdin 有两种形态：
	//   - 未被重定向（stdinTTY）：直接接虚拟 tty，与真实 shell 一致，
	//     `tty`/`test -t 0`/直接读 stdin 的程序都按终端语义工作；
	//   - 有管道/重定向/heredoc：接一根管道，由父进程经 frameIn 搬运。
	var inW *os.File
	if req.stdinTTY && hp.dev != nil {
		// 接虚拟 tty：命令读 stdin 等价读终端（`tty`/`test -t 0`/`read` 依赖它）。
		// 注意这会命令一直持有终端读端，但命令自己退出后 Wait 即返回，
		// 不依赖 EOF（sh/bash 不读 stdin 时不会等）。
		cmd.Stdin = hp.dev
	} else {
		inR, w, err := os.Pipe()
		if err != nil {
			return 1
		}
		cmd.Stdin = inR
		inW = w
		defer inR.Close()
	}
	if inW != nil {
		j.attachStdin(inW)
	}
	defer func() {
		j.mu.Lock()
		if j.in != nil {
			j.in.Close()
			j.in = nil
		}
		j.mu.Unlock()
	}()
	cmd.Stdout = &frameSink{out: out, job: id, fd: 1}
	cmd.Stderr = &frameSink{out: out, job: id, fd: 2}

	// 作业分组：同一条管道的各段进同一个进程组。组长由**宿主按到达顺序**选，
	// 不能由解释器标「第一段」——管道段可能是内建命令，根本不产生宿主作业。
	g := hp.group(req.job)
	attr := syscall.SysProcAttr{Setpgid: true}
	isLeader := false
	if g != nil {
		isLeader = hp.claimLeader(g)
		if !isLeader {
			// 等组长把组 id 定下来（成功或失败都会 close），再决定入组还是自建组。
			select {
			case <-g.ready:
			case <-time.After(hostLeaderWait):
			}
			if pgid := hp.groupPGID(g); pgid > 0 {
				attr.Pgid = pgid
			}
		}
	}
	cmd.SysProcAttr = &attr
	// stdout/stderr 是 frameSink（非 *os.File），os/exec 会建内部管道并在 Wait 里
	// 等拷贝完成；命令的子孙若继承并长期持有该管道，Wait 会一直挂。
	// WaitDelay 让 Wait 在进程退出后限时放弃等待 I/O 拷贝。
	cmd.WaitDelay = shellWaitDelay
	err := cmd.Start()
	if err != nil && attr.Pgid > 0 {
		// 组长已经退出、组里暂时没有成员时，setpgid 到该组会失败（EPERM）：
		// 退化为自建组，而不是把这一段报成「起不来」。
		attr.Pgid = 0
		cmd.SysProcAttr = &attr
		err = cmd.Start()
	}
	if err != nil {
		// 启动失败（cwd 不存在、路径不可 exec 等）：诊断写回 stderr，pgid 报 0。
		// 不报 0 的话父进程只能等满握手超时，把「命令起不来」误报成「宿主不可用」。
		if isLeader {
			hp.settleLeader(g, 0)
		}
		_ = out.write(frameData, id, append([]byte{2}, err.Error()+"\n"...))
		_ = out.write(frameStart, id, putU32(0))
		return 127
	}
	// 组长：组 id 就是自己的 pid；其余段入组后与组长同组。
	pgid := cmd.Process.Pid
	if isLeader {
		hp.settleLeader(g, pgid)
	} else if got, gerr := syscall.Getpgid(cmd.Process.Pid); gerr == nil && got > 0 {
		pgid = got
	}
	j.mu.Lock()
	j.pgid = pgid
	j.mu.Unlock()
	// 先回报**所在进程组**的 id，父进程据此在超时/中断时杀组（杀组即杀整条管道）。
	_ = out.write(frameStart, id, putU32(uint32(pgid)))
	if req.front && hp.frontFor(g, pgid) {
		// 每个前台段都设（幂等：同作业各段指向同一个组，不存在互抢）。
		_ = ctty.SetForeground(hp.dev, pgid)
		// 窗口期（Start 到设前台之间）里被 SIGTTIN 停住的段，成为前台组后唤醒。
		_ = syscall.Kill(-pgid, syscall.SIGCONT)
	}
	werr := cmd.Wait()
	// 前台组**不回收**：宿主不读 tty，下一个作业直接覆盖。
	return exitCodeOf(werr)
}

// frameSink 把命令输出切块成 frameData 帧。
type frameSink struct {
	out  *frameWriter
	job  uint32
	fd   int
	mu   sync.Mutex
	rest []byte
}

func (s *frameSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		chunk := p
		if len(chunk) > hostOutChunk {
			chunk = chunk[:hostOutChunk]
		}
		p = p[len(chunk):]
		payload := make([]byte, 1+len(chunk))
		payload[0] = byte(s.fd)
		copy(payload[1:], chunk)
		if err := s.out.write(frameData, s.job, payload); err != nil {
			return n, err
		}
	}
	return n, nil
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			if ws.Signaled() {
				return 128 + int(ws.Signal())
			}
			return ws.ExitStatus()
		}
		return exitErr.ExitCode()
	}
	return 1
}

// hostSignalGroup 向进程组投信号（先 CONT 唤醒可能被停住的成员）。
func hostSignalGroup(pgid, sig int) error {
	if pgid <= 0 {
		return os.ErrProcessDone
	}
	if sig == sigKillNum {
		_ = syscall.Kill(-pgid, syscall.SIGCONT)
	}
	err := syscall.Kill(-pgid, syscall.Signal(sig))
	if err == syscall.ESRCH {
		return os.ErrProcessDone
	}
	return err
}

// sigKillNum 是 SIGKILL 的编号（transport/host 两侧共用，避免各平台重复常量）。
const sigKillNum = 9
