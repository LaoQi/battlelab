//go:build linux

package shell

import (
	"bytes"
	"context"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

const liveVbashOutput = true

// newVbashDisplay 在 Linux 上返回实时上屏的按流工厂：调用方按来源各取一个
// 写函数（stdout/stderr 需补 \r，虚拟 tty 原样透传），每个流各自记行尾状态。
// 设备不可用（拿不到 fd、无法置非阻塞）时返回 nil，由调用方回退到旧路径。
func newVbashDisplay(ctx context.Context, dev *os.File) func(bool) func([]byte) {
	conn, err := dev.SyscallConn()
	if err != nil {
		return nil
	}
	ready := false
	if cerr := conn.Control(func(fd uintptr) {
		flags, ferr := unix.FcntlInt(fd, unix.F_GETFL, 0)
		if ferr != nil {
			return
		}
		if flags&unix.O_NONBLOCK == 0 && unix.SetNonblock(int(fd), true) != nil {
			return
		}
		ready = true
	}); cerr != nil || !ready {
		return nil
	}
	var wmu sync.Mutex
	return func(lineEndings bool) func([]byte) {
		var cr bool
		return func(p []byte) {
			if len(p) == 0 || ctx.Err() != nil {
				return
			}
			wmu.Lock()
			defer wmu.Unlock()
			if ctx.Err() != nil {
				return
			}
			if lineEndings && bytes.IndexByte(p, '\n') >= 0 {
				q := make([]byte, 0, len(p))
				prev := cr
				for _, b := range p {
					if b == '\n' && !prev {
						q = append(q, '\r')
					}
					q = append(q, b)
					prev = b == '\r'
				}
				p = q
			}
			_ = conn.Control(func(fd uintptr) {
				for len(p) > 0 && ctx.Err() == nil {
					n, err := unix.Write(int(fd), p)
					if n > 0 {
						if lineEndings {
							cr = p[n-1] == '\r'
						}
						p = p[n:]
					}
					if err == unix.EINTR {
						continue
					}
					if err != nil || n <= 0 {
						break
					}
				}
			})
		}
	}
}
