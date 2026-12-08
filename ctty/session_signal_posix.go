//go:build linux || darwin

package ctty

import (
	"os"
	"os/signal"

	"golang.org/x/sys/unix"
)

// signalIgnoreTTOU 忽略 SIGTTOU：宿主在后台进程组里调 tcsetpgrp 时，
// 默认会因 SIGTTOU 被停住。
func signalIgnoreTTOU() {
	signal.Ignore(unix.SIGTTOU)
}

// DefaultTTIN 把 SIGTTIN 恢复成**默认处置**：非前台进程组读终端时进程被停住，
// 而不是让 read 立刻失败。
//
// 为什么不能只调 signal.Reset：Go 的 signal.Reset 只撤销本进程自己 Notify 过的
// 信号；处置若是**从父进程继承来的 SIG_IGN**（调用方启动时忽略 SIGTTIN/SIGTTOU，
// exec 之后子进程照样继承），Reset 什么都不做——实测 /proc/self/status 的 SigIgn
// 位不变。Notify 再 Stop 则让 runtime 装一次 handler 又卸掉，卸载时按「回到默认
// 处置」处理，继承来的 SIG_IGN 因此被清掉（实测有效，且与调用顺序无关：继承的、
// 本进程自己 Ignore 的都清得掉）。
func DefaultTTIN() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, unix.SIGTTIN)
	signal.Stop(ch)
}
