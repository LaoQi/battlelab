package vbash

import (
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"syscall"
)

// IO 是执行期的 fd 表：0/1/2 走 In/Out/Err 快路径，3 以上分读/写两张表
// （Extra = 可写，ExtraIn = 可读）。Shut 记录被 `n<&-`/`n>&-` 关掉的 fd——
// 「关掉」与「没设过」不同：前者对 fd 的操作必须报 Bad file descriptor。
type IO struct {
	In      io.Reader
	Out     io.Writer
	Err     io.Writer
	Extra   map[int]io.Writer
	ExtraIn map[int]io.Reader
	Shut    map[int]bool
}

func (x *IO) closed(fd int) bool {
	if x.Shut == nil {
		return false
	}
	return x.Shut[fd]
}

func (x *IO) writer(fd int) (io.Writer, bool) {
	if x.closed(fd) {
		return nil, false
	}
	switch fd {
	case 0:
		if w, ok := x.In.(io.Writer); ok {
			return w, true
		}
		return nil, false
	case 1:
		return x.Out, true
	case 2:
		return x.Err, true
	}
	if x.Extra == nil {
		return nil, false
	}
	w, ok := x.Extra[fd]
	return w, ok
}

// reader 返回 fd 的读取端。fd 0 恒有读取端（未注入视作空输入），3 以上不存在即 false。
func (x *IO) reader(fd int) (io.Reader, bool) {
	if x.closed(fd) {
		return nil, false
	}
	if fd == 0 {
		return x.input(), true
	}
	if x.ExtraIn == nil {
		return nil, false
	}
	r, ok := x.ExtraIn[fd]
	return r, ok
}

func (x *IO) withReader(fd int, r io.Reader) {
	if x.Shut != nil {
		delete(x.Shut, fd)
	}
	if fd == 0 {
		x.In = r
		return
	}
	if x.ExtraIn == nil {
		x.ExtraIn = map[int]io.Reader{}
	}
	x.ExtraIn[fd] = r
}

func (x *IO) withWriter(fd int, w io.Writer) {
	if x.Shut != nil {
		delete(x.Shut, fd)
	}
	switch fd {
	case 0:
		if r, ok := w.(io.Reader); ok {
			x.In = r
			return
		}
	case 1:
		x.Out = w
		return
	case 2:
		x.Err = w
		return
	}
	if x.Extra == nil {
		x.Extra = map[int]io.Writer{}
	}
	x.Extra[fd] = w
}

func (x *IO) shutFd(fd int) {
	switch fd {
	case 0:
		x.In = emptyReader()
	case 1:
		x.Out = errWriter{}
	case 2:
		x.Err = errWriter{}
	default:
		if x.Extra != nil {
			delete(x.Extra, fd)
		}
		if x.ExtraIn != nil {
			delete(x.ExtraIn, fd)
		}
	}
	if x.Shut == nil {
		x.Shut = map[int]bool{}
	}
	x.Shut[fd] = true
}

type closedFdError struct{ fd int }

func (e closedFdError) Error() string { return "Bad file descriptor" }

type errWriter struct{ fd int }

func (w errWriter) Write([]byte) (int, error) { return 0, closedFdError{w.fd} }

func (x *IO) extraFds() []int {
	if len(x.Extra) == 0 && len(x.ExtraIn) == 0 {
		return nil
	}
	seen := map[int]bool{}
	out := make([]int, 0, len(x.Extra)+len(x.ExtraIn))
	for fd := range x.Extra {
		if fd >= 3 && !seen[fd] {
			seen[fd] = true
			out = append(out, fd)
		}
	}
	for fd := range x.ExtraIn {
		if fd >= 3 && !seen[fd] {
			seen[fd] = true
			out = append(out, fd)
		}
	}
	sort.Ints(out)
	return out
}

// input 返回 fd 0 的当前读取端。未注入视作空输入（读即 EOF，等价 /dev/null）。
// 这里刻意不做缓冲包装：fd 0 必须原样留给后续的外部命令——
// 换成 *bufio.Reader 会让 os/exec 走管道拷贝（拿到非 *os.File 时），
// 而终端上的 fd 0 不会 EOF，`read x; some-cmd` 于是双向卡死；
// 缓冲器预读还会吞掉本该交给下一条命令的输入。
func (x *IO) input() io.Reader {
	if x.In == nil {
		return emptyReader()
	}
	return x.In
}

func (x *IO) clone() *IO {
	c := &IO{In: x.In, Out: x.Out, Err: x.Err}
	if len(x.Shut) > 0 {
		c.Shut = make(map[int]bool, len(x.Shut))
		for k, v := range x.Shut {
			c.Shut[k] = v
		}
	}
	if len(x.Extra) > 0 {
		c.Extra = make(map[int]io.Writer, len(x.Extra))
		for k, v := range x.Extra {
			c.Extra[k] = v
		}
	}
	if len(x.ExtraIn) > 0 {
		c.ExtraIn = make(map[int]io.Reader, len(x.ExtraIn))
		for k, v := range x.ExtraIn {
			c.ExtraIn[k] = v
		}
	}
	return c
}

func (x *IO) WriteString(w io.Writer, s string) error {
	if w == nil {
		return nil
	}
	_, err := io.WriteString(w, s)
	if err != nil && isBrokenPipe(err) {
		return nil
	}
	return err
}

func isBrokenPipe(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, io.ErrClosedPipe) {
		return true
	}
	return strings.Contains(err.Error(), "broken pipe")
}

type nopReader struct{}

func (nopReader) Read([]byte) (int, error) { return 0, io.EOF }

func emptyReader() io.Reader { return nopReader{} }

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func devNull() io.Writer { return discard{} }

func stringReader(s string) io.Reader { return strings.NewReader(s) }

func stdIO() *IO {
	return &IO{In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
}
