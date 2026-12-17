# 虚拟 bash：实施记录

> 配套 `docs/vbash-plan.md`（范围与决策）。入门与文档导航见 `docs/vbash-intro.md`。
> 本文只记**实施过程中的偏差与自定决策**，按阶段（S1…S13）分节，每节记录：做了什么、与规划不一致处、为什么。

## S13 执行层边界收口（2026-12-18）

依据 `docs/vbash-plan.md` §10，保留解析与前台会话宿主架构，分四步落地：

| 阶段 | 落地与验证重点 |
|---|---|
| 作用域与控制流 | `runner*` 统一有效 IO 和子级退出边界，管道先接好各段 IO，再执行。`runner_scope_test.go` 覆盖管道内 `exit`、`exec`、条件豁免和选项继承。 |
| fd 与 FIFO | `io.go` 共享句柄所有权，`redirect.go` 用临时层恢复局部重定向，并在整组成功后提交 `exec` fd 表。提交不回滚已发生的文件创建或截断。`procsub.go` 让命令帧和打开的 fd 共同持有进程替换；关闭文件端点后才等待 FIFO 收尾。`io_owner_test.go` 与 `procsub_posix_test.go` 覆盖别名、继承、失败清理及后台持有。 |
| 后台与等待 | `jobs_run.go` 不再另做展开、命令查找和启动；由正常分派回报真实 PID。工具通过 `BackgroundLocal` 让所有后台形态使用本地启动与围栏，保留直接使用库时零值下复合分支的 `Handler` 行为。后台管道每个外部段各有自己的进程组。Linux 集成测试覆盖输入、围栏、跨轮存活与结果封存，`jobs_test.go` 覆盖取消等待而不消费状态。 |
| 解析与门禁 | `parser.go` 在复合列表实际遇到闭合符时要求列表非空，保留空源码与空 `$()`。`Invocation.Run` 优先返回已有错误，其次将非零状态包装为实现 `ExitCode() int` 的错误；Make 自测目标传播回放器退出状态。 |

关键取舍：`$!` 保留上一个实际启动的简单后台外部进程 PID；没有实际 PID 的分支既不填占位值，也不清空旧值。
工具的后台启动脱离本轮生命周期，但不会迁移已经由前台宿主启动的进程替换，也不会替调用方脱离真实控制会话。

验收：Linux `go build ./...`、`go test ./...`、`go test -race ./vbash ./tools/shell`、`go vet ./...` 均通过；
`make cross` 通过 macOS/Windows 的 vet 与逐包测试编译，未做两平台真机验证。Bubblewrap 的独立 mount/PID/网络命名空间内，
用只读源码和用例挂载跑 `make vbash-check vbash-self vbash-self-detail`：各通过 362 个已有 golden 的用例，另有 1 个无 golden 的用例未比对。
以固定返回非零的回放器验证两个自测目标均失败。未重录 golden，也未执行基准以外的历史会话命令。

## S12 进程替换 `<()` / `>()`（2026-11-27，把 §3.5 定稿落地）

**动机**：`docs/vbash-plan.md` §3.5 定的实施目标。真实语料 64 处 / 41 次 `run_shell` 调用
（`diff`/`comm`/`paste`/`sha256sum -c` 为主，`>(...)` 9 次），报错会让模型把整条命令重写。

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/token.go` | `SegProcSub` 段种类 + `Segment.ProcOut`（真 = `>(...)`） |
| `vbash/lexer.go` | `readProcSubWord`（复用 `$()` 的括号配对与引号状态机）；`<(`/`>(` 从 `unsupportedOps` 移除；**限定独立单词**（前后紧贴别的字符都报语法错误，见 S12-1） |
| `vbash/parser.go` | `resolveWord` 预解析 `seg.Sub`（与 `$()` 同一入口，执行期不再解析源码） |
| `vbash/expand.go` | `SegProcSub` → 单字段路径：不参与 IFS 分词、不参与 glob |
| `vbash/procsub.go` | `procSub` 实体、`procSubstitution`、`makeFifoPath`、两个 goroutine 侧、`close`、帧级/脚本级两套收摊 |
| `vbash/procsub_posix.go` | `fifoOpenWrite`（O_NONBLOCK 轮询等消费者，ctx 可取消）/ `fifoOpenRead` / `fifoBlocking` |
| `vbash/procsub_nofifo.go` | 无 FIFO 平台的桩（永远走不到，只为跨平台编译） |
| `vbash/platform*.go` | `platformOps.Mkfifo`：posix 填 `syscall.Mkfifo`，Windows 显式 nil（= 不支持） |
| `vbash/runner.go` | `procSubs`（帧级）/ `rootProcSubs`（脚本级）/ `procSubPersist`；`runCommand` 顶部帧化；`RunList` 兜底 |
| `vbash/redirect.go` | `applyExecRedirects` 期间置 `procSubPersist`；把 shell 自持的 FIFO 写端交给实体 |
| `vbash/procsub_posix_test.go` | 7 组用例：外部消费 / 两路消费者 / 解释器消费与 `while read` / `>( )` 写侧 / `exec > >(tee)` 持久 / 没人消费即返回 / 词内拼接报错 |
| `vbash/procsub_nofifo_test.go` | Windows：展开期 `UnsupportedError`、命令一条都不执行 |
| `vbash/parse_invariant_test.go` | `walkWords` 断言补 `SegProcSub → seg.Sub != nil` |

### 关键设计点（都是踩出来的，别改回去）

1. **fd 要显式改回阻塞**：`os.OpenFile(..., O_NONBLOCK)` 之后 `(*os.File).Fd()` **不会**恢复阻塞
   （Go 的 `newFile` 只在 `kind == kindSock` 时置 `f.nonblock`），子进程继承 O_NONBLOCK，`cat`/`tee`
   读 FIFO 直接 `EAGAIN`（`tee: 读取错误: 资源暂时不可用`）。故 `fifoBlocking` 显式
   `syscall.SetNonblock(fd, false)`。用 O_NONBLOCK 打开只是为了能轮询等消费者——阻塞 open 无法被 ctx 取消。
2. **内层的 stdout/stderr 取「展开那一刻」**：`exec > >(tee log)` 的重定向在目标展开**之后**才生效；
   内层若在 goroutine 里读 `r.IO`，tee 就会写回自己读的 FIFO（实测回灌 27MB）。故 `startProcSub`
   在调用方 goroutine 里先把 `Out`/`Err` 取好传进去。
3. **`>(...)` 的收摊顺序**：`closeWriter`（保护写端）→ 关 shell 自持写端 → `waitDone` → 才 `cancel`。
   **不能**先 cancel：内层可能还没 start，一 cancel 连命令都起不来（`echo hi > >(cat)` 静默丢输出）。
4. **shell 自持写端必须交回实体**：`exec > >(tee f)` 的 fd 留给 shell（不进 `redirectCleanup`），
   内层因此永远等不到 EOF——不交回就只能靠 500ms×2 超时 + cancel 硬杀（实测每条这种脚本结尾慢 1s，
   且内层未写出的数据可能被丢）。`applyExecRedirects` 装配完把 `cl.files` 里 `Name()` 等于 FIFO 路径
   的那个交给 `procSub.adoptShellWriter`，脚本结束时先关它。
5. **不许跨 goroutine 关 `*os.File`**：内层的读端会作为内层命令的 stdin 交给 `os/exec`，`Cmd.Start`
   要调 `Fd()`；收摊时从主 goroutine 关它是数据竞争（CPU 压力下 `-race` 能稳定撞出
   `internal/poll.(*FD).destroy` vs `os.(*File).fd`）。现在内层的 fd 一律由内层 goroutine 自己的
   `defer f.Close()` 关。
6. **帧边界 = 一条简单命令**：`while read …; do …; done < <(…)` 的 producer 必须撑过整个循环体，
   `diff <(a) <(b)` 的两条要在 `diff` 返回后才收。`runCommand` 顶部存旧帧、退出时收本帧再还原
   （嵌套命令各管各的）；`RunList` 兜底收掉 `cmd &` 这类不走帧的路径。

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S12-1 | §3.5 未定「词内拼接」 | `x<(a)` / `<(a)x` 一律解析期报错，不做拼接 | bash 允许（`--file=<(x)` → `--file=/dev/fd/63`），但那要求 `<`/`>` 不再是元字符，会推翻整个词法层的边界假设；**静默拆成两个参数**比报错危险。语料 0 次。检出靠 lexer 记住上一个 `TokWord` 的结束下标 |
| S12-2 | §3.5 未定 Windows 的降级形态 | `Mkfifo == nil` 的平台在**展开期**报 `UnsupportedError`，不回落 | 没有 FIFO 就没有「名字 → 流」的形态；普通文件替代会让消费者拿到可 seek、一次性的语义，与 bash 完全不同，不如显式失败 |
| S12-3 | 桩文件 `procsub_nofifo.go` | 保留两个永远返回错误的 open 函数 | 让实现文件不必按平台拆两份（与 `shtool_*`/`testpath_*` 同一口径） |
| S12-4 | `close()` 原设计「关读端把阻塞的读捅醒」 | 删掉这个兜底分支 | 读端会作为子进程 stdin 被 `os/exec` 调 `Fd()`，跨 goroutine 关它是数据竞争；取消（`cancel`）本来就会杀掉内层进程，兜底分支既无用又有害 |

### 验收

- `go test ./vbash/`、`go test -race ./vbash/`（含 4 路 CPU 压力下 `-run TestProcSub -count=60`）、
  `go build ./... && go vet ./...`、`go test ./...`
- `make cross`（darwin/windows 的 vet + 逐包测试编译，含 nofifo 桩与 Windows 用例）、
  `make vbash-check` 295/295（零变动）
- tanya / ivan 全仓 `go build`/`vet`/`test` 通过
- 手工核对：`diff <(a) <(b)`、`comm -23`、`paste`、`md5sum <(…)`、`sort <(…) <(…)`、
  `while read l; do …; done < <(…)`、`read -r x < <(…)`、`echo hi > >(cat)`、`exec > >(tee f)`、
  `tee >(cat) < <(…)`、`echo <(sleep 100)`（立即返回）、`diff -q <(yes) <(echo y)`；
  收尾无 `/tmp/vbash-ps-*` 残留

## S11 重定向 fd 语义与失败语义（2026-11-27）

**动机**：AST 收口那一轮把「源代码不再在执行期解析」做干净了，但重定向层的**运行时语义**
还留着几个静默错误——它们不会报错、只在结果上偏离 bash，属于最难被调用方发现的一类。

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/io.go` | `ExtraIn map[int]io.Reader` + `reader`/`withReader`；`shutFd`/`clone`/`extraFds` 覆盖输入侧；`IO` 加结构注释（0/1/2 快路径 + 3+ 双表 + `Shut`） |
| `vbash/redirect.go` | 输入类重定向按 `redir.Fd` 落地；`<>` 走 `O_RDWR`；`<&`/`>&` 按方向取源；歧义重定向改「诊断 + `errRedirectFailed`」；noclobber；拆出 `applyRedirectList` |
| `vbash/runner.go` | `Runner.NoClobber` |
| `vbash/runner_group.go` | `runSubshell` 先 clone IO；`funcDef.redirs` + `callFunc` 调用时套用 |
| `vbash/parser.go` | `tryFuncDef` 把重定向从体内 Command 上移到 `FuncDef.Redirs`；解析期一并解析这些目标 |
| `vbash/builtin.go` | `set -C`/`-o noclobber`、`set -o` 清单补一行、`read -u N` |
| `vbash/redirect_fd_test.go`（新） | 9 组用例守住上述语义 |

### 关键设计点

- **`Shut` 与「没设过」必须区分**：`exec 3<&-` 之后对 fd 3 的任何操作都要报
  `Bad file descriptor`，而「从未设过的 fd 3」在 `read -u 3` 下报的是
  `read: 3: invalid file descriptor: Bad file descriptor`（bash 两种文案不同）。
- **复制按方向取源**：`>&N` 找写侧（`writer(N)`）、`<&N` 找读侧（`reader(N)`）；
  原来一律找写侧，导致 `3<&0` 这类读侧复制只能碰运气。`<&file` 这种「非数字目标」bash
  按**读**打开，`>&file` 按写打开。
- **子 shell 只隔离 fd 表绑定，不隔离句柄**：clone 复制的是「哪个 fd 指向谁」，
  `*os.File` 本身共享（偏移共享，与 bash 一致）。这条同时是进程替换的前置条件。
- **函数定义上的重定向属于定义、不属于体**：解析器原先让体的 `parseCommand` 把
  `> log` 收进体内 Command 的 `Redirs`，执行函数体时又不看它，于是静默丢弃。上移到
  `FuncDef.Redirs` 后，解析期也要解析它们的目标（`f() { …; } > "$(date).log"`）。
- **noclobber 只拦「截断已存在的普通文件」**：`O_EXCL` + 先判 `/dev/null`，
  `>|`/`>>`/`&>>` 不参与，与 bash 的边界一致。

### 验收

- 与真 bash 5.3（`LC_ALL=C.UTF-8`）差分 46 例（重定向语义 28 + fd 复制/关闭 18）：**全部一致**
- `make vbash-check` **295/295 golden 零变动**（本轮语义修正都没被基准覆盖，说明这些是基准盲区）
- `go test ./...`、`go test -race ./vbash/`、`make cross`、tanya/ivan 全仓测试全绿
- 未做（有意）：`PIPESTATUS`（需要数组）、外部程序的 fd 3+ 传递（要动宿主 stdio 协议）

## S10 解析/求值分层收口（2026-11-27，原规划无此阶段）

**动机**：`Parse` 是纯函数，但长期不是源码的唯一入口——`$(( … ))`、`${…}` 的操作数、
heredoc 体、以及 `commandSubstitution` 的 `seg.Inner` 都在执行期重新词法化/解析。
后果不是性能，而是**报错时机不可控**（脚本执行到一半才炸）与**同一段文本两套解析器**
（运行期那份往往缺边界处理，如 `${x:$((a>b?1:2))}` 的 `:` 被误切）。本阶段把解析彻底收敛到 `Parse`。

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/arith_node.go`（新） | `parseArith` 纯函数 + 算术 AST（Num/Var/Sub/Unary/Binary/Ternary/Assign/Incr/Comma） |
| `vbash/arith_eval.go`（新） | `evalArith`：依赖 shell 状态求值（变量、`$( )`、赋值副作用、`&&`/`\|\|` 短路、三元只求被选分支） |
| `vbash/param_exp.go`（新） | `parseParamExp` + `paramExp{Name,Op,Pattern,Offset,Length,Pos}`、`splitSubstringArg` |
| `vbash/expand.go` | `bracedAt`/`parseBraced`/`expandArbitrary` 换成 `bracedParam`/`paramWord`/`paramName`；`parameter` 只消费 `Param` |
| `vbash/expand_extra.go` | `substringOp`/`subscriptValue`/`caseOp` 改收 `*Word` |
| `vbash/parser.go` | `resolveWord` 覆盖 `$()`/`$(( ))`/`${…}`，新增 `resolveArith`/`resolveParamExp`/`resolveHeredoc`/`resolveCompound`；`readFileSubstitution` 迁入 |
| `vbash/token.go` | `Segment.Arith`/`Param`/`FileSub`、`Heredoc.Segments`，并给 `Text`/`Inner` 写明「诊断用」 |
| `vbash/runner.go` | `commandSubstitution` 只接受已备好的 `Sub`/`FileSub`，运行期 `Parse` 兜底改内部错误断言 |
| `vbash/parse_invariant_test.go`（新） | AST 遍历断言「段已解析」+ 六类源码错误零输出 + `${…}` 操作数按数据处理 |
| 删除 | `arith_extra.go`、`arith_dollar.go`、`parseBraced`、`bracedAt`、`braced`、`expandArbitrary`、`expansion.depth` |

### 不变量（新增的硬约束）

1. **解析器是源码的唯一入口**：`grep newLexer(` 只允许出现在 `parseAt`（`parser.go`）与
   `RunScript`（`runner.go`）；`lexWordSegments`/`lexHeredocSegments` 只能在解析期调用。
2. **段执行前必须带齐语义字段**：`SegCmdSub`→`Sub`（或 `FileSub`）、`SegBraced`→`Param`、
   `SegArith`→`Arith`。缺了就是 bug，执行期报「内部错误」而不是现场解析。
3. **`Word.Text` 只回显**：语义一律从 `Segments` 得出（需要字面文本时用 `Word.literal()`）。
   `Segment.Inner` 同理，只有 `$name` 的名字必须留在 `Inner`。
4. **数据不是源码**：变量内容进算术（`x='1+2'; echo $((x))`）、`${x:off:len}` 的下标仍会
   在求值期解析一次——那是 bash 语义（数据求值），与「源码不再解析」不冲突，`arith.go` 顶部已注明。

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S10-1 | bash 对算术/坏替换/heredoc 反引号是**运行期**报错 | 一律**解析期**报错：退出码 2、一行不执行 | 用户决策：vbash 跑在 agent 回合内，「执行了一半才失败」会逼 agent 猜哪些副作用已生效；零副作用才可安全重试。代价写进 `capability` §3.3.2 |
| S10-2 | 规划漏了 if/for/while 的 `$( )` 解析 | `resolveSubstitutions` 补 `Compound`（条件、循环体、elif/else） | 此前这些位置只能靠运行期兜底，收口后会直接暴露为缺口 |
| S10-3 | `$(<file)` 的形态判定读 `seg.Inner` | 上移到解析期填 `Segment.FileSub` | 否则「执行期不解析」名不副实；该判定要看源码字符（`<`、`$`），属解析职责 |
| S10-4 | 嵌套深度上限原来靠运行期 `expansion.depth` 计数 | `${…}` 改在 `resolveWord` 按解析深度报（`maxNestDepth`） | 解析期不设限就成了纯递归炸弹；`TestNestDepthBraced` 守这条 |
| S10-5 | `${x^[}]`、`${x,[}]` 的模式字符取自原文 | 经 `paramWord` 展开后再判 `[ … ]` | 与其他算子一致（操作数是数据），顺带去掉对 `Inner` 原文形态的依赖 |
| S10-6 | 空 `$()` 与 `$(<file)` 都靠「`Sub` 为 nil 时重新 `Parse`」兼容 | 空体照常解析成空 `List`，`FileSub` 单独走字段 | 断言分支要能区分「没解析」与「解析出空列表」 |

### 验收

- `go build/vet ./...`、`go test ./...`、`go test -race ./vbash/`、`make cross` 全绿
- `make vbash-check` **295/295，golden 零变动**（解析期收口未改任何既有输出）
- 自建 bash 差分（`${…}` 71 例 + heredoc 22 例，`LC_ALL=C.UTF-8`）：除 `capability` §3.3 既有
  已知缺口外无回退；新增分歧只有「坏替换的报错时机与退出码」一条（即 S10-1）
- 新增 `parse_invariant_test.go` 三条用例；`TestNestDepthBraced` 从运行期转为解析期后仍过

## S9 `command` 内建（2026-11-19，原属 P2 视需要项，按语料频次提前落地）

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/builtin_command.go` | `builtinCommand`：选项解析、`-v`/`-V` 渲染、`commandPathLookup`（bash 兼容查找）、`commandExecute`（跳过函数） |
| `vbash/builtin.go` | `init()` 里注册 `builtins["command"]`（不写字面量，防初始化环） |
| `vbash/builtin_command_test.go` | 13 例：查找顺序、miss 语义、PATH 形态、选项、执行态、`-p` |
| `vbash/builtin_command_windows_test.go` | windows 专属：`.cmd`/`.bat` 后缀语义与「自带后缀不重复补」 |
| `testdata/vbash-bench/cases/C-corpus.case` | `C/031`–`C/036` 六条（其中 `C/036` 为 `optional`） |

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S9-1 | 规划把 `command` 列为 P2「视需要」 | 提前实现（`-p`/`-v`/`-V`/执行态全套） | 语料 `command -v` 27 次 + `-V` 3 次，且工具结果里 `command: command not found` 70 次——是「偶发但结果明确错误」的摩擦，非性能问题 |
| S9-2 | `builtins` 字面量注册会形成初始化环 | 改 `init()` 注册 | 编译期实测报 `initialization cycle for builtins`：`builtins → builtinCommand → canBuiltin → builtins` |
| S9-3 | 既有 `lookPath` 不可复用 | 另写 `commandPathLookup` | 语义不同：非可执行也算命中、路径不 clean。（初版还有第三条理由是「`lookPath` 在注入 `Handler` 时直接短路返回原名字」，该短路已随 `Handler` 契约改为「交已解析路径」而删除，见 `CHANGELOG` 2026-11-19 的宿主路径形态条目） |
| S9-4 | bash 的 `command -v` 读 hash 表，会报陈旧路径 | 不复刻，每次新鲜查找 | 实现细节而非契约；复刻会把「程序删了还报旧路径」这个 bug 一起复制进来 |
| S9-5 | `-V` 查函数时 bash 连带打印函数体 | 只打 `f is a function` | `FuncDef` 只存 AST 不存源码，做打印需 AST pretty-printer；语料 `-V` 共 3 次且都不查函数 |
| S9-6 | `command -p` 的默认 PATH 与 bash 不同 | 用既有 `plat.DefaultPath` | bash 读 `getconf PATH`（本机 `/bin:/usr/bin`），`plat.DefaultPath` 是 `/usr/local/bin:/usr/bin:/bin`。改平台常量会波及既有 `lookPath` 的语义，不在本步范围；差异记入 capability §3.3 |
| S9-7 | 基准 C/034 原含外部程序的 `-V` | 收敛为「内建/关键字/miss」三类 | `-V` 对 PATH 命中会打印沙箱绝对路径，`mkdtemp` 每次不同，golden 不可复现；绝对化形态改由单测逐形态断言 |
| S9-8 | `command -v` 无名字时 bash 返回 0 | 对齐（初版误返回 1，已修） | 实测 `command -v` / `-V` / `-v --` 无参均 rc=0 且无输出 |

### 验收

- `gofmt -l` 干净；`go build/vet ./...`、`go test ./...` 全绿
- `make cross` OK（darwin/windows 的 vet 与逐包测试编译）
- `make vbash-check` 295/295、`make vbash-self` 295/295
- 与真 bash 5.3 的 36 例差分（`LC_ALL=C`）：仅剩 capability §3.3 所记 4 条已知差异

## S8 接入 tools/shell（2026-11-04）

### 产出

| 文件 | 内容 |
|---|---|
| `tools/shell/vbash.go` | `Tool.runVbash`：进程内跑 `vbash.RunScript`，复用 `streamCapture`/`waitBounded`/超时与中断语义 |
| `tools/shell/tool.go` | `Config.Override: "vbash"`（开关就是 `shell` 取值）+ `Config.Environ`（外部命令的环境来源）；装配期校验 |
| `tools/shell/messages.go` | vbash 描述句与两条装配错误文案 |
| `tools/shell/shell.go` | `streamCapture.seal()`：`finish()` 幂等（放弃等待后迟到写入不再改动结果） |
| `tools/shell/vbash_test.go` | 内建/展开/外部透传/环境注入/cwd/不支持不回落/语法错误/超时/纯内建死循环/中断/截断/装配校验/描述 |
| `tools/shell/vbash_interactive_linux_test.go` | interactive 的 pty 集成用例（内建 read 可读、外部命令拿到真实 pts 与 `/dev/tty`、`GPG_TTY`/`SSH_TTY`、read 后外部命令不挂、后台作业行为（S13 后改为本地启动用例）、stdin 重定向仍拿终端、借不到即报错、退出码与超时） |
| `vbash/runner.go` | `Config.ConfigureCmd`/`CancelCmd` 注入点（进程组与树杀策略留在调用方）、`branch()` 统一派生执行器、`runList` 每项前检查 `Ctx` |
| `vbash/exec.go` | 外部命令套用 `ConfigureCmd`/`CancelCmd`（含 `WaitDelay`） |
| `vbash/errors.go` | 位置为零时省略「第 0 行第 0 列」 |

### 实现要点

- **开关就是 `shell` 取值**（2026-11-09 改口径，取代原「`Config.Vbash` 默认关闭」）：写 `Override: "vbash"`
  （前台配置为 `shell: vbash`）即走进程内解释器，写 `bash`/空（按平台探测）仍是真实 shell 子进程。
  `Config.Vbash` 字段与 `tools.Options.Vbash` 均已删除。
- **不回落**（D9）：`vbash` 报 `UnsupportedError`/`SyntaxError` 时直接进 `Result.Err` 或 stderr，
  绝不改走宿主 shell；`TestVbashUnsupportedDoesNotFallBack` 断言 `case` 语句既不执行也无输出。
- **错误分流**：`SyntaxError` 已由解释器按 bash 文案写进 stderr（基准逐字节要求），不再重复写 `Err`；
  `ExitRequest`/`ReturnRequest` 是控制流信号不算错误；只有 `UnsupportedError` 与内部错误进 `Err` 行。
- **超时与中断**：`waitBounded` 包住 `RunScript`（放弃等待即 `MsgAbandoned`），解释器内部靠
  `runList` 的 `Ctx` 检查让纯内建死循环（`while true; do :; done`）也能在截止时间退出，
  外部命令则由 `exec.CommandContext` + `CancelCmd` 组杀。
- **进程组与树杀留在调用方**：`vbash` 只提供 `ConfigureCmd`/`CancelCmd` 两个钩子，
  具体策略由 `tools/shell` 传 `platform.ConfigureGroup`/`platform.KillGroup`
  ——库不预设平台策略（分层约束），Windows 的 `taskkill /T /F` 因此自动生效。
- **`Environ` 必须注入**：`vbash` 是纯库，不读 `os.Environ`；装配期缺 `Environ` 直接报错，
  避免外部命令拿到空环境这种静默故障。
- **interactive 由解释器承担**（更正 2026-11-09）：`interactive: true` 走 `runVbashInteractive`，
  命令仍进 `vbash.RunScript`，只是 stdio 接到 `LendFull` 借来的 pty slave，前台子进程再以它作
  控制终端。原文写"仍走 `runFull`、不经解释器"，而 `builtinProfile().Path` 为空串，`exec.Command`
  必然报 `exec: no command`——`shell: vbash` 下的 interactive 因此从未成功过。

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S8-1 | 规划 §6 把 `ConfigureGroup`/`KillGroup` 视为现成能力直接沿用 | `vbash.Config` 新增 `ConfigureCmd`/`CancelCmd` 钩子，由 `tools/shell` 注入 | `vbash` 是纯库不能 import `tools/shell`；把策略做成钩子既守住分层，也让 Windows 树杀自动生效 |
| S8-2 | 规划未提解释器内部的取消检查 | `runList` 每项前检查 `Ctx`，并在展开/管道派生处补 `branch()` 传播钩子 | 纯内建死循环不开子进程，没有取消点就只能靠外层放弃等待（会白等满宽限期） |
| S8-3 | 规划要求「配置开关（默认关闭）」但未定开关失败语义 | 非 POSIX 宿主 shell（pwsh/cmd）下启用内置解释器在 `New` 期报错 | 解释器只实现 bash 语法；装配期拒绝比运行期每条命令报错清楚。（2026-11-09 `338a9e3` 后此项作废：非 POSIX 宿主上写 `vbash` 是 Windows 的目标场景，已允许，见 `TestVbashIgnoresHostShell`） |
| S8-4 | `vbash` 原先的 `UnsupportedError`/`SyntaxError` 文案总会带「第 0 行第 0 列」 | 位置为零时省略位置段 | 解析期错误多半没有精确位置；`Err` 行会直接进模型视野，不能带着假位置 |
| S8-5 | `streamCapture.finish()` 原先非幂等 | 加 `sealed` 标记，写入与收尾在放弃等待后失效 | 超时放弃后迟到的写入不该改动已交付结果（`-race` 下也是数据竞争源） |

### 验收

- `go build ./... && go vet ./... && go test ./... && go test -race ./...` 全绿；`make cross` OK
- `make vbash-self` 仍 **193/193**（接入未改动解释器语义）
- 新增 `tools/shell/vbash_test.go` 18 条用例全过（含 1 秒超时的三条慢用例）

## S7 控制流（2026-11-04）

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/parser_control.go` | `for`/`while`/`until`/`if`-`elif`-`else` 的递归下降解析，`expect()` 终止字校验 |
| `vbash/runner_control.go` | 复合命令执行、`break`/`continue` 的 `loopControl` 信号与深度传播 |
| `vbash/runner_group.go` | 子 shell（`Env` 克隆隔离）、花括号分组（共享 `Env`）、函数表与调用栈 |
| `vbash/errexit.go` | `set -e` 触发规则与条件上下文例外 |
| `vbash/ast.go` | 新增 `Compound{Kind,Name,Words,Cond,Body,Elifs,Else}`、`CondClause` |
| `vbash/builtin.go` | 新增内建 `break` `continue` `local` |
| `vbash/env.go` | `inFunc` 标记、`locals` 记录 |
| `vbash/parser.go` | 解析器加 `stop` 词栈（`do`/`then`/`done`/`fi`/`elif`/`else`） |

### 基准结果（`make vbash-self`）

| 层 | 结果 |
|---|---|
| C / T0 / T1 / T2 / T3c / T3h / X | **全部 100%** |
| 合计 | **193/193** |

### 实现要点

- **终止字栈**：`for f in a b; do ... done` 里条件与循环体都调 `parseList`，靠 `p.stop` 栈
  决定在哪停下（`pushStop("do")` → 解析条件 → `popStop`）；`if` 在 `then`/`elif`/`else`/`fi`
  四个词上停。没有这个栈，`parseList` 会把 `done` 当成普通命令。
- **子 shell 与分组的区别**：`( )` 用 `r.Env.Clone()`（`cd`、变量都不回传）；`{ ; }` 直接共享
  `r.Env`。`T3c/119` 靠这条区分（`x=2` 回传、`( x=3 )` 不回传）。
- **函数调用**：切到克隆的 `Env`（`inFunc=true`、位置参数换成 `argv[1:]`、`arg0` 换成函数名），
  `return` 用 `ReturnRequest` 信号穿透，`local` 靠 `inFunc` 判定合法位置。
  函数体若是 `{ }` 分组则 `runList` 执行。
- **`set -e` 的三条例外**（全部用真 bash 核对）：
  1. 条件上下文（`if`/`while`/`until` 的条件）不触发 —— `inCondition()` 递增 `condDepth`
  2. `||` 链结尾失败不触发
  3. `&&` 链**短路未执行到末段**时不触发（`false && echo x` 后面照常执行）
  实现上由 `runAndOr` 自己判定「链尾段是否真的执行且失败」，而不是让 `runList` 事后检查
  ——后者拿不到短路信息，会把 `false && echo x` 误判成需要退出。
- **`break`/`continue` 带深度**：`loopControl{depth}` 逐层递减，`break 2` 能跳出双层循环。

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S7-1 | 规划 §3.2 列 `for`/`if` 为 P1，`while`/函数/`case` 为 P2 | `for`/`if`/`while`/`until`/函数/分组全部实现，`case`/`select`/`function`/`coproc`/`time` 仍报 `UnsupportedError` | 基准里 `while` 与函数有专门用例，做完能让 `T3c` 到 100%，成本很低 |
| S7-2 | 规划未提 `break`/`continue` | 作为内建实现（含 `break N` 深度） | 基准 `T3c/105`、`106` 需要；不实现这两条无法通过 |
| S7-3 | 规划把 `set -e` 放 P1 但未定义例外 | 实现三条例外并在 `TestRunSetMinusEChains` 覆盖 | 不做例外会让 `set -e; false && echo x` 行为与 bash 不符 |
| S7-4 | 规划 §3.4 说 `wait` 报错 | 维持 S3 的无害内建 | 已在 S3 决策，S7 无变化 |
| S7-5 | `local` 不在规划的内建清单里 | 加入（仅函数内合法） | `T3c/116` 需要；它是 bash builtin，符合 D5 |

### 验收

- `go build ./... && go vet ./... && go test ./... && go test -race ./...` 全绿；`make cross` OK
- `make vbash-self`：**193/193**，七层全部 100%
- 新增执行层用例：`for`/`while`/`if`-`elif`-`else`/`break`(含深度)/`continue`/子 shell/分组/
  函数(返回码、`local`、`$1`)/`set -e`(五种链式组合 + 条件上下文)/嵌套控制流/`while read`

## S6 跨平台归一（2026-11-05）

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/platform.go`（新） | `platformOps` 差异表 + `fillPlatform` 缺省值；`absInternal`/`posixPath`/`hostPath`/`hostDir`/`isPathLike`/`isDevNull`/`resolveSymlinks` 六个归一原语 |
| `vbash/platform_posix.go`（新） | `posixPlatform()`：`/dev/null`、POSIX 默认 `PATH`、mode&0111、`WaitStatus` 信号退出码与信号名 |
| `vbash/platform_linux.go` / `_darwin.go`（新） | 白名单装配（`var plat = fillPlatform(posixPlatform())`） |
| `vbash/platform_windows.go`（新） | 盘符与 `\\server\share` 归一、`;` 分隔的 `PATH`、`PATHEXT` 式后缀查找、大小写不敏感匹配、退出码低 8 位与 `0xC000013A`→130 |
| `vbash/platform_stub.go`（新） | 其余平台落空表（`make cross` 拦漏标） |
| `vbash/signal_unix.go` / `signal_other.go`（删） | 被 `platformOps` 取代，信号面只留一份 |
| `vbash/env.go` | `hostVar`/`internalVar`：`HOME`/`PWD`/`OLDPWD` 存 POSIX 形式，`PATH` 内部一律 `:` 分隔，`Environ` 出口转回宿主形式 |
| `tools/shell/tool.go` | 去掉「启用 vbash 要求宿主 shell 是 POSIX」的装配期拒绝；非 POSIX 宿主上的描述改走 `describeVbash` |
| `tools/shell/vbash.go` | `Arg0`/`ShellName` 在非 POSIX 宿主上取 `bash`（诊断前缀，不再出现 `pwsh.exe`） |

### 实现要点

- **内部只用一个表示：POSIX `/`**。语法层、展开层、`glob`、`test`、重定向目标全程按 `/` 处理，
  只在两类边界转成宿主形式：文件系统调用（`os.Stat`/`Open`/`ReadDir`/`Readlink`）与 `exec`（`cmd.Dir`、`argv[0]`）。
- **盘符按 Git-Bash 惯例**：`C:\x` ↔ `/c/x`；UNC `\\server\share` 保留不动。
  `PATH` 里的条目同样归一，因此 `$PATH` 在三平台都是 `:` 分隔。
- **`/dev/null` 走映射而非字符串比较**：`isDevNull` 按表匹配（Windows 额外认 `nul`、不区分大小写）。
  重定向命中时写端走内部 `discard` 汇、读端走空 `Reader`，不产生文件句柄；若目标经展开后落到
  `/dev/null`（如 `test -e "$X"`），`hostPath` 再兜一层映射到 `os.DevNull`，避免拼出宿主上不存在的路径。
- **`-x`/可执行判定按平台**：POSIX 看 mode，Windows 看后缀是否在 `PATHEXT` 清单内；
  `lookPath` 在候选名已带后缀时不再追加，避免 `git.exe.exe`。
- **退出码统一在表里**：Windows 的 `ExitCode` 取低 8 位（与 bash 的 `$?` 截断一致），
  Ctrl-C 的 `0xC000013A` 记 130；POSIX 保留 `128+signum` 并继续输出 `<Signal> <command>` 诊断行。
- **`RunScript` 入口归一注入值**：`Config.Dir`/`Config.Home`/`Config.Env` 在 `NewRunner` 里就转成内部形式，
  调用方（`tools/shell`）继续传宿主原生路径即可，不需要知道内部表示。
- **装配期不再拒绝非 POSIX 宿主**：这正是本特性的目标场景（Windows 只有 pwsh/cmd）；
  描述文案改为提示 bash 写法（`/` 分隔、`/c/` 盘符、`\` 只作转义）。

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S6-1 | 规划 §6 要求 `vbash/platform_{linux,darwin,windows}.go` 三分片 | 增补 `platform_posix.go`（linux\|darwin 共享）与 `platform_stub.go`，共五文件 | 与库内 `tools/shell/platform*.go` 的既有约定一致（posix 共享实现 + 三装配 + stub） |
| S6-2 | 规划未定义宿主路径到内部表示的具体形式 | 采用 Git-Bash 的 `/c/x` 而非 `C:/x` | 与语料里实际出现的写法一致（模型在 Windows 上本来就照 Git-Bash 写）；`C:/x` 仍可作输入 |
| S6-3 | 规划 §5.2 要求「参数中遇 NUL 报错」 | 未实现，`$'a\0b'` 仍产出字面量 `a\0b` | 现实现的 `$'…'` 只认单字节转义，`\0` 不在其表内；`os/exec` 遇 NUL 由内核拒绝（`invalid argument`），已在 `spawn` 归为普通失败。留作后续 |
| S6-4 | 规划未提「非 POSIX 宿主能否启用 vbash」 | 放开 `New` 的装配期拒绝，改由描述文案指引写法 | 拒绝等于特性在 Windows 上不可用，与 D1 直接矛盾 |
| S6-5 | 规划未提大小写不敏感的文件名匹配 | Windows 上 `glob` 折小写比较 | 「保持宿主行为」（§5.1 末行）的落地方式 |
| S6-6 | 路径型命令不存在时的退出码原为 1 | 改为 127（不存在）/126（不可执行），并补 diag | bash 如此；原行为属既有缺陷，归一过程顺带修正 |
| S6-7 | 规划未提「`a/b` 是盘符还是相对目录」 | `a/b` 仅当 `A:\` 真实存在才当盘符 | 无条件当盘符会把 Windows 上的相对目录 `a/b` 解析到错误位置，且失败后难排查 |
| S6-8 | 规划未提 `PATH` 里同名**目录**怎么处理 | `IsExec` 除 mode 位外必须排除目录（`!st.IsDir()`） | 首版只查 `mode&0111`，而目录的 0755 也满足，`PATH` 中若存在同名目录就会被当成可执行文件选中，报 `Permission denied`。由基准 `C/029`（`cp`）暴露：`/tmp` 在 `PATH` 里且 `/tmp/cp` 是目录 |

### 验收

- `go build ./... && go vet ./... && go test ./... && go test -race ./...` 全绿
- `make cross`（darwin/windows 的 vet + 逐包测试编译）OK
- `make vbash-check`（真 bash 录 golden）**268/268**、`make vbash-self`（跑 vbash 适配器）**268/268**
  ——两者口径不同，前者只证明用例与 bash 一致，**后者才是被测实现**；本轮回归正是由后者才发现
- **未验证项**：Windows/macOS 真机基准未跑（当前环境只有 Linux），故文档一律标「实现完成、待验证」

## S3 执行层（2026-11-04）

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/env.go` | `Env` 变量表（值 + 导出标志）、位置参数、`$?`/`$#`/`$@`/`$$`/`PWD` 等特殊参数、`Clone` |
| `vbash/io.go` | `IO` 三流 + 额外 fd 表、克隆、`/dev/null` 汇 |
| `vbash/expand.go` | 展开：字面/变量/`${...}`/`$((...)`/`$(...)`、IFS 字段切分、`~` 展开、glob、`${...}` 全套算子 |
| `vbash/arith.go` | `$(( ))` 递归下降求值（优先级、赋值、三元、比较、位运算、进制） |
| `vbash/glob.go` / `match.go` | glob 展开与自有的模式匹配器（`*` 可跨 `/`，与 bash 的 `##`/`%%` 语义一致） |
| `vbash/redirect.go` | 重定向落地：fd 复制、`&>`、`>|`、`<>`、heredoc 体（含引号化判断）、`/dev/null` |
| `vbash/exec.go` | 外部程序透传：`$PATH` 查找、126/127/128+signum、`argv[0]` 原样、信号诊断 |
| `vbash/builtin.go` | 内建：`:` `true` `false` `echo` `printf` `cd` `pwd` `export` `unset` `set` `shift` `exit` `return` `read` `wait` |
| `vbash/test.go` | `test`/`[` 求值（`-e -f -d -s -r -w -x -L`、`=`/`!=`/`-eq` 系列、`-z`/`-n`） |
| `vbash/runner.go` | 执行器：列表/and-or/管道（各段独立 Env 副本，避免竞争）/命令/重定向套用 |
| `vbash/diag.go` | 诊断文案：`<shell>: line N: ...`、`syntax error near unexpected token`、EOF 与 heredoc 告警 |
| `vbash/runner_test.go` | 执行层单测 30 组 |
| `vbash/testdata/cmd/vbashrun` | 基准适配器：把 vbash 包装成 `bash -c` 兼容可执行文件 |
| `Makefile` | `vbash-self` / `vbash-self-detail` / `vbash-run` |

### 基准结果（`make vbash-self`）

| 层 | 通过率 | 门槛 | 结论 |
|---|---|---|---|
| T0 | 20/20 = 100% | 100% | ✅ |
| T1 | 35/36 = 97.2% | 100% | 差 1 条 = 子 shell（S7） |
| T2 | 32/32 = 100% | 95% | ✅ |
| T3h | 20/20 = 100% | 90% | ✅ |
| X | 30/30 = 100% | 100% | ✅ |
| T3c | 6/25 = 24% | 0（S7 前） | 符合预期 |
| C | 29/30 = 96.7% | 100% | 差 1 条 = `for` 打表（S7） |

合计 **172/193**。

### 实现要点

- **失败语义按用户决策**：`( )`、`{ }`、函数定义已能解析但**报「暂不支持执行」**（`诊断 + 退出码 1`），
  不静默执行错误语义。因此 `T1/017`（子 shell 隔离 `cd`）在 S7 之前不会通过。
- **诊断文案对齐 bash**：基准逐字节比对 stderr，故文案必须精确。已核对并复刻：
  `cd: X: No such file or directory` / `Not a directory`、`X: command not found`、
  `X: Is a directory` / `Permission denied`、`syntax error near unexpected token \`;'` +
  `` `;' ``、`unexpected EOF while looking for matching \`''`、
  `warning: here-document at line N delimited by end-of-file (wanted \`EOF')`、
  `<signal> <command>`（信号退出）。**shell 名前缀**由 `Config.ShellName` 注入，
  基准里取 `/bin/bash`（bash 用 `argv[0]` 作前缀）。
- **`cd` 的显示名**：诊断用用户**输入的**路径，不用拼接后的绝对路径（`cd nope` 而非 `cd /abs/nope`）。
- **管道并发安全**：每个管道段跑在自己的 `Env` 克隆里，否则 `-race` 会报数据竞争。
- **赋值右侧的展开**：不走字段切分（`X="a  b"` 保留空格），且 `$(...)` 的退出状态传递给 `$?`。
- **`printf`**：自实现格式化（`%s %d %i %u %o %x %X %c %b %q`、宽度/精度/`-`/`0`），
  格式串里的 `\n \t \r \a \b \f \v \e \\ \0NNN \xHH` 全部解释。
- **模式匹配**：`path.Match` 的 `*` 不跨 `/`，而 bash 的 `${F##*/}` 必须跨，故自写 `match.go`
  （`*` `?` `[abc]` `[a-z]` `[!...]` `\` 转义）。

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S3-1 | 规划 §6 把执行层放在 `tools/shell` 内驱动 | `vbash` 自带 `Runner`/`Config`/`RunScript`，`tools/shell` 只在 S8 接线 | 库分层要求 `vbash` 不依赖 `tools/shell`；自带执行器也让基准可直接跑（`vbashrun`） |
| S3-2 | 规划未定义子 shell/分组/函数在 S7 前的行为 | 报「暂不支持执行」，退出码 1 | 用户明确决策；符合 D9「不回落、不静默」 |
| S3-3 | `wait` 在规划 §3.4 写「报错」 | 实现为无害内建（返回 0） | 语料里 `& wait` 是常见写法（`T1/031`），报错会让整条命令失败且无收益 |
| S3-4 | `${...}` 里 `#` 既可能是长度也可能是前缀删除 | `parseBraced` 先判 `${#name}` 纯名字形式为长度，其余按 `#`/`##` 删前缀 | 两者语法重叠，靠「`#` 之后是否仍是一个纯名字」区分 |
| S3-5 | 重定向打开失败如何终止 | 打诊断 + 该命令退出码 1，**不中断脚本** | 与 bash 一致（`echo x > nodir/f; echo rc=$?` 后续仍执行） |
| S3-6 | 信号退出诊断 | 输出 `<Signal> <command>`（`%-26s`） | 复刻 bash 的作业控制提示行 |

### 验收

- `go build ./... && go vet ./... && go test ./... && go test -race ./...` 全绿；`make cross` OK
- `make vbash-self`：**172/193**（T0=100、T2=100、T3h=100、X=100、T1=97.2、C=96.7、T3c=24）
- 未达 100% 的三条全部是控制流/子 shell，属 S7 范围

## S2 解析层（2026-11-04）

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/ast.go` | AST 类型与裸打印：`List`/`ListItem`/`AndOr`/`PipeItem`/`Pipeline`/`Command`/`Assign`/`Redirect`/`Word`/`Segment` |
| `vbash/parser.go` | 递归下降解析器：列表/and-or/管道/简单命令/分组/函数定义/重定向/heredoc 挂载 |
| `vbash/parser_test.go` | 解析单元用例（赋值、重定向与 fd、heredoc、分组、函数、展开片段、语法错误） |
| `vbash/fuzz_test.go` | 随机片段拼接回归：不 panic、不死循环、AST 结构完整 |
| `vbash/corpus_test.go` | 新增 `TestCorpusParses`（全量可解析或按预期报错）与 `TestCorpusTreeInvariants`（AST 无空节点） |

### 语法层次（自顶向下）

```
List        := AndOr ((';' | '&' | NEWLINE) AndOr)*      ListItem{AndOr, Sep, Newline}
AndOr       := Pipeline (('&&' | '||') NEWLINE* Pipeline)*
Pipeline    := ['!'] Command ('|' NEWLINE* Command)*
Command     := Prefix* (Group | FuncDef | Word+)? Redirect*
Prefix      := Assign | Redirect
Group       := '(' List ')' | '{' List '}'
FuncDef     := NAME '(' ')' Group
```

`Command` 同时记录 `GroupKind`（`GroupSubshell` / `GroupBrace`）与 `Func`，重定向一律挂在
`Command.Redirs` 上（`Redirect.Fd` 默认 `DefaultFd = -1`）。

### 实现要点

- **fd 识别规则**：只有当「纯数字 Word」与「重定向操作符」**无空白相邻**（`tok.End == opTok.Pos`）、
  且该 Word 未被引号包裹时，才把数字当作 fd。因此 `2>f` 的 `2` 是 fd，`2 >f`、`"2">f` 的 `2` 是参数——
  三种写法已用真 bash 逐条核对（`/tmp` 下的落地文件内容）。
- **重定向顺序保留**：`Redirs` 按出现顺序追加，`2>&1 >f` 与 `>f 2>&1` 得到不同序列。
- **heredoc 关联**：词法层把 `<<` 的分隔符作为普通 Word token 交出去（`Token.Heredocs` 携带
  `*Heredoc` 指针），解析层在构造 `Redirect` 时把同一指针挂到 `Redirect.Heredoc`。
  词法器在整段脚本解析结束时 `finishHeredocs()` 补齐尚未读取的体，因此「命令在终止符之后」的
  情况自然成立，AST 里 `Redirect.Heredoc.Body` 一定是填好的。
- **赋值只在命令前缀位置识别**（真 bash 亦然）：`X="a b"` 拆成 `Name=X` + 值 `Word`（保留片段模式，
  双引号值不会被当成多词）；`echo a=1` 里的 `a=1` 是普通参数。
- **保留字**：`if`/`for`/`while`/`until`/`case`/`function`/`coproc`/`time` 在命令首词位置直接
  `UnsupportedError`（带 `docs/vbash-plan.md §3.2` 提示）；`fi`/`then`/`done`/`esac` 等**闭合词**
  则报 `SyntaxError`（与 bash 的「未预期记号」一致）。
- **展开片段结构化**：`Word.Segments []Segment` 记录 `字面`/`变量`/`${...}`/`$((...))`/`$(...)` 五类
  片段，并带引号模式（未引用/双引号内/字面），`$(...)` 的内层文本在解析结束时递归解析为 `Segment.Sub`。
  S5 只需实现语义（展开值、词分割、glob），不必再动词法与解析层。
- **`[[` 提前报错**：`[[` 在词法层是 `[` 开头的普通词，解析层在命令参数位置检查前缀即报
  `UnsupportedError`（提示改用 `[ ]`）。

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S2-1 | 规划建议 AST 用 `Redirect{Target Word}`，未提展开片段 | `Word` 改为 `Segments` 承载展开结构，`Text` 保留拼接后的字面结果 | 把 S5 的展开语义前移到解析层之外，避免 S5 二次修改词法器；`Text` 让不需要展开的消费者（诊断、裸打印）直接用 |
| S2-2 | 词法层原先在 `<<` 位置就地登记 heredoc，把分隔符吞掉 | 改为「登记 + 把分隔符作为普通 Word 返回」，体的读取延后到脚本解析完成 | 否则解析器看不到分隔符 Word，且「终止符后接命令」需要体的读取时机可推迟 |
| S2-3 | 空的 `{}`、`( )` 在 bash 里都是语法错误 | `parseList` 在括号/花括号内允许空列表返回，由调用方检查；`{}` 空体报 `SyntaxError` | 与 bash 一致（`bash -n -c '{ }'` 报错） |
| S2-4 | `( )` 与 `{ }` 的分隔符在词法层分别是 `OpLParen`/`OpRParen` 与普通词 `{`/`}` | 解析层两套分别处理 | bash 中 `{` `}` 是保留字（需空格分隔），不是操作符；`(` `)` 才是操作符 |
| S2-5 | `;;` 词法层已拆为 `OpDSemi` | 解析层在 `case` 之外遇到 `OpDSemi` 报 `SyntaxError` | `case` 属 P2（明确不做一阶段），语法位置错误应按 bash 口径报错 |
| S2-6 | 反引号、`<<<`、`|&`、`;;&`、`;&`、`<(`/`>(`、`((` 原会落到 `matchOp` 返回 `OpNone,0` 的**原地死循环** | 词法层新增 `unsupportedOp` 前缀表，命中即 `UnsupportedError` | 这是 S1 遗留的死循环风险（`matchOp` 返回 0 表示"不消费字符"，调用方必须继续走别的分支）|

### 验收

- `go build ./... && go vet ./... && go test ./... && go test -race ./...` 全绿；`make cross` OK
- 解析层单测 33 个用例（含随机片段回归）、语料回归：192 条基准命令中 **168 条成功解析**、
  18 条按设计不支持（控制流、`[[ ]]`、反引号）、6 条按预期语法错误（未闭合引号、
  `;`、`|`、`&&` 开头、`fi`）
- **与 `bash -n` 交叉核对**：192 条里「bash 判语法错」与「vbash 报 SyntaxError」的集合完全一致
  （另有 18 条 vbash 主动报不支持，bash 侧是合法语法）
- `make vbash-check` 仍 193/193（本轮未触碰基准与 `tools/shell`）

## S1 词法层（2026-11-04）

### 产出

| 文件 | 内容 |
|---|---|
| `vbash/errors.go` | `UnsupportedError`（构造名 + 提示 + 位置）、`SyntaxError`（消息 + 位置） |
| `vbash/token.go` | `Pos`、`Token`、`OpKind`、`Heredoc` 类型 |
| `vbash/lexer.go` | 词法扫描器：引号状态机、操作符、注释、heredoc 配对 |
| `vbash/lexer_test.go` | 单元用例（引号/转义/续行/注释/操作符/heredoc/CRLF/畸形输入） |
| `vbash/corpus_test.go` | 全量语料回归：192 条基准命令逐条过词法，不得死循环/意外报错 |
| `vbash/testdata/bench_commands.json` | 从基准 `.case` 导出的命令清单（测试输入） |

### 实现要点

- **引号状态机**：单引号内完全字面；双引号内只有 `$` `` ` `` `"` `\` 四者转义；
  `$'...'` 按 ANSI-C 解释 `\n \t \r \a \b \f \v \\ \' \" \e`；词内 `\` 转义下一个字符。
- **词间续行与词内续行**：`abc \<newline> def`（换行后有空格）是两个词；
  `abc\<newline>def`（紧接）拼接成 `abcdef`。两者行为已用真 bash 核对。
- **heredoc**：`<<` / `<<-`；终止符可单/双引号或反斜杠引用（引用即禁用体内展开）；
  多个 heredoc 按出现顺序排队，栈式逐个读取；终止符后同一行的剩余命令继续正常扫描。
  未闭合时按 EOF 截断（与 bash 一致，不报错）。
- **CRLF**：输入先归一 `\r\n` → `\n`（规划 §5.2 要求）。

### 与规划的偏差与自定决策

| # | 情况 | 处理 | 理由 |
|---|---|---|---|
| S1-1 | `$((...))` 与 `$(...)` 在词法阶段就整体识别（跳过内部括号配对） | 词法层给出单个 `Word` token，内部结构留给 S5 展开阶段再解析 | 若词法阶段就切开，`$(printf 'a\nb')` 里的引号会污染外层状态机 |
| S1-2 | `(` `)` 原本在 `matchOp` 里返回 `OpNone, 0`，导致**原地死循环** | 新增 `OpLParen` / `OpRParen` 两种操作符 token | 死循环是实施中发现的真 bug；`( )` 是子 shell/函数定义必需 token |
| S1-3 | 反引号在词法层直接 `UnsupportedError` | 保持（规划 §3.4 明确不做） | 早报错比执行到一半失败更清晰 |
| S1-4 | 未闭合引号报 `SyntaxError`，未闭合 heredoc **不报错** | 两者区别对待 | 与真 bash 一致：引号未闭合退出码 2；heredoc 未闭合只警告并按 EOF 截断 |
| S1-5 | `;;` 暂按两个 `OpSemi` 处理 | 未单独建 `OpDSemi` | `case` 属 P2，到 S7 再补 |
| S1-6 | `2>&1` 词法形态是 `Word("2") OpGreatAmp Word("1")` | 不在词法层合并 | fd 重定向的识别属解析层（S2）职责 |

### 验收

- `go test ./vbash/` 全绿；192 条基准命令词法全部通过（1 条按设计不支持=反引号，2 条按预期报语法错误=未闭合引号）
- `go build ./... && go vet ./...` 全绿；`make vbash-check` 仍 193/193（本轮未触碰基准与 `tools/shell`）
