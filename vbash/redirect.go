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
	for _, redir := range cmd.Redirs {
		if err := r.applyRedirect(r.IO, redir, cl); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) applyRedirects(cmd *Command, base *IO) (*IO, func(), error) {
	if len(cmd.Redirs) == 0 {
		return base, nil, nil
	}
	io := base.clone()
	cl := &redirectCleanup{}
	for _, redir := range cmd.Redirs {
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
		case OpLess, OpLessGreat, OpDLess, OpDLessDash, OpLessAmp:
			fd = 0
		case OpAndGreat, OpAndDGreat:
			fd = -2
		default:
			fd = 1
		}
	}
	target := ""
	if redir.Heredoc != nil {
		target = redir.Heredoc.Body
	} else if len(redir.Target.Segments) > 0 || redir.Op != OpGreatAmp && redir.Op != OpLessAmp {
		fields, err := r.expn.expand(redir.Target)
		if err != nil {
			return err
		}
		if len(fields) == 0 {
			return runtimeErrf(redir.Pos, "%s: ambiguous redirect", redir.Op.String())
		}
		if len(fields) > 1 {
			return runtimeErrf(redir.Pos, "%s: ambiguous redirect", redir.Target.Text)
		}
		target = fields[0]
	}
	switch redir.Op {
	case OpAndGreat, OpAndDGreat:
		flags := os.O_CREATE | os.O_WRONLY
		if redir.Op == OpAndDGreat {
			flags |= os.O_APPEND
		} else {
			flags |= os.O_TRUNC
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
			src, found := io.writer(n)
			if !found {
				r.diagf(r.IO.Err, redir.Pos, "%s: Bad file descriptor", target)
				return errRedirectFailed
			}
			io.withWriter(fd, src)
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
			io.In = emptyReader()
			return nil
		}
		f, err := os.Open(r.hostPath(target))
		if err != nil {
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		cl.files = append(cl.files, f)
		io.In = f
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
		io.In = stringReader(body)
		return nil
	case OpGreat, OpDGreat, OpClobber, OpLessGreat:
		flags := os.O_CREATE | os.O_WRONLY
		switch redir.Op {
		case OpDGreat:
			flags |= os.O_APPEND
		default:
			flags |= os.O_TRUNC
		}
		if isDevNull(target) {
			io.withWriter(fd, devNull())
			return nil
		}
		f, err := os.OpenFile(r.hostPath(target), flags, 0o666)
		if err != nil {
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
