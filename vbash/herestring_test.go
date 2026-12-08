package vbash

import (
	"strings"
	"testing"
)

func TestHereStringOpLexing(t *testing.T) {
	if op, n := matchOp([]rune("<<<")); op != OpDLessLess || n != 3 {
		t.Errorf("<<< 应为 OpDLessLess/3，实得 %v/%d", op, n)
	}
	if op, n := matchOp([]rune("<<")); op != OpDLess || n != 2 {
		t.Errorf("<< 应为 OpDLess/2，实得 %v/%d", op, n)
	}
	if op, n := matchOp([]rune("<<-")); op != OpDLessDash || n != 3 {
		t.Errorf("<<- 应为 OpDLessDash/3，实得 %v/%d", op, n)
	}
	if op, n := matchOp([]rune("<>")); op != OpLessGreat || n != 2 {
		t.Errorf("<> 应为 OpLessGreat/2，实得 %v/%d", op, n)
	}
	toks := lexAll(t, "a<<<b")
	if len(toks) != 3 || toks[0].Text != "a" || toks[1].Op != OpDLessLess || toks[2].Text != "b" {
		t.Errorf("a<<<b 应切成 词/<<< /词，实得 %v", toks)
	}
	if got := words(lexAll(t, `echo "<<<"`)); len(got) != 2 || got[1] != "<<<" {
		t.Errorf("双引号内的 <<< 应是字面词，实得 %v", got)
	}
}

func TestHereStringContent(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, dir, "aa.txt", "x\n")
	cases := []struct {
		src  string
		want string
	}{
		{`read -r x <<< hi; printf '[%s]\n' "$x"`, "[hi]\n"},
		{`cat <<< "a  b"`, "a  b\n"},
		{`v='a  b'; cat <<< $v`, "a  b\n"},
		{`read -r x <<< "a  b"; printf '[%s]\n' "$x"`, "[a b]\n"},
		{`v='a b'; read -r x <<< $v; printf '[%s]\n' "$x"`, "[a b]\n"},
		{`read -r x <<< *.txt; printf '[%s]\n' "$x"`, "[*.txt]\n"},
		{`read -r x <<< {a,b}; printf '[%s]\n' "$x"`, "[{a,b}]\n"},
		{`read -r x <<< a\b; printf '[%s]\n' "$x"`, "[ab]\n"},
		{`read -r x <<< 'a\b'; printf '[%s]\n' "$x"`, "[a\\b]\n"},
		{`read -r x <<< $((1+2)); printf '[%s]\n' "$x"`, "[3]\n"},
		{`read -r x <<< ${NOPE:-dflt}; printf '[%s]\n' "$x"`, "[dflt]\n"},
		{`read -r x <<< $(echo hi); printf '[%s]\n' "$x"`, "[hi]\n"},
		{`read -r x <<< ~/foo; printf '[%s]\n' "$x"`, "[" + dir + "/foo]\n"},
		{`read -r x <<< a"b c"d; printf '[%s]\n' "$x"`, "[ab cd]\n"},
		{`read -r x<<<hi; printf '[%s]\n' "$x"`, "[hi]\n"},
		{`read -r x <<< a b; printf '[%s]\n' "$x"`, "[a]\n"},
		{`read -r -u 3 x 3<<< hi; printf '[%s]\n' "$x"`, "[hi]\n"},
		{`exec 3<<< hi; read -r -u 3 x; printf '[%s]\n' "$x"`, "[hi]\n"},
		{`read -r x <<< a <<< b; printf '[%s]\n' "$x"`, "[b]\n"},
		{`echo pre | { read -r x <<< hi; printf '[%s]\n' "$x"; }`, "[hi]\n"},
		{`f() { read -r x; printf '[%s]\n' "$x"; }; f <<< hi`, "[hi]\n"},
		{`while read -r l; do printf 'L:%s\n' "$l"; done <<< $'x\ny'`, "L:x\nL:y\n"},
		{`v=$(read -r x <<< hi; echo "$x"); printf '[%s]\n' "$v"`, "[hi]\n"},
		{`cat <<< hi`, "hi\n"},
		{`cat <<< a <<EOF
b
EOF`, "b\n"},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		if got.stdout != c.want {
			t.Errorf("%s\n输出 %q，期望 %q（stderr %q）", c.src, got.stdout, c.want, got.stderr)
		}
	}
}

func TestHereStringAppendsNewline(t *testing.T) {
	dir := tempDir(t)
	cases := []struct {
		src  string
		want string
	}{
		{`n=0; while IFS= read -r l; do n=$((n+1)); done <<< a; echo n=$n`, "n=1\n"},
		{`n=0; while IFS= read -r l; do n=$((n+1)); done <<< $'a\nb'; echo n=$n`, "n=2\n"},
		{`n=0; while IFS= read -r l; do n=$((n+1)); done <<< $'a\n'; echo n=$n`, "n=2\n"},
		{`n=0; while IFS= read -r l; do n=$((n+1)); done <<< $'a\n\n'; echo n=$n`, "n=3\n"},
		{`n=0; while IFS= read -r l; do n=$((n+1)); done <<< ''; echo n=$n`, "n=1\n"},
		{`n=0; while IFS= read -r l; do n=$((n+1)); done <<< $(printf 'a\n'); echo n=$n`, "n=1\n"},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		if got.stdout != c.want {
			t.Errorf("%s\n输出 %q，期望 %q", c.src, got.stdout, c.want)
		}
	}
}

func TestHereStringMissingWord(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `echo before; read -r x <<<; echo after`)
	if got.code != 2 {
		t.Errorf("缺词应退出码 2，实得 %d", got.code)
	}
	if got.stdout != "" {
		t.Errorf("解析期报错不应执行任何命令，实得 %q", got.stdout)
	}
	if !strings.Contains(got.stderr, "syntax error") {
		t.Errorf("应报语法错误，实得 %q", got.stderr)
	}
}

func TestHereStringNounset(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `set -u; read -r x <<< $NOPE; echo rc=$?`)
	if got.code != 127 {
		t.Errorf("未绑定变量应退出码 127，实得 %d", got.code)
	}
	if !strings.Contains(got.stderr, "unbound variable") {
		t.Errorf("应报 unbound variable，实得 %q", got.stderr)
	}
}

func TestHereStringParseShape(t *testing.T) {
	list, err := Parse(`cat <<< hi`)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	cmd := list.Items[0].AndOr.Pipes[0].Pipeline.Commands[0]
	if len(cmd.Redirs) != 1 || cmd.Redirs[0].Op != OpDLessLess {
		t.Fatalf("应有一个 <<< 重定向，实得 %v", cmd.Redirs)
	}
	if cmd.Redirs[0].Heredoc != nil {
		t.Errorf("here-string 不应挂 heredoc")
	}
	if !redirectsToStdin(OpDLessLess) {
		t.Errorf("<<< 应算 stdin 侧重定向")
	}
}
