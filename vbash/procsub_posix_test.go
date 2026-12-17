//go:build linux || darwin

package vbash

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 进程替换在 POSIX 上走 bash 的降级路线：解释器 mkfifo 造一个命名管道，把**名字**
// 交给消费者，内层命令在 goroutine 里读写它。本组用例守四件事：
//  1. 外部程序按名字消费（cat/comm/head）与解释器自己消费（redir 到 FIFO、while read）都通；
//  2. `exec > >(tee)` 的内层活到脚本结束，不会在后续命令写入之前就被收掉；
//  3. 没人消费时立刻返回，不卡死、不残留命名管道；
//  4. 词内拼接（`x<(a)`）在解析期就被拒绝，不静默拆成两个参数。

const procSubPrefix = "vbash-ps-"

func procSubFifos(t *testing.T) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(os.TempDir(), procSubPrefix+itoa(os.Getpid())+"-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// assertNoProcSubFifo 断言本进程没留下命名管道（收摊必须删名字）。
func assertNoProcSubFifo(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if left := procSubFifos(t); len(left) == 0 {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("残留命名管道: %v", left)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// runProcSub 跑脚本并断言收摊干净。
//
// 不用 runScript：内层 goroutine 与主 goroutine 并发写 stdout，strings.Builder 会
// 数据竞争（race 下必炸），所以走 safeBuf（jobs_test.go）；另外给 ctx 超时兜底，
// 卡住的用例不至于拖死整轮测试。
func runProcSub(t *testing.T, dir, src string) runOut {
	t.Helper()
	t.Cleanup(func() { assertNoProcSubFifo(t) })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out, errb safeBuf
	cfg := Config{
		Dir:       dir,
		Home:      dir,
		Env:       []string{testPath},
		Stdout:    &out,
		Stderr:    &errb,
		Stdin:     strings.NewReader(""),
		ShellName: "/bin/bash",
	}
	code, _ := RunScript(ctx, src, cfg)
	return runOut{code: code, stdout: out.String(), stderr: errb.String()}
}

func TestProcSubExternalConsumer(t *testing.T) {
	dir := t.TempDir()
	if got := runProcSub(t, dir, `cat <(echo hi)`); got.stdout != "hi\n" || got.code != 0 {
		t.Errorf("cat <(echo hi)：stdout %q code %d stderr %q", got.stdout, got.code, got.stderr)
	}
	// 消费者只读一行就走：内层随后写到没人读的 FIFO 上（EPIPE），不能卡住外层。
	if got := runProcSub(t, dir, `head -1 <(printf 'a\nb\n')`); got.stdout != "a\n" {
		t.Errorf("head -1 <(...)：stdout %q stderr %q", got.stdout, got.stderr)
	}
}

func TestProcSubTwoConsumers(t *testing.T) {
	got := runProcSub(t, t.TempDir(), `comm -23 <(printf 'a\nb\n') <(printf 'b\n')`)
	if want := "a\n"; got.stdout != want {
		t.Errorf("comm -23 <(...) <(...)：stdout %q，期望 %q", got.stdout, want)
	}
	if got.code != 0 {
		t.Errorf("退出码 %d", got.code)
	}
}

func TestProcSubInterpreterConsumer(t *testing.T) {
	dir := t.TempDir()
	// 重定向目标就是 FIFO：解释器自己 open，与外部程序按名字 open 是同一条路。
	if got := runProcSub(t, dir, `tr a-z A-Z < <(echo hi)`); got.stdout != "HI\n" {
		t.Errorf("tr < <(...)：stdout %q stderr %q", got.stdout, got.stderr)
	}
	if got := runProcSub(t, dir, `read -r x < <(echo line); echo "x=$x"`); got.stdout != "x=line\n" {
		t.Errorf("read < <(...)：stdout %q", got.stdout)
	}
	// producer 必须撑过整个循环体：帧是 while 那条复合命令，不是循环里每条命令。
	got := runProcSub(t, dir, `n=0; while read -r l; do n=$((n+1)); done < <(printf 'a\nb\nc\n'); echo n=$n`)
	if want := "n=3\n"; got.stdout != want {
		t.Errorf("while read < <(...)：stdout %q，期望 %q", got.stdout, want)
	}
}

func TestProcSubWriteConsumer(t *testing.T) {
	got := runProcSub(t, t.TempDir(), `echo hi > >(cat)`)
	if got.stdout != "hi\n" {
		t.Errorf("echo hi > >(cat)：stdout %q stderr %q", got.stdout, got.stderr)
	}
	if got.code != 0 {
		t.Errorf("退出码 %d", got.code)
	}
}

// `exec > >(tee f)` 把 fd 留给 shell：内层不能跟着这条命令的帧收摊，
// 否则 tee 在后续命令写入之前就没了（曾经就是这条挂了）。
func TestProcSubExecPersists(t *testing.T) {
	dir := t.TempDir()
	got := runProcSub(t, dir, `exec > >(tee log.txt); echo a; echo b`)
	if want := "a\nb\n"; got.stdout != want {
		t.Errorf("stdout %q，期望 %q（tee 应把内容转回 stdout）", got.stdout, want)
	}
	body, err := os.ReadFile(filepath.Join(dir, "log.txt"))
	if err != nil {
		t.Fatalf("读 log.txt 失败: %v", err)
	}
	if want := "a\nb\n"; string(body) != want {
		t.Errorf("log.txt 为 %q，期望 %q", string(body), want)
	}
}

// 没人消费（`echo <(cmd)`）：内层等不到读端，必须由收摊取消，不能永久卡住。
func TestProcSubNoConsumer(t *testing.T) {
	start := time.Now()
	got := runProcSub(t, t.TempDir(), `echo <(true)`)
	elapsed := time.Since(start)
	path := strings.TrimSuffix(got.stdout, "\n")
	if base := filepath.Base(path); !strings.HasPrefix(base, procSubPrefix) {
		t.Errorf("展开结果应为命名管道路径，得到 %q", got.stdout)
	}
	if !strings.HasPrefix(path, os.TempDir()) {
		t.Errorf("命名管道应在系统临时目录下，得到 %q", path)
	}
	if got.code != 0 {
		t.Errorf("退出码 %d，stderr %q", got.code, got.stderr)
	}
	if elapsed > 5*time.Second {
		t.Errorf("没人消费时耗时 %v（应收摊即返回）", elapsed)
	}
}

// 词内拼接不支持（bash 会拼成一个词）：必须解析期报错，不能静默拆成两个参数。
func TestProcSubGluedWordRejected(t *testing.T) {
	cases := []string{
		`echo <(echo a)x`,
		`echo x<(echo a)`,
		`x=<(echo a); echo $x`,
	}
	for _, src := range cases {
		got := runProcSub(t, t.TempDir(), src)
		if got.code != 2 {
			t.Errorf("%q 退出码 %d，期望 2", src, got.code)
		}
		if got.stdout != "" {
			t.Errorf("%q 解析期报错却有输出 %q", src, got.stdout)
		}
		if !strings.Contains(got.stderr, "进程替换只能作为独立单词") {
			t.Errorf("%q 诊断为 %q", src, got.stderr)
		}
	}
}
func TestProcSubLastFDAliasReleasesConsumer(t *testing.T) {
	got := runProcSub(t, t.TempDir(), `exec 3> >({ while read -r line; do echo "$line"; done; echo EOF; }) 4>&3; exec 3>&-; echo alias >&4; exec 4>&-; echo after`)
	if got.code != 0 || got.stdout != "alias\nEOF\nafter\n" || got.stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", got.code, got.stdout, got.stderr)
	}
}

func TestFailedExecReleasesProcSub(t *testing.T) {
	got := runProcSub(t, t.TempDir(), `exec 3> >({ while read -r line; do echo "$line"; done; echo EOF; }) 4>&9; echo status=$?`)
	if got.code != 0 || got.stdout != "EOF\nstatus=1\n" || !strings.Contains(got.stderr, "Bad file descriptor") {
		t.Fatalf("code=%d stdout=%q stderr=%q", got.code, got.stdout, got.stderr)
	}
}

func TestProcSubKeepsInheritedFDs(t *testing.T) {
	got := runProcSub(t, t.TempDir(), `exec 3> >(cat); exec 4> >(cat >&3); exec 3>&-; echo chained >&4; exec 4>&-; echo after`)
	if got.code != 0 || got.stdout != "chained\nafter\n" {
		t.Fatalf("code=%d stdout=%q stderr=%q", got.code, got.stdout, got.stderr)
	}
}
func TestBackgroundKeepsProcSubAcrossScopeExit(t *testing.T) {
	t.Cleanup(func() { assertNoProcSubFifo(t) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resume, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer resume.Close()
	defer writer.Close()
	var out safeBuf
	r := NewRunner(ctx, Config{Dir: t.TempDir(), Stdout: &out})
	r.IO.withReader(7, resume)
	list, err := Parse(`exec 3> >({ while read -r line; do echo "$line"; done; echo EOF; }); { read -r -u 7 ready; echo background >&3; } &`)
	if err != nil {
		t.Fatal(err)
	}
	if code, err := r.RunList(list); code != 0 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	cancel()
	if _, err := writer.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	for _, j := range r.jobs.pending() {
		select {
		case <-j.done:
			if j.code != 0 {
				t.Errorf("job code=%d", j.code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("background did not finish")
		}
	}
	if got := out.String(); got != "background\nEOF\n" {
		t.Errorf("stdout=%q", got)
	}
}
