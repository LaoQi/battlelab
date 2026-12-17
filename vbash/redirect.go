package vbash

import (
	"os"
	"strings"
)

func (r *Runner) applyExecRedirects(cmd *Command) error {
	if len(cmd.Redirs) == 0 {
		return nil
	}
	target, cleanup, err := r.applyRedirects(cmd, r.IO)
	if err != nil {
		return err
	}
	defer cleanup()
	for fd := range target.mask {
		r.IO.persistFD(fd, target)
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
	io.overlay = base
	io.mask = make(map[int]bool, len(redirs))
	for _, redir := range redirs {
		if err := r.applyRedirect(io, redir); err != nil {
			io.release()
			return nil, nil, err
		}
	}
	return io, io.release, nil
}

func (r *Runner) applyRedirect(io *IO, redir *Redirect) error {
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
	if redir.Op == OpAndGreat || redir.Op == OpAndDGreat {
		io.mask[1], io.mask[2] = true, true
	} else {
		io.mask[fd] = true
		if fd == 0 {
			io.stdinBound = true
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
		f, err := r.openRedirect(target, flags)
		if err != nil {
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		io.withFile(1, f, false, true, r.procSubForPath(f.Name()))
		io.copyFD(2, io, 1)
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
				_, found := io.reader(n)
				if !found {
					r.diagf(r.IO.Err, redir.Pos, "%s: Bad file descriptor", target)
					return errRedirectFailed
				}
				io.copyFD(fd, io, n)
				return nil
			}
			_, found := io.writer(n)
			if !found {
				r.diagf(r.IO.Err, redir.Pos, "%s: Bad file descriptor", target)
				return errRedirectFailed
			}
			io.copyFD(fd, io, n)
			return nil
		}
		// 非数字目标：bash 按方向把词当文件名打开（`<&file` 读、`>&file` 写）。
		if redir.Op == OpLessAmp {
			f, err := os.Open(r.hostPath(target))
			if err != nil {
				r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
				return errRedirectFailed
			}
			io.withFile(fd, f, true, false, r.procSubForPath(f.Name()))
			return nil
		}
		f, err := r.openRedirect(target, os.O_CREATE|os.O_WRONLY)
		if err != nil {
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		io.withFile(fd, f, false, true, r.procSubForPath(f.Name()))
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
		io.withFile(fd, f, true, false, r.procSubForPath(f.Name()))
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
			io.setFD(fd, emptyReader(), devNull(), true, false, nil)
			return nil
		}
		f, err := os.OpenFile(r.hostPath(target), os.O_CREATE|os.O_RDWR, 0o666)
		if err != nil {
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		io.withFile(fd, f, true, true, r.procSubForPath(f.Name()))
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
		f, err := r.openRedirect(target, flags)
		if err != nil {
			if r.NoClobber && os.IsExist(err) {
				r.diagf(r.IO.Err, redir.Pos, "%s: cannot overwrite existing file", target)
				return errRedirectFailed
			}
			r.diagf(r.IO.Err, redir.Pos, "%s: %s", target, errText(err))
			return errRedirectFailed
		}
		io.withFile(fd, f, false, true, r.procSubForPath(f.Name()))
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
