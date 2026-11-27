package vbash

import (
	"strings"
	"testing"
)

// 本文件守护「执行期不解析源码」这条不变量：
//  1. 解析产物里每个 $()/${…}/$(( )) 段都必须已经带好 Sub/Param/Arith（或 FileSub）；
//  2. 同类源码错误一律在解析期报出，脚本一行都不执行。
// 破坏其中任一条，编译期看不出来、golden 也未必察觉，所以单独钉死。

func walkWords(list *List, fn func(Word)) {
	if list == nil {
		return
	}
	for _, item := range list.Items {
		if item.AndOr == nil {
			continue
		}
		for _, pipe := range item.AndOr.Pipes {
			if pipe.Pipeline == nil {
				continue
			}
			for _, cmd := range pipe.Pipeline.Commands {
				for _, w := range cmd.Words {
					fn(w)
				}
				for _, a := range cmd.Assigns {
					fn(a.Value)
				}
				for _, r := range cmd.Redirs {
					fn(r.Target)
					if r.Heredoc != nil {
						for _, seg := range r.Heredoc.Segments {
							fn(Word{Segments: []Segment{seg}})
						}
					}
				}
				walkWords(cmd.Group, fn)
				for _, r := range funcRedirs(cmd) {
					fn(r.Target)
					if r.Heredoc != nil {
						for _, seg := range r.Heredoc.Segments {
							fn(Word{Segments: []Segment{seg}})
						}
					}
				}
				if cmd.Func != nil && cmd.Func.Body != nil {
					one := &List{Items: []*ListItem{{AndOr: &AndOr{Pipes: []*PipeItem{
						{Pipeline: &Pipeline{Commands: []*Command{cmd.Func.Body}}}}}}}}
					walkWords(one, fn)
				}
				if c := cmd.Compound; c != nil {
					for _, w := range c.Words {
						fn(w)
					}
					walkWords(c.Cond, fn)
					walkWords(c.Body, fn)
					for _, e := range c.Elifs {
						walkWords(e.Cond, fn)
						walkWords(e.Body, fn)
					}
					walkWords(c.Else, fn)
				}
			}
		}
	}
}

func TestParseResolvesAllSegments(t *testing.T) {
	src := `
		a=$(echo one)
		b=$(< /etc/hostname)
		c=${d:-${e:-fallback}}
		d=$((1 + $((2)) + ${f:-3}))
		f() {
			cat <<-IN
				body $((1+1)) ${g:-x} $(echo sub) $h
			IN
		}
		if [ -n "${i}" ]; then
			echo "${j:1:2}"
		else
			echo $(echo else)
		fi
		for k in 1 2; do
			echo "${k#1}"
		done
		while [ -z "$(echo w)" ]; do break; done
		echo <(echo ps) >(echo ps)
		cat <(echo $(echo nested)) 2>/dev/null
		echo "${l/a/b}" "${m^^}" "${!n}"
	`
	list, err := Parse(src)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	var bad []string
	walkWords(list, func(w Word) {
		for _, seg := range w.Segments {
			switch seg.Kind {
			case SegCmdSub:
				if seg.Sub == nil && seg.FileSub == "" {
					bad = append(bad, "未解析的 $()："+seg.Text)
				}
			case SegBraced:
				if seg.Param == nil {
					bad = append(bad, "未解析的 ${…}："+seg.Text)
				}
			case SegArith:
				if seg.Arith == nil {
					bad = append(bad, "未解析的 $(( ))："+seg.Text)
				}
			case SegProcSub:
				if seg.Sub == nil {
					bad = append(bad, "未解析的进程替换："+seg.Text)
				}
			}
		}
	})
	if len(bad) > 0 {
		t.Fatalf("解析期漏解析：%s", strings.Join(bad, "; "))
	}
}

// 解析期报错的几类（算术、${…}、heredoc 体、$() 内部、函数体）都必须在执行前爆出：
// 前面的 echo 不能有输出，退出码为 2。
func TestParseErrorsRunNothing(t *testing.T) {
	cases := []string{
		`echo before; echo $((1+)); echo after`,
		`echo before; echo ${x@Q}; echo after`,
		`echo before; echo ${}; echo after`,
		"echo before; cat <<EOF\n" + "`date`" + "\nEOF\necho after",
		`echo before; cat <<EOF
$(echo ${x@Q})
EOF
echo after`,
		`echo before; f() { echo ${x@Q}; }; echo after`,
	}
	for _, src := range cases {
		dir := tempDir(t)
		got := runScript(t, dir, src)
		if got.code != 2 {
			t.Errorf("%q 退出码为 %d，期望 2", src, got.code)
		}
		if got.stdout != "" {
			t.Errorf("%q 解析期报错却有输出 %q", src, got.stdout)
		}
	}
}

// ${…} 的操作数是数据：展开结果不会再被当作源码解析。
func TestParamOperandIsData(t *testing.T) {
	dir := tempDir(t)
	got := runScript(t, dir, `x='$(echo hi)'; echo "${y:-$x}"; z='a b'; echo "${w:-$z}"`)
	if want := "$(echo hi)\na b\n"; got.stdout != want {
		t.Errorf("输出为 %q，期望 %q", got.stdout, want)
	}
}

func funcRedirs(cmd *Command) []*Redirect {
	if cmd.Func == nil {
		return nil
	}
	return cmd.Func.Redirs
}
