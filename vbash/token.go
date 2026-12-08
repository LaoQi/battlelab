package vbash

import "fmt"

type Pos struct {
	Line int
	Col  int
}

func (p Pos) String() string { return fmt.Sprintf("%d:%d", p.Line, p.Col) }

type TokenKind int

const (
	TokEOF TokenKind = iota
	TokWord
	TokOp
	TokNewline
	TokComment
	TokHeredocBody
)

type OpKind int

const (
	OpNone OpKind = iota
	OpSemi
	OpDSemi
	OpAnd
	OpOr
	OpPipe
	OpAmp
	OpLess
	OpGreat
	OpDGreat
	OpDLess
	OpDLessDash
	OpDLessLess
	OpGreatAmp
	OpLessAmp
	OpClobber
	OpAndGreat
	OpAndDGreat
	OpLessGreat
	OpLParen
	OpRParen
)

var opNames = map[OpKind]string{
	OpSemi: "';'", OpDSemi: "';;'", OpAnd: "'&&'", OpOr: "'||'", OpPipe: "'|'", OpAmp: "'&'",
	OpLess: "'<'", OpGreat: "'>'", OpDGreat: "'>>'", OpDLess: "'<<'", OpDLessDash: "'<<-'", OpDLessLess: "'<<<'",
	OpGreatAmp: "'>&'", OpLessAmp: "'<&'", OpClobber: "'>|'", OpAndGreat: "'&>'",
	OpAndDGreat: "'&>>'", OpLessGreat: "'<>'", OpLParen: "'('", OpRParen: "')'",
}

func (o OpKind) String() string {
	if s, ok := opNames[o]; ok {
		return s
	}
	return "op"
}

type WordMode int

const (
	ModeUnquoted WordMode = iota
	ModeDoubleQuoted
	ModeLiteral
)

func (m WordMode) String() string {
	switch m {
	case ModeDoubleQuoted:
		return "双引号内"
	case ModeLiteral:
		return "字面"
	}
	return "未引用"
}

type SegmentKind int

const (
	SegLiteral SegmentKind = iota
	SegVar
	SegBraced
	SegArith
	SegCmdSub
	SegProcSub
)

func (k SegmentKind) String() string {
	switch k {
	case SegVar:
		return "变量"
	case SegBraced:
		return "${...}"
	case SegArith:
		return "$((...))"
	case SegCmdSub:
		return "$(...)"
	case SegProcSub:
		return "进程替换"
	}
	return "字面"
}

type Segment struct {
	Kind SegmentKind
	// Text 是段的字面文本（SegLiteral 的内容，或整段源码原文）。
	Text string
	// Inner 是构造内部的源码原文：${…} / $((…)) / $(…) 的括号内文本。仅供诊断；
	// 语义看 Sub / Arith / Param。SegVar 没有括号，名字只能放这里（$name 的 name）。
	Inner string
	Mode  WordMode
	Sub   *List
	// FileSub 非空表示 $() 体内是纯文件替换（$(<file)），值为文件名，执行期直接读文件。
	FileSub string
	// ProcOut 只在 SegProcSub 上有意义：真 = `>(...)`（消费者写入），假 = `<(...)`。
	ProcOut bool
	// Arith 是 $(( … )) 的表达式 AST，由解析期填好；执行期不得再解析 Inner。
	Arith *arithNode
	// Param 是 ${…} 的解析结果（操作数已递归解析成 Word），同样由解析期填好。
	Param *paramExp
	Pos   Pos
}

type Token struct {
	Kind     TokenKind
	Op       OpKind
	Text     string
	Pos      Pos
	End      Pos
	Heredocs []*Heredoc
	Quoted   bool
	segs     []Segment
}

type Heredoc struct {
	Delim      string
	StripTabs  bool
	ExpandBody bool
	Body       string
	// Segments 是体内部的词段（仅 ExpandBody 为真时填）：解析期词法化并解析完，
	// 执行期只遍历求值。空体为 nil。
	Segments []Segment
	Pos      Pos
}

func (t Token) String() string {
	switch t.Kind {
	case TokEOF:
		return "EOF"
	case TokNewline:
		return "NEWLINE"
	case TokOp:
		return t.Op.String()
	case TokComment:
		return "#" + t.Text
	}
	return fmt.Sprintf("%q", t.Text)
}

func (t Token) Segments() []Segment { return t.segs }
