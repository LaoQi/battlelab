//go:build linux

package shell

import (
	"os"
	"syscall"
	"time"

	"github.com/LaoQi/battlelab/ctty"
)

// grabForegroundArg 是测试专用入口参数（见 main_test.go）。
const grabForegroundArg = "zz-grab-foreground"

// grabForegroundMark 是可选环境变量：抢前台成功时往这个路径写个标记，
// 用例据此确认「另一段确实把前台组抢走了」这一步真的发生了。
const grabForegroundMark = "ZZ_GRAB_MARK"

// grabForeground 等一小会儿（让管道里其它段先启动完），再把**本进程所在的
// 进程组**设为控制终端的前台组——模拟「管道另一段抢走了前台」。
// 宿主与它 fork 的命令都忽略 SIGTTOU，所以后台组也能设成功。
func grabForeground() int {
	time.Sleep(300 * time.Millisecond)
	dev, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return 1
	}
	defer dev.Close()
	if err := ctty.SetForeground(dev, syscall.Getpgrp()); err != nil {
		return 2
	}
	if mark := os.Getenv(grabForegroundMark); mark != "" {
		_ = os.WriteFile(mark, []byte("grabbed\n"), 0o644)
	}
	return 0
}
