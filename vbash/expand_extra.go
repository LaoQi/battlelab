package vbash

import "strings"

// substringOp 处理 ${x:off:len}。off/len 是解析期备好的 Word，这里只做数据展开与算术求值。
func (x *expansion) substringOp(value string, offWord, lenWord *Word) (string, error) {
	off, _, err := x.subscriptValue(offWord)
	if err != nil {
		return "", err
	}
	runes := []rune(value)
	if off < 0 {
		off += len(runes)
		if off < 0 {
			return "", nil
		}
	}
	if off > len(runes) {
		return "", nil
	}
	rest := runes[off:]
	if lenWord == nil {
		return string(rest), nil
	}
	n, text, err := x.subscriptValue(lenWord)
	if err != nil {
		return "", err
	}
	if n < 0 {
		n += len(runes)
		if n < 0 {
			return "", runtimeErrf(Pos{}, "%s: substring expression < 0", text)
		}
		n -= off
		if n <= 0 {
			return "", nil
		}
	}
	if n > len(rest) {
		n = len(rest)
	}
	return string(rest[:n]), nil
}

// subscriptValue 求 ${x:off:len} 的下标表达式：先做数据展开，再按算术求值
// （变量内容按表达式处理，与 $((x)) 一致），返回求值结果与展开后的文本。
func (x *expansion) subscriptValue(w *Word) (int, string, error) {
	if w == nil || len(w.Segments) == 0 {
		return 0, "", runtimeErrf(Pos{}, "substring expression < 0")
	}
	v, err := x.expandSegments(w.Segments)
	if err != nil {
		return 0, "", err
	}
	text := strings.TrimSpace(v)
	n, err := x.arith(text, Pos{})
	return n, text, err
}

// caseOp 处理 ${x^p}/${x^^p}/${x,p}/${x,,p}：p 是解析期备好的 Word。
func (x *expansion) caseOp(value string, patWord *Word, upper, single bool) (string, error) {
	text, err := x.paramWord(patWord)
	if err != nil {
		return "", err
	}
	pattern := ""
	if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		pattern = text[1 : len(text)-1]
	}
	runes := []rune(value)
	for i, r := range runes {
		if pattern != "" && !matchGlob(pattern, string(r)) {
			continue
		}
		if upper {
			runes[i] = toUpperRune(r)
		} else {
			runes[i] = toLowerRune(r)
		}
		if single {
			break
		}
	}
	return string(runes), nil
}

func toUpperRune(r rune) rune {
	if r >= 'a' && r <= 'z' {
		return r - 'a' + 'A'
	}
	return r
}

func toLowerRune(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r - 'A' + 'a'
	}
	return r
}
