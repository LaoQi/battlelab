package vbash

import "testing"

func TestDeBackslash(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"abc", "abc"},
		{"\\$x", "$x"},
		{"\\`", "`"},
		{"\\\\", "\\"},
		{"a\\tb", "a\\tb"},
		{"\\$HOME", "$HOME"},
		{"\\\\$HOME", "\\$HOME"},
		{"\\\\\\$HOME", "\\$HOME"},
		{"\\", "\\"},
		{"\\\\\\\\", "\\\\"},
		{"x\\", "x\\"},
	}
	for _, c := range cases {
		if got := deBackslash(c.in); got != c.want {
			t.Errorf("deBackslash(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

func TestBacktickSegment(t *testing.T) {
	list, err := Parse("echo `echo hi` \"a`echo b`c\"")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	var got []string
	walkWords(list, func(w Word) {
		for _, seg := range w.Segments {
			if seg.Kind == SegCmdSub {
				got = append(got, seg.Text+"|"+seg.Inner+"|"+itoa(int(seg.Mode)))
			}
		}
	})
	want := []string{"`echo hi`|echo hi|0", "`echo b`|echo b|1"}
	if len(got) != len(want) {
		t.Fatalf("命令替换段为 %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 段为 %q，期望 %q", i, got[i], want[i])
		}
	}
}

func TestBacktickSemantics(t *testing.T) {
	dir := tempDir(t)
	writeFile(t, dir, "f", "x\n")
	cases := []struct {
		src  string
		want string
	}{
		{"echo `echo hi`", "hi\n"},
		{"echo \"a`echo hi`b\"", "ahib\n"},
		{"echo `echo \\`echo deep\\``", "deep\n"},
		{"x=1; echo `echo \\$x`", "1\n"},
		{"x=1; echo `echo \\\\$x`", "$x\n"},
		{"echo `echo a\\tb`", "atb\n"},
		{"echo `echo \"a\\\\b\"`", "a\\b\n"},
		{"echo '`echo hi`'", "`echo hi`\n"},
		{"echo $(echo `echo in`)", "in\n"},
		{"echo $(echo 'a`b')", "a`b\n"},
		{"echo $(echo \"a`echo in`b\")", "ainb\n"},
		{"echo $(echo `echo \")\"`)", ")\n"},
		{"echo ${x:-`echo d`}", "d\n"},
		{"echo ${x:-`echo \"a}b\"`}", "a}b\n"},
		{"echo ${x:-\"a`echo in`b\"}", "ainb\n"},
		{"echo ${x:-'a`b'}", "a`b\n"},
		{"echo ${x:-\"a}b\"}", "a}b\n"},
		{"echo ${x:-'a}b'}", "a}b\n"},
		{"echo ${x:-`echo a}`}", "a}\n"},
		{"echo ${x:-`echo ${y:-z}`}", "z\n"},
		{"echo $((`echo 1`+1))", "2\n"},
		{"echo $((1+`echo 2`*2))", "5\n"},
		{"x=abcdef; echo ${x:`echo 1`:2}", "bc\n"},
		{"cat <<EOF\n`echo h`\nEOF", "h\n"},
		{"cat <<'EOF'\n`echo h`\nEOF", "`echo h`\n"},
		{"for i in `echo \"a b\"`; do echo \"<$i>\"; done", "<a>\n<b>\n"},
		{"x=`printf 'a\\n\\n'`; echo \"[$x]\"", "[a]\n"},
		{"v=`exit 3`; echo $?", "3\n"},
		{"echo `echo a # b`", "a\n"},
		{"cat <(echo `echo ps`)", "ps\n"},
		{"cat <<< `echo hs`", "hs\n"},
		{"echo `< f`", "x\n"},
		{"echo `echo ${y:-z}`", "z\n"},
		{"echo ``", "\n"},
		{"echo \"a\\`b\"", "a`b\n"},
		{"echo `echo a` `echo b`", "a b\n"},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		if got.stdout != c.want {
			t.Errorf("%q 输出 %q，期望 %q（stderr %q）", c.src, got.stdout, c.want, got.stderr)
		}
	}
}

func TestBacktickUnterminated(t *testing.T) {
	dir := tempDir(t)
	for _, src := range []string{
		"echo `echo hi",
		"echo before; echo `echo hi",
		"echo `echo `echo hi`",
		"echo `echo \\`",
	} {
		got := runScript(t, dir, src)
		if got.code != 2 {
			t.Errorf("%q 退出码 %d，期望 2", src, got.code)
		}
		if got.stdout != "" {
			t.Errorf("%q 解析期报错却有输出 %q", src, got.stdout)
		}
	}
}
