//go:build linux

package shell

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type liveOutputConsole struct {
	nullConsole
	dev *os.File
}

func (c liveOutputConsole) LendFull(*exec.Cmd, io.Writer) (Lease, error) {
	return &fakeLease{stdin: c.dev}, nil
}

func readLivePTY(t *testing.T, fd int, until string, deadline time.Time) string {
	t.Helper()
	var got strings.Builder
	var b [4096]byte
	for time.Now().Before(deadline) {
		n, err := unix.Read(fd, b[:])
		if n > 0 {
			got.Write(b[:n])
		}
		if strings.Contains(got.String(), until) {
			return got.String()
		}
		if err != nil && err != unix.EAGAIN && err != unix.EINTR {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("terminal output did not show %q: %q", until, got.String())
	return ""
}

func TestVbashLiveOutputBeforeSecretInput(t *testing.T) {
	master, slave, err := openHostPTY()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	fd := int(master.Fd())
	if err := unix.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	tool := testVbashTool(t, func(c *Config) { c.Console = liveOutputConsole{dev: slave} })
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *Result, 1)
	go func() {
		done <- tool.run(ctx, request{Interactive: true, Cwd: dir, TimeoutSec: 15, Command: `
 printf 'PIPE-ONLY\n' | grep -q PIPE-ONLY
 printf 'FILE-ONLY\n' > capture.txt
 x=$(printf 'SUBST-HIDDEN'); test "$x" = SUBST-HIDDEN
 printf 'STDOUT-READY\n'
 sh -c 'stty -echo </dev/tty; printf "STDERR-ASK: " >&2; IFS= read -r x; stty echo </dev/tty; test "$x" = fake-secret-731 && printf "ANSWER-OK\n"'
 `})
	}()
	deadline := time.Now().Add(10 * time.Second)
	seen := readLivePTY(t, fd, "STDERR-ASK: ", deadline)
	if !strings.Contains(seen, "STDOUT-READY\r\n") {
		t.Errorf("stdout not displayed with CRLF: %q", seen)
	}
	if _, err := unix.Write(fd, []byte("fake-secret-731\n")); err != nil {
		t.Fatal(err)
	}
	seen += readLivePTY(t, fd, "ANSWER-OK\r\n", deadline)
	select {
	case res := <-done:
		var stderr strings.Builder
		for _, c := range res.Stderr {
			stderr.WriteString(c.Data)
		}
		if res.Err != "" || res.TimedOut || res.ExitCode != 0 || shellStdout(res) != "STDOUT-READY\nANSWER-OK\n" || stderr.String() != "STDERR-ASK: " {
			t.Fatalf("unexpected result: %+v", res)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("tool did not return after input")
	}
	for _, s := range []string{"fake-secret-731", "PIPE-ONLY", "FILE-ONLY", "SUBST-HIDDEN"} {
		if strings.Contains(seen, s) {
			t.Errorf("unexpected output on terminal: %q", seen)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "capture.txt")); err != nil || string(got) != "FILE-ONLY\n" {
		t.Errorf("redirected output=%q, err=%v", got, err)
	}
}

func TestVbashLiveOutputLineEndingPerStream(t *testing.T) {
	master, slave, err := openHostPTY()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	fd := int(master.Fd())
	if err := unix.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	tool := testVbashTool(t, func(c *Config) { c.Console = liveOutputConsole{dev: slave} })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *Result, 1)
	go func() {
		done <- tool.run(ctx, request{Interactive: true, TimeoutSec: 15, Command: `
 sh -c 'printf "abc\r"; sleep 0.1; printf "\n"'
 sh -c 'printf "p\r"; sleep 0.1; printf "\n" >&2'
 printf 'STREAM-END\n'
 `})
	}()
	seen := readLivePTY(t, fd, "STREAM-END\r\n", time.Now().Add(10*time.Second))
	if !strings.Contains(seen, "abc\r\n") || strings.Contains(seen, "abc\r\r\n") {
		t.Errorf("same-stream CR carry broken: %q", seen)
	}
	if !strings.Contains(seen, "p\r\r\n") {
		t.Errorf("stderr leading newline lost its CR: %q", seen)
	}
	select {
	case res := <-done:
		if res.Err != "" || res.TimedOut || res.ExitCode != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("tool did not return")
	}
}

func TestVbashLiveOutputSlowTerminalDoesNotBlockCapture(t *testing.T) {
	master, slave, err := openHostPTY()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	tool := testVbashTool(t, func(c *Config) { c.Console = liveOutputConsole{dev: slave} })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *Result, 1)
	go func() {
		done <- tool.run(ctx, request{Interactive: true, TimeoutSec: 10, Command: `sh -c 'head -c 100000 /dev/zero | tr "\000" x; printf END-OUTPUT'`})
	}()
	select {
	case res := <-done:
		if res.Err != "" || res.TimedOut || res.ExitCode != 0 || !strings.HasSuffix(shellStdout(res), "END-OUTPUT") {
			t.Fatalf("slow terminal changed the result: err=%q timeout=%v exit=%d", res.Err, res.TimedOut, res.ExitCode)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("slow terminal blocked tool completion")
	}
}
