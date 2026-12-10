# vbash 能力清单

> 归属（2026-11-04）：本文面向**使用者**，回答「这个解释器现在能跑什么、跑不了什么、跑不了会怎样」。
> 入门与文档导航见 `docs/vbash-intro.md`；范围与决策见 `docs/vbash-plan.md`，实施偏差见
> `docs/vbash-impl.md`，回归基准见 `docs/vbash-bench.md`，接入方式见 `docs/shell-tool.md` §17。

## 1 一句话定位

`vbash` 是一个**跨平台的 bash 子集解释器**：同一段命令在 Linux、macOS、Windows 上行为一致，
不支持的构造**明确报错、绝不静默回落**系统 shell。

> **验证状态（2026-11-05）**：三平台分片（`vbash/platform_{linux,darwin,windows}.go`）已实现，
> Windows 侧含盘符归一、`;` 分隔 `PATH`、`PATHEXT` 查找、大小写不敏感匹配与退出码映射。
> 但**只在 Linux 上跑过基准**（`make vbash-self` 全绿）；darwin/windows 目前仅由 `make cross` 保证编译与 vet 通过。
> 跨平台一致性属「实现完成、待验证」，不要当作已验证结论引用。

一阶段只虚拟解释器本身，**外部程序一律透传**（`cat`/`grep`/`sed`/`git`/`go`… 跑的是用户系统上那个），
所以它不是 coreutils 的复刻，也不是性能优化项目（实测 200 次 `echo hi`：vbash 0.42s、`bash -c` 0.40s，
没有可感知差异）。

## 2 现在怎么用

开关就是 `shell` 配置项本身，`vbash` 与 `bash`/`zsh`/`pwsh` 同级（没有独立的布尔开关）：

```go
tool, err := shell.New(shell.Config{
	Override:  "vbash",       // 与 "bash"/"zsh" 同级的取值；空则按平台自动探测
	LookPath:  exec.LookPath,
	Home:      home,
	Workspace: func() string { return cwd },
	Console:   console,
	Environ:   os.Environ,    // 必填：解释器不读 os.Environ
})
```

| 约束 | 行为 |
|---|---|
| `Override` 为空 | 按平台探测真实 shell（`bash -c "$command"`），与历史一致 |
| `Override: "bash"` 等 | 仍起真实 shell 子进程；要让命令走系统 shell 就显式这么写 |
| `Override: "vbash"` + `Environ` 缺失 | `New` 期报错，不起解释器 |
| `Override: "vbash"` | 进程内解释器，**不查 `PATH`**、不要求磁盘上存在该文件 |
| 判断入口 | `shell.IsBuiltin(name)`：供调用方判断某取值是否指向内置解释器（大小写/首尾空白不敏感） |
| 宿主为 pwsh / cmd | 与宿主无关：写 `vbash` 即生效，命令仍按 bash 语法书写（Windows 上的目标场景） |
| `interactive: true` | 仍由**解释器执行**，但必须先借到终端：借来的 pty 作解释器 stdio，外部命令交**独立会话宿主**承载（宿主持有该 pts 并管前台组，见 §3.6） |
| 旁路执行（通知等） | 同样进解释器：`shell.Resolve` 给出 `Invocation{Builtin: true}`，`Run` 不回落系统 shell |

## 3 能力矩阵

### 3.1 已支持

| 类别 | 内容 |
|---|---|
| **列表与连接** | `;` `&&` `\|\|` 短路、`!` 取反、换行分隔、`&`（后台，见 §4） |
| **管道** | `cmd1 \| cmd2 \| cmd3`，各段独立 `Env` 克隆，内外建混用 |
| **复合命令** | `for x in …; do … done`（含 `for x; do`）、`while`/`until … do … done`、`if`-`elif`-`else`-`fi`、任意嵌套 |
| **函数** | `name() { …; }` 定义与调用、位置参数、`$#`、`shift`、`return N`、递归、`local`（仅函数内） |
| **分组** | `( … )` 子 shell（`cd`/变量不回传）、`{ …; }` 花括号分组（共享环境） |
| **循环控制** | `break`/`continue`，支持 `break 2` 深度 |
| **time 关键字** | 管道级保留字：只在管道首（`!` 前后均可）识别，范围是整条管道；`&&`/`\|\|` 链每条各自计时；重复 `time` 前缀（`time time cmd`）仍只出一个计时块。选项至多一个 `-p`、其后至多一个 `--`（两者都出 POSIX 格式），其余 `-x` 之类按命令名处理（127）；`time` 后无命令则计时空管道（退出码 0）。退出码透传。计时块写**管道自身重定向之前**的 fd 2（`time cmd 2>/dev/null` 仍打印，`{ time …; } 2>&1` 能捕获，`$(time …)` 捕获不到），命令 stderr 先出、计时块最后，`set -e` 下照常打印后退出。默认格式 `\nreal\t%3lR\nuser\t%3lU\nsys\t%3lS`（长格式按分钟拆分，无小时档），`-p` 出 `real %2R\nuser %2U\nsys %2S` 并覆盖 `TIMEFORMAT`。`TIMEFORMAT` 只认 `%` 序列：不做变量展开、反斜杠不转义、`%%`→`%`、末尾孤立 `%` 当字面、`%[p][l]R\|U\|S\|E`（`p` 单位数、缺省 3、大于 6 封顶 6；`l` = `MmS.ssss`；`E` 即 real）、`%P` CPU 百分比（`<整数>.00`）；空串完全不输出；未知转换符（含末尾的 `%3`/`%l`）报 ``TIMEFORMAT: `x': invalid format character`` 且完全不输出计时，管道照跑、退出码不受影响。小数进位溢出与 bash 同（`%1R` 在 0.96s 上打 `0.:`） |
| **`set` 选项** | `set -e`（含 bash 的三条例外）、`set -u`（未绑定变量：`$VAR` 与 `${VAR}`、`${#V}`、`${V^^}`、`${V:off}`、`${V#p}`、`${V/p/r}` 同样触发；带默认值的 `:-`/`-`/`:=`/`=`/`:+`/`+`/`?`/`:?` 不受影响；诊断 + 退出码 127）、`set -o pipefail`（管道取首个非零段）、`set -C`/`set -o noclobber`（禁 `>` 覆盖已存在文件）、`set -x` 被接受（不打印）、`set --` 位置参数；支持选项簇 `-euo pipefail` 与 `-o`/`+o` 无参打印 |
| **重定向** | `>` `>>` `<` `n>` `n>>` `2>&1` `>&2` `&>` `&>>` `>\|` `<>`（读写同文件，不截断）`<&` `>&`、`n<&m`/`n>&m` 复制（按方向取源）、`<&-`/`>&-` 关闭、`/dev/null` 内部映射；**fd 号对输入侧同样生效**（`exec 3< f` 装到 fd 3，不劫持 fd 0），配 `read -u N` 与 `<&N` 使用；**严格保序**（`2>&1 >f` ≠ `>f 2>&1`）；redirs 可挂在分组/复合命令上，**函数定义上的重定向按每次调用套用**（`f() { …; } > log`）；`set -C` 下 `>` 拒绝覆盖已存在文件（`>\|`/`>>`/`/dev/null` 不受限）；歧义重定向（目标为空或多字段）打诊断并只让该命令失败，脚本继续；`<<<` here-string：目标词按赋值口径展开（波浪号/变量/`$()`/`$(( ))`/`${}`/引号去除，**不分词、不 glob、不 brace 展开**），结果**无条件补一个换行**后装到该 fd 作输入，`n<<<` 前缀生效，同一命令上多个重定向后者胜，覆盖管道传来的 stdin |
| **heredoc** | `<<EOF`、`<<-EOF`（剥前导 tab）、`<<'EOF'`（禁展开）、多 heredoc 队列、未闭合按 EOF 截断并告警；**未引用体内**支持 `$VAR` `${…}` `$( )`（含嵌套）`$(( ))`、`$*`（按 IFS 首字符）`$@`、`\$ \\ \`` 去一层反斜杠、行尾 `\` 续行、`` `…` `` 反引号 |
| **参数展开** | `$VAR`、`${VAR}`、`${#VAR}`（字符数）、`${V:off}` `${V:off:len}`（负偏移/负长度）、`${V^^}` `${V,,}` `${V^}` `${V,}`（可带 `[pat]` 限定）、`${!V}`（间接展开）、`${V:-x}` `${V-x}` `${V:=x}` `${V= x}` `${V:?x}` `${V?x}` `${V:+x}` `${V+x}`、`${V##p}` `${V#p}` `${V%%p}` `${V%p}`、`${V/p/r}` `${V//p/r}` `${V/#p/r}`；模式里可用 `*?[...]`；操作数里的引号内 `}` 不提前结束 `${}`（`${x:-"a}b"}`、`${x:-'a}b'}`） |
| **特殊变量** | `$? $# $@ $* $0 $1…$9`、`${10}`、`$PWD`（活取当前目录）、`$IFS`、`${#@}`、`$$`（宿主进程 pid，非 0） |
| **算术** | `$(( … ))`：`+ - * / %`、`**` 幂（右结合）、`<< >> & \| ^ ~ !`、比较与 `&&`/`\|\|`/三元 `?:`、赋值 `= += -= *= /= %= <<= >>= &= \|= ^=`、自增 `n++`/`n--`/`++n`/`--n`、`base#num`（2–64 进制）、逗号、括号、`0x` 十六进制、前导零八进制（`010`=8）、变量与 `$VAR` `${…}` `$( )` `$(( ))` 混写、反引号操作数（`` $((`echo 1`+1)) ``） |
| **命令替换** | `$( … )`，任意嵌套，末尾换行剥离，`$?` 传播子命令退出码；`$(<file)` 直接读文件（等价 `$(cat file)`，不启子进程） |
| **反引号命令替换** | `` `…` ``：结束符是**第一个未转义反引号**（读体时 `\` 跳过下一字符，不识别引号与嵌套，嵌套要写 `` \` ``）；体内先做**一层**去转义（`\$`、`` \` ``、`\\` 去掉反斜杠，单遍、删除后不重查），结果当**完整脚本**解析（注释、glob、`~`、管道、heredoc 都生效），其余与 `$( )` 同口径（末尾换行剥离、IFS 分词、退出码传播、`` `< file` `` 读文件）；单引号内字面、双引号内展开；`$( )`/`<( )`/`${ }`/`$(( ))`/未引用 heredoc 体内均可嵌套，体内的 `)`/`}`/引号不影响外层；未闭合按解析期语法错误（退出码 2、零执行，与 bash 一致） |
| **引号** | 单引号全字面、双引号（仅 `$ \` \" \\` 转义）、`\` 转义、`$'…'` ANSI-C（`\n \t \r \a \b \f \v \e \\ \' \"`）、行续 |
| **分词与 glob** | 未引用展开按 IFS 切分、双引号不切、`"$@"` 逐元素保形、空引号参数保留（`f ""` 传 1 个空串）、glob `* ? [...]`（无匹配保字面、不匹配隐藏文件） |
| **`~` 展开** | `~` → `$HOME`、`~/x` |
| **大括号展开** | `{a,b}`（可嵌套、可与前后缀拼接、可连写做笛卡尔积）、`{1..3}`/`{3..1}`/`{01..03}`/`{1..10..3}`、`{a..e..2}`、字母与负数范围；引号内与 `\{` 转义不展开 |
| **内建命令** | `: true false echo printf cd pwd export unset set shift exit return read wait local break continue test [ kill command` |
| **`exec`** | `exec >f 2>&1`（无命令，**重定向持久生效**到脚本结束）、`exec <cmd> [args]`（执行该命令后不再继续，退出码取该命令）、裸 `exec` 无副作用；`-c`/`-l`/`-a name` 前缀被接受但语义简化 |
| **`test`/`[`** | 一元 `-z -n -e -a -f -d -s -r -w -x -L -h`、二元 `= == != < > -eq -ne -lt -le -gt -ge`、`!` 取反；整数比较接受前导 `+`/`-`，**按十进制**解释（`010`=10，`0x10` 报错），非数值诊断 `[: abc: integer expected`；`-r`/`-w`/`-x` 与 bash 同口径，按**当前身份**问内核（access 语义，见 §3.5） |
| **`printf`** | `%s %c %b %q %d %i %u %o %x %X %f %F %e %E %g %G`、宽度/左对齐/零填充/`+`/` `(空格)/`#`、精度（字符串截断、整数补零、浮点小数位）、格式复用、`-v var`（写变量而非输出，坏标识符按 bash 报 `not a valid identifier`）、`\n \t \r \\ \" \a \b \f \v \e \0NNN \xHH`；无效数字按 bash 打诊断并置退出码 1 |
| **`echo`** | `-n`、`-e`/`-E`；`-e` 下 `\c` 立即截断并抑制换行，支持 `\0NNN` 八进制、`\xHH`、`\uHHHH`、`\UHHHHHHHH` |
| **`cd`** | `cd`（回家）、`cd -`（并打印目标）、`-L`/`-P`、维护 `PWD`/`OLDPWD` |
| **`read`** | `-r`、`-u N`（从 fd N 读，坏 fd 按 bash 打 `read: N: invalid file descriptor`）、多变量切分（末变量吃剩余）、缺省 `REPLY`、EOF 返回 1、`while read` 惯用法 |
| **外部程序** | `$PATH` 查找、`argv[0]` 原样传递、cwd 与导出环境继承、退出码透传、信号退出复刻 `Killed  cmd` 文案、126/127 语义 |
| **进程替换** | POSIX：`<(...)` 与 `>(...)`。展开成一个**命名管道路径**（系统临时目录下 `vbash-ps-<pid>-<序号>`，0600，不参与 IFS 分词与 glob），内层命令在 goroutine 里读写它。可用：`diff <(a) <(b)`（多路并存到命令结束）、`wc -l < <(cmd)`、`while read …; do …; done < <(…)`（撑过整个循环体）、`echo hi > >(cat)`、`exec > >(tee log)`（内层活到脚本结束）、没人消费的 `echo <(cmd)`（立即返回）。**无命名管道的平台（Windows）在展开期报 `UnsupportedError`**；词内拼接（`x<(a)`）解析期报错，见 §3.3.2 |
| **错误口径** | 语法错误/命令不存在/`Is a directory`/heredoc 告警等 stderr **文案对齐 C locale 下的 bash**（`LANG=C`/`LC_ALL=C`，无 gettext 翻译）；shell 名前缀可注入。非 C locale 下 bash 会本地化，差异记录在 §3.3 |

### 3.2 明确不支持（报错，不回落）

| 构造 | 行为 |
|---|---|
| `case`/`esac` | `UnsupportedError`，退出码 2（P2 计划） |
| `[[ … ]]` | `UnsupportedError`，提示改用 `[ ]` |
| `(( … ))` 算术命令 | `UnsupportedError`，提示改用 `$(( … ))` |
| `\|&` | `UnsupportedError`，提示改用 `2>&1 \|` |
| `;&` / `;;&` | `UnsupportedError`（`case` 分支符） |
| `select` / `coproc` / `function` 关键字 | `UnsupportedError` |
| 数组 `a=(1 2)`、`${a[1]}` | 语法错误 / bad substitution |
| 嵌套超过 64 层（`$()` / `${}` / `$(( ))`） | `SyntaxError`，退出码 2（保护宿主不被撑爆内存） |
| 别名 `alias`、`source`/`.`、`eval`、`declare`、`type`、`trap`、`ulimit`、`umask`、`getopts`、`mapfile`、`jobs`/`fg`/`bg`/`disown` | 按普通命令处理 → `command not found`（退出码 127） |

### 3.3 与真 bash 的已知差异（不报错，但结果不同）

这些是**当前实现的行为**，不在基准覆盖内，写命令时要避开：

| 差异 | vbash | bash |
|---|---|---|
| 函数内对全局变量赋值 | 不回传（函数环境是克隆的）：`x=1; f(){ x=2; }; f` → `1` | 回传 → `2` |
| 函数内 `$0` | 函数名 | shell 名 |
| `set -x` | 被接受但不打印追踪 | 打印 `+ cmd` |
| `${V:?msg}` 失败 | 退出码 1、无 stderr | 退出码 127、stderr 打 `V: msg` |
| `[ … ]` 的 `( … )` 分组、`-a`/`-o` 逻辑连接 | 报错（`binary operator expected` / `too many arguments`） | 支持 |
| `[ f1 -nt f2 ]` 等文件比较 | 报错 | 支持 |
| `$RANDOM $SECONDS $LINENO` | 空 | 有值 |
| `$_` | 上一个命令名（实现细节，值可能不同） | 上一命令的末参数 |
| `$!`（末后台进程 pid） | 命令位 `&` 有值且完成后保留；**复合形态（`( ) &`/`{ } &`/函数 `&`/管道 `&`）不置 `$!`**（虚拟外壳无 pid，置空而非留旧值，避免 `kill $!` 误杀上一作业）；从未起过后台作业时为空，`set -u` 下报 unbound（同 bash） | 任何 `&` 都置真 pid |
| 后台命令的 stdin | 无 `<` 重定向时接 `/dev/null`（非交互 bash 语义），`<` 重定向生效 | 同 |
| `wait` 已完成作业 | 状态保留到被 `wait` 消费，与 bash 一致 | 同 |
| 内建/函数在 `&` 位 | 正常执行（虚拟子 shell）；纯内建后台（`export X=1 &`）不占 `$!` | 执行于子 shell，占 `$!` |
| 函数/复合命令后台化 | 跑在独立 goroutine 的隔离 env 上（bash 是子 shell 共享，`x=1 & echo $x` 时有偶然性），**赋值与 `cd` 不回流**属有意偏差 | 部分共享 |
| 作业控制（`jobs`/`fg`/`bg`/`disown`/`kill %N`） | 不实现（语料零使用）；`jobs` → `command not found`(127)、`kill %1` → 报 `arguments must be process or job IDs` | 支持 |
| 主动 `setsid` 逃逸 | **允许逃逸**，围栏收割时放行（设计取舍，见 §4） | 无此概念 |
| 外部命令的 fd 3+ | **解释器内部**（内建、`read -u N`、`<&N` 复制）完全生效，但 fd 3+ **不传给外部程序**（`sh -c 'echo x >&3' 3>f` 会失败）。首次遇到会打一条 `fd N: not passed to external commands` 提示，避免静默误判 | 支持 |
| 进程替换的路径形态 | `<系统临时目录>/vbash-ps-<pid>-<序号>`（真实存在的 FIFO；命令结束后即删除） | `/dev/fd/N`（bash 在无 `/dev/fd` 时才降级到 FIFO，名字是 `/tmp/sh-thd-*`） |
| 进程替换内层的收尾 | `>(...)` 收摊会等内层退出（最多 0.5s，等不到就取消）；`<(...)` 直接取消 + 删名字 | bash 不等待进程替换的子进程，内层可能在本条命令结束后继续跑 |
| 已关闭的 stdin 传给外部程序 | `exec 0<&-` 后外部程序读到的是空输入（EOF）而非 `Bad file descriptor` | 子进程继承到已关闭 fd 0，读即报错 |
| `command -V` 查函数 | 只报 `f is a function` | 除该行外还格式化打印函数体（`FuncDef` 只存 AST 不存源码，做函数体打印需 AST pretty-printer，收益不足；`-v` 两家一致） |
| `command -V`/`-v` 的 PATH 命中路径 | 每次都新鲜查找 | 读 shell 的 hash 表：程序被删/移走后仍报**陈旧**路径直到 `hash -r`（vbash 不复刻这个实现细节） |
| `command -p` 用的默认 PATH | `plat.DefaultPath`（posix 为 `/usr/local/bin:/usr/bin:/bin`） | 读 `getconf PATH`（本机为 `/bin:/usr/bin`），故同一程序可能解析出不同绝对路径 |
| `command -v` 的 shell 名前缀诊断 | `<ShellName>: line N: command: X: not found` | 前缀为调用时的 `$0`，两者形态可能不同（`/bin/bash` vs `bash`） |
| `time` 的 `user`/`sys`（含 `%P`） | 进程级 rusage（self + children）差值：vbash 自身（Go 运行时）开销计入；由 Handler 承载、未起真子进程的外部命令不计入，故数值与 bash 不同（`time true` 的 `%P` 可达几十） | 真实子进程的 CPU 时间 |
| Windows 上的 `user`/`sys` | 记 0（无 rusage），`real` 正常 | 有值 |
| `!` 的重复与孤立 | 只识别一次：`! ! cmd`、`time ! ! cmd` 的第二个 `!` 按命令名处理（127）；孤立 `!`（`!;`）报语法错误，而 `time !;` 正常（取反的空管道，rc=1） | `!` 可重复（逐个取反）；孤立 `!` 是取反的空管道（rc=1） |
| 未闭合构造的诊断文案 | `` syntax error near unexpected token `$( 未闭合' ``（`$(`/`${`/`<(`/反引号同一形态，退出码 2、零执行） | `unexpected EOF while looking for matching …`（退出码 2、零执行） |
| stderr 诊断文案 | 一律英文 + `line N`（`bash: line 1: f: No such file or directory`），不随 locale 变化 | 跟随 locale：本机 `LANG=zh_CN.UTF-8` 下为 `bash: 行 1: f: 没有那个文件或目录`；`LANG=C` 下与 vbash 同为英文 + `line N`。**只影响回显文案与 golden 录制口径，不影响语义、退出码与诊断触发条件** |

### 3.3.1 heredoc 体内 `$*` 与 `$@` 同现

真 bash 有一条未文档化的怪癖：未引用的 heredoc 体内**只要出现 `$@`**，同一体内所有 `$*` 都改按空格连接
（`IFS=,` 时 `[$*][$@]` → `[a b c][a b c]`，单独 `[$*]` 才是 `[a,b,c]`）。

vbash **不复刻**这条：`$*` 一律按 IFS 首字符、`$@` 一律按空格。基准 `T3h/027` 按此口径录制
（把两种形态分到两个 heredoc 里回避歧义）。真实语料里同现次数为 0，收益不足以换来实现复杂度。

### 3.3.2 解析期报错（有意偏离 bash）

bash 对**算术语法错误**（`echo $((1+))`）、**`${…}` 坏替换**、**反引号体内的语法错误与坏替换**
这类问题是**运行期**报错——前面的命令已经执行完了。vbash 一律在**解析期**报错：`RunScript` 先整份
解析，失败即退出码 2，**一行都不执行**。

理由：vbash 默认在 agent 回合内执行命令，「执行了一半才失败」会让 agent 去猜哪些副作用
已生效；解析期报错保证零副作用、可安全重试。代价是与 bash 的报错时机不同，脚本不能依赖
「先执行、后报错」的顺序。

另有一条**专属**的解析期报错：**进程替换只能作为独立单词**。bash 允许词内拼接
（`--file=<(gen)` → `--file=/dev/fd/63`、`x<(gen)` → `x/dev/fd/63`），vbash 对
`x<(a)` / `<(a)x` / `x=<(a)` 一律报 `SyntaxError`（退出码 2，零执行）。理由是拼接要求
`<`/`>` 不再是词法层的元字符，会推翻整个单词边界假设；而**静默拆成两个参数**
（`echo x<(a)` 变 `x /tmp/vbash-ps-…`）比报错危险得多。接 `--flag=` 的写法改用变量：
`f=<(gen); cmd --file=$f`。

### 3.4 嵌套深度与规模上限

四处嵌套/递归受 `maxNestDepth = 64` 限制，超过即报错（不静默降级）：

| 构造 | 上限 | 超限表现 |
|---|---|---|
| 命令替换 `$( … )` | 64 层 | 解析期语法错误（`parser.go`） |
| 参数展开 `${x:-…}` | 64 层 | 展开期错误（`expand.go`） |
| 算术 `$(( … ))` | 64 层 | 词法期语法错误（`lexer.go`） |
| 大括号展开 `{a,{a,…}}` | 64 层 | 展开期错误（`vbash/brace.go`） |

```
$ vbashrun -c 'echo $($($(...)))'   # 超过 64 层
/bin/bash: -c: line 1: syntax error near unexpected token `$('
```

大括号展开另有**字段数**上限 `maxBraceFields = 16384`（按一次词列表展开累积，不是每词各自计）。
`{a,b}` 连写 n 组产生 2ⁿ 个字段、`{1..N}` 产生 N 个，是命令行里唯一的指数级放大点：
不加限制时 66 字节的 `{a,b}`×22 就能吃掉几 GB。超限报「大括号展开字段过多」，不再静默膨胀。

shell 函数调用深度上限 `maxFuncDepth = 512`，超限打
`f: maximum function nesting level exceeded (512)` 并让**该次调用**返回 1，
脚本继续执行（同 bash `FUNCNEST` 的语义，不终止整个脚本）。子 shell 与管道分支继承当前深度——
它们是同一个 goroutine 里的同步递归，不继承就等于绕过了上限。

这些上限都是**安全阀**，不是兼容性缺口：无上限时 lexer 会逐层复制内层文本（O(n²)）、
函数递归几十万层才栈溢出，深层/大输入能把宿主进程撑到内核 OOM killer 出手——`recover()`
拦不住 OOM，只能靠提前拒绝。真实脚本实测远低于 10 层嵌套、字段数在数十量级、
函数递归深度个位数，余量充足。

### 3.5 跨平台行为（Windows 侧未真机验证）

内部只用一个路径表示：**POSIX `/`**。同一条命令在三平台按同一套规则解析，差异都在边界吸收：

| 写法 | 行为 |
|---|---|
| `/c/Users/x` | Windows 上映射到 `C:\Users\x`；Linux/macOS 上就是 `/c/Users/x`（不特殊对待） |
| `C:/Users/x`、`C:\Users\x` | 仅 Windows 上识别为盘符并归一为 `/c/Users/x`；`\` 在 bash 里本是转义符，所以实际书写请用 `/` |
| `cd d/x`（相对盘符） | 仅 Windows、且 `D:\` 真实存在时归一为 `/d/x`；否则仍按相对目录处理 |
| `\\server\share` | 仅 Windows：UNC 路径，原样保留 |
| `$PATH` | 三平台都是 `:` 分隔（Windows 上 `;` 分隔在内部被归一）；外部程序拿到的仍是宿主形式 |
| `~/x` | 用注入的 `Home`（`tools/shell.Config.Home`），不读环境变量 |
| `/dev/null` | 三平台都识别；Windows 另认 `nul`（不区分大小写） |
| `-x` / 命令查找 | POSIX 用 `access(X_OK)`（含属主/属组/root 特例）；Windows 看后缀是否在 `.exe .cmd .bat .com` 内（类似 `PATHEXT`） |
| glob 匹配 | POSIX 大小写敏感；Windows 折成小写（保持宿主行为） |
| 被信号杀 | POSIX `128+signum`；Windows 取退出码低 8 位，Ctrl-C（`0xC000013A`）记 130 |

### 3.5.1 文件权限判定（`-r` / `-w` / `-x` / 命令查找）

POSIX 上四者都走 `access(2)`，与 bash 的 `test -r/-w/-x` 同口径：算上属主、属组、补充组、
root 特例（mode 无位也能读写）与只读文件系统，而不只是看 mode 里有没有那一位。
早先只看 mode 位，`[ -w /usr/local/bin ]`（root 所有 0755）会被判成可写——调用者是普通用户时实际写不进去。

**性能口径**：`mode` 位保留为**否决快路径**——非 root 时连该类权限位都没有就一定没有该权限，
此时零系统调用（实测 72 ns/op）；只有 mode 说「可能可以」时才问一次内核（ext4 上 521 ns/op）。
换机器绝对值会差数倍（N100 上 196 / 700 ns/op），量级关系不变。
这一层不是过度设计：DrvFs（WSL 的 `/mnt/c`）上一次 `access` 约 0.7 ms，无谓地问会成倍放大。
root 不看否决位，一律交给 `access`。

两条既有边界（本次未改）：`[ -x <目录> ]` 仍为假（bash 为真，vbash 把目录排除在「可执行」外）；
Windows 的 `-w`/`-r` 仍按 mode 位判（Go 在 Windows 上把只读属性映射为 `0444`、否则 `0666`）：
`-w` 与只读属性一致，`-r` 则对普通文件恒为真——此前是 `os.Open` 实试。
`-r` 不再 `os.Open`，因此对 FIFO/字符设备不会阻塞打开。

宿主 shell 是 pwsh/cmd 时也**允许**开启 vbash——这正是 Windows 上的目标场景，命令仍按 bash 语法书写。
`interactive: true` 同样由解释器承担，**不回落宿主 shell**，见下节。

### 3.6 interactive：解释器自己拿终端

`interactive: true` 只改变「终端从哪来」，不改变「命令由谁执行」——命令照旧进解释器，
否则 `shell: vbash` 就暗中依赖了它刻意要脱离的系统 shell（跨平台归一会当场失效）。

| 平台 | 借出的终端 | 解释器 stdio | 外部命令能否拿控制终端 |
|---|---|---|---|
| Linux | pty（`LendFull` 走 pty 泵） | stdin/stdout/stderr 全是 pty slave，输出实时上屏并进工具结果 | 能：外部命令由**独立会话宿主**承载，宿主是会话首进程、持有这台 pts，各命令只建自己的进程组 |
| macOS | 同 Linux | 同上 | 同上（`make cross` 仅保证编译通过，未真机验证） |
| Windows | `CONIN$` 直通 | 只有 stdin 是终端，输出仍走结果管道 | 无 `/dev/tty` 概念 |

关键语义（2026-11-10 改口径：会话只建立一次；2026-12-08 改：每个作业一个进程组）：

- **会话宿主**：借出 pty 后，调用方用**当前可执行文件**自举一个 `setsid`+`TIOCSCTTY` 的会话首进程，
  由它持有这台 pts 并 fork 每条外部命令、按作业管进程组与前台组。解释器自己不能 `setsid`
  （会脱离 REPL 的终端），而让每条命令各自 `setsid` 会让并发存活的管道各段互相抢一个 pts
  （第二段 `EPERM`，表现为 `echo x | cat | cat` 报 `Permission denied`）。调用方二进制因此必须在入口
  调用 `shell.RunSessionHostIfRequested()`，漏接即 `interactive` 一律失败。
- **每个作业（一条管道）一个进程组**（2026-12-08）：同一条管道各段共用一个进程组，作业运行期
  该组就是终端前台组，宿主自己不在其中（与真实 bash 实测一致）。组长由宿主按到达顺序选，
  前台组不回收。此前每条命令各自建组、各自 `tcsetpgrp`，一台 tty 只有一个前台组，管道各段
  并发启动时谁最后启动谁赢——非末段的 `sudo`/`ssh`/`gpg` 于是落在后台组读 `/dev/tty`，
  继承来的 `SIGTTIN` 忽略让读立刻 `EIO`，提示原地重打刷屏、按键永不消费。宿主因此还要把
  `SIGTTIN` 恢复默认处置（`ctty.DefaultTTIN`），窗口期被停住的段成为前台组后由 `SIGCONT` 唤醒。
- **前台标记由解释器给出**：`vbash.CmdState{Background, InPipeline}` 随 `ConfigureCmd` 传递给实现方，
  控制终端经**额外 fd**（子进程 `fd 3`，`Ctty` 指向它）交付。判据因此与「子进程 stdin 是什么」彻底
  解耦——早先拿 stdin 形态当判据，把 `sudo ... < /dev/null`、`cmd | sudo ...` 这类显式重定向 stdin
  的前台命令误判成后台，它们进新会话却拿不到 ctty，`sudo` 报「读取密码需要一个终端」。
- **后台作业同样能打开 `/dev/tty`**：这是真实 bash 的行为，差别的表现是读终端会被 `SIGTTIN` 停住，
  而不是打不开（`TestVbashHostBackgroundReadStops`）。注意**简单命令的 `&`**（`vbash` 的
  `startAsync`）由调用方进程直接起、不经宿主，继承的是调用方的信号处置；只有后台管道 /
  复合命令 / 函数 / 内建才走宿主这条路。
- **内存形态的 stdio 由父进程桥接**：`< /dev/null` 的空读取器、heredoc 字符串、捕获 buffer 都不是
  fd，父进程建临时管道搬运——宿主协议只认 fd 编号（经 `/proc/<ppid>/fd/<n>` 打开）。
- **`GPG_TTY`/`SSH_TTY` 指向借出的设备**：gpg、ssh 否则会去问 agent 要终端或读到一个已失效的旧值。
- **借不到终端时不回落系统 shell**：vbash 路径退化为「不接真实终端」（输出只进工具结果，外部命令
  仍由会话宿主持有虚拟 pty）；真实 shell 路径则报 `interactive 不支持（无法借出终端）`。两条路都不
  静默改走系统 shell。
- **`read` 不预读 fd 0**：解释器的 `read` 逐字节读，绝不套 `bufio`。否则 `read x; head -1` 会把
  后一条命令的输入吞进缓冲区；更糟的是 fd 0 被换成非 `*os.File` 后，`os/exec` 会改用管道拷贝，
  而终端不会 EOF，`read x; some-cmd` 当场双向卡死。

## 4 语义细节速查

- **`set -e` 三条例外**（与 bash 一致，逐条核对过）：条件上下文（`if`/`while`/`until` 的条件）不触发；
  `||` 链尾失败不触发；`&&` 链因短路没执行到末段时不触发。函数内失败会传导到调用方。
- **重定向保序**：`cmd 2>&1 >f` 把 stderr 留在原处、stdout 进 `f`；`cmd >f 2>&1` 两者都进 `f`。
- **heredoc 展开**：终止符被引号/反斜杠引用则体内不展开（`$`、反引号保持字面）。
- **`( )` vs `{ ; }`**：子 shell 克隆环境（`cd`、变量都不回传），花括号共享——`{` 后必须跟空格、`}` 前必须有 `;` 或换行。
- **函数环境**：调用时切克隆环境（`local` 生效、位置参数换成实参），这也是 §3.3 第一条「全局赋值不回传」的来源。
- **退出码**：`exit 300` → 44、`exit -1` → 255、`exit -300` → 212（统一按 `& 0xff` 取模，与 bash 一致）；
  外部命令被信号杀 → `128+signum`。参数语义同 bash：`exit abc` 打 `numeric argument required` 并**继续执行**
  （状态 2），`exit 1 2` 打 `too many arguments` 并**终止**（状态 1）。
- **`set -u`**：未绑定变量打 `<shell>: line N: NAME: unbound variable` 并以 127 退出
  （`$VAR` 与 `${VAR}` 一致；特殊参数名按 bash 口径，`$!` 报 `$!`、`${!}` 报 `!`、`$9` 报 `$9`、`${9}` 报 `9`）；
  `${NAME:-x}`/`${NAME-x}` 等带默认值的形态不受影响。
- **`kill` 内建安全阀**：`$$` 取宿主进程 pid（非 0），但 `kill` 对 `pid <= 0`（含 `kill 0` 进程组、
  `kill -1` 全体）与宿主自身 pid **一律拒绝**（`Operation not permitted`，退出码 1），
  只有 `-0` 探测自身是允许的。`kill -l` 走内部信号表，不触碰任何进程。
- **后台 `&` 真异步**：`sleep 2 & echo done` 立即返回、`for i in 1 2 3; do sleep 1 & done; wait`
  并行约 1s（同步实现时代为 3s）。命令位 `&` 起真进程，`( cmd & )`、管道内、循环内、函数内同样生效。
  附带的 bash 语义全部对齐：`$!` 为最近后台 pid、`wait`/`wait PID` 返回作业状态、
  `set -e` 下后台失败不触发退出；后台命令的**赋值前缀与 `cd` 不回流**父 shell（`x=2 & echo $x` → 原值）。
- **后台作业只跟随调用方主进程生命周期**（见 §4 进程围栏）：单轮 `RunScript` 结束后后台进程继续存活，
  直到调用方显式 `Fence.Reap()`（主进程退出路径）才被统一收割；`CancelCmd`/ctx 取消不影响已起的后台作业。

### 4.1 进程围栏（禁止污染宿主）

目标：**后台进程只跟随调用方主进程生命周期，退出时保底拦截，防止污染宿主**。

| 要素 | 做法 |
|---|---|
| 收容 | 调用方在主进程启动时 `vbash.EnableSubreaper()`（Linux 置 `PR_SET_CHILD_SUBREAPER`，零权限；darwin 不支持，退化） |
| 登记 | **只登记 `&` 分支起的进程**（pid + starttime），跨轮保留；不靠扫描全表猜归属 |
| 管理范围 | 管理范围即登记范围（`&` 分支及其子孙）；前台命令不进围栏（生命周期归 `CancelCmd`/ctx 超时），其残留的子孙也不收 |
| 收割时机 | **只在调用方主进程退出时** `Fence.Reap()`；单轮 `RunScript` 结束**不收割**（跨轮存活是需求） |
| 放行判据 | 后台根的 `sid != 主进程 sid` → 整棵会话树放行（**主动 `setsid`/double-fork 视为有意逃逸，一律放行**，设计决策）；linux 上另以 starttime 防 pid 复用 |
| 收割方式 | 以登记的后台项为根：进程表收集子孙 → 过滤 `sid == 主 sid` → 按进程组去重后 `kill(-pgid, SIGKILL)`；根已退出的也照杀其进程组（覆盖 `sh -c 'x &'` 留下的同组孤儿）；宽限 2s 后清僵尸 |
| 僵尸回收 | subreaper 收来的子进程必须 `Wait4(-1, WNOHANG)` 循环回收，否则永久 `state=Z` |
| 接线 | 调用方构造 `Fence` 后经 `tools.ShellConfig.Fence`（或 `vbash.Config.Fence`）传入；现行接入由 `tools.ShellRuntime` 统一负责；`EnableSubreaper` 与退出路径的 `Reap` 由调用方主进程负责。**退出路径必须覆盖「函数返回」而非只有 `os.Exit` 分支**——tanya 首轮接线只挂在 `exitNow` 上，`ask`/REPL 正常结束走的是 `main` 直接 `return`，`Reap` 从未执行（实测 `sleep 240 &` 端口残留），改为构造 `Fence` 处 `defer fence.Reap()` 后收效 |

**已知边界**（除注明外都是"漏收"方向，不会误杀）：

- **darwin 没有 `/proc`**：子孙收集与 starttime 防复用不可用，退化为「根级 `getsid` 判放行 + 杀根进程组」；
  自立进程组且不 setsid 的孙进程可能漏收，根 pid 被复用的小概率窗口无法排除
- 进程在**退出收割之后**才 `setsid` 的，围栏覆盖不到（收割是快照式，不是持续监控）
- `env -i cmd` / 显式覆盖环境后起的进程，若改用 token 归属则不可见（当前实现用围栏登记表，不受此影响）
- `sudo` 等提权后的进程不属于本围栏职责

**并发写**：后台作业与前台命令可能同时写 `Stdout`/`Stderr`。库用 `vbash.NewSyncWriter(w)` 串行化
（锁按 writer 实例，Out/Err 各包一层即互不干扰）；不经包装时**调用方 writer 必须并发安全**。

## 5 基准成绩

`make vbash-self`（适配器 `vbash/testdata/cmd/vbashrun` 模拟 `/bin/bash -c`）：

| 层 | 内容 | 结果 | 门槛 |
|---|---|---|---|
| T0 | 单命令 + 参数 | 全绿 | 100% |
| T1 | 管道/串联/重定向/退出码/`cd` | 全绿 | 100% |
| T2 | 变量/命令替换/参数展开/分词/大括号/printf/赋值前缀/nounset | 全绿 | 95% |
| T3h | heredoc | 全绿 | 90% |
| T3c | 控制流/函数/分组 | 全绿 | 门槛见 `Makefile` 的 `--min-rates` |
| C | 真实语料高频形态 | 全绿 | 100% |
| X | 边界鲁棒性 | 全绿 | 100% |

用例数随 `cases/*.case` 增减，本表只记「门槛 + 是否达标」，不记条数；跑 `make vbash-self` 看当前成绩。
用例取自真实会话语料、golden 由真 bash 录制（`docs/vbash-bench.md`）。

### 5.1 解析性能

命令替换的解析开销随**嵌套层数**线性增长：每一层都要重新 lex 内层整段文本。
深度上限（64 层）把最坏情况封住了，实际表现（400KB body，取多次最快值）：

| 嵌套层数 | 解析耗时 |
|---|---|
| 1 | 12ms |
| 8 | 47ms |
| 16 | 83ms |
| 64（上限） | 296ms |

真实命令（无深层嵌套）在微秒级：`echo hi` 2µs、`ls -la \| grep go \| head -5` 5µs、
`for i in 1 2 3; do echo $i; done` 7µs。

`wordBuilder` 的字面量累积曾是 O(n²)（逐字符 `Text += s`），已改为 builder 缓冲，
50KB body 单层从 328ms 降至 1.8ms。**若后续改动内部表示，务必用这个口径复核**。

### 5.2 真实语料差分的数据来源与审计（2026-11-05 补记）

除 §5 的录制基准外，另有一轮**真实语料差分**：从调用方会话记录（含归档卷）抽取
约 2 万条历史 `run_shell` 命令，逐条交给 `vbash.Parse` 与真 `bash -n` 比对，
并对其中 400 条做 vbash 与 bash 的行为差分。**该轮的过滤审计不充分，结论可用、方法不可复用**：

| 问题 | 说明 |
|---|---|
| 只按首词白名单判只读 | `sed`/`sort`/`find`/`date`/`awk` 都可能带写标志（`-i`/`-o`/`-delete`/`-s`/`print >`），首词白名单拦不住 |
| 把子进程 `cwd` 当沙盒 | 命令内部可 `cd` 到沙盒之外，`exec.Cmd.Dir` 对脚本内的 `cd` 没有约束力 |
| 未限制访问范围 | 只读遍历可触达可移动介质与整机路径，既是挂起风险，也让无关的路径信息进入上下文 |

**事后复核结果（无实际损害）**：各仓库工作树 `git status` 干净；家目录与文件系统根在时间窗内无新增项；
越界写入的目标父目录本就不存在（写入失败、未创建）；沙盒目录之外无写入目标
（全部 `2>` 重定向指向 `/dev/null`，命令替换与嵌套 `sh -c` 内零写动作）。

**该轮结论的可用性**：解析层通过率与各构造命中数是**纯静态统计**，不受影响；
行为差异项（多段 glob 不展开、`$$`/`$!` 取值、函数内全局赋值不回传、`pipefail` 被忽略等）
另有一组 90 条自建沙盒用例独立复现，结论成立。

**复跑这类差分时必须遵守**（已写入 `AGENTS.md`）：在容器 / mount namespace / 只读 bind mount 内执行；
或退一步只跑不触达文件系统的纯内建用例。**不得以「子进程 cwd 指向临时目录」代替隔离**。

## 6 代码地图

| 文件 | 职责 |
|---|---|
| `lexer.go` `token.go` | 词法：引号状态机、操作符、heredoc 配对、`$'…'` |
| `parser.go` `parser_control.go` `ast.go` | 递归下降：list / and-or / pipeline / command / 复合命令 / 重定向挂载 |
| `env.go` `expand.go` `arith.go` `glob.go` `match.go` | 变量表与环境克隆、参数展开、算术求值、glob |
| `runner.go` `runner_control.go` `runner_group.go` `exec.go` `redirect.go` | 执行：列表/管道/复合命令/函数/分组/重定向/外部透传 |
| `builtin.go` `test.go` `strconv.go` `exec_builtin.go` | 内建命令、`test` 运算、数字格式化、`exec` 持久重定向 |
| `errexit.go` | `set -e` 判定 |
| `timefmt.go` `timeusage_posix.go` `timeusage_windows.go` | `time` 计时：格式串解析与 `mkfmt` 移植、rusage 快照差值（Windows 记 0） |
| `diag.go` `errors.go` | bash 对齐的诊断文案、`UnsupportedError`/`SyntaxError`/`RuntimeError`/`ExitRequest` |
| `brace.go` | 大括号展开：字符级摊平后找括号对，嵌套/序列/步长/前导零 |
| `printf.go` | `printf` 格式化：浮点/整数/字符串动词、标志位、精度、无效数字诊断 |
| `platform.go` `platform_posix.go` `platform_{linux,darwin,windows}.go` `platform_stub.go` | 平台差异表：路径与盘符归一、`PATH` 分隔、可执行判定、`/dev/null`、信号名与退出码 |

入口三个：`Parse(src) (*List, error)`、`RunScript(ctx, src, cfg) (int, error)`、
`Run(ctx, src, cfg) (ExecResult, error)`。`Config` 里 `Dir`/`Home`/`Env`/`Args`/`Arg0`/
`Stdout`/`Stderr`/`Stdin`/`ShellName` 全部注入，另可注入 `Handler`（接管外部命令）与
`ConfigureCmd`/`CancelCmd`（进程组与树杀策略）。

配套文件：`parser_control.go` 复合命令语法、`runner_control.go` 复合命令执行、
`runner_group.go` 子 shell/分组/函数、`heredoc_warn.go` 未闭合告警、`fuzz_test.go` 随机片段不 panic、
`corpus_test.go` 全量语料回归、`testdata/cmd/vbashrun` 基准适配器。

## 7 什么场景可以放心用

- **模型生成的一般 shell 命令**：读写文件、grep/sed/awk 管道、`for` 循环、`if` 判断、函数封装、
  heredoc 写文件、命令替换、变量与参数展开——这些是语料里 90% 以上的形态，全部覆盖且绑基准。
- **需要跨平台一致的脚本片段**：语法层三平台统一（外部程序本身的行为差异仍在）。
- **需要确定性诊断的场景**：错误文案与退出码对齐 bash，不支持的构造立即报错并带位置。

**暂时不要依赖**：数组、`case`、`[[ ]]`、作业控制（`jobs`/`fg`/`bg`/`kill %N`）、函数内改写全局变量。这些要么报错（好排查），要么行为与 bash 不同（§3.3，需避开）。
