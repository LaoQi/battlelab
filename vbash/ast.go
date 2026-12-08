package vbash

import (
	"strconv"
	"strings"
)

type List struct {
	Items []*ListItem
	Pos   Pos
	// Warnings 是词法阶段就能确定、只提示不改变语义的告警（如未引用的 X:\ 形态）。
	Warnings []Warning
}

// Warning 是一条执行前的提示：位置 + 说明。
type Warning struct {
	Pos Pos
	Msg string
}

// mergeWarnings 把子 List（命令替换内部）的警告并入父 List：只有顶层 List 会
// 被 printWarnings 打印，不合并就等于静默丢弃。上限与词法阶段一致。
func mergeWarnings(dst *List, src []Warning) {
	if dst == nil {
		return
	}
	for _, w := range src {
		if len(dst.Warnings) >= maxWarnings {
			return
		}
		dst.Warnings = append(dst.Warnings, w)
	}
}

type ListItem struct {
	AndOr   *AndOr
	Sep     OpKind
	Newline bool
	Pos     Pos
}

type AndOr struct {
	Pipes []*PipeItem
	Pos   Pos
}

type PipeItem struct {
	Pipeline *Pipeline
	Op       OpKind
	Pos      Pos
}

type Pipeline struct {
	Commands  []*Command
	Bang      bool
	Timed     bool
	TimePosix bool
	Pos       Pos
}

type GroupKind int

const (
	GroupNone GroupKind = iota
	GroupSubshell
	GroupBrace
)

type Command struct {
	Assigns   []Assign
	Words     []Word
	Redirs    []*Redirect
	Group     *List
	GroupKind GroupKind
	Func      *FuncDef
	Compound  *Compound
	Pos       Pos
}

type CompoundKind int

const (
	CompoundNone CompoundKind = iota
	CompoundFor
	CompoundWhile
	CompoundUntil
	CompoundIf
)

type Compound struct {
	Kind  CompoundKind
	Name  string
	Words []Word
	NoIn  bool
	Cond  *List
	Body  *List
	Elifs []*CondClause
	Else  *List
	Pos   Pos
}

type CondClause struct {
	Cond *List
	Body *List
	Pos  Pos
}

type FuncDef struct {
	Name string
	Body *Command
	// Redirs 是挂在函数定义上的重定向（`f() { …; } > log`），每次调用时套用。
	Redirs []*Redirect
	Pos    Pos
}

type Assign struct {
	Name  string
	Value Word
	Pos   Pos
}

type Redirect struct {
	Fd      int
	Op      OpKind
	Target  Word
	Heredoc *Heredoc
	Pos     Pos
}

// Word 是一个词。**不变量**：语义一律从 Segments 得出（展开、分词、判定），
// Text 只是源码原文，仅供回显与诊断（错误消息、AST dump、函数定义打印）。
// 执行期不得用 Text 驱动任何语义决策——它是扁平字符串，看不出引号与段边界。
type Word struct {
	Segments []Segment
	Text     string
	Pos      Pos
	End      Pos
}

func LiteralWord(text string, pos Pos) Word {
	return Word{
		Segments: []Segment{{Text: text, Mode: ModeUnquoted, Pos: pos}},
		Text:     text,
		Pos:      pos,
		End:      pos,
	}
}

func (w Word) Segs() []Segment { return w.Segments }

func (w Word) Quoted() bool {
	for _, s := range w.Segments {
		if s.Mode != ModeUnquoted {
			return true
		}
	}
	return false
}

func (w Word) Plain() bool {
	if len(w.Segments) != 1 {
		return false
	}
	return w.Segments[0].Mode == ModeUnquoted
}

// literal 返回该词的字面文本：仅当它正好是一个未引用的字面段。
func (w Word) literal() (string, bool) {
	if len(w.Segments) != 1 {
		return "", false
	}
	seg := w.Segments[0]
	if seg.Kind != SegLiteral || seg.Mode != ModeUnquoted {
		return "", false
	}
	return seg.Text, true
}

func (w Word) Digits() (int, bool) {
	text, ok := w.literal()
	if !ok || text == "" {
		return 0, false
	}
	n := 0
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
		if n > 1<<20 {
			return 0, false
		}
	}
	return n, true
}

const DefaultFd = -1

func redirectsToStdin(op OpKind) bool {
	return op == OpLess || op == OpLessGreat || op == OpDLess || op == OpDLessDash || op == OpDLessLess || op == OpLessAmp
}

func (c *Command) noPrefix() bool {
	return len(c.Words) == 0 && len(c.Assigns) == 0 && len(c.Redirs) == 0 &&
		c.Group == nil && c.Func == nil && c.Compound == nil
}

func (c *Command) isSimple() bool {
	return c.Group == nil && c.Func == nil && c.Compound == nil
}

func (c *Command) IsEmpty() bool {
	return len(c.Assigns) == 0 && len(c.Words) == 0 && len(c.Redirs) == 0 &&
		c.Group == nil && c.Func == nil && c.Compound == nil
}

func (l *List) String() string {
	if l == nil {
		return ""
	}
	parts := make([]string, 0, len(l.Items))
	for _, it := range l.Items {
		parts = append(parts, it.String())
	}
	return strings.Join(parts, " ")
}

func (it *ListItem) String() string {
	s := it.AndOr.String()
	if it.Newline {
		return s + " nl"
	}
	switch it.Sep {
	case OpSemi:
		return s + " ;"
	case OpAmp:
		return s + " &"
	}
	return s
}

func (a *AndOr) String() string {
	if a == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range a.Pipes {
		switch p.Op {
		case OpAnd:
			b.WriteString(" && ")
		case OpOr:
			b.WriteString(" || ")
		}
		b.WriteString(p.Pipeline.String())
	}
	return b.String()
}

func (p *Pipeline) String() string {
	if p == nil {
		return ""
	}
	parts := make([]string, 0, len(p.Commands))
	for _, c := range p.Commands {
		parts = append(parts, c.String())
	}
	s := strings.Join(parts, " | ")
	prefix := ""
	if p.Timed {
		prefix = "time "
		if p.TimePosix {
			prefix = "time -p "
		}
	}
	if p.Bang {
		return prefix + "! " + s
	}
	return prefix + s
}

func (c *Command) String() string {
	if c == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("[")
	for i, a := range c.Assigns {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(a.Name)
		b.WriteString("=")
		b.WriteString(quoteForDump(a.Value.Text))
	}
	if len(c.Assigns) > 0 && (len(c.Words) > 0 || c.Group != nil) {
		b.WriteString(" ")
	}
	for i, w := range c.Words {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(quoteForDump(w.Text))
	}
	if c.Compound != nil {
		b.WriteString(c.Compound.String())
	}
	if c.Func != nil {
		b.WriteString("函数 ")
		b.WriteString(c.Func.Name)
		b.WriteString(" ")
		b.WriteString(c.Func.Body.String())
	}
	if c.Group != nil {
		if len(c.Words) > 0 {
			b.WriteString(" ")
		}
		if c.GroupKind == GroupBrace {
			b.WriteString("{ ")
			b.WriteString(c.Group.String())
			b.WriteString(" }")
		} else {
			b.WriteString("( ")
			b.WriteString(c.Group.String())
			b.WriteString(" )")
		}
	}
	for _, r := range c.Redirs {
		b.WriteString(" ")
		b.WriteString(r.String())
	}
	b.WriteString("]")
	return b.String()
}

func (r *Redirect) String() string {
	fd := ""
	if r.Fd != DefaultFd {
		fd = strconv.Itoa(r.Fd)
	}
	return fd + r.Op.String() + quoteForDump(r.Target.Text)
}

func quoteForDump(s string) string {
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, " \t\n'\"") {
		return strconv.Quote(s)
	}
	return s
}

func (c *Compound) String() string {
	if c == nil {
		return ""
	}
	switch c.Kind {
	case CompoundFor:
		return "for " + c.Name + " in " + joinWords(c.Words) + " do " + c.Body.String() + " done"
	case CompoundWhile:
		return "while " + c.Cond.String() + " do " + c.Body.String() + " done"
	case CompoundUntil:
		return "until " + c.Cond.String() + " do " + c.Body.String() + " done"
	case CompoundIf:
		s := "if " + c.Cond.String() + " then " + c.Body.String()
		for _, e := range c.Elifs {
			s += " elif " + e.Cond.String() + " then " + e.Body.String()
		}
		if c.Else != nil {
			s += " else " + c.Else.String()
		}
		return s + " fi"
	}
	return ""
}

func joinWords(ws []Word) string {
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		parts = append(parts, w.Text)
	}
	return strings.Join(parts, " ")
}
