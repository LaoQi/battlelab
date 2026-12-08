//go:build linux

package shell

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/LaoQi/battlelab/vbash"
)

// stdinTTY 的 job 不该起 stdin 泵：宿主已把它的 stdin 直接接虚拟 tty，父进程没有
// 可搬的字节源；硬搬会把命令自己的提示回显行当成「用户输入」灌回 frameIn。
// 非 stdinTTY 的 job（管道/重定向/heredoc）照常搬运。
func TestHostStdinPumpOnlyWhenHostUsesPipe(t *testing.T) {
	h, err := startSessionHost()
	if err != nil {
		t.Fatalf("起宿主失败：%v", err)
	}
	defer h.close()

	cap := &frameCapture{}
	cap.w = h.reqW.w
	h.reqW.w = cap

	dir := t.TempDir()
	// 1) stdinTTY：命令 stdin 接虚拟 tty，父进程不该发任何 frameIn。
	var out strings.Builder
	code, runErr := h.run(context.Background(), reqPayload{
		path:     "/bin/sh",
		argv:     []string{"sh", "-c", "echo ok"},
		cwd:      dir,
		env:      os.Environ(),
		stdinTTY: true,
	}, &vbash.IO{In: strings.NewReader("不该被搬\n"), Out: &out, Err: &out})
	if runErr != nil || code != 0 || !strings.Contains(out.String(), "ok") {
		t.Fatalf("stdinTTY 命令应正常执行：code=%d err=%v out=%q", code, runErr, out.String())
	}
	if n := cap.count(frameIn); n != 0 {
		t.Errorf("stdinTTY 的 job 不应发 frameIn（stdin 已接虚拟 tty），实际 %d 帧", n)
	}

	// 2) 非 stdinTTY：stdin 走管道，父进程必须把数据搬过去。
	var out2 strings.Builder
	code, runErr = h.run(context.Background(), reqPayload{
		path: "/bin/sh",
		argv: []string{"sh", "-c", "cat"},
		cwd:  dir,
		env:  os.Environ(),
	}, &vbash.IO{In: strings.NewReader("搬过去\n"), Out: &out2, Err: &out2})
	if runErr != nil || code != 0 {
		t.Fatalf("管道 stdin 命令应正常执行：code=%d err=%v", code, runErr)
	}
	if !strings.Contains(out2.String(), "搬过去") {
		t.Errorf("stdin 应经 frameIn 送达：out=%q", out2.String())
	}
	if n := cap.count(frameIn); n == 0 {
		t.Errorf("非 stdinTTY 的 job 应发 frameIn")
	}
}

// frameCapture 旁路记录父进程写给宿主的所有帧（不拦截，原样透传）。
type frameCapture struct {
	mu  sync.Mutex
	w   io.Writer
	buf []byte
}

func (c *frameCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.buf = append(c.buf, p...)
	c.mu.Unlock()
	return c.w.Write(p)
}

// count 统计已写出的某型帧数量。
func (c *frameCapture) count(typ byte) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for len(c.buf) >= frameHeaderSize {
		t := c.buf[0]
		size := int(binary.BigEndian.Uint32(c.buf[5:9]))
		if len(c.buf) < frameHeaderSize+size {
			break
		}
		if t == typ {
			n++
		}
		c.buf = c.buf[frameHeaderSize+size:]
	}
	return n
}
