package vbash

import (
	"io"
	"os"
	"strings"
)

type redirectCleanup struct {
	files []*os.File
}

func (c *redirectCleanup) close() {
	for _, f := range c.files {
		f.Close()
	}
}

func (r *Runner) applyExecRedirects(cmd *Command) error {
	if len(cmd.Redirs) == 0 {
		return nil
	}
	cl := &redirectCleanup{}
	// `exec > >(cmd)`：fd 留给 shell，内层 producer 的寿命也就到脚本结束，
	// 不能跟着本条命令的帧收摊（否则 tee/cat 会在后续命令写入之前就被收掉）。
	r.procSubPersist = true
	defer func() { r.procSubPersist = false }()
	for _, redir := range cmd.Redirs {
		if err := r.applyRedirect(r.IO, redir, cl); err != nil {
			return err
		}
	}
	// `exec > >(cmd)` 打开的 FIFO 写端由 shell 持有（不进 cl，fd 要留给后续命令）：
	// 把它交给实体，脚本结束时先关它，内层才拿到干净的 EOF 自行退出。
	for _, f := range cl.files {
		for _, ps := range r.rootProcSubs {
			if ps.out && ps.path == f.Name() {
				ps.adoptShellWriter(f)
			}
		}
	}
	return nil
}

func (r *Runner) applyRedirects(cmd *Command, base *IO) (*IO, func(), error) {
	return r.applyRedirectList(cmd.Redirs, base)
}

// applyRedirectList 在一份独立 IO 上套用一组重定向（命令上的、或函数定义上的）。
func (r *Runner) applyRedirectList(redirs []*Redirect, base *IO) (*IO, func(), error) {
	if len(redirs) == 0 {
		return base, nil, nil
	}
	io := base.clone()
	cl := &redirectCleanup{}
	for _, redir := range redirs {
		if err := r.applyRedirect(io, redir, cl); err != nil {
			cl.close()
			return nil, nil, err
		}
	}
	return io, cl.close, nil
}

func (r *Runner) applyRedirect(io *IO, redir *Redirect, cl *redirectCleanup) error {
	fd := redir.Fd
	if fd == DefaultFd {
		switch redir.Op {
		case OpLess, OpLessGreat, OpDLess, OpDLessDash, OpDLessLess, OpLessAmp:
			fd = 0
		case OpAndGreat, OpAndDGreat:
			fd = -2
		default:
			fd = 1
		}
	}
	if redir.Op == OpDLessLess {
		body, err := r.expn.expandToString(redir.Target)
		if err != nil {
			return err
		}
		io.withReader(fd, stringReader(body+"\n"))
		return nil
	}
	target := ""
	if redir.Heredoc != nil {
		target = redir.Heredoc.Body
	} else if len(redir.Target.Segments) > 0 || redir.Op != OpGreatAmp && redir.Op != OpLessAmp {
		fields, err := r.expn.expand(redir.Target)
		if err != nil {
			return err
		}
		// 歧义重定向在 bash 里只让**这条命令**失败（status 1，脚本继续），
		// 且诊断打的是重定向目标的源码原文（`$v` 而非展开后的 `a b`）。
		if len(fields) != 1 {
			r.diagf(r.IO.Err, redir.Pos, "%s: ambiguous redirect", redir.Target.Text)
			return errRedirectFailed
		}
		target = fields[0]
	}
	switch redir.Op {
	case OpAndGreat, OpAndDGreat:
		flags := os.O_CREATE | os.O_WRONLY
		if redir.Op == OpAndDGreat {
			flags |= os.O_APPEND
		} else {
			if r.NoClobber && !isDevNull(target) {
				flags |= os.O_EXCL
			}
			flags |= os.O_TRUNC
		}
		if isDevNull(target) {
			io.withWriter(1, devNull())
			io.withWriter(2, devNull())
			return nil
		}
		f, err := os.OpenFile(r.hostPath(target), flags, 0o666)
		if err != nil {
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		cl.files = append(cl.files, f)
		io.withWriter(1, f)
		io.withWriter(2, f)
		return nil
	case OpGreatAmp, OpLessAmp:
		if target == "-" {
			if fd < 0 {
				r.diagf(r.IO.Err, redir.Pos, "%s", "ambiguous redirect")
				return errRedirectFailed
			}
			io.shutFd(fd)
			return nil
		}
		if n, ok := numericName(target); ok {
			if redir.Op == OpLessAmp {
				src, found := io.reader(n)
				if !found {
					r.diagf(r.IO.Err, redir.Pos, "%s: Bad file descriptor", target)
					return errRedirectFailed
				}
				io.withReader(fd, src)
				return nil
			}
			src, found := io.writer(n)
			if !found {
				r.diagf(r.IO.Err, redir.Pos, "%s: Bad file descriptor", target)
				return errRedirectFailed
			}
			io.withWriter(fd, src)
			return nil
		}
		// 非数字目标：bash 按方向把词当文件名打开（`<&file` 读、`>&file` 写）。
		if redir.Op == OpLessAmp {
			f, err := os.Open(r.hostPath(target))
			if err != nil {
				r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
				return errRedirectFailed
			}
			cl.files = append(cl.files, f)
			io.withReader(fd, f)
			return nil
		}
		f, err := os.OpenFile(r.hostPath(target), os.O_CREATE|os.O_WRONLY, 0o666)
		if err != nil {
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		cl.files = append(cl.files, f)
		io.withWriter(fd, f)
		return nil
	case OpLess:
		if isDevNull(target) {
			io.withReader(fd, emptyReader())
			return nil
		}
		f, err := os.Open(r.hostPath(target))
		if err != nil {
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		cl.files = append(cl.files, f)
		io.withReader(fd, f)
		return nil
	case OpDLess, OpDLessDash:
		body := target
		if redir.Heredoc != nil && redir.Heredoc.ExpandBody {
			expanded, err := r.expandHeredoc(redir.Heredoc)
			if err != nil {
				return err
			}
			body = expanded
		}
		io.withReader(fd, stringReader(body))
		return nil
	case OpLessGreat:
		// `<>` 同时读写同一文件：不截断，读端与写端指向同一个 *os.File（共享偏移，
		// 与 bash 一样「先读后写」在同一位置上交替）。
		if isDevNull(target) {
			io.withReader(fd, emptyReader())
			io.withWriter(fd, devNull())
			return nil
		}
		f, err := os.OpenFile(r.hostPath(target), os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		cl.files = append(cl.files, f)
		io.withReader(fd, f)
		io.withWriter(fd, f)
		return nil
	case OpGreat, OpDGreat, OpClobber:
		flags := os.O_CREATE | os.O_WRONLY
		switch redir.Op {
		case OpDGreat:
			flags |= os.O_APPEND
		default:
			// `set -C`（noclobber）只禁截断已存在的普通文件，`>|` 与 `>>` 不受限，
			// /dev/null 一类的设备也照旧可写（bash 语义）。
			if r.NoClobber && redir.Op == OpGreat && !isDevNull(target) {
				flags |= os.O_EXCL
			}
			flags |= os.O_TRUNC
		}
		if isDevNull(target) {
			io.withWriter(fd, devNull())
			return nil
		}
		f, err := os.OpenFile(r.hostPath(target), flags, 0o666)
		if err != nil {
			if r.NoClobber && os.IsExist(err) {
				r.diagf(r.IO.Err, redir.Pos, "%s: cannot overwrite existing file", target)
				return errRedirectFailed
			}
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		cl.files = append(cl.files, f)
		io.withWriter(fd, f)
		return nil
	}
	return runtimeErrf(redir.Pos, "不支持的重定向 %s", redir.Op.String())
}

// expandHeredoc 展开 heredoc 体：体内的词段已在解析期备好，这里只遍历求值。
func (r *Runner) expandHeredoc(h *Heredoc) (string, error) {
	if h == nil {
		return "", nil
	}
	var b strings.Builder
	for _, seg := range h.Segments {
		switch seg.Kind {
		case SegLiteral:
			b.WriteString(seg.Text)
		case SegVar, SegBraced:
			if seg.Kind == SegVar && seg.Inner == "*" {
				b.WriteString(r.Env.JoinArgs())
				continue
			}
			v, err := r.expn.parameter(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(v)
		case SegArith:
			v, err := r.expn.evalArithSeg(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(itoa(v))
		case SegCmdSub:
			v, err := r.expn.commandSubstitution(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(v)
		}
	}
	return b.String(), nil
}

func errText(err error) string {
	if os.IsNotExist(err) {
		return "No such file or directory"
	}
	if os.IsPermission(err) {
		return "Permission denied"
	}
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

var errRedirectFailed = runtimeErrf(Pos{}, "redirect failed")

var _ = io.Discard
