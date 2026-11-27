package vbash

import (
	"strings"
)

type expansion struct {
	env  *Env
	runs *Runner
	io   *IO
}

func (x *expansion) commandSubstitution(seg Segment) (string, error) {
	return x.runs.commandSubstitution(seg)
}

type fieldState struct {
	parts  []string
	quoted bool
	flush  func(bool)
	emit   func(string)
}

func (s *fieldState) text() string { return strings.Join(s.parts, "") }

func (s *fieldState) put(text string, quoted bool) {
	if quoted {
		s.quoted = true
		s.parts = append(s.parts, text)
		return
	}
	if text == "" {
		return
	}
	s.quoted = true
	s.parts = append(s.parts, text)
}

func (s *fieldState) putSplit(value, ifs string) {
	parts := splitIFS(value, ifs)
	if len(parts) == 0 {
		return
	}
	s.quoted = true
	s.parts = append(s.parts, parts[0])
	for _, p := range parts[1:] {
		s.flush(false)
		s.parts = append(s.parts, p)
		s.quoted = true
	}
}

func (x *expansion) expandWords(list []Word) ([]string, error) {
	var out []string
	lim := &braceLimits{}
	for _, w := range list {
		words, err := lim.word(w)
		if err != nil {
			return nil, err
		}
		for _, bw := range words {
			fs, err := x.expand(bw)
			if err != nil {
				return nil, err
			}
			out = append(out, fs...)
		}
	}
	return out, nil
}

func (x *expansion) expand(w Word) ([]string, error) {
	if len(w.Segments) == 0 {
		if w.Quoted() {
			return []string{""}, nil
		}
		return nil, nil
	}
	segs := x.applyTilde(w)
	var out []string
	st := &fieldState{}
	st.emit = func(s string) { out = append(out, s) }
	st.flush = func(force bool) {
		if len(st.parts) > 0 || force || st.quoted {
			out = append(out, st.text())
		}
		st.parts = nil
		st.quoted = false
	}
	for _, seg := range segs {
		if err := x.applySegment(st, seg); err != nil {
			return nil, err
		}
	}
	st.flush(false)
	if !x.needsGlob(segs) {
		return out, nil
	}
	var globbed []string
	for _, name := range out {
		if hasGlobMeta(name) {
			globbed = append(globbed, x.runs.globExpand(name)...)
			continue
		}
		globbed = append(globbed, name)
	}
	return globbed, nil
}

func (x *expansion) applySegment(st *fieldState, seg Segment) error {
	switch seg.Kind {
	case SegLiteral:
		st.put(seg.Text, seg.Mode != ModeUnquoted)
		return nil
	case SegVar, SegBraced:
		name := paramName(seg)
		if name == "@" && seg.Mode != ModeUnquoted {
			args := x.env.Args()
			if len(args) == 0 {
				return nil
			}
			st.put(args[0], true)
			for _, a := range args[1:] {
				st.flush(false)
				st.put(a, true)
			}
			return nil
		}
		if name == "*" && seg.Mode != ModeUnquoted {
			st.put(x.env.JoinArgs(), true)
			return nil
		}
		if name == "*" {
			st.putSplit(x.env.JoinArgs(), x.env.IFS())
			return nil
		}
		if x.env.NounSet && seg.Kind == SegVar {
			if _, set := x.env.Lookup(seg.Inner); !set {
				if name, ok := expandUnboundName(seg); ok {
					return x.runs.unboundAt(name, seg.Pos)
				}
			}
		}
		value, err := x.parameter(seg)
		if err != nil {
			return err
		}
		if seg.Mode != ModeUnquoted {
			st.put(value, true)
			return nil
		}
		st.putSplit(value, x.env.IFS())
		return nil
	case SegArith:
		v, err := x.evalArithSeg(seg)
		if err != nil {
			return err
		}
		st.put(itoa(v), seg.Mode != ModeUnquoted)
		return nil
	case SegCmdSub:
		text, err := x.commandSubstitution(seg)
		if err != nil {
			return err
		}
		if seg.Mode != ModeUnquoted {
			st.put(text, true)
			return nil
		}
		st.putSplit(text, x.env.IFS())
		return nil
	case SegProcSub:
		// 展开结果是**一个**不参与 IFS 分词、不参与 glob 的绝对路径（bash 同样如此：
		// 进程替换永远产出单个字段，即便路径里有空格）。
		path, err := x.runs.procSubstitution(seg)
		if err != nil {
			return err
		}
		st.put(path, true)
		return nil
	}
	return nil
}

func (x *expansion) needsGlob(segs []Segment) bool {
	for _, seg := range segs {
		if seg.Kind == SegLiteral && seg.Mode == ModeUnquoted && hasGlobMeta(seg.Text) {
			return true
		}
	}
	return false
}

func (x *expansion) applyTilde(w Word) []Segment {
	segs := w.Segments
	if len(segs) == 0 {
		return segs
	}
	first := segs[0]
	if first.Kind != SegLiteral || first.Mode != ModeUnquoted || !strings.HasPrefix(first.Text, "~") {
		return segs
	}
	text := first.Text
	end := strings.IndexAny(text, "/")
	var prefix, rest string
	if end < 0 {
		prefix, rest = text, ""
	} else {
		prefix, rest = text[:end], text[end:]
	}
	home := x.tildeHome(prefix)
	if home == "" {
		return segs
	}
	out := []Segment{{Kind: SegLiteral, Text: home, Mode: ModeLiteral, Pos: first.Pos}}
	if rest != "" {
		out = append(out, Segment{Kind: SegLiteral, Text: rest, Mode: ModeUnquoted, Pos: first.Pos})
	}
	return append(out, segs[1:]...)
}

func (x *expansion) tildeHome(prefix string) string {
	if prefix == "~" {
		return DisplayPath(x.env.Home())
	}
	switch prefix {
	case "~+":
		return DisplayPath(x.env.Dir())
	}
	return ""
}

func splitIFS(s, ifs string) []string {
	if ifs == "" {
		if s == "" {
			return nil
		}
		return []string{s}
	}
	var out []string
	var cur strings.Builder
	started := false
	for i := 0; i < len(s); {
		c := s[i]
		if strings.IndexByte(ifs, c) < 0 {
			cur.WriteByte(c)
			started = true
			i++
			continue
		}
		ws := isIFSWhite(c)
		j := i
		if ws {
			for j < len(s) && isIFSWhite(s[j]) && strings.IndexByte(ifs, s[j]) >= 0 {
				j++
			}
			if j < len(s) && strings.IndexByte(ifs, s[j]) >= 0 && !isIFSWhite(s[j]) {
				j++
			}
		} else {
			j++
		}
		if started {
			out = append(out, cur.String())
			cur.Reset()
			started = false
		}
		_ = ws
		i = j
	}
	if started {
		out = append(out, cur.String())
	}
	return out
}

func isIFSWhite(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// paramName 返回「纯引用」的参数名：$name 取名字，${name}（无任何操作符）取 Name，
// 带操作符的 ${…} 返回 ""——它的语义由 Param.Op 决定，不是对某个参数的裸引用。
func paramName(seg Segment) string {
	if seg.Kind == SegVar {
		return seg.Inner
	}
	if seg.Param != nil && seg.Param.Op == "" {
		return seg.Param.Name
	}
	return ""
}

func (x *expansion) parameter(seg Segment) (string, error) {
	if seg.Kind == SegVar {
		if seg.Inner == "@" || seg.Inner == "*" {
			return strings.Join(x.env.Args(), " "), nil
		}
		value, _ := x.env.LookupDisplay(seg.Inner)
		return value, nil
	}
	if seg.Param == nil {
		return "", runtimeErrf(seg.Pos, "内部错误：${…} 段未经解析：%s", seg.Text)
	}
	return x.bracedParam(seg.Param)
}

// paramWord 把 ${…} 的操作数 Word 展开成字符串（数据展开，不参与 IFS 分词）。
func (x *expansion) paramWord(w *Word) (string, error) {
	if w == nil {
		return "", nil
	}
	return x.expandSegments(w.Segments)
}

func isBracedPlainName(expr string) bool {
	if expr == "" {
		return false
	}
	if isBracedSpecialName(expr) {
		return true
	}
	for i := 0; i < len(expr); i++ {
		if !isBracedNameRune(expr[i]) {
			return false
		}
	}
	return true
}

func splitBracedSuffix(expr string) (string, string, string, bool) {
	start := 0
	if !isBracedNameRune(expr[0]) {
		if isBracedSpecialName(expr) {
			return expr, "", "", true
		}
		return "", "", "", false
	}
	i := 0
	for i < len(expr) && isBracedNameRune(expr[i]) {
		i++
	}
	start = i
	if start == len(expr) {
		return expr, "", "", true
	}
	rest := expr[start:]
	for _, op := range []string{":-", ":=", ":?", ":+", "##", "%%", "//", "/#", "^^", ",,"} {
		if strings.HasPrefix(rest, op) {
			return expr[:start], op, rest[len(op):], true
		}
	}
	switch rest[0] {
	case '-', '=', '?', '+', '#', '%', '/', '^', ',':
		return expr[:start], rest[:1], rest[1:], true
	case ':':
		return expr[:start], ":", rest[1:], true
	}
	return "", "", "", false
}

func isBracedNameRune(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isBracedSpecialName(expr string) bool {
	if expr == "" {
		return false
	}
	switch expr {
	case "@", "*", "?", "$", "!", "#", "-":
		return true
	}
	_, ok := numericName(expr)
	return ok
}

// bracedParam 执行期求值 ${…}：各操作数已是解析期备好的 Word/paramExp，
// 这里只做数据展开与算术求值，不再解析任何脚本文本。
func (x *expansion) bracedParam(p *paramExp) (string, error) {
	if p.Name == "@" || p.Name == "*" {
		if p.Op == "#len" {
			return itoa(len(x.env.Args())), nil
		}
		return strings.Join(x.env.Args(), " "), nil
	}
	value, set := x.env.LookupDisplay(p.Name)
	if x.env.NounSet && !set {
		if name, ok := bracedUnboundName(p); ok {
			return "", x.runs.unboundAt(name, p.Pos)
		}
	}
	switch p.Op {
	case "":
		return value, nil
	case "#len":
		return itoa(len([]rune(value))), nil
	case ":":
		return x.substringOp(value, p.Offset, p.Length)
	case "^^":
		return x.caseOp(value, p.Pattern, true, false)
	case ",,":
		return x.caseOp(value, p.Pattern, false, false)
	case "^":
		return x.caseOp(value, p.Pattern, true, true)
	case ",":
		return x.caseOp(value, p.Pattern, false, true)
	case "!":
		if !set {
			return "", runtimeErrf(p.Pos, "%s: invalid indirect expansion", p.Name)
		}
		target, ok := x.env.Lookup(value)
		if !ok {
			return "", runtimeErrf(p.Pos, "%s: invalid indirect expansion", value)
		}
		return target, nil
	case ":-":
		if !set || value == "" {
			return x.paramWord(p.Pattern)
		}
		return value, nil
	case "-":
		if !set {
			return x.paramWord(p.Pattern)
		}
		return value, nil
	case ":=":
		if !set || value == "" {
			v, err := x.paramWord(p.Pattern)
			if err != nil {
				return "", err
			}
			x.env.Set(p.Name, v, false)
			return v, nil
		}
		return value, nil
	case "=":
		if !set {
			v, err := x.paramWord(p.Pattern)
			if err != nil {
				return "", err
			}
			x.env.Set(p.Name, v, false)
			return v, nil
		}
		return value, nil
	case ":?", "?":
		bad := !set || (p.Op == ":?" && value == "")
		if bad {
			msg, err := x.paramWord(p.Pattern)
			if err != nil {
				return "", err
			}
			if msg == "" {
				msg = "parameter null or not set"
			}
			return "", runtimeErrf(p.Pos, "%s: %s", p.Name, msg)
		}
		return value, nil
	case ":+":
		if set && value != "" {
			return x.paramWord(p.Pattern)
		}
		return "", nil
	case "+":
		if set {
			return x.paramWord(p.Pattern)
		}
		return "", nil
	case "#", "##", "%", "%%":
		pat, err := x.paramWord(p.Pattern)
		if err != nil {
			return "", err
		}
		return trimPattern(value, pat, map[string]int{"#": 1, "##": 2, "%": 3, "%%": 4}[p.Op])
	case "/", "//":
		pat, err := x.paramWord(p.Pattern)
		if err != nil {
			return "", err
		}
		return replacePattern(value, pat, p.Op == "//")
	case "/#":
		pat, err := x.paramWord(p.Pattern)
		if err != nil {
			return "", err
		}
		return replacePrefixPattern(value, pat)
	}
	return "", runtimeErrf(p.Pos, "%s: bad substitution", p.Name)
}

func trimPattern(value, spec string, kind int) (string, error) {
	pattern, repl := spec, ""
	set := -1
	switch kind {
	case 1, 2:
		for k := 0; k <= len(value); k++ {
			ok, err := patternMatches(pattern, value[:k])
			if err != nil {
				return "", err
			}
			if ok {
				set = k
				if kind == 1 {
					return repl + value[k:], nil
				}
			}
		}
	case 3, 4:
		for k := len(value); k >= 0; k-- {
			ok, err := patternMatches(pattern, value[k:])
			if err != nil {
				return "", err
			}
			if ok {
				set = k
				if kind == 3 {
					return value[:k] + repl, nil
				}
			}
		}
	}
	if set < 0 {
		return value, nil
	}
	if kind == 2 {
		return repl + value[set:], nil
	}
	return value[:set] + repl, nil
}

func replacePattern(value, spec string, all bool) (string, error) {
	pattern, repl := spec, ""
	if i := strings.IndexByte(spec, '/'); i >= 0 {
		pattern, repl = spec[:i], spec[i+1:]
	}
	if pattern == "" {
		return value, nil
	}
	var b strings.Builder
	i := 0
	for i < len(value) {
		n, err := longestPatternMatch(pattern, value[i:])
		if err != nil {
			return "", err
		}
		if n > 0 {
			b.WriteString(repl)
			i += n
			if !all {
				b.WriteString(value[i:])
				return b.String(), nil
			}
			continue
		}
		b.WriteByte(value[i])
		i++
	}
	return b.String(), nil
}

func replacePrefixPattern(value, spec string) (string, error) {
	pattern, repl := spec, ""
	if i := strings.IndexByte(spec, '/'); i >= 0 {
		pattern, repl = spec[:i], spec[i+1:]
	}
	for k := len(value); k >= 0; k-- {
		ok, err := patternMatches(pattern, value[:k])
		if err != nil {
			return "", err
		}
		if ok {
			return repl + value[k:], nil
		}
	}
	return value, nil
}

func longestPatternMatch(pattern, s string) (int, error) {
	for n := len(s); n > 0; n-- {
		ok, err := patternMatches(pattern, s[:n])
		if err != nil {
			return 0, err
		}
		if ok {
			return n, nil
		}
	}
	return 0, nil
}

func patternMatches(pattern, s string) (bool, error) {
	if !hasGlobMeta(pattern) {
		return pattern == s, nil
	}
	return matchGlob(pattern, s), nil
}

func (x *expansion) expandToString(w Word) (string, error) {
	var b strings.Builder
	segs := x.applyTilde(w)
	for _, seg := range segs {
		if x.env.NounSet && seg.Kind == SegVar {
			if _, set := x.env.Lookup(seg.Inner); !set {
				if name, ok := expandUnboundName(seg); ok {
					return "", x.runs.unboundAt(name, seg.Pos)
				}
			}
		}
		switch seg.Kind {
		case SegLiteral:
			b.WriteString(seg.Text)
		case SegVar, SegBraced:
			if name := paramName(seg); name == "@" {
				b.WriteString(strings.Join(x.env.Args(), " "))
				continue
			} else if name == "*" {
				b.WriteString(x.env.JoinArgs())
				continue
			}
			v, err := x.parameter(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(v)
		case SegArith:
			v, err := x.evalArithSeg(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(itoa(v))
		case SegCmdSub:
			v, err := x.commandSubstitution(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(v)
		}
	}
	return b.String(), nil
}

// expandSegments 按段把值拼成字符串：不参与 IFS 分词，供 ${…} 操作数、
// 算术里的 $ 操作数等「数据展开」复用。
func (x *expansion) expandSegments(segs []Segment) (string, error) {
	var b strings.Builder
	for _, seg := range segs {
		switch seg.Kind {
		case SegLiteral:
			b.WriteString(seg.Text)
		case SegVar, SegBraced:
			v, err := x.parameter(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(v)
		case SegArith:
			v, err := x.evalArithSeg(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(itoa(v))
		case SegCmdSub:
			v, err := x.commandSubstitution(seg)
			if err != nil {
				return "", err
			}
			b.WriteString(v)
		}
	}
	return b.String(), nil
}
