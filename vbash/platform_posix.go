//go:build linux || darwin

package vbash

import (
	"os"
	"os/exec"
	"syscall"
)

func posixPlatform() platformOps {
	return platformOps{
		DevNull:      []string{"/dev/null"},
		DefaultPath:  "/usr/local/bin:/usr/bin:/bin",
		PathSep:      ":",
		ExecSuffixes: []string{""},
		Argv0:        identityPath,
		IsExec:       func(name string, st os.FileInfo) bool { return !st.IsDir() && posixAccessible(name, st, accessExec) },
		IsAccessible: posixAccessible,
		SignalNumber: posixSignalNumber,
		ExitCode:     posixExitCode,
		SignalName:   posixSignalName,
		DeliverSignal: func(pid, sig int) bool {
			return syscall.Kill(pid, syscall.Signal(sig)) == nil
		},
		SetProcessGroup: func(cmd *exec.Cmd, _ bool) {
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		},
		CanReap: true,
		Mkfifo:  syscall.Mkfifo,
		KillProcessGroup: func(pid, sig int) error {
			if pid <= 0 {
				return os.ErrProcessDone
			}
			err := syscall.Kill(-pid, syscall.Signal(sig))
			if err == syscall.ESRCH {
				return os.ErrProcessDone
			}
			return err
		},
	}
}

// posixAccessible 用 access(2) 判定「当前进程对这个文件有没有该类权限」，
// 与 bash 的 `test -w` / `-r` / `-x` 同口径：算上属主/属组/补充组、root 特例
// 与只读文件系统，而不只是看 mode 位里有没有那位。
//
// mode 位只在第一段做**否决**：非 root 的进程连该类权限位都没有，就一定没有该
// 权限，此时不花系统调用。只有 mode 说「可能可以」时才问内核 —— 这一步在 DrvFs
// 上约 0.7ms/次（ext4 上约 0.4µs），见 docs/vbash-capability.md。
// root 不看否决位（mode 无写位也能写），一律交给 access。
//
// access(2) 用**真实** uid/gid；vbash 不 setuid，真实与有效一致，与 bash 的
// eaccess 结果相同。
func posixAccessible(name string, st os.FileInfo, class accessClass) bool {
	mode, bits := uint32(0o4), st.Mode().Perm()&0o444
	switch class {
	case accessWrite:
		mode, bits = 0o2, st.Mode().Perm()&0o222
	case accessExec:
		mode, bits = 0o1, st.Mode().Perm()&0o111
	}
	if os.Geteuid() != 0 && bits == 0 {
		return false
	}
	return syscall.Access(name, mode) == nil
}

func posixSignalName(n int) string {
	switch syscall.Signal(n) {
	case syscall.SIGTERM:
		return "Terminated"
	case syscall.SIGKILL:
		return "Killed"
	case syscall.SIGINT:
		return "Interrupt"
	case syscall.SIGQUIT:
		return "Quit"
	case syscall.SIGPIPE:
		return "Broken pipe"
	case syscall.SIGHUP:
		return "Hangup"
	case syscall.SIGSEGV:
		return "Segmentation fault"
	case syscall.SIGABRT:
		return "Aborted"
	}
	return "Unknown signal"
}

func posixSignalNumber(err *exec.ExitError) int {
	if ws, ok := err.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return int(ws.Signal())
	}
	return 1
}

func posixExitCode(err *exec.ExitError) int {
	if code := err.ExitCode(); code >= 0 {
		return code
	}
	return 128 + posixSignalNumber(err)
}
