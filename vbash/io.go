package vbash

import (
	"errors"
	"io"
	"maps"
	"os"
	"sort"
	"strings"
	"sync/atomic"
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

	owned        map[int]*fdOwner
	overlay      *IO
	mask         map[int]bool
	stdinBound   bool
	defaultInput map[int]bool
}

type fdOwner struct {
	refs atomic.Int64
	file *os.File
	proc *procSub
}

func (o *fdOwner) retain() {
	if o != nil {
		o.refs.Add(1)
	}
}

func (o *fdOwner) release() *procSub {
	if o != nil && o.refs.Add(-1) == 0 {
		o.file.Close()
		if o.proc != nil && o.proc.drop() {
			return o.proc
		}
	}
	return nil
}

func (x *IO) release() {
	var finish []*procSub
	for _, o := range x.owned {
		if ps := o.release(); ps != nil {
			finish = append(finish, ps)
		}
	}
	x.owned = nil
	for _, ps := range finish {
		ps.finish()
	}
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
		if w, ok := x.Extra[0]; ok {
			return w, true
		}
		w, ok := x.In.(io.Writer)
		return w, ok && x.owned[0] == nil
	case 1:
		_, unavailable := x.Out.(errWriter)
		return x.Out, !unavailable
	case 2:
		_, unavailable := x.Err.(errWriter)
		return x.Err, !unavailable
	}
	w, ok := x.Extra[fd]
	return w, ok
}

func (x *IO) reader(fd int) (io.Reader, bool) {
	if x.closed(fd) {
		return nil, false
	}
	if fd == 0 {
		if x.In == nil {
			if _, writeOnly := x.Extra[0]; writeOnly {
				return nil, false
			}
		}
		return x.input(), true
	}
	r, ok := x.ExtraIn[fd]
	return r, ok
}

func (x *IO) withReader(fd int, r io.Reader) {
	x.setFD(fd, r, nil, false, false, nil)
}

func (x *IO) withWriter(fd int, w io.Writer) {
	x.setFD(fd, nil, w, true, false, nil)
}

func (x *IO) withFile(fd int, f *os.File, read, write bool, ps *procSub) {
	o := &fdOwner{file: f, proc: ps}
	if ps != nil {
		ps.refs.Add(1)
	}
	var r io.Reader
	var w io.Writer
	if read {
		r = f
	}
	if write {
		w = f
	}
	x.setFD(fd, r, w, write, false, o)
}

func (x *IO) shutFd(fd int) {
	x.setFD(fd, nil, nil, false, true, nil)
}

func (x *IO) copyFD(fd int, src *IO, from int) {
	r, _ := src.reader(from)
	w, writable := src.writer(from)
	fromDefault := src.defaultInput[from]
	x.setFD(fd, r, w, writable, src.closed(from), src.owned[from])
	if fromDefault {
		if x.defaultInput == nil {
			x.defaultInput = make(map[int]bool)
		}
		x.defaultInput[fd] = true
	}
}

func (x *IO) persistFD(fd int, src *IO) {
	for layer := x; layer != nil; layer = layer.overlay {
		layer.copyFD(fd, src, fd)
		if fd == 0 {
			layer.stdinBound = true
		}
		if layer.mask[fd] {
			break
		}
	}
}

func (x *IO) setFD(fd int, r io.Reader, w io.Writer, writable, shut bool, o *fdOwner) {
	old := x.owned[fd]
	o.retain()
	if o != nil {
		if x.owned == nil {
			x.owned = map[int]*fdOwner{}
		}
		x.owned[fd] = o
	} else {
		delete(x.owned, fd)
	}
	delete(x.defaultInput, fd)
	delete(x.ExtraIn, fd)
	delete(x.Extra, fd)
	delete(x.Shut, fd)
	if shut {
		if x.Shut == nil {
			x.Shut = map[int]bool{}
		}
		x.Shut[fd] = true
	}
	if fd == 0 {
		x.In = r
	} else if r != nil {
		if x.ExtraIn == nil {
			x.ExtraIn = map[int]io.Reader{}
		}
		x.ExtraIn[fd] = r
	}
	switch fd {
	case 1, 2:
		if !writable {
			w = errWriter{fd}
		}
		if fd == 1 {
			x.Out = w
		} else {
			x.Err = w
		}
	default:
		if writable {
			if x.Extra == nil {
				x.Extra = map[int]io.Writer{}
			}
			x.Extra[fd] = w
		}
	}
	if ps := old.release(); ps != nil {
		ps.finish()
	}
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
	c := &IO{In: x.In, Out: x.Out, Err: x.Err, stdinBound: x.stdinBound, defaultInput: maps.Clone(x.defaultInput)}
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
	if len(x.owned) > 0 {
		c.owned = make(map[int]*fdOwner, len(x.owned))
		for fd, o := range x.owned {
			o.retain()
			c.owned[fd] = o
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
