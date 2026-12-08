package shell

import (
	"os"
	"testing"
)

// TestMain 让本包的测试二进制也能作为「会话宿主」被自举：
// run_shell 的所有外部命令都由「当前可执行文件」起的宿主进程承载，测试二进制
// 不接这个钩子就会被当成宿主跑起来却进不了宿主循环，表现为握手超时或递归自举。
// 必须**不带平台 tag**：宿主机制在 linux/darwin/windows 上都启用。
func TestMain(m *testing.M) {
	// 测试专用入口：管道里另一段用它把**自己所在的进程组**抢成终端前台组，
	// 让「读终端的那段不在前台组」确定发生（否则取决于宿主里各段谁最后启动，
	// 竞态下用例可能假绿）。见 grab_fg_linux_test.go。
	if len(os.Args) > 1 && os.Args[1] == grabForegroundArg {
		os.Exit(grabForeground())
	}
	RunSessionHostIfRequested()
	os.Exit(m.Run())
}
