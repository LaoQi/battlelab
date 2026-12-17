//go:build linux

package shell

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/LaoQi/battlelab/vbash"
	"golang.org/x/sys/unix"
)

// 作业进程组：一个作业（一条管道）共用一个进程组，作业运行期该组是终端前台组，
// 宿主自己不在其中（对齐真实 bash）。下列用例锁住这条语义。

// parseSeg 解析一行 `ps -o pid=,pgid=,tpgid=`。
func parseSeg(t *testing.T, what, line string) (pid, pgid, tpgid int) {
	t.Helper()
	f := strings.Fields(line)
	if len(f) != 3 {
		t.Fatalf("%s: 应有 pid/pgid/tpgid 三个数，实际 %q", what, line)
	}
	vals := make([]int, 3)
	for i, s := range f {
		v, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("%s: 解析 %q 失败: %v", what, line, err)
		}
		vals[i] = v
	}
	return vals[0], vals[1], vals[2]
}

// 管道各段同组，且该组就是终端前台组——管道中间段因此也能合法读 /dev/tty。
func TestVbashHostPipelineSegmentsShareForegroundGroup(t *testing.T) {
	dir := t.TempDir()
	files := []string{filepath.Join(dir, "s1"), filepath.Join(dir, "s2"), filepath.Join(dir, "s3")}
	var sb strings.Builder
	for i, f := range files {
		sb.WriteString(fmt.Sprintf("sh -c 'ps -o pid=,pgid=,tpgid= -p $$ > %s'", f))
		if i != len(files)-1 {
			sb.WriteString(" | ")
		}
	}
	sb.WriteString("; cat " + strings.Join(files, " "))

	res := hostTool(t).run(context.Background(), request{Command: sb.String(), TimeoutSec: 20})
	lines := strings.Fields(strings.TrimSpace(shellStdout(res)))
	if len(lines) != 9 {
		t.Fatalf("应拿到三段各 pid/pgid/tpgid，实际 %q（err=%q）", shellStdout(res), res.Err)
	}
	pgids := make([]int, 3)
	pids := make([]int, 3)
	for i := 0; i < 3; i++ {
		pid, pgid, tpgid := parseSeg(t, fmt.Sprintf("段%d", i+1), strings.Join(lines[i*3:i*3+3], " "))
		pids[i], pgids[i] = pid, pgid
		if pgid != tpgid {
			t.Errorf("段%d 应是前台组：pgid=%d tpgid=%d", i+1, pgid, tpgid)
		}
	}
	if pgids[0] != pgids[1] || pgids[1] != pgids[2] {
		t.Errorf("同一条管道的各段应同组：%v", pgids)
	}
	// 组长就是组 id 的来源：组 id 必须等于其中某一段的 pid。
	if pgids[0] != pids[0] && pgids[0] != pids[1] && pgids[0] != pids[2] {
		t.Errorf("组 id 应等于组长 pid：pgid=%d pids=%v", pgids[0], pids)
	}
}

// 组长起不来时其余段退化为自建组：不能挂死，也不能误报「宿主不可用」，
// 同一 run 内后续命令照常执行。
func TestVbashHostLeaderStartFailureDegrades(t *testing.T) {
	dir := t.TempDir()
	// 解释器侧 stat 得到可执行文件（进得了宿主），宿主 exec 时因解释器不存在而失败。
	bad := filepath.Join(dir, "badinterp")
	if err := os.WriteFile(bad, []byte("#!/nonexistent-interp-xyz\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res := hostTool(t).run(context.Background(), request{
		Command:    "PATH=" + dir + ":$PATH; badinterp | cat; echo alive",
		TimeoutSec: 20,
	})
	elapsed := time.Since(start)
	if !strings.Contains(shellStdout(res), "alive") {
		t.Errorf("组长失败后后续命令仍应执行：stdout=%q err=%q", shellStdout(res), res.Err)
	}
	if strings.Contains(res.Err, "不可用") {
		t.Errorf("组长起不来≠宿主不可用：err=%q", res.Err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("不应挂死，实际耗时 %v", elapsed)
	}
}

// ^C 投给作业组：整条管道被杀，**宿主存活**（同一次宿主内后续请求仍可执行）。
func TestVbashHostSIGINTKillsPipelineKeepsHost(t *testing.T) {
	h, err := startSessionHost()
	if err != nil {
		t.Fatalf("起宿主失败：%v", err)
	}
	defer h.close()

	dir := t.TempDir()
	const job = 7
	var wg sync.WaitGroup
	codes := make([]int, 2)
	runErrs := make([]error, 2)
	outs := make([]strings.Builder, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// 两段同 job：宿主把它们放进同一个进程组，并设该组为前台组。
			codes[i], runErrs[i] = h.run(context.Background(), reqPayload{
				path: "/bin/sh",
				argv: []string{"sh", "-c", "sleep 30"},
				cwd:  dir,
				env:  os.Environ(),
				// front：作业组成为前台组，^C 才投得到它。
				front: true,
				job:   job,
			}, &vbash.IO{In: emptyStdin(), Out: &outs[i], Err: &outs[i]})
		}(i)
	}
	// 等两段都起来并设好前台组，再把 ^C 写进虚拟 tty。
	time.Sleep(time.Second)
	if err := h.writeTTY([]byte{3}); err != nil {
		t.Fatalf("写 ^C 失败：%v", err)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("^C 应杀掉整条管道（两段都应退出）")
	}
	for i := range codes {
		if codes[i] == 0 {
			t.Errorf("段%d 应被 ^C 杀掉，实得退出码 0", i)
		}
		if runErrs[i] != nil {
			t.Errorf("段%d 不应报错：%v", i, runErrs[i])
		}
	}

	// 宿主必须还活着：再发一条请求。
	var out strings.Builder
	code, runErr := h.run(context.Background(), reqPayload{
		path: "/bin/sh",
		argv: []string{"sh", "-c", "echo alive"},
		cwd:  dir,
		env:  os.Environ(),
		job:  job + 1,
	}, &vbash.IO{In: emptyStdin(), Out: &out, Err: &out})
	if runErr != nil {
		t.Fatalf("宿主应仍可用：%v", runErr)
	}
	if code != 0 || !strings.Contains(out.String(), "alive") {
		t.Errorf("宿主应仍可用：code=%d out=%q", code, out.String())
	}
}

func TestVbashBackgroundStdinAndWait(t *testing.T) {
	res := hostTool(t).run(context.Background(), request{
		Command: `sh -c 'read -r x || echo simple-eof; exit 7' & wait $!; echo status=$?;
{ sh -c 'read -r x || echo compound-eof'; } & wait;
{ read -r x || echo builtin-eof; } & wait;
sh -c 'read -r x && echo "simple=$x"' <<< input & wait $!;
{ sh -c 'read -r x && echo "compound=$x"'; } <<< input & wait;
{ { read -r x && echo "outer=$x"; } & wait; } <<< input;
printf 'input\n' | { { read -r x && echo "pipe=$x"; } & wait; };
exec 8<&0; { read -ru 8 x || echo alias-eof; } & wait`,
		TimeoutSec: 5,
	})
	want := "simple-eof\nstatus=7\ncompound-eof\nbuiltin-eof\nsimple=input\ncompound=input\nouter=input\npipe=input\nalias-eof"
	if got := strings.TrimSpace(shellStdout(res)); got != want || res.ExitCode != 0 || res.Err != "" || res.TimedOut {
		t.Fatalf("stdout=%q want %q; result=%+v", got, want, res)
	}
}

func TestVbashBackgroundSurvivesHostClose(t *testing.T) {
	for _, compound := range []bool{false, true} {
		t.Run(fmt.Sprint(compound), func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pid")
			release := filepath.Join(dir, "release")
			done := filepath.Join(dir, "done")
			fence := vbash.NewFence()
			t.Cleanup(func() { fence.Reap() })
			tool := testVbashTool(t, func(cfg *Config) {
				cfg.Console = nullConsole{}
				cfg.Fence = fence
			})
			cmd := fmt.Sprintf("sh -c 'echo $$ > %s; while [ ! -f %s ]; do sleep 0.02; done; echo late; echo done > %s'",
				pidFile, release, done)
			tail := `echo "pid=$!"`
			if compound {
				cmd = "{ " + cmd + "; }"
				tail = "echo compound"
			}
			first := tool.run(context.Background(), request{Command: cmd + " & " + tail, TimeoutSec: 10})
			if first.ExitCode != 0 || first.Err != "" || first.TimedOut || first.Interrupted {
				t.Fatalf("first result: %+v", first)
			}
			var pid int
			for until := time.Now().Add(3 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
				b, _ := os.ReadFile(pidFile)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
				if pid > 0 {
					break
				}
			}
			if pid <= 0 {
				t.Fatal("background did not publish a PID")
			}
			if !compound && strings.TrimSpace(shellStdout(first)) != fmt.Sprintf("pid=%d", pid) {
				t.Fatalf("$! does not match the background PID %d: %q", pid, shellStdout(first))
			}
			if pgid, err := syscall.Getpgid(pid); err != nil || pgid != pid {
				t.Fatalf("background process group: got %d, %v; want %d", pgid, err, pid)
			}
			if sid, err := unix.Getsid(pid); err != nil {
				t.Fatal(err)
			} else if own, err := unix.Getsid(0); err != nil || sid != own {
				t.Fatalf("background attached to tool session: got %d, caller session %d, %v", sid, own, err)
			}
			second := tool.run(context.Background(), request{Command: "echo next", TimeoutSec: 10})
			if strings.TrimSpace(shellStdout(second)) != "next" {
				t.Fatalf("second result: %+v", second)
			}
			if compound {
				if got := fence.Reap(); got != 1 {
					t.Fatalf("Reap cleaned %d groups, want 1", got)
				}
				if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
					t.Fatalf("background pid still exists after Reap: %v", err)
				}
				return
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			for until := time.Now().Add(3 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
				if b, _ := os.ReadFile(done); string(b) == "done\n" {
					if strings.TrimSpace(shellStdout(first)) != fmt.Sprintf("pid=%d", pid) {
						t.Fatalf("late output changed sealed result: %q", shellStdout(first))
					}
					return
				}
			}
			t.Fatal("background did not produce output after the next tool call")
		})
	}
}

// 核心验收：管道**首段**（非末段）跑读 /dev/tty 的交互程序时，
// 提示只出现一次并阻塞等输入——不是「读立刻 EIO → 原地重打提示」刷屏。
//
// 假 sudo 自带（PATH 前置），不碰真 sudo：真 sudo 反复失败会触发 pam_faillock。
//
// 「读终端的那段不在前台组」这一步由管道另一段**确定性地**制造（见
// grabForeground）：修复前各段各建组、谁最后启动谁抢到前台，读终端那段因此
// 落在后台组；修复后整条管道同组，抢来抢去都是同一个组。
func TestVbashHostInteractiveSegmentBlocksNotFlood(t *testing.T) {
	dir := t.TempDir()
	countFile := filepath.Join(dir, "count")
	markFile := filepath.Join(dir, "grabbed")
	fake := filepath.Join(dir, "fakesudo")
	script := "#!/bin/sh\n" +
		"sleep 0.8\n" + // 等另一段把前台组抢走
		"n=0\n" +
		"while [ $n -lt 50 ]; do\n" +
		"  echo prompt >> " + countFile + "\n" +
		"  printf 'Password: ' > /dev/tty\n" +
		"  if IFS= read -r pw < /dev/tty; then exit 0; fi\n" +
		"  n=$((n+1))\n" +
		"done\n" +
		"exit 1\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	res := hostTool(t).run(context.Background(), request{
		Command: "PATH=" + dir + ":$PATH; fakesudo | " +
			grabForegroundMark + "=" + markFile + " " + exe + " " + grabForegroundArg,
		TimeoutSec: 4,
	})
	if _, err := os.Stat(markFile); err != nil {
		t.Fatalf("另一段应已抢到前台组（场景没搭起来，结论不可信）：%v", err)
	}

	prompts := 0
	if b, err := os.ReadFile(countFile); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(line) != "" {
				prompts++
			}
		}
	}
	if prompts != 1 {
		t.Errorf("提示应只出现 1 次，实际 %d 次（刷屏即读终端被 EIO 打断）", prompts)
	}
	if !res.TimedOut {
		t.Errorf("读 /dev/tty 应阻塞等输入直到超时：%+v", res)
	}
}
