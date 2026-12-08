package vbash

import (
	"fmt"
	"strings"
)

// ${…} 的解析结果。解析期填好每个操作数的 Word（内部再递归解析 $()/$(( ))），
// 执行期只做求值，不再解析文本。
//
// Op 取值沿用既有口径：
//
//	""      ${x}            "#len"  ${#x}        "!"   ${!x}
//	":-"    ${x:-w}         "-"     ${x-w}       ":="  ${x:=w}      "="  ${x=w}
//	":?"    ${x:?m}         "?"     ${x?m}       ":+"  ${x:+w}      "+"  ${x+w}
//	"#"     ${x#p}          "##"    ${x##p}      "%"   ${x%p}       "%%" ${x%%p}
//	"/"     ${x/p}          "//"    ${x//p}      "/#"  ${x/#p}
//	"^"     ${x^p}          "^^"    ${x^^p}      ","   ${x,p}       ",," ${x,,p}
//	":"     ${x:off:len}
type paramExp struct {
	Name    string
	Op      string
	Pattern *Word // 绝大多数操作的唯一操作数（默认值/模式/大小写）
	Offset  *Word // Op == ":"：起点
	Length  *Word // Op == ":"：长度（可能为 nil）
	Pos     Pos
}

func parseParamExp(expr string, pos Pos) (*paramExp, error) {
	if expr == "" {
		return nil, paramErr(pos, "bad substitution: ${}")
	}
	if strings.HasPrefix(expr, "#") && len(expr) > 1 {
		rest := expr[1:]
		if !strings.HasPrefix(rest, "#") && isBracedPlainName(rest) {
			return &paramExp{Name: rest, Op: "#len", Pos: pos}, nil
		}
	}
	if strings.HasPrefix(expr, "!") && len(expr) > 1 && isBracedPlainName(expr[1:]) {
		return &paramExp{Name: expr[1:], Op: "!", Pos: pos}, nil
	}
	name, op, arg, ok := splitBracedSuffix(expr)
	if !ok {
		return nil, paramErr(pos, "%s: bad substitution", expr)
	}
	p := &paramExp{Name: name, Op: op, Pos: pos}
	if op == ":" {
		offText, lenText, hasLen := splitSubstringArg(arg)
		offWord, err := wordFromText(offText, pos)
		if err != nil {
			return nil, err
		}
		p.Offset = &offWord
		if hasLen {
			lenWord, err := wordFromText(lenText, pos)
			if err != nil {
				return nil, err
			}
			p.Length = &lenWord
		}
		return p, nil
	}
	if arg != "" || op != "" {
		w, err := wordFromText(arg, pos)
		if err != nil {
			return nil, err
		}
		p.Pattern = &w
	}
	return p, nil
}

func paramErr(pos Pos, format string, args ...any) error {
	return &SyntaxError{Msg: fmt.Sprintf(format, args...), Pos: pos, Verbatim: true}
}

// wordFromText 在解析期把一段文本词法化为 Word（结果会再被 resolveWord 递归解析）。
func wordFromText(text string, pos Pos) (Word, error) {
	if text == "" {
		return Word{Text: "", Pos: pos, End: pos}, nil
	}
	segs, err := lexWordSegments(text)
	if err != nil {
		return Word{}, err
	}
	return Word{Segments: segs, Text: text, Pos: pos, End: pos}, nil
}

// resolveParamExp 递归解析 ${…} 各操作数里的嵌套构造。
func resolveParamExp(p *paramExp, depth int) error {
	if p == nil {
		return nil
	}
	for _, w := range []*Word{p.Pattern, p.Offset, p.Length} {
		if w == nil {
			continue
		}
		if err := resolveWord(w, depth, nil); err != nil {
			return err
		}
	}
	return nil
}

// splitSubstringArg 在**第一层**的 ':' 处切开 ${x:off:len}。
// 扫描时跳过引号、反斜杠与 $( )/${ }/$(( )) 内部，因此
// ${x:$((a>b?1:2)):1} 这类表达式的 ':' 不会被误当分隔符。
func splitSubstringArg(s string) (string, string, bool) {
	src := []rune(s)
	depth := 0
	quote := rune(0)
	for i := 0; i < len(src); i++ {
		r := src[i]
		if quote != 0 {
			if r == '\\' && quote == '"' {
				i++
				continue
			}
			if r == quote {
				quote = 0
			}
			continue
		}
		switch r {
		case '\\':
			i++
		case '\'', '"':
			quote = r
		case '(', '{':
			depth++
		case ')', '}':
			if depth > 0 {
				depth--
			}
		case '`':
			next, _ := skipBacktickRunes(src, i)
			i = next - 1
		case ':':
			if depth == 0 {
				return string(src[:i]), string(src[i+1:]), true
			}
		}
	}
	return s, "", false
}
