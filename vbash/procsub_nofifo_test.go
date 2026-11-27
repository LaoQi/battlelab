//go:build !linux && !darwin

package vbash

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// 没有命名管道的平台（Windows）：`<(...)`/`>(...)` 在**展开期**就报 UnsupportedError，
// 命令一条都不执行。这是显式降级——不做普通文件之类的替代（消费者拿到的语义会与
// bash 完全不同：可 seek、一次性、没有并发写），也不假装支持。
func TestProcSubUnsupported(t *testing.T) {
	for _, src := range []string{`cat <(echo hi)`, `echo hi > >(cat)`} {
		dir := t.TempDir()
		var out, errb strings.Builder
		cfg := Config{
			Dir:       dir,
			Home:      dir,
			Env:       []string{testPath},
			Stdout:    &out,
			Stderr:    &errb,
			Stdin:     strings.NewReader(""),
			ShellName: "/bin/bash",
		}
		code, err := RunScript(context.Background(), src, cfg)
		var ue *UnsupportedError
		if !errors.As(err, &ue) {
			t.Fatalf("%q 应报 UnsupportedError，得到 %v", src, err)
		}
		if got := out.String(); got != "" {
			t.Errorf("%q 不应产生 stdout，得到 %q", src, got)
		}
		if code == 0 {
			t.Errorf("%q 退出码不应为 0", src)
		}
	}
}
