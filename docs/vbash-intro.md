# vbash：进程内 bash 子集解释器

> 归属（2026-12-09）：本文是 vbash 的**入门介绍**——它是什么、为什么需要、怎么接入、
> 能力边界在哪、出问题看哪篇文档。能力口径以 `docs/vbash-capability.md` 为准，
> 范围与决策见 `docs/vbash-plan.md`，实施偏差见 `docs/vbash-impl.md`，回归基准见
> `docs/vbash-bench.md`，语料依据见 `docs/vbash.md`。

## 1 一句话定位

`vbash` 是一个**跨平台的 bash 子集解释器**：同一段命令在 Linux、macOS、Windows 上
按同一套语法解析与执行，尽量得到一致的结果。

- 支持的构造在**调用方进程内**解释（词法、展开、内建、管道、重定向、复合命令）；
- 首词不是内建的外部程序（`git`/`go`/`python3`/`adb`…）仍**透传宿主**执行；
- 不支持的构造**明确报错**（带构造名与位置），不静默回落系统 shell。

它不是 bash 的完整实现，也不是 coreutils 的复刻，更不是性能优化项目
（实测 `bash -c` 基线约 1.7–3.9 ms/次，vbash 纯内建可省进程，但外部程序仍要 `exec`）。

## 2 为什么需要

`run_shell` 原本把命令交给宿主真实 shell。跨平台时这条路径的语义并不一致：

| 宿主 | 断点 |
|---|---|
| Linux/macOS `bash -c` | 与目标语法一致 |
| Windows `pwsh` | 管道传对象而非文本；`\` 是路径分隔符；`$VAR` 语义不同；`&&` 需 PowerShell 7+ |
| Windows `cmd` | 管道/引号/变量展开规则都不同 |

后果是系统提示必须教模型「在哪个平台写哪种命令」，同一件事要维护两套写法。
vbash 把语法层收敛到一份 bash 子集：**模型只学一种写法，平台差异由解释器吸收**。

语料分析（505 个会话 / 35062 次真实 `run_shell` 调用）给出的边界：

| 结论 | 数值 |
|---|---|
| 只用到「切分 + 执行 + 传退出码」的命令 | T0+T1 = 67.5% |
| 复杂度主要来自 heredoc（而非控制流） | 26.3% 的命令含 heredoc；控制流关键字合计 <6% |
| 引号状态机是刚性要求 | 23.9% 的命令在引号内含 `;`、`&` 或换行，盲切必错 |
| 真实语法错误率 | <0.1% |

完整分层与统计口径见 `docs/vbash.md`。

## 3 边界：虚拟解释器，不虚拟外部程序

| 做 | 不做 |
|---|---|
| bash 子集语法：引号、管道、重定向、heredoc、参数/算术/命令替换、glob、大括号展开 | 复刻 `sed`/`grep`/`awk` 的内部方言 |
| bash 内建：`cd`/`echo`/`printf`/`read`/`set`/`test`/`exec`/`command` 等 | 作业控制：`jobs`/`fg`/`bg`/`disown`/`kill %N` |
| 外部程序透传、退出码、信号退出映射 | PowerShell / cmd 语法解析或翻译 |
| 跨平台路径、盘符、`PATH` 分隔、`/dev/null`、编码归一 | 为性能而内建 coreutils |

这条边界的直接结果是：外部程序的行为仍取决于用户系统上那个程序；vbash 只保证
**调用约定与脚本语义**在三平台一致。真实语料里构建/系统/网络三类命令合计约 19%，
一律透传，不做模拟。

## 4 怎么启用

### 4.1 开关就是 `shell` 的取值

没有独立的 `vbash: true` 开关：`vbash` 与 `bash`/`zsh`/`pwsh` 是同一层级的选择，
由调用方配置注入。

| 层 | 写法 | 行为 |
|---|---|---|
| `tools/shell.Config` | `Override: "vbash"` | 进程内解释器；不查 `PATH`，不要求磁盘上存在该文件 |
| `tools/shell.Config` | `Override: ""` | 按平台探测真实 shell（历史行为） |
| `tools/shell.Config` | `Override: "bash"` 等 | 仍起真实 shell 子进程 |
| 判断入口 | `shell.IsBuiltin(name)` | 大小写/首尾空白不敏感，供调用方判断是否接线围栏等 |
| 旁路执行 | `shell.Resolve("vbash")` + `Invocation.Run` | 同样进解释器；解析与执行错误保留，脚本非零状态可通过错误的 `ExitCode()` 读取 |

库内**不设默认值**。当前两个前台的取值：

- `tanya`：配置默认 `shell: vbash`（`tanya/config/config.go` 的 `DefaultShell`）；
- `ivan`：由环境变量 `IVAN_SHELL` 指定，未设时按平台探测。

### 4.2 最小装配

```go
tool, err := shell.New(shell.Config{
	Override:  "vbash",          // 与 "bash"/"zsh" 同级
	LookPath:  exec.LookPath,
	Home:      home,             // ~ 展开
	Workspace: func() string { return cwd },
	Console:   console,          // 无终端场景可不注入
	Environ:   os.Environ,       // vbash 必填：解释器不读 os.Environ
})
```

`Environ` 缺失时 `New` 直接报错，不会退化成「外部命令没有环境变量」的半可用状态。
需要完整接入仪式（Resolve、进程围栏、旁路执行、引号、环境段、退出收割）时用
`tools.NewShellRuntime`，再把 `rt.Config()` 交给 `tools.Standard`；细节见
`docs/shell-tool.md` §17。

### 4.3 interactive

`interactive: true` 仍由解释器执行，**不回落宿主 shell**。前台外部命令交给
**独立会话宿主**进程承载：POSIX 上宿主自建虚拟 pty、自任会话首进程，命令因此仍能
打开 `/dev/tty` 应答 `sudo`/`ssh`/`gpg`；Windows 没有 `/dev/tty` 概念，退化为进程组
加 `taskkill /T` 树杀。`interactive` 只决定虚拟 tty 是否与真实终端双向泵接。
后台外部命令不进入本轮宿主，可以跨轮运行，默认 stdin 为空，详见 `docs/shell-tool.md` §17.2。

调用方入口必须调 `shell.RunSessionHostIfRequested()`，漏接会在本轮开始时报告宿主自举失败。
借不到终端时，vbash 路径退化为「输出只进工具结果」，不静默改走系统 shell；
真实 shell 路径则明确报错 `interactive 不支持（无法借出终端）`。

## 5 架构

```
源码
  → lexer/token      词法：引号状态机、操作符、heredoc 配对、$'…'
  → parser/ast       递归下降：list / and-or / pipeline / command / 复合命令 / 重定向挂载
                     解析一次到底：$()/${…}/$(( ))/heredoc 体都在 Parse 期解析
  → runner           执行：列表、管道、复合命令、函数、分组、子 shell
      ├─ expand      变量/参数/算术/命令替换/进程替换/分词/glob/大括号
      ├─ redirect    fd 语义、保序、noclobber、here-string、持久重定向
      ├─ builtin     cd/echo/printf/read/set/test/exec/command …
      └─ exec        外部程序：本地启动或交给 Handler（tools/shell 的前台走会话宿主）
  → platform         路径与盘符归一、PATH 分隔、可执行判定、/dev/null、信号名与退出码
```

关键不变量：**解析器是源码的唯一入口**。执行期不再解析源码（包括 heredoc 体、
`${…}` 操作数与算术表达式），因此语法错误一律在 `Parse`/`RunScript` 开头暴露，
不会「脚本执行到一半才炸」。四条不变量与实施背景见 `docs/vbash-impl.md` S10。

## 6 公开 API

```go
// 只要 AST 或做语法检查
list, err := vbash.Parse(src)

// 执行脚本，拿退出码（stderr/stdout 由 Config 注入的 writer 接收）
code, err := vbash.RunScript(ctx, src, vbash.Config{
	Dir:       cwd,
	Home:      home,
	Env:       os.Environ(),
	Arg0:      "bash",
	Stdout:    os.Stdout,
	Stderr:    os.Stderr,
	Stdin:     os.Stdin,
	ShellName: "bash",
	Handler:   handler,      // 接管外部程序；nil 时用默认 exec
	Fence:     fence,        // 后台作业围栏；可 nil
})

// 需要把 stdout/stderr 收成字符串时
res, err := vbash.Run(ctx, src, cfg)
```

`Config` 的目录、HOME、环境、参数、stdio、shell 名全部注入，但库不读环境变量；
`Handler`、`ConfigureCmd`、`CancelCmd` 把「外部命令怎么起、进程组怎么建、超时怎么杀」
留给调用方，因此 `vbash` 本身不预设平台策略。并发写同一 writer 时用
`vbash.NewSyncWriter` 包一层，或由调用方保证 writer 并发安全。

## 7 能力概览

完整清单以 `docs/vbash-capability.md` 为准，这里只给轮廓。

**已支持**（均绑基准）：

- 列表与连接 `;` `&&` `||` `!`、管道、`&` 真异步、`wait`/`$!`；
- `for`/`while`/`until`/`if`-`elif`-`else`、函数与 `local`、`( )` 子 shell、`{ ; }` 分组；
- 重定向全家族：`>` `>>` `<` `n>` `2>&1` `&>` `>|` `<>` `<&` `>&`、fd 复制/关闭、
  here-string `<<<`、heredoc（含 `<<-`、引号化、多终止符）；
- 参数展开 `${…}` 常用形态、算术 `$(( ))`、命令替换 `$( )` 与反引号、进程替换 `<()`/`>()`（无 FIFO 的平台报错）；
- glob、`~`、大括号展开、引号与 `$'…'`；
- 内建 `cd pwd echo printf test [ true false : exit return export unset set shift read wait local break continue kill command exec`；
- `time` 关键字、`set -e`/`-u`/`-o pipefail`/`-C`。

**明确不支持**（报错，退出码 2 或 127，不回落）：`case`、`[[ ]]`、`(( ))` 语句、
数组、`|&`、`select`/`coproc`、`eval`/`trap`/`source`/`alias`/`declare` 等；
作业控制整体不做。

**与真 bash 的已知差异**（不报错但结果不同）：函数内对全局赋值不回传、
`set -x` 不打印追踪、`${V:?}` 的退出码、fd 3+ 不传给外部程序、`$RANDOM`/`$SECONDS`
为空、进程替换路径形态等。写脚本时按 `docs/vbash-capability.md` §3.3 避开。

## 8 失败与安全

| 机制 | 行为 |
|---|---|
| 不支持的构造 | `UnsupportedError`，带构造名/位置/替代写法；整份命令不执行 |
| 语法错误 | `SyntaxError`，退出码 2；`RunScript` 先整份解析，**脚本零执行**；空分组和空复合条件/体报错，空脚本和空 `$()` 合法 |
| 嵌套上限 | `$()`/`${}`/`$(( ))`/大括号展开 64 层、函数 512 层、大括号字段 16384，超限报错 |
| 后台作业围栏 | `vbash.EnableSubreaper()` + `NewFence()` 登记 `&` 分支；调用方退出时 `Fence.Reap()` 收割，防止污染宿主 |
| `kill` 内建 | 拒绝 `pid <= 0`、进程组与宿主自身 pid，只允许 `-0` 探测 |
| 进程组/超时 | 由调用方注入 `ConfigureCmd`/`CancelCmd`；`tools/shell` 在 Windows 用 `taskkill /T` |

`Fence` 的已知边界（darwin 无 `/proc` 时退化、退出后才 `setsid` 的进程收不到等）
见 `docs/vbash-capability.md` §4.1。

## 9 验证状态与基准

| 项 | 状态 |
|---|---|
| Linux | 基准全绿（`make vbash-self`） |
| macOS | 实现完成，`make cross` 保证编译/vet；未真机跑基准 |
| Windows | 实现完成（盘符、`;` 分隔 `PATH`、`PATHEXT`、大小写、退出码映射），同样仅编译/vet |

基准 `testdata/vbash-bench/` 的 golden 由真 bash 录制，按 T0/T1/T2/T3h/T3c/C/X
分层设门槛；用例数随 `cases/*.case` 增减，不写死在文档里：

```bash
make vbash-check     # 用真 bash 跑 golden，自检基准本身
make vbash-self      # 用 vbash 适配器跑同一套基准
```

新增/修改语义时，先跑 `make vbash-check` 确认 golden 未漂移，再用
`make vbash-self` 看实现成绩，回放失败会让目标非零退出；跨实现差分须在隔离环境内运行（见 `AGENTS.md`）。

## 10 文档导航

| 想知道 | 看 |
|---|---|
| 现在能跑什么、跑不了什么、差在哪 | `docs/vbash-capability.md` |
| 为什么定这些范围、哪些构造不做 | `docs/vbash-plan.md` |
| 执行作用域、fd 与进程生命周期怎么收口 | `docs/vbash-plan.md` §10 |
| 某阶段为什么这样实现、踩过什么坑 | `docs/vbash-impl.md` |
| 基准怎么跑、用例怎么加、golden 怎么录 | `docs/vbash-bench.md` |
| 语料分层与真实命令分布 | `docs/vbash.md` |
| 还有哪些未闭合问题 | `docs/vbash-open-issues.md` |
| 怎么接进 `run_shell`、终端从哪来 | `docs/shell-tool.md` §17 |
