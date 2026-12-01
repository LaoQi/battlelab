//go:build linux || darwin

package vbash

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func writeMode(t *testing.T, dir, name string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func testExpr(t *testing.T, dir, expr string) bool {
	t.Helper()
	got := runScript(t, dir, "if "+expr+"; then echo t; else echo f; fi")
	if got.code != 0 {
		t.Fatalf("%s: 退出码 %d，stderr=%q", expr, got.code, got.stderr)
	}
	return got.stdout == "t\n"
}

// mode 位只在非 root 时能否决；root 对无写位/无读位的文件照样能读写。
func skipUnlessUnprivileged(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root 不受 mode 位否决，用例语义不适用")
	}
}

// 找一个「非属主、但 mode 里有写位」的目录当样本：只看 mode 位的老实现在这里
// 会答错（判成可写），问内核的实现会答 false。挑不到就跳过——本机 `/` 常是 0555。
func foreignWritableDir(t *testing.T) string {
	t.Helper()
	for _, p := range []string{"/usr/local/bin", "/usr/bin", "/bin", "/etc", "/usr", "/opt", "/"} {
		st, err := os.Stat(p)
		if err != nil || !st.IsDir() || st.Mode().Perm()&0o222 == 0 {
			continue
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || int(sys.Uid) == os.Geteuid() {
			continue
		}
		return p
	}
	t.Skip("找不到「非属主但 mode 有写位」的目录样本")
	return ""
}

// 只看 mode 位的实现会在这里答 true：目录属主是别人、但写位在。
func TestTestCaseWritableFollowsIdentity(t *testing.T) {
	skipUnlessUnprivileged(t)
	dir := tempDir(t)
	sample := foreignWritableDir(t)
	if testExpr(t, dir, "[ -w "+sample+" ]") {
		t.Errorf("非属主被判可写（%s）：仍在看 mode 位而不是问内核", sample)
	}
}

func TestTestCaseReadWriteByMode(t *testing.T) {
	dir := tempDir(t)
	writeMode(t, dir, "rw", 0o644)
	writeMode(t, dir, "ro", 0o444)
	writeMode(t, dir, "wo", 0o200)

	if !testExpr(t, dir, "[ -r rw ]") || !testExpr(t, dir, "[ -w rw ]") {
		t.Error("0644 应读写皆可")
	}
	if !testExpr(t, dir, "[ -r ro ]") {
		t.Error("0444 应可读")
	}
	if testExpr(t, dir, "[ -w ro ]") {
		t.Error("0444 不该判可写")
	}
	skipUnlessUnprivileged(t)
	if testExpr(t, dir, "[ -r wo ]") {
		t.Error("0200 不该判可读")
	}
	if !testExpr(t, dir, "[ -w wo ]") {
		t.Error("0200 应判可写")
	}
}

func TestTestCaseExecByMode(t *testing.T) {
	dir := tempDir(t)
	writeMode(t, dir, "tool.sh", 0o755)
	writeMode(t, dir, "data", 0o644)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	if !testExpr(t, dir, "[ -x tool.sh ]") {
		t.Error("0755 应判可执行")
	}
	if testExpr(t, dir, "[ -x data ]") {
		t.Error("0644 不该判可执行")
	}
	if testExpr(t, dir, "[ -x sub ]") {
		t.Error("目录不判可执行（保持既有语义）")
	}
	if testExpr(t, dir, "[ -x nope ]") {
		t.Error("不存在的路径不该判可执行")
	}
}

func TestTestCaseMissingPathIsFalse(t *testing.T) {
	dir := tempDir(t)
	for _, expr := range []string{"[ -r nope ]", "[ -w nope ]"} {
		if testExpr(t, dir, expr) {
			t.Errorf("%s: 不存在的路径不该判真", expr)
		}
	}
}

// 老实现走 os.Open：没有写端的 FIFO 会让解释器永久阻塞。
func TestTestCaseReadFifoDoesNotBlock(t *testing.T) {
	dir := tempDir(t)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skipf("mkfifo 不可用: %v", err)
	}
	done := make(chan bool, 1)
	go func() {
		got := runScript(t, dir, "if [ -r pipe ]; then echo t; else echo f; fi")
		done <- got.stdout == "t\n"
	}()
	select {
	case got := <-done:
		if !got {
			t.Error("FIFO 可读应判 true")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("[ -r fifo ] 阻塞：仍在使用 os.Open 而不是 access")
	}
}

// 快路径：mode 位否决，一次系统调用都不花（DrvFs 上这一条能省 0.7ms）。
func BenchmarkIsAccessibleDeniedByMode(b *testing.B) {
	p := filepath.Join(b.TempDir(), "ro")
	if err := os.WriteFile(p, nil, 0o400); err != nil {
		b.Fatal(err)
	}
	if err := os.Chmod(p, 0o444); err != nil {
		b.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if plat.IsAccessible(p, st, accessWrite) {
			b.Fatal("0444 不该判可写")
		}
	}
}

// 需要真判据时的那一次 access（ext4 亚微秒级）。
func BenchmarkIsAccessibleSyscall(b *testing.B) {
	p := filepath.Join(b.TempDir(), "rw")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		b.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		b.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !plat.IsAccessible(p, st, accessWrite) {
			b.Fatal("0644（自有）应判可写")
		}
	}
}
