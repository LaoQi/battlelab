package vbash

import (
	"fmt"
	"strings"
)

// 算术表达式 AST。$(( … )) 与 ${x:off:len} 的下标都走这里。
//
// 分层：
//   - parseArith：纯函数。只依赖输入文本，不碰 Env / Runner / 文件系统，
//     可并发重入；语法错误在解析期就报（有意偏离 bash 的运行期报错）。
//   - evalArith（arith_eval.go）：依赖 shell 状态求值（变量、$() 展开、赋值副作用）。
//
// 变量的**内容**在求值时仍按表达式再求值（`x='1+2'; echo $((x))` → 3，bash 亦然），
// 那是数据而非源码，不违背「解析只在 Parse 里发生」。
type arithKind int

const (
	arithNum arithKind = iota
	arithVar
	arithSub
	arithUnary
	arithBinary
	arithTernary
	arithAssign
	arithIncr
	arithCommaKind
)

type arithNode struct {
	Kind  arithKind
	Op    string // 一元/二元/赋值/自增运算符
	Num   int    // arithNum
	Name  string // arithVar / arithAssign / arithIncr 的变量名
	Index *arithNode
	Word  Word // arithSub：$name / ${…} / $( ) / $(( )) 的原文段，求值期展开
	X     *arithNode
	Y     *arithNode
	Z     *arithNode
	// Prefix 仅 arithIncr 用：true 为 ++x/--x（先加后用），false 为 x++/x--。
	Prefix bool
	Pos    Pos
}

type arithParser struct {
	src   []rune
	i     int
	depth int
	pos   Pos
}

// parseArith 把表达式文本解析为 AST。纯函数：无全局状态、不读环境。
func parseArith(expr string, pos Pos) (*arithNode, error) {
	a := &arithParser{src: []rune(expr), pos: pos}
	n, err := a.parseComma()
	if err != nil {
		return nil, err
	}
	a.skipSpace()
	if !a.eof() {
		return nil, a.errf("%s: syntax error in expression", strings.TrimSpace(expr))
	}
	return n, nil
}

func (a *arithParser) errf(format string, args ...any) error {
	return &SyntaxError{Msg: fmt.Sprintf(format, args...), Pos: a.pos, Verbatim: true}
}

func (a *arithParser) eof() bool { return a.i >= len(a.src) }
func (a *arithParser) peek() rune {
	if a.eof() {
		return 0
	}
	return a.src[a.i]
}

func (a *arithParser) peekAt(n int) rune {
	if a.i+n >= len(a.src) {
		return 0
	}
	return a.src[a.i+n]
}

func (a *arithParser) skipSpace() {
	for !a.eof() {
		switch a.src[a.i] {
		case ' ', '\t', '\n':
			a.i++
		default:
			return
		}
	}
}

func (a *arithParser) accept(tok string) bool {
	a.skipSpace()
	r := []rune(tok)
	if a.i+len(r) > len(a.src) {
		return false
	}
	for k, c := range r {
		if a.src[a.i+k] != c {
			return false
		}
	}
	a.i += len(r)
	return true
}

func (a *arithParser) hasPrefix(tok string) bool {
	return strings.HasPrefix(string(a.src[a.i:]), tok)
}

func (a *arithParser) readName() string {
	a.skipSpace()
	start := a.i
	if a.eof() || !isArithNameStart(a.src[a.i]) {
		return ""
	}
	for !a.eof() && (isArithNameStart(a.src[a.i]) || (a.src[a.i] >= '0' && a.src[a.i] <= '9')) {
		a.i++
	}
	return string(a.src[start:a.i])
}

func isArithNameStart(r rune) bool {
	return r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func (a *arithParser) parseComma() (*arithNode, error) {
	left, err := a.parseAssign()
	if err != nil {
		return nil, err
	}
	for {
		a.skipSpace()
		if a.eof() || a.peek() != ',' {
			return left, nil
		}
		a.i++
		right, err := a.parseAssign()
		if err != nil {
			return nil, err
		}
		left = &arithNode{Kind: arithCommaKind, X: left, Y: right, Pos: a.pos}
	}
}

func (a *arithParser) parseAssign() (*arithNode, error) {
	save := a.i
	a.skipSpace()
	if a.peek() == '+' || a.peek() == '-' {
		if c := a.peekAt(1); c == a.peek() {
			a.i = save
			return a.parseTernary()
		}
	}
	name := a.readName()
	if name != "" {
		p := a.i
		a.skipSpace()
		if a.hasPrefix("++") || a.hasPrefix("--") {
			a.i = save
			return a.parseTernary()
		}
		a.i = p
	}
	if name != "" {
		a.skipSpace()
		for _, op := range []string{"<<=", ">>=", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "="} {
			if a.accept(op) {
				rhs, err := a.parseAssign()
				if err != nil {
					return nil, err
				}
				return &arithNode{Kind: arithAssign, Name: name, Op: op, X: rhs, Pos: a.pos}, nil
			}
		}
	}
	a.i = save
	return a.parseTernary()
}

func (a *arithParser) parseTernary() (*arithNode, error) {
	cond, err := a.parseBinary(0)
	if err != nil {
		return nil, err
	}
	a.skipSpace()
	if a.eof() || a.peek() != '?' {
		return cond, nil
	}
	a.i++
	then, err := a.parseAssign()
	if err != nil {
		return nil, err
	}
	if !a.accept(":") {
		return nil, a.errf("expected ':' in ternary")
	}
	other, err := a.parseAssign()
	if err != nil {
		return nil, err
	}
	return &arithNode{Kind: arithTernary, X: cond, Y: then, Z: other, Pos: a.pos}, nil
}

type arithOp struct {
	tok   string
	prec  int
	right bool
}

var arithOps = []arithOp{
	{"||", 1, false}, {"&&", 2, false},
	{"|", 3, false}, {"^", 4, false}, {"&", 5, false},
	{"==", 6, false}, {"!=", 6, false},
	{"<=", 7, false}, {">=", 7, false}, {"<", 7, false}, {">", 7, false},
	{"<<", 8, false}, {">>", 8, false},
	{"+", 9, false}, {"-", 9, false},
	{"*", 10, false}, {"/", 10, false}, {"%", 10, false},
}

func (a *arithParser) parseBinary(minPrec int) (*arithNode, error) {
	left, err := a.parsePow()
	if err != nil {
		return nil, err
	}
	for {
		a.skipSpace()
		op, prec, ok := a.peekOp()
		if !ok || prec < minPrec {
			return left, nil
		}
		a.i += len([]rune(op))
		right, err := a.parseBinary(prec + 1)
		if err != nil {
			return nil, err
		}
		left = &arithNode{Kind: arithBinary, Op: op, X: left, Y: right, Pos: a.pos}
	}
}

func (a *arithParser) peekOp() (string, int, bool) {
	rest := string(a.src[a.i:])
	for _, op := range arithOps {
		if !strings.HasPrefix(rest, op.tok) {
			continue
		}
		switch op.tok {
		case "|":
			if strings.HasPrefix(rest, "||") {
				continue
			}
		case "&":
			if strings.HasPrefix(rest, "&&") {
				continue
			}
		case "<":
			if strings.HasPrefix(rest, "<<") || strings.HasPrefix(rest, "<=") {
				continue
			}
		case ">":
			if strings.HasPrefix(rest, ">>") || strings.HasPrefix(rest, ">=") {
				continue
			}
		}
		return op.tok, op.prec, true
	}
	return "", 0, false
}

func (a *arithParser) parsePow() (*arithNode, error) {
	left, err := a.parsePostfix()
	if err != nil {
		return nil, err
	}
	save := a.i
	a.skipSpace()
	if !a.hasPrefix("**") {
		a.i = save
		return left, nil
	}
	a.i += 2
	right, err := a.parsePow()
	if err != nil {
		return nil, err
	}
	return &arithNode{Kind: arithBinary, Op: "**", X: left, Y: right, Pos: a.pos}, nil
}

func (a *arithParser) parsePostfix() (*arithNode, error) {
	if a.peek() == '+' || a.peek() == '-' {
		sign := a.peek()
		if sign == '+' && a.peekAt(1) == '+' || sign == '-' && a.peekAt(1) == '-' {
			return a.parsePreIncrement()
		}
	}
	v, err := a.parseUnary()
	if err != nil {
		return nil, err
	}
	save := a.i
	a.skipSpace()
	if !a.hasPrefix("++") && !a.hasPrefix("--") {
		a.i = save
		return v, nil
	}
	if v.Kind != arithVar || v.Index != nil {
		a.i = save
		return v, nil
	}
	op := string(a.src[a.i : a.i+2])
	a.i += 2
	return &arithNode{Kind: arithIncr, Op: op, Name: v.Name, X: v, Pos: a.pos}, nil
}

func (a *arithParser) parsePreIncrement() (*arithNode, error) {
	op := string(a.src[a.i : a.i+2])
	a.i += 2
	name := a.readName()
	if name == "" {
		return nil, a.errf("syntax error: operand expected")
	}
	return &arithNode{Kind: arithIncr, Op: op, Name: name, Prefix: true, Pos: a.pos}, nil
}

func (a *arithParser) parseUnary() (*arithNode, error) {
	a.skipSpace()
	if a.eof() {
		return nil, a.errf("syntax error: operand expected")
	}
	switch a.peek() {
	case '+', '-', '!', '~':
		op := string(a.advance())
		v, err := a.parseUnary()
		if err != nil {
			return nil, err
		}
		return &arithNode{Kind: arithUnary, Op: op, X: v, Pos: a.pos}, nil
	}
	return a.parsePrimary()
}

func (a *arithParser) advance() rune {
	r := a.src[a.i]
	a.i++
	return r
}

func (a *arithParser) parsePrimary() (*arithNode, error) {
	a.skipSpace()
	if a.eof() {
		return nil, a.errf("syntax error: operand expected")
	}
	if a.accept("(") {
		if a.depth >= maxNestDepth {
			return nil, a.errf("算术表达式嵌套过深（上限 %d 层）", maxNestDepth)
		}
		a.depth++
		v, err := a.parseComma()
		a.depth--
		if err != nil {
			return nil, err
		}
		if !a.accept(")") {
			return nil, a.errf("missing ')' in arithmetic expression")
		}
		return v, nil
	}
	if a.peek() >= '0' && a.peek() <= '9' {
		return a.parseNumber()
	}
	if a.peek() == '$' {
		v, ok, err := a.parseDollarOperand()
		if err != nil {
			return nil, err
		}
		if ok {
			return v, nil
		}
	}
	if a.peek() == '`' {
		return a.parseBacktickOperand()
	}
	name := a.readName()
	if name != "" {
		if a.accept("[") {
			idx, err := a.parseComma()
			if err != nil {
				return nil, err
			}
			if !a.accept("]") {
				return nil, a.errf("missing ']' in array subscript")
			}
			return &arithNode{Kind: arithVar, Name: name, Index: idx, Pos: a.pos}, nil
		}
		return &arithNode{Kind: arithVar, Name: name, Pos: a.pos}, nil
	}
	return nil, a.errf("syntax error near unexpected token %q", string(a.peek()))
}

func (a *arithParser) parseNumber() (*arithNode, error) {
	if v, ok, err := a.readBaseConstant(); ok {
		if err != nil {
			return nil, err
		}
		return &arithNode{Kind: arithNum, Num: v, Pos: a.pos}, nil
	}
	start := a.i
	for !a.eof() && ((a.src[a.i] >= '0' && a.src[a.i] <= '9') || a.src[a.i] == 'x' || a.src[a.i] == 'X' ||
		(a.src[a.i] >= 'a' && a.src[a.i] <= 'f') || (a.src[a.i] >= 'A' && a.src[a.i] <= 'F')) {
		a.i++
	}
	text := string(a.src[start:a.i])
	v, ok := parseInt(text)
	if !ok {
		return nil, a.errf("invalid number %s", text)
	}
	return &arithNode{Kind: arithNum, Num: v, Pos: a.pos}, nil
}

// readBaseConstant 解析 `基#数字`（2..64）。返回 (0,false,nil) 表示不是该形态。
func (a *arithParser) readBaseConstant() (int, bool, error) {
	i := a.i
	for i < len(a.src) && a.src[i] >= '0' && a.src[i] <= '9' {
		i++
	}
	if i >= len(a.src) || a.src[i] != '#' {
		return 0, false, nil
	}
	baseText := string(a.src[a.i:i])
	base, ok := parseDigits(baseText, 10)
	if !ok || base < 2 || base > 64 {
		return 0, true, a.errf("%s#: invalid integer constant", baseText)
	}
	j := i + 1
	if j < len(a.src) && (a.src[j] == '-' || a.src[j] == '+') {
		return 0, true, a.errf("%s#: invalid integer constant", baseText)
	}
	digitStart := j
	for j < len(a.src) && baseDigitValue(a.src[j]) < base && baseDigitValue(a.src[j]) >= 0 {
		j++
	}
	if j == digitStart {
		return 0, true, a.errf("%s#: invalid integer constant", baseText)
	}
	text := string(a.src[digitStart:j])
	n, ok := parseDigits(text, base)
	if !ok {
		return 0, true, a.errf("%s#%s: value too great for base", baseText, text)
	}
	a.i = j
	return n, true, nil
}

func baseDigitValue(r rune) int {
	switch {
	case r >= '0' && r <= '9':
		return int(r - '0')
	case r >= 'a' && r <= 'z':
		return int(r-'a') + 10
	case r >= 'A' && r <= 'Z':
		return int(r-'A') + 10
	case r == '@':
		return 62
	case r == '_':
		return 63
	}
	return -1
}

// parseDollarOperand 处理算术里以 $ 开头的操作数：$name、${…}、$( )、$(( ))。
// 解析期只把原文词法化成 Word 存进节点，展开与再求值都在求值期。
func (a *arithParser) parseDollarOperand() (*arithNode, bool, error) {
	start := a.i
	a.i++
	switch {
	case a.peek() == '{':
		a.i = skipDelimited(a.src, a.i, '{', '}')
	case a.peek() == '(' && a.peekAt(1) == '(':
		a.i = skipArithSub(a.src, a.i)
	case a.peek() == '(':
		a.i = skipDelimited(a.src, a.i, '(', ')')
	default:
		if a.peek() != 0 && isSpecialParam(a.peek()) {
			a.i++
			break
		}
		for !a.eof() && (isArithNameStart(a.src[a.i]) || (a.src[a.i] >= '0' && a.src[a.i] <= '9')) {
			a.i++
		}
	}
	text := string(a.src[start:a.i])
	if text == "$" {
		a.i = start
		return nil, false, nil
	}
	segs, err := lexWordSegments(text)
	if err != nil {
		return nil, true, err
	}
	return &arithNode{
		Kind: arithSub,
		Word: Word{Segments: segs, Text: text, Pos: a.pos, End: a.pos},
		Pos:  a.pos,
	}, true, nil
}

func skipDelimited(src []rune, i int, open, close rune) int {
	depth := 1
	i++
	for i < len(src) {
		switch src[i] {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i + 1
			}
		case '`':
			next, _ := skipBacktickRunes(src, i)
			i = next - 1
		}
		i++
	}
	return i
}

func skipArithSub(src []rune, i int) int {
	depth := 0
	i += 2
	for i < len(src) {
		switch src[i] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				if i+1 < len(src) && src[i+1] == ')' {
					return i + 2
				}
				return i + 1
			}
			depth--
		case '`':
			next, _ := skipBacktickRunes(src, i)
			i = next - 1
		}
		i++
	}
	return i
}

func skipBacktickRunes(src []rune, i int) (int, bool) {
	i++
	for i < len(src) {
		r := src[i]
		i++
		if r == '\\' {
			if i < len(src) {
				i++
			}
			continue
		}
		if r == '`' {
			return i, true
		}
	}
	return i, false
}

func (a *arithParser) parseBacktickOperand() (*arithNode, error) {
	start := a.i
	end, ok := skipBacktickRunes(a.src, a.i)
	if !ok {
		return nil, a.errf("` 未闭合")
	}
	a.i = end
	text := string(a.src[start:end])
	segs, err := lexWordSegments(text)
	if err != nil {
		return nil, err
	}
	return &arithNode{
		Kind: arithSub,
		Word: Word{Segments: segs, Text: text, Pos: a.pos, End: a.pos},
		Pos:  a.pos,
	}, nil
}
