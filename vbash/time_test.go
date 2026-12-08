package vbash

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

var timeBlockRe = regexp.MustCompile(`^\nreal\t\d+m\d+\.\d{3}s\nuser\t\d+m\d+\.\d{3}s\nsys\t\d+m\d+\.\d{3}s\n$`)

var timeBlockAnyRe = regexp.MustCompile(`\nreal\t\d+m\d+\.\d{3}s\nuser\t\d+m\d+\.\d{3}s\nsys\t\d+m\d+\.\d{3}s\n`)

var timePosixRe = regexp.MustCompile(`^real \d+\.\d{2}\nuser \d+\.\d{2}\nsys \d+\.\d{2}\n$`)

func timePipeline(t *testing.T, src string) *Pipeline {
	t.Helper()
	list := mustParse(t, src)
	if len(list.Items) != 1 {
		t.Fatalf("%q 应只有一项，实得 %d", src, len(list.Items))
	}
	return list.Items[0].AndOr.Pipes[0].Pipeline
}

func pipelineWords(pl *Pipeline) string {
	parts := make([]string, 0, len(pl.Commands))
	for _, c := range pl.Commands {
		parts = append(parts, strings.Join(wordTexts(c), " "))
	}
	return strings.Join(parts, " | ")
}

func countTimeBlocks(s string) int {
	return len(timeBlockAnyRe.FindAllString(s, -1))
}

func TestParseTimePrefix(t *testing.T) {
	cases := []struct {
		src   string
		timed bool
		posix bool
		bang  bool
		cmd   string
	}{
		{"time echo hi", true, false, false, "echo hi"},
		{"time -p true", true, true, false, "true"},
		{"time -- true", true, true, false, "true"},
		{"time -p -- true", true, true, false, "true"},
		{"time -p -p true", true, true, false, "-p true"},
		{"time -- -p true", true, true, false, "-p true"},
		{"time -- -- true", true, true, false, "-- true"},
		{"time -x true", true, false, false, "-x true"},
		{"time -ap true", true, false, false, "-ap true"},
		{"time -ptrue", true, false, false, "-ptrue"},
		{"time -p=true", true, false, false, "-p=true"},
		{`time '-p' true`, true, false, false, "-p true"},
		{`time "-p" true`, true, false, false, "-p true"},
		{`time \-p true`, true, false, false, "-p true"},
		{"time ! false", true, false, true, "false"},
		{"! time false", true, false, true, "false"},
		{"time time true", true, false, false, "true"},
		{"time -p time true", true, true, false, "true"},
		{"time time -p true", true, true, false, "true"},
		{"time time time true", true, false, false, "true"},
		{"time", true, false, false, ""},
		{"time -p", true, true, false, ""},
		{"time --", true, true, false, ""},
	}
	for _, c := range cases {
		pl := timePipeline(t, c.src)
		if pl.Timed != c.timed || pl.TimePosix != c.posix || pl.Bang != c.bang {
			t.Errorf("%q: timed=%v posix=%v bang=%v，期望 %v/%v/%v", c.src, pl.Timed, pl.TimePosix, pl.Bang, c.timed, c.posix, c.bang)
		}
		if got := pipelineWords(pl); got != c.cmd {
			t.Errorf("%q: 命令词 %q，期望 %q", c.src, got, c.cmd)
		}
	}
}

func TestParseTimeNullPipeline(t *testing.T) {
	for _, src := range []string{"time; echo hi", "time\necho hi", "time &", "time -p; echo hi"} {
		list := mustParse(t, src)
		pl := list.Items[0].AndOr.Pipes[0].Pipeline
		if !pl.Timed || len(pl.Commands) != 0 {
			t.Errorf("%q: 应为无命令的计时管道，实得 timed=%v cmds=%d", src, pl.Timed, len(pl.Commands))
		}
	}
}

func TestParseTimeNotReserved(t *testing.T) {
	cases := []struct {
		src string
		cmd string
	}{
		{"echo hi | time cat", "echo hi | time cat"},
		{`\time true`, "time true"},
		{`'time' true`, "time true"},
		{`"time" true`, "time true"},
		{"x=1 time true", "time true"},
		{"command time true", "command time true"},
		{"echo time", "echo time"},
		{`>/dev/null time true`, "time true"},
	}
	for _, c := range cases {
		pl := timePipeline(t, c.src)
		if pl.Timed {
			t.Errorf("%q: 不应识别为 time 前缀", c.src)
		}
		if got := pipelineWords(pl); got != c.cmd {
			t.Errorf("%q: 命令词 %q，期望 %q", c.src, got, c.cmd)
		}
	}
}

func TestParseTimeSyntaxErrors(t *testing.T) {
	for _, src := range []string{
		"time && echo hi",
		"time || echo hi",
		"time | cat",
		"(time)",
		"time )",
		"time() { :; }",
		"time time() { :; }",
	} {
		_, err := Parse(src)
		var se *SyntaxError
		if !errors.As(err, &se) {
			t.Errorf("%q 应报 SyntaxError，得到 %v", src, err)
		}
	}
}

func TestTimeDefaultFormat(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `time true`)
	if !timeBlockRe.MatchString(got.stderr) {
		t.Errorf("默认计时块 %q 不匹配", got.stderr)
	}
	if got.stdout != "" || got.code != 0 {
		t.Errorf("stdout=%q code=%d", got.stdout, got.code)
	}
}

func TestTimePosixFormat(t *testing.T) {
	dir := tempDir(t)
	for _, src := range []string{
		`time -p true`,
		`time -- true`,
		`time -p -- true`,
		`TIMEFORMAT='R=%R'; time -p true`,
		`time -p`,
	} {
		got := runScript(t, dir, src)
		if !timePosixRe.MatchString(got.stderr) {
			t.Errorf("%q: POSIX 计时块 %q 不匹配", src, got.stderr)
		}
	}
}

func TestTimeExitCodeAndStream(t *testing.T) {
	dir := tempDir(t)
	cases := []struct {
		src    string
		stdout string
		code   int
		block  bool
	}{
		{`time false; echo st=$?`, "st=1\n", 0, true},
		{`time ! false; echo st=$?`, "st=0\n", 0, true},
		{`! time false; echo st=$?`, "st=0\n", 0, true},
		{`time nosuchcmd; echo st=$?`, "st=127\n", 0, true},
		{`time true 2>/dev/null; echo st=$?`, "st=0\n", 0, true},
		{`{ time true; } 2>/dev/null; echo st=$?`, "st=0\n", 0, false},
		{`v=$(time true 2>&1); echo "[$v]"`, "[]\n", 0, true},
		{`set -e; time false; echo after`, "", 1, true},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		if got.stdout != c.stdout || got.code != c.code {
			t.Errorf("%q: stdout=%q code=%d，期望 %q/%d", c.src, got.stdout, got.code, c.stdout, c.code)
		}
		if has := countTimeBlocks(got.stderr) > 0; has != c.block {
			t.Errorf("%q: 计时块出现=%v（stderr %q），期望 %v", c.src, has, got.stderr, c.block)
		}
	}
}

func TestTimeGroupRedirectCaptures(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `{ time true; } 2>&1; echo st=$?`)
	if !timeBlockAnyRe.MatchString(got.stdout) {
		t.Errorf("组重定向应捕获计时块，stdout=%q stderr=%q", got.stdout, got.stderr)
	}
	if got.stderr != "" {
		t.Errorf("stderr 应为空，实得 %q", got.stderr)
	}
	if !strings.HasSuffix(got.stdout, "st=0\n") {
		t.Errorf("stdout 应以 st=0 结尾，实得 %q", got.stdout)
	}
}

func TestTimeOutputAfterCommand(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `time { echo out; echo err >&2; }`)
	if got.stdout != "out\n" {
		t.Errorf("stdout=%q", got.stdout)
	}
	if !strings.HasPrefix(got.stderr, "err\n") {
		t.Errorf("命令 stderr 应先出，实得 %q", got.stderr)
	}
	if countTimeBlocks(got.stderr) != 1 {
		t.Errorf("应恰有一个计时块，实得 %q", got.stderr)
	}
	if strings.Index(got.stderr, "real\t") < strings.Index(got.stderr, "err") {
		t.Errorf("计时块应在命令 stderr 之后，实得 %q", got.stderr)
	}
}

func TestTimePipelineScope(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `f() { read -r l; echo "got:$l"; }; time { echo a; echo b; } | f`)
	if got.stdout != "got:a\n" {
		t.Errorf("stdout=%q", got.stdout)
	}
	if n := countTimeBlocks(got.stderr); n != 1 {
		t.Errorf("整条管道应只计时一次，实得 %d 块（%q）", n, got.stderr)
	}
	got = runScript(t, dir, `time true && time false; echo st=$?`)
	if got.stdout != "st=1\n" {
		t.Errorf("stdout=%q", got.stdout)
	}
	if n := countTimeBlocks(got.stderr); n != 2 {
		t.Errorf("&& 链每条各自计时，实得 %d 块（%q）", n, got.stderr)
	}
}

func TestTimeCompoundTargets(t *testing.T) {
	dir := tempDir(t)
	cases := []struct {
		src    string
		stdout string
	}{
		{`time (echo sub)`, "sub\n"},
		{`time { echo g; }`, "g\n"},
		{`time for i in 1 2; do echo $i; done`, "1\n2\n"},
		{`f() { echo fn; }; time f`, "fn\n"},
		{`time if true; then echo y; fi`, "y\n"},
		{`f() { time true; }; f; echo st=$?`, "st=0\n"},
		{`time echo hi | { read -r x; echo "[$x]"; }`, "[hi]\n"},
		{`time read -r x <<< hi; echo "[$x]"`, "[hi]\n"},
		{`time x=1; echo "x=$x"`, "x=1\n"},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		if got.stdout != c.stdout {
			t.Errorf("%q: stdout=%q，期望 %q（stderr %q）", c.src, got.stdout, c.stdout, got.stderr)
		}
		if n := countTimeBlocks(got.stderr); n != 1 {
			t.Errorf("%q: 应恰有一个计时块，实得 %d 块（%q）", c.src, n, got.stderr)
		}
	}
}

func TestTimeNonFirstWordIsCommand(t *testing.T) {
	dir := tempDir(t)
	cases := []struct {
		src    string
		stdout string
	}{
		{`echo hi | time read -r x; echo st=$?`, "st=127\n"},
		{`\time true; echo st=$?`, "st=127\n"},
		{`command time true; echo st=$?`, "st=127\n"},
		{`x=1 time true; echo st=$?`, "st=127\n"},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		if got.stdout != c.stdout {
			t.Errorf("%q: stdout=%q，期望 %q", c.src, got.stdout, c.stdout)
		}
		if countTimeBlocks(got.stderr) != 0 {
			t.Errorf("%q: 不应计时，实得 %q", c.src, got.stderr)
		}
	}
}

func TestTimeNullPipelineRun(t *testing.T) {
	dir := tempDir(t)
	cases := []struct {
		src    string
		stdout string
	}{
		{`time; echo st=$?`, "st=0\n"},
		{"time\ntrue; echo st=$?", "st=0\n"},
		{`{ time; } && echo hi; echo st=$?`, "hi\nst=0\n"},
		{`time & wait; echo st=$?`, "st=0\n"},
		{`time !; echo st=$?`, "st=1\n"},
		{`! time; echo st=$?`, "st=1\n"},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		if got.stdout != c.stdout {
			t.Errorf("%q: stdout=%q，期望 %q", c.src, got.stdout, c.stdout)
		}
		if n := countTimeBlocks(got.stderr); n != 1 {
			t.Errorf("%q: 应恰有一个计时块，实得 %d 块（%q）", c.src, n, got.stderr)
		}
	}
}

func TestTimeForLoopVariableNamedTime(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `for time in a b; do echo "[$time]"; done`)
	if got.stdout != "[a]\n[b]\n" || got.stderr != "" {
		t.Errorf("stdout=%q stderr=%q", got.stdout, got.stderr)
	}
}

func TestTimeFormatEnv(t *testing.T) {
	dir := tempDir(t)
	cases := []struct {
		src    string
		stderr string
		re     *regexp.Regexp
	}{
		{`TIMEFORMAT='$NOPE'; time true`, "$NOPE\n", nil},
		{`TIMEFORMAT='a\tb'; time true`, "a\\tb\n", nil},
		{`TIMEFORMAT='100%%'; time true`, "100%\n", nil},
		{`TIMEFORMAT='abc%'; time true`, "abc%\n", nil},
		{`TIMEFORMAT='%%|%%%'; time true`, "%|%%\n", nil},
		{`TIMEFORMAT='%R%'; time true`, "", regexp.MustCompile(`^\d+\.\d{3}%\n$`)},
		{`TIMEFORMAT='R=%R U=%U S=%S'; time true`, "", regexp.MustCompile(`^R=\d+\.\d{3} U=\d+\.\d{3} S=\d+\.\d{3}\n$`)},
		{`TIMEFORMAT='%lR'; time true`, "", regexp.MustCompile(`^\d+m\d+\.\d{3}s\n$`)},
		{`TIMEFORMAT='%P'; time true`, "", regexp.MustCompile(`^\d+\.00\n$`)},
		{`TIMEFORMAT='%E'; time true`, "", regexp.MustCompile(`^\d+\.\d{3}\n$`)},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		if c.re != nil {
			if !c.re.MatchString(got.stderr) {
				t.Errorf("%q: stderr %q 不匹配 %v", c.src, got.stderr, c.re)
			}
			continue
		}
		if got.stderr != c.stderr {
			t.Errorf("%q: stderr=%q，期望 %q", c.src, got.stderr, c.stderr)
		}
	}
}

func TestTimeFormatEmpty(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `TIMEFORMAT=''; time true; echo st=$?`)
	if got.stderr != "" || got.stdout != "st=0\n" {
		t.Errorf("空 TIMEFORMAT 应完全不输出：stdout=%q stderr=%q", got.stdout, got.stderr)
	}
}

func TestTimeFormatInvalid(t *testing.T) {
	dir := tempDir(t)
	cases := []struct {
		src string
		bad string
	}{
		{`TIMEFORMAT='%x'; time true`, "`x'"},
		{`TIMEFORMAT='%R %q'; time true`, "`q'"},
		{`TIMEFORMAT='%10R'; time true`, "`0'"},
		{`TIMEFORMAT='%12R'; time true`, "`2'"},
		{`TIMEFORMAT='%l3R'; time true`, "`3'"},
		{`TIMEFORMAT='%3x'; time true`, "`x'"},
		{`TIMEFORMAT='%3P'; time true`, "`P'"},
		{`TIMEFORMAT='%lP'; time true`, "`P'"},
		{`TIMEFORMAT='abc%3'; time true`, "`\x00'"},
		{`TIMEFORMAT='abc%l'; time true`, "`\x00'"},
	}
	for _, c := range cases {
		got := runScript(t, dir, c.src)
		want := "TIMEFORMAT: " + c.bad + ": invalid format character"
		if !strings.Contains(got.stderr, want) {
			t.Errorf("%q: stderr %q 应含 %q", c.src, got.stderr, want)
		}
		if strings.Contains(got.stderr, "real") {
			t.Errorf("%q: 未知转换符应完全不输出计时，实得 %q", c.src, got.stderr)
		}
		if got.code != 0 || got.stdout != "" {
			t.Errorf("%q: 管道应照常跑完：stdout=%q code=%d", c.src, got.stdout, got.code)
		}
	}
}

func TestTimeFormatInvalidKeepsExitCode(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `TIMEFORMAT='%x'; time false; echo st=$?`)
	if got.stdout != "st=1\n" {
		t.Errorf("stdout=%q stderr=%q", got.stdout, got.stderr)
	}
}

func TestMkTimeFmt(t *testing.T) {
	cases := []struct {
		prec int
		lng  bool
		st   timeStat
		want string
	}{
		{3, true, timeStat{0, 0}, "0m0.000s"},
		{3, true, timeStat{61, 202000}, "1m1.202s"},
		{3, true, timeStat{119, 702000}, "1m59.702s"},
		{3, true, timeStat{3661, 0}, "61m1.000s"},
		{3, false, timeStat{2, 500000}, "2.500"},
		{3, false, timeStat{2, 499999}, "2.500"},
		{3, false, timeStat{2, 499000}, "2.499"},
		{0, true, timeStat{0, 500000}, "0m0s"},
		{0, false, timeStat{3, 999999}, "3"},
		{1, true, timeStat{0, 500000}, "0m0.5s"},
		{1, false, timeStat{0, 940000}, "0.9"},
		{2, false, timeStat{0, 962000}, "0.96"},
		{2, false, timeStat{0, 999999}, "0.:0"},
		{1, false, timeStat{0, 999999}, "0.:"},
		{3, false, timeStat{0, 999999}, "0.:00"},
		{6, false, timeStat{0, 123456}, "0.123456"},
		{6, true, timeStat{0, 123456}, "0m0.123456s"},
	}
	for _, c := range cases {
		if got := mkTimeFmt(c.prec, c.lng, c.st); got != c.want {
			t.Errorf("mkTimeFmt(%d, %v, %v) = %q，期望 %q", c.prec, c.lng, c.st, got, c.want)
		}
	}
}

func TestExpandTimeFormat(t *testing.T) {
	real := timeStat{1, 500000}
	user := timeStat{61, 0}
	sys := timeStat{0, 250000}
	cases := []struct {
		format string
		want   string
		bad    byte
		ok     bool
	}{
		{"abc", "abc", 0, true},
		{"%%", "%", 0, true},
		{"%%%", "%%", 0, true},
		{"%", "%", 0, true},
		{"%R", "1.500", 0, true},
		{"%E", "1.500", 0, true},
		{"%2R", "1.50", 0, true},
		{"%0R", "1", 0, true},
		{"%9R", "1.500000", 0, true},
		{"%U", "61.000", 0, true},
		{"%S", "0.250", 0, true},
		{"%2lU", "1m1.00s", 0, true},
		{"%lR", "0m1.500s", 0, true},
		{"%3lR", "0m1.500s", 0, true},
		{"[%R][%U][%S]", "[1.500][61.000][0.250]", 0, true},
		{"%P", "0.00", 0, true},
		{"%x", "", 'x', false},
		{"%10R", "", '0', false},
		{"%l3R", "", '3', false},
		{"%3P", "", 'P', false},
		{"%3", "", 0, false},
		{"%l", "", 0, false},
	}
	for _, c := range cases {
		got, bad, ok := expandTimeFormat(c.format, real, user, sys, 0)
		if ok != c.ok || bad != c.bad || (ok && got != c.want) {
			t.Errorf("expandTimeFormat(%q) = (%q, %q, %v)，期望 (%q, %q, %v)", c.format, got, string([]byte{bad}), ok, c.want, string([]byte{c.bad}), c.ok)
		}
	}
}

func TestExpandTimeFormatCPU(t *testing.T) {
	got, _, ok := expandTimeFormat("%P", timeStat{}, timeStat{}, timeStat{}, 9950)
	if !ok || got != "99.00" {
		t.Errorf("%%P = %q ok=%v，期望 99.00", got, ok)
	}
	got, _, ok = expandTimeFormat("%P", timeStat{}, timeStat{}, timeStat{}, 0)
	if !ok || got != "0.00" {
		t.Errorf("%%P = %q ok=%v，期望 0.00", got, ok)
	}
}

func TestStatOf(t *testing.T) {
	if got := statOf(1500 * time.Microsecond); got != (timeStat{sec: 0, usec: 1500}) {
		t.Errorf("statOf = %v", got)
	}
	if got := statOf(3661 * time.Second); got != (timeStat{sec: 3661, usec: 0}) {
		t.Errorf("statOf = %v", got)
	}
	if got := statOf(-time.Second); got != (timeStat{}) {
		t.Errorf("负时长应归零，实得 %v", got)
	}
}
