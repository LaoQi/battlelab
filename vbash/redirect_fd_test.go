package vbash

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 本组用例守「fd 号真的生效」与「重定向失败只影响自己那条命令」两条语义，
// 对照真 bash 5.3（LC_ALL=C）逐条核过。

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func readFileT(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("读 %s 失败: %v", name, err)
	}
	return string(b)
}

// `exec 3< f` 装到 fd 3 上，不得劫持 fd 0（曾经的缺陷：`3< f` 无视 fd 号写了 In）。
func TestExecHighFdInput(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, dir, "f.txt", "file-line\n")
	got := runScript(t, dir, `exec 3< f.txt; read -r l; echo "stdin=[$l]"; read -u 3 m; echo "fd3=[$m]"`)
	if want := "stdin=[]\nfd3=[file-line]\n"; got.stdout != want {
		t.Errorf("输出为 %q，期望 %q", got.stdout, want)
	}
}

func TestReadInvalidFd(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `read -u 9 x; echo "rc=$?"`)
	if got.stdout != "rc=1\n" {
		t.Errorf("输出为 %q（read 应返回 1）", got.stdout)
	}
	if !strings.Contains(got.stderr, "read: 9: invalid file descriptor") {
		t.Errorf("stderr 为 %q", got.stderr)
	}
}

// `( exec > f )` 是子 shell，不得污染父 shell 的 fd 表。
func TestSubshellExecDoesNotLeak(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `( exec > o.txt ); echo visible`)
	if got.stdout != "visible\n" {
		t.Errorf("输出为 %q（父 shell 的 stdout 被污染）", got.stdout)
	}
	if body := readFileT(t, dir, "o.txt"); body != "" {
		t.Errorf("o.txt 应为空，得到 %q", body)
	}
}

// 歧义重定向：打诊断、该命令 status 1、脚本继续（曾经整脚本静默中止）。
func TestAmbiguousRedirectContinues(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `v="a b"; echo hi > $v; echo "after rc=$?"`)
	if got.stdout != "after rc=1\n" {
		t.Errorf("输出为 %q", got.stdout)
	}
	if !strings.Contains(got.stderr, "$v: ambiguous redirect") {
		t.Errorf("stderr 为 %q（应打目标原文而非展开结果）", got.stderr)
	}
	if got.code != 0 {
		t.Errorf("整脚本退出码为 %d，应为 0", got.code)
	}
}

// `<>` 读写同一文件：不截断，读端可读。
func TestRedirectReadWrite(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, dir, "rw.txt", "abc\n")
	got := runScript(t, dir, `read -r l <> rw.txt; echo "[$l]"`)
	if got.stdout != "[abc]\n" {
		t.Errorf("输出为 %q", got.stdout)
	}
	if body := readFileT(t, dir, "rw.txt"); body != "abc\n" {
		t.Errorf("<> 不应截断文件，得到 %q", body)
	}
}

// 函数定义上的重定向按**调用时**套用：`>` 每次截断，`>>` 每次追加。
func TestFuncDefRedirect(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `f() { echo body; } > a.txt; f; f; g() { echo y; } >> b.txt; g; g`)
	if got.stdout != "" {
		t.Errorf("输出应为空（全部写进文件），得到 %q", got.stdout)
	}
	if body := readFileT(t, dir, "a.txt"); body != "body\n" {
		t.Errorf("a.txt 为 %q（每次调用应重新截断）", body)
	}
	if body := readFileT(t, dir, "b.txt"); body != "y\ny\n" {
		t.Errorf("b.txt 为 %q（追加应累积）", body)
	}
}

// 函数定义重定向失败只让这次调用失败。
func TestFuncDefRedirectFailure(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `f() { echo x; } > nodir/x.txt; f; echo "rc=$?"`)
	if got.stdout != "rc=1\n" {
		t.Errorf("输出为 %q", got.stdout)
	}
	if !strings.Contains(got.stderr, "No such file or directory") {
		t.Errorf("stderr 为 %q", got.stderr)
	}
}

// `set -C`（noclobber）：`>` 拒绝覆盖已存在文件，`>|`/`>>`/`/dev/null` 不受限。
func TestNoClobber(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, dir, "nc.txt", "old\n")
	got := runScript(t, dir, `set -C; echo new > nc.txt; echo "rc=$?"; cat nc.txt`)
	if got.stdout != "rc=1\nold\n" {
		t.Errorf("输出为 %q（文件应保持原样）", got.stdout)
	}
	if !strings.Contains(got.stderr, "nc.txt: cannot overwrite existing file") {
		t.Errorf("stderr 为 %q", got.stderr)
	}
	got = runScript(t, dir, `set -C; echo new >| nc.txt; echo "rc=$?"; cat nc.txt`)
	if got.stdout != "rc=0\nnew\n" {
		t.Errorf("`>|` 应放行，输出为 %q", got.stdout)
	}
	got = runScript(t, dir, `set -C; echo more >> nc.txt; echo "rc=$?"; cat nc.txt`)
	if got.stdout != "rc=0\nnew\nmore\n" {
		t.Errorf("`>>` 应放行，输出为 %q", got.stdout)
	}
	got = runScript(t, dir, `set -C; echo x > /dev/null; echo "rc=$?"`)
	if got.stdout != "rc=0\n" {
		t.Errorf("`> /dev/null` 应放行，输出为 %q", got.stdout)
	}
}

// `set -o` 的清单要跟上新增的 noclobber。
func TestSetOPrintsNoclobber(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `set -C; set -o`)
	if !strings.Contains(got.stdout, "noclobber") || !strings.Contains(got.stdout, "on") {
		t.Errorf("输出为 %q", got.stdout)
	}
}
