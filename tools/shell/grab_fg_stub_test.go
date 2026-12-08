//go:build !linux

package shell

// grabForegroundArg 是测试专用入口参数（见 main_test.go）；抢前台的用例只在
// linux 上跑（其它平台没有 /dev/tty 与前台组），这里只保证编译得过。
const grabForegroundArg = "zz-grab-foreground"

func grabForeground() int { return 0 }
