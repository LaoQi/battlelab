//go:build linux

package ctty

import (
	"os"
	"os/signal"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// DefaultTTIN 必须把 SIGTTIN 的忽略清掉——无论这个 SIG_IGN 是本进程自己设的，
// 还是从父进程继承来的（继承的只能靠 Notify+Stop 清，signal.Reset 无效）。
func TestDefaultTTINClearsIgnore(t *testing.T) {
	t.Cleanup(func() { signal.Ignore(unix.SIGTTIN) })
	signal.Ignore(unix.SIGTTIN)
	if !sigTTINIgnored(t) {
		t.Fatal("前置条件不成立：signal.Ignore 后 SIGTTIN 应处于忽略")
	}
	DefaultTTIN()
	if sigTTINIgnored(t) {
		t.Error("DefaultTTIN 应把 SIGTTIN 恢复默认处置")
	}
}

func sigTTINIgnored(t *testing.T) bool {
	t.Helper()
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skipf("读不到 /proc/self/status：%v", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		v, ok := strings.CutPrefix(line, "SigIgn:")
		if !ok {
			continue
		}
		mask, err := strconv.ParseUint(strings.TrimSpace(v), 16, 64)
		if err != nil {
			t.Fatalf("解析 SigIgn 失败：%q", v)
		}
		return mask&(1<<(uint(unix.SIGTTIN)-1)) != 0
	}
	t.Fatal("/proc/self/status 里没有 SigIgn 行")
	return false
}
