# run_shell 组件化：shellTool 设计与实施

> 归属（2026-10-22）：本文随 `agent`/`tools`/`ctty` 从 tanya 迁入 `battlelab`。文中历史段落引用的 tanya 时代路径按迁移映射对照：`agent/shelltool.go`→`tools/shell/`（符号对照见正文 2026-09-28 更正段）、`agent/builtin.go`→`tools/builtin/`、`agent/tools.go` 的工具注册即本仓 `agent/tools.go`；`tools/shell/view`、通知实现等表现层留在 tanya（`views/shell`、`notify`）。`tanya 的 …` 前缀指向 tanya 仓库里的同名文档/文件（本仓没有）；本仓文档见 `docs/`（`agent-control-tool.md`、`ctty.md`、`shell-tool.md`、`agent-event-seams.md`、`session-archive.md`、`session-handoff.md`、`cache-probe.md`）。

状态：**S1–S4 已实施**（组件落在 `agent/shelltool.go`，包级可变状态清零；tanya 的 `AGENTS.md`/tanya 的 `docs/design.md`/tanya 的 `docs/interactive-tty.md` 已同步）。本文保留设计意图与决策，落地偏差见 §15。**更正（2026-09-14）**：§12 表中的 `envSection(profile)` 签名已变为 `envSection(cwd, profile)`（构造期调用一次、`envProbeFunc` 注入删除），见 tanya 的 `docs/design.md`《环境段（envprobe）》。**更正（2026-09-15）**：§7 表中的 `ToolDefs(tool *shellTool)` 已被 `Tool` 接口 + `toolRegistry`（`agent/tools.go`）取代——清单改由 `allTools()` 编译期显式组装、`defs()` 注入 client；`run_shell` 的描述/参数 schema/args 解析随之下沉进 `agent/shelltool.go`，内置三件套进 `agent/builtin.go`。**更正（2026-09-25）**：


**更正（2026-09-27，控制台层 S5）**：终端一侧的落地形态已变——`Bridge`/`TTYBridge` 收编为 `Console` + `Lease`（接口定义在 `tools/types`，`tools/shell` 以别名导出），普通命令的 stdin 由 `LendStdin` 发空设备（`os.DevNull`，不再直通终端）、不再移交前台组，挂起探测（`waitShell` 轮询 / `ProcessStopped` / `Result.Stopped` / `MsgStopped`）删除，`interactive` 借不出即报错。§5「唯一需要串行的是物理资源」的实际落点是实例级 `ttyMu` 覆盖 `LendStdin`/`LendFull`，结论不变；现行口径见 tanya 的 `docs/terminal-console.md` 与 tanya 的 `docs/design.md`《run_shell》。**更正（2026-12-03）**：`Console`/`Lease` 作为工具契约的一部分移入 `tools/types`，`tools/shell` 与 `readline` 两侧均为别名，`main` 直接注入 `readline.NewConsole()`，`consoleForShell` 适配器删除。**更正（2026-09-28，分层收口 S5）**：`run_shell` 的**表现层视图**外置到 `tools/shell/view`（参数区与结果区，经 `present.ToolView` 注册、`main` 注入 `repl.WithToolViews`），`notify_cmd` 的命令构造外置到 `tools/shell.CommandNotifier`——`repl` 不再导入 `tools/*`，见 tanya 的 `docs/layering-refactor.md`。`run_shell` 已整体外置到 `tools/shell`——`shell.go`/`shelltool.go`/`tty_bridge.go`/`shell_platform*.go` 分别成为 `tools/shell/shell.go`、`tool.go`、`bridge.go`、`platform*.go`，`shellTool`→`Tool`、`shellToolConfig`→`Config`、`newShellTool`→`New`、`ShellResult`→`Result`、`TTYBridge`→`Bridge`、`ResolveShell`→`Resolve`；`Config.Workspace` 由字符串改 `func() string` 活取（`main` 传 `a.Workspace`，`/switch` 后自动跟随、工具不再随换区重建），标准集由 `tools.Standard` 装配注入。下文 §1–§16 的构造与字段结论仍成立，符号名按此对照。

**更正（2026-09-24）**：`envSection` 已整体移出 `agent`——环境段改由 `main` 组装（`main.systemBase` = 内置提示词 + 环境段，经 `agent.WithSystemPrompt` 注入为基座），`agent` 删除 `envSection`/`Agent.env`/`runtimePrompt`/`EnvReporter`，环境段同时去掉 `CWD` 行；shell 执行契约常量改为导出（`ShellTimeoutSec`/`ShellInteractiveTimeoutSec`/`ShellTimeoutLimit`/`ShellMaxOutput`），`ShellInvocation` 增 `Name` 字段供 `main` 拼 SHELL 行，见 tanya 的 `docs/design.md`《系统提示头部（env 段）》。本文其余部分保留当时的实施记录。
相关的诊断与评估过程见 tanya 的 `docs/design.md`《架构》（原 tanya 的 `docs/open-questions.md` B1 的诊断记录已随方案落地清理）。

## 1. 要解决的问题

shell 执行层没有所有者，三条症状同一根因：

- `resolveShellCwd` 是包级自由函数，拿不到"谁的工作区"，只能在**参数穿线**（当前 `base` 参数：`RunShellResult` 6 参、两个相邻 string）与**现查环境**（`os.Getwd()`）之间二选一
- 包级可变状态三组：`shellRuntime`（`InitShell` 缓存 + 懒解析 + mutex）、`shellLookPath`、`ttyBridgeCur`
- LLM client 伸手读包级工具清单：`agent/llm.go` 与 `agent/llm_responses.go` 的请求组装调 `ToolDefs()`，而 `ToolDefs()` 内部读 `ShellRuntime()`

组件化的目标不是"多一个类型"，而是给这些状态一个**所有者**：由 `Agent` 在装配期定格，之后只读（`workspace` 随 `/switch` 由 `Agent.loadWorkspace` 换新实例）。

## 2. 定位与四条硬约束

| 约束 | 含义 |
|---|---|
| 参数可构建 | 构造只吃参数（含注入的函数），不读环境、不依赖包级状态 |
| 可测试 | 解析/展开/桥接/失败路径都可在无 chdir、无全局注入的前提下单测 |
| 可重入 | `run` 可被并发调用；实例字段构造后只读，每调用状态全在栈上 |
| 禁读环境 | 组件内部不得出现 `os.Getwd`/`os.UserHomeDir`/`os.Getenv`/`exec.LookPath`/`runtime.GOOS` |

保留的副作用只有两件（工具本职）：启动子进程、打开 `/dev/tty` 交接终端。
`time.Now()`（只为 `Duration` 字段）记账保留，不做时钟注入（属过度设计；将来要做确定性录制再加 `now func() time.Time`）。

## 3. 类型与文件布局

```go
// agent/shelltool.go（新增）
type shellToolConfig struct {
	Override  string                      // cfg.Shell
	LookPath  func(string) (string, error)
	Home      string                      // ~ 展开用，注入
	Workspace string                      // 相对 cwd 的基准，注入
	Bridge    TTYBridge                   // nil = 不启用桥接
	Programs  []string                    // nil = shellProgramCandidates
}

type shellRequest struct {
	Command     string
	TimeoutSec  int
	Interactive bool
	Cwd         string
}

type shellTool struct {
	profile   *shellProfile          // 只读
	programs  []string               // 只读
	workspace string                 // 只读
	home      string                 // 只读
	bridge    TTYBridge              // 只读
	ttyMu     sync.Mutex             // 唯一可变字段：真实终端租约
}

func newShellTool(cfg shellToolConfig) (*shellTool, error)
func (t *shellTool) run(ctx context.Context, req shellRequest) *ShellResult
func (t *shellTool) resolveCwd(cwd string) (string, error)
func (t *shellTool) toolDesc() string
func (t *shellTool) invocation() string   // env 段 SHELL 行用
```

文件布局：

- `agent/shelltool.go`（新增）：`shellTool` / `shellToolConfig` / `shellRequest` / 构造 / `run` / `resolveCwd` / `toolDesc` / `invocation`
- `agent/shell.go` 退化为"解析器 + 叶子"：`ShellResult`/`ShellChunk`/`streamCapture`/`writeStream`/`shellArgs`/`waitShell`/超时常量 + `shellProfile`/`resolveProfile`/`newProfile`/`probePrograms`（纯构造器，只收 `lookPath`；候选链取自平台抽象 `platform.Candidates`，算法 `firstAvailable` 可注入候选）
- 平台文件收敛为平台抽象：`shell_platform.go`（无 tag，表定义 + `fillDefaults` 零值兜底 + `ProtectTerminalSignals`）、`shell_platform_posix.go`（`linux || darwin`，共享实现）、`shell_platform_linux.go`（`linux`，`/proc` 挂起探测）、`shell_platform_darwin.go`（`darwin`，`sysctl` 挂起探测）、`shell_platform_windows.go`（`windows`，`taskkill` 树杀）、`shell_platform_stub.go`（其余平台），取代 `shell_unix.go`/`shell_other.go`/`shell_proc_*.go`/`shell_candidates_*.go`；tty 组（原 `shell_tty_unix.go`/`shell_tty_stub_unix.go`）后随 `ctty` 抽包删除（`docs/ctty.md`）
- `agent/tty_bridge.go`：保留 `TTYBridge` 接口，删包级注入，改 Option

## 4. 隐式依赖注入表

| 现状（自行读取/全局） | 改造后来源 |
|---|---|
| `os.Getwd()`（`RunShell` 包装、`base` 参数） | `shellToolConfig.Workspace`（`agent.New` 读一次） |
| `os.UserHomeDir()`（`shell.go` 的 `~` 展开） | `shellToolConfig.Home` |
| `runtime.GOOS`（`resolveShellRuntime`/`resolveProfile`） | 删除：平台差异改由编译 tag 装配的 `shellPlatform` 表提供，不再进 config |
| `exec.LookPath`（包级 `shellLookPath` 变量） | `shellToolConfig.LookPath` |
| 包级 `shellRuntime`/`shellRuntimeMu/Cur/Set/Err` | 删除，取值全部来自 config |
| 包级 `ttyBridgeCur`/`ttyBridgeMu` | `shellToolConfig.Bridge`（来自 `WithTTYBridge` Option） |
| `openForegroundTTY()` 打开 `/dev/tty` | 保留（工具本职副作用） |
| `time.Now()` | 保留（记账） |

## 5. 可重入与并发契约

- **字段只读 + 每调用局部状态**：`ShellResult`、`streamCapture`、`exec.Cmd`、pty/tty 句柄、计时全在调用栈上；`run` 可被并发调用而不共享可变状态
- **唯一需要串行的是物理资源**：真实终端（前台进程组 + raw mode）进程内只有一份。凡触碰它的路径——桥接 `Attach`、`ctty.Open` + 前台移交——由实例级 `ttyMu` 串行。这不是妥协而是物理限制的显式化：两个子进程不可能同时拥有终端前台组
- **今天等价于 `run` 串行**：当前所有调用都尝试交接终端。将来要真正并行，需要的不是拆锁，而是把"是否需要终端"变成显式输入（`shellRequest` 加字段，或按 `Interactive` 与宿主能力判定），让读文件/grep 之类完全不碰 `ttyMu`；这一步留给并行调度落地时做（见本节末"并行工具调用：预留"），组件内部到时无需改动
- **并发验收用例**：`-race` 下 N 个 goroutine 并发 `run` 非交互命令，断言各自 `ShellResult`（stdout/退出码/耗时）互不串扰

**并行工具调用：预留，不实施**（原 tanya 的 `docs/open-questions.md` A8；`agent` 的 `runTurn` 现为顺序 `for _, tc := range resp.ToolCalls` + 顺序 `EventToolStart/End` + 顺序 append history）：

- **需求侧：无**。当前唯一主工具是 `run_shell`（`builtin` 三个为小型纯计算），模型一次返回多个 `tool_calls` 时顺序执行是正确行为——顺序确定、事件不交错、history 顺序稳定；并行只省墙钟时间，而同一回合的多条命令常有数据依赖。协议层支持多 `tool_calls`（chat 按 `tc.Index` 合并增量、responses 按 item）
- **组件侧已就绪**：字段构造后只读 + 每调用状态全在栈上 = `run` 可并发调用；`shellRequest` 是纯请求值对象、组件不回连调度层 → 并行调度落地时组件内部无需改动
- **真正的约束（落地时的核心决策）**：并行与"stdin 直通可应答密码"互斥——`runShellForeground` 无条件 `openForegroundTTY()` + 交接前台组 + stdin 接 tty，而同一时刻只有一个进程组能拥有终端前台。并行化必须选一种降级契约：并行批次中最多一个 interactive、其余降级为无 tty stdin（牺牲应答能力）；或仅对显式声明不需终端的命令并行
- **届时改动清单**（全在调度侧）：① 把"是否需要终端"变成显式输入（`shellRequest` 加字段，或按批次约定判定——§13 第 4 条已预留该决策），使不碰终端的调用不拿 `ttyMu`；② `EventToolStart/End` 填 `ToolIndex`/`ToolID`（字段已在 `agent/event.go`，当前只有流式 `EventToolCall` 填）；③ history 按 index 收敛（并行执行、**顺序 append**，协议要求 tool 消息与 `tool_calls` 一一对应且同序）；④ `toolView` 支持多块（现为单块状态机：`dirty`/`justEnded` + 单条 `heartbeat`；渲染已追加化，无"上移 N 行"）并定义中断时部分结果的收敛语义
- **不变量**：不得现在加死字段（无写入方、无判定方的 `NeedsTTY` 之类，与已清掉的 `Profile.Unicode`/`Level256`/`RGB` 同类）

## 6. 装配点（`agent.New`）

```go
cwd, err := os.Getwd()                       // 装配点读一次
home, _ := os.UserHomeDir()                  // 装配点读一次
tool, err := newShellTool(shellToolConfig{
	Override: cfg.Shell,
	LookPath: exec.LookPath, Home: home,
	Workspace: cwd, Bridge: bridge,      // 来自 WithTTYBridge Option
})
if err != nil {
	return nil, err                      // 保留"启动即要求可用 shell、无降级路径"
}
client := NewClient(cfg, ToolDefs(tool.profile))   // 工具清单随 client 定格
```

## 7. 消费者改造

| 位置（组件化前） | 现状（组件化前） | 改后 |
|---|---|---|
| `dispatch`（`agent.go`） | `RunShellResult(ctx, cmd, timeout, interactive, cwd, a.cwd)` | `a.tool.run(ctx, shellRequest{Command:…, Cwd:…, TimeoutSec:…, Interactive: interactive})` |
| `envSection`（`envprobe.go`） | 内部读包级 `ShellRuntime().profile` | 签名加 `profile *shellProfile`（保持纯函数）；`runtimePrompt()` 传 `a.tool.profile` |
| `describeShell`（原 `runShellDesc` 转发层，`agent.go` → `shelltool.go`） | 收 `*shellRuntime` | 收 `shellPlatform` + `*shellProfile` + `[]string`（描述还需要可用程序清单；能力句、清单与平台名同取自平台抽象 `platform.Capabilities`/`platform.Programs`/`platform.GOOS`，2026-09-16 收敛 GOOS 到表并删转发层） |
| `ToolDefs()`（`agent.go`） | 内部读 `ShellRuntime()` | 纯函数 `ToolDefs(tool *shellTool)`（描述依赖 profile+programs，收组件而非单 profile） |
| `agent/llm.go` / `agent/llm_responses.go` | 每次请求调包级 `ToolDefs()` | `NewClient(cfg, tools []ToolDef)` 构造期注入，请求组装读 `c.tools` |
| `main.go` | `agent.InitTTYBridge(readline.NewTTYBridge())` | `agent.New(cfg, agent.NoSave(*noSave), agent.WithTTYBridge(readline.NewTTYBridge()))` |
| `Option`/`NoSave`（`agent.go`） | `func(*Agent)`，选项在构造后应用 | `func(*Options)`（`Options{noSave, bridge}`），构造前算出，bridge 供 `newShellTool` 使用 |
| `shell_test.go` | `RunShell(ctx, cmd, timeout)` | 测试内构造 runner 后 `run(...)` |

> 2026-11-26 变更：上表 `NewClient(cfg, tools)` 这一行描述的是当时的形态；`NewClient` 现已去掉 `tools` 形参，请求形态由调用方逐次给出（`Client.Request(ctx, LLMRequest{Messages, Tools}, sink)`），见 `force-handoff.md` §4。

## 8. 删除 / 保留 / 新增

**删除**（已完成，`rg` 归零）：`InitShell`、`ShellRuntime`、`shellRuntime`、`shellRuntimeMu`/`shellRuntimeCur`/`shellRuntimeSet`/`shellRuntimeErr`、`shellLookPath`、`resolveShellRuntime`、`RunShell`、`RunShellResult`、`resolveShellCwd`（→ `shellTool.resolveCwd` 方法）、`InitTTYBridge`/`currentTTYBridge`/`ttyBridgeMu`/`ttyBridgeCur`。

**保留**：`ShellResult`/`String()`/`ShellChunk`/`streamCapture`/`writeStream`/`shellArgs`/`shellExitCode`/`effectiveShellTimeout`/`statState`/`waitShell`；`shellProfile`/`resolveProfile`/`newProfile`/`probePrograms`；进程/信号平台文件（后续收敛为平台抽象 `shell_platform*.go`：`shellExitCode`→`platform.ExitCode`、`statState` 移入 posix 平台文件，见 tanya 的 `docs/design.md`《shell》）；tty 能力常量后迁至 `ctty.Supported`（`docs/ctty.md`）。

**新增**（已完成）：`shellTool`、`shellToolConfig`、`shellRequest`、`Options`、`WithTTYBridge`。

## 9. 不变量（改造必须保持）

1. shell 解析失败 → `New` 报错退出，无 noshell 降级路径
2. profile 非空不变量：`run_shell` 恒定注册、env 段恒定输出 SHELL/TIMEOUT/OUTPUT 行
3. 工具清单**顺序与内容字节级不变**（改造验收口径：改造前后 wire 请求体一致即证明无行为变化；「运行期顺序稳定」是运行要求，与开发期改动无关，见 `docs/cache-probe.md`）
4. 进程 cwd 不变（全程不 `os.Chdir`）；默认目录取当前工作区（`/switch` 后随工作区变），`cwd` 参数只设 `cmd.Dir`，且桥接与回退两条路径都设置
5. bridge 未注入或 `Prepare` 失败 → 回退 foreground
6. 输出头尾截断、超时（60/300/900）、`128 + signum`、中断与挂起标记语义不变；**切点对齐 UTF-8 边界**（`runeBoundary`/`rollTail`，字节上限不变），不得按字节硬切劈开多字节字符

## 10. 测试策略

| 测试类型 | 现状做法 | 改造后 |
|---|---|---|
| profile 解析 | 改包级 `shellRuntime`（`withShellRuntime`）+ `InitShell` 缓存语义 | 算法层注入候选（`firstAvailable([]string{"pwsh", "powershell"}, stub)`）覆盖优先级与错误路径，平台候选链由 tag 化用例断言（`shell_platform_{posix,windows}_test.go`），表完整性由无 tag 用例守卫（`TestPlatformComplete`）——已落地（`TestFirstAvailable*`/`TestResolveProfileUsesPlatformCandidates`/`TestNewShellTool*`） |
| 相对 cwd | 依赖进程 cwd 或 chdir | `Workspace` 注入，**不再需要 chdir**——已落地（`TestShellToolResolveCwdInjected`） |
| `~` 展开 | 依赖真实 `$HOME` | `Home` 注入，可测成功与失败两条分支——已落地（含 `~user` 不支持、基准缺失） |
| 桥接路径 | `InitTTYBridge(fake)` + Cleanup 复原 | 构造时注入 fake bridge——已落地（`bridgeTool(t, fake)`，全局桩用例删除） |
| 并发 | 不可能 | 并发 `run` 用例（§5）——已落地（`TestShellToolConcurrentRun`，8 路 `-race` 绿） |
| 门控 E2E | `TTY_E2E` / `TTY_E2E_REUSE` | 保持，用于验证组件化未破坏真实 tty 路径 |

副作用：**测试顺序无关**——不再存在"包级值被先跑的测试定格"的路径（本轮 `cwd` 实现中曾被这一点咬到）。

## 11. 分步实施

| 步 | 内容 | 验证 |
|---|---|---|
| S1 | 新增 `shelltool.go`；`Agent` 持有 `a.tool`；`dispatch` 改走组件；`resolveCwd` 读 `t.workspace`（`base` 参数与 6 参形态消失）；旧包级入口暂留 | ✅ 与 S2 合并落地（S2 删掉包级状态后 `RunShellResult` 无法编译，故旧入口未暂留，直接随 S4 清理掉） |
| S2 | `envSection(profile)`、`runShellDesc(profile)`、`ToolDefs` + client 注入；删全部 shell 包级状态与 `shellLookPath` | ✅ 全量 + `-race` 绿；`rg` 归零；工具清单与 env 段经 worktree 对拍与 HEAD **逐字节一致** |
| S3 | `WithTTYBridge` Option，删 `InitTTYBridge`/`currentTTYBridge`；main 改接线 | ✅ 已完成（`Options{noSave, bridge}`；门控 E2E 需真实 tty，未在本机执行） |
| S4 | 清理导出面（删 `RunShell`）；测试 helper 收敛；新增并发用例；文档同步（AGENTS/design/interactive-tty） | ✅ 已完成（`RunShell*` 随 S2 删除；helper 见 §10；并发用例 `-race` 绿；三份文档已同步） |

## 12. 收益 / 代价

**收益**：工作区归属明确（参数之争根治）；包级可变状态净减三组；LLM client 不再伸手读包级工具清单；测试注入从"改全局 + 复原"变成"构造时给值"，并顺带消除测试顺序耦合；`Agent` 少一类职责，为拆分铺接缝。

**代价**：`New` 每次构造多约 21 次 `LookPath`（可从组件上移到进程级 memo，若实测在意）；改动跨 `shell.go`/`agent.go`/`envprobe.go`/`llm.go`/`llm_responses.go`/`tty_bridge.go`/`main.go` + 5 个测试文件；删除部分导出符号（本仓库惯例：模块非公共库，仓库内调用点同步）。

## 13. 决策记录（全部按推荐采纳）

1. bridge 与 shell 同轮组件化（S3），同属"去包级单例"
2. `ToolDefs` 改纯函数 + client 构造注入（而非让 client 继续读包级/Agent）
3. `HOME` 也走注入（由"禁读环境"直接推出）
4. "终端租约"暂不提前提为 `shellRequest` 字段，等并行调度落地时再加，避免猜错抽象
5. `time.Now()` 不注入（记账）

## 14. 与当前代码的关系

原 `cwd` 参数实现（`RunShellResult` 6 参 + `base`）的过渡形态已随本轮删除：`base` 被 `shellTool.workspace` 取代，请求形态收敛为 `shellRequest`，tanya 的 `docs/design.md` 的 run_shell「执行目录」段与组件化说明已同步改写。

## 15. 落地偏差记录（实施时定稿）

1. `ToolDefs(tool *shellTool)` 而非 `ToolDefs(profile)`：`run_shell` 描述同时依赖 `profile` 与 `programs`，收组件避免两个参数各传一半；实现上 `ToolDefs` 调 `tool.toolDesc()`（`toolDesc` 是设计的组件方法，由此有了实际调用点）
2. `envSection(cwd, probe, profile)` 保留 `profile` 参数而不收组件：守"纯函数/收参数"红线，组件只作为取 profile 的来源（`a.tool.profile`）
3. `shellTool.invocation()` 未落地：env 段的 SHELL 行直接用 `profile.invocation()`，包一层方法只会成为死代码
4. `RunShell`/`RunShellResult`/`resolveShellCwd` 提前到本轮删除：S2 删包级状态后它们无法编译，故 S1 未"暂留"旧入口
5. S1 原计划的"过渡双解析"（`New` 里既 `InitShell` 又 `newShellTool`）未出现：改用单一解析路径（`New` 只调 `newShellTool`），避免 `shell:` 覆盖在描述/环境段短暂失效
6. `Option` 签名从 `func(*Agent)` 改为 `func(*Options)`：`bridge` 必须在构造 shellTool 之前算出来，而 `NoSave` 仍是 `Agent` 字段（构造后赋值）；`NoSave`/新增 `WithTTYBridge` 的对外用法不变
7. A6（原 B6，构造缺项失败语义）定调为沿用 `MsgBadCwd`，不新增文案、不 panic
8. `newShellTool` 的 `Programs` 为 nil 时才探测（`nil` = 未注入）；空切片 `[]string{}` 视为"显式无程序"

## 16. 边界：明确不做的事

组件化收口时一并定下的相邻结论（原件 tanya 的 `docs/open-questions.md` 已删除，内容归于此与 tanya 的 `docs/design.md`/tanya 的 `docs/style-split.md`）：

- **不新立进程事实层（`env` 包）**：`cwd` 的老问题不是"缺全局暴露点"，而是"shell 层没有所有者"——已由 `shellTool` 解决（§1–§4）。进程事实就此收口，不再另设包级暴露点
- **不用 `context` 承载进程事实**：仓库里没有会话级 `ctx`（`repl.Run()` 不收 ctx；ctx 每回合由 `InterruptContext()` 现造、以 `context.Background()` 为根，只承担取消）；读取点之一（cwd 短路径显示）在渲染路径上、手上没有 ctx；`context.Value` 返回 `any` 无编译期保证，且全仓 `context.WithValue` 使用数为 0。结论：ctx 属请求层（取消/超时），进程事实不进 ctx
- **构造缺项的失败语义**：`Workspace`/`Home` 为空（构造方漏传）时沿用 `MsgBadCwd`（`resolveCwd` 对相对路径与 `~` 分别报错），不新增专用文案、不 panic（§15 第 7 条）
- **旧 `cwd` 过渡形态已删**：`RunShellResult` 六参 + `base` 参数不复存在，请求形态就是 `shellRequest`（§14）

## 17. 虚拟 bash 接入（S8，2026-11-04）

`run_shell` 增加一条执行路径：把命令交给进程内的 bash 子集解释器（`vbash`）执行，
不再起 `bash -c` 子进程。**开关就是 `shell` 配置项本身**——`vbash` 与 `bash`/`zsh`/`pwsh`
同级，不是独立的布尔开关：

| 层 | 取值 | 内容 |
|---|---|---|
| `tools/shell.Config` | `Override: "vbash"` | 解析为内置解释器 profile（`profile.Builtin`，不查 `PATH`、不需要磁盘上有这个文件） |
| `tools.ShellConfig` | `Override: "vbash"` | 经 `tools.Standard` 原样转发；围栏由 `ShellRuntime` 注入 |
| `tools/shell.Config` | `Environ` | 解析为内置解释器时**必填**（`func() []string`）：`vbash` 是纯库不读 `os.Environ`，外部命令的环境由此注入；缺失在 `New` 期报错 |
| 判断入口 | `shell.IsBuiltin(name)` | 供调用方判断某个配置值是否指向内置解释器（大小写与首尾空白不敏感），如决定是否接线进程围栏 |
| 宿主 shell | — | 与宿主实际装了什么无关：`pwsh`/`cmd` 宿主的 Windows 上写 `shell: vbash` 同样生效（跨平台归一正是目标），命令仍按 bash 写法；描述走 `describeVbash` |
| 旁路执行 | `shell.Resolve("vbash")` + `Invocation.Run` | `Invocation` 增 `Builtin`：内置解释器时 `Argv` 为空、不查 `PATH`；`Run(ctx, script, RunOptions)` 按 `Builtin` 分派（解释器 / 真实 shell `argv + script`），真实 shell 的平台组杀与 `WaitDelay` 由库配置；`vbash` 保留解析与执行错误，正常执行但状态非零时返回实现 `ExitCode() int` 的错误 |
| 行为 | `interactive: true` | 普通与 `interactive` 同一条执行路径：前台外部命令交**独立会话宿主**承载，后台走调用方本地启动路径（见 §17.1–17.2）；`interactive` 只影响呈现——借 `LendFull` 把虚拟 tty 经双向泵接到真实终端（Linux 起 stdout/stderr 也实时上屏，见 §17.1）。宿主自举失败即报错；借不到终端时 `interactive` 退化为不接终端执行（输出只进工具结果），都不回落系统 shell |
| 行为 | 失败语义 | 不支持的构造/语法错误**直接报错，不回落宿主 shell**（`docs/vbash-plan.md` D9） |
| 行为 | 描述 | 开启时 `toolDesc()` 前置一句「命令由内置 bash 解释器执行（不支持的构造直接报错、不回落系统 shell）」**并列出不支持的构造**（`case`/`[[ ]]`/`(( ))`/数组/函数内改全局变量/`select`/`coproc`），给出替代写法——不列清单模型只能靠报错试错。清单以 `docs/vbash-capability.md` §3.2 为准，由 `MsgVbashDescFmt` + `MsgVbashUnsupported` 拼装，与本行同批更新：误列已支持的构造会让模型无谓回避（进程替换、`${V:off:len}`、算术 `n++` 与 `**`、`set -o pipefail` 曾被误列）；**清单按平台生成**——平台不支持的构造直接进清单（无命名管道的 Windows 追加 `MsgVbashUnsupportedWindows` = 进程替换），清单外不再另写平台说明 |

实现要点：

- 复用既有结果管道：`streamCapture` 截断/`waitBounded` 放弃等待/`Result` 字段语义与 `runForeground` 一致；
  `streamCapture.finish()` 封存后幂等，超时放弃或后台跨轮执行时的迟到写入不再改动结果
- 超时与中断：`waitBounded` 包住 `vbash.RunScript`，解释器内部在 `runList` 每项前检查 `Ctx`，
  纯内建死循环也能在截止时间退出；前台外部命令由会话宿主按组取消，已启动的后台作业不随轮次取消
- `vbash.Config.CancelCmd` 由工具注入平台组杀逻辑；工具的后台分支由解释器按平台建独立进程组。
  会话宿主的取消与分组另走宿主协议
- 错误分流：`SyntaxError` 由解释器按 bash 文案写进 stderr（不再重复进 `Err`）；
  `ExitRequest` 是控制流信号；只有 `UnsupportedError` 与内部错误进 `Result.Err`
- 内置解释器的普通与 interactive 调用都走 `runVbash`：前台外部命令经
  `vbash.Config.Handler` 交会话宿主，后台命令走 §17.2；interactive 借 `LendFull` 接 `ttyRelay` 双向泵（Linux 起
  stdout/stderr 实时上屏，见 §17.1「interactive 的呈现」），非
  interactive 借 `LendStdin` 只为终端锚点（归还时复位内建重定向写真实终端留下的模式污染；
  两种租约不得并用——console 的 lend 记账是状态位）。真实 shell 仍走 `runFull`，
  **借不到终端即报错**，都不回落
- 平台差异收进宿主的 `hostPlatform` 分片：`sessionhost_posix.go`（linux/darwin）自建虚拟 pty、
  `BecomeSessionLeader` 自任会话首进程与前台组，`GPG_TTY`/`SSH_TTY` 指向它；
  `sessionhost_windows.go` 无会话语义，退化为「进程组 + `taskkill /T` 树杀」。旧的
  `PtyLend`/`ConfigureTTY` 平台能力不再是宿主路径的依赖

#### 17.1 会话宿主（2026-11-10 引入，2026-11-16 改自建虚拟 pty）

一个 pts 同一时刻只能属于一个会话。此前每条外部命令各自 `setsid`+`TIOCSCTTY` 抢同一个借出的 pts，
管道各段并发存活时第二段拿到 `EPERM`，表现为 fork/exec 直接失败（`echo x | cat | cat` 报
`Permission denied`）；而「子进程 stdin 是否正好是借出的 slave」这个授终端判据，又把
`sudo ... < /dev/null`、`cmd | sudo ...` 这类显式重定向 stdin 的前台命令误判成后台。

现按真实 bash 的模型改：**每轮只建立一次会话，每个前台作业（一条管道）一个进程组**。宿主也不再
消费调用方借出的 pts——它自建一台虚拟 pty 并成为该 pty 的会话首进程（**但不是前台组**，
见下）；父子进程间只走宿主的 stdin/stdout（9 字节帧头 `type+jobID+len`、8 种帧型，jobID
多路复用并发命令），不依赖 socketpair、`ExtraFiles` 或 `/proc/<ppid>/fd`——这三样在
Windows 上都不存在，而 vbash 要求跨平台一致。

**每个作业一个进程组**（2026-12-08 修）：一条管道的各段共用一个进程组，作业运行期该组就是
终端前台组，宿主自己不在其中——与真实 bash 实测一致（三段管道各段 `pgid` 相同且 `== tpgid`，
bash 自己不在组里）。此前每条命令各自建组、各自 `tcsetpgrp`，一台 tty 只有一个前台组，
管道各段并发启动时谁最后启动谁赢，**非末段的交互程序（`sudo`/`ssh`/`gpg`）于是落在后台组**：
调用方启动时忽略的 `SIGTTIN` 沿 exec 继承下来，后台组读 `/dev/tty` 不排队、直接 `EIO`，
交互程序原地重打提示（实测刷屏）、按键永不消费。现在：

- 解释器给每次 `runPipeline` 分配作业 id（`Runner.JobID()`），同一条管道各段带同一个值
  经协议（`reqPayload.job`）交给宿主；子 shell、命令替换、进程替换各自是新作业。
- 宿主按**到达顺序**选组长（管道段可能是内建命令、根本不产生宿主作业），组长 `Setpgid`
  起自己的组并放行其余段；其余段 `Setpgid+Pgid` 入组，组长起不来或等待超时则退化为自建组。
- 每个前台段启动后都把**作业组**设为前台组并 `SIGCONT`（幂等，不互抢）；前台组**不回收**
  ——宿主只读写 master、不读 tty，下一个作业直接覆盖。
- 宿主把 `SIGTTIN` 恢复默认处置（`ctty.DefaultTTIN`）：窗口期里被停住的段在成为前台组后
  被 `SIGCONT` 唤醒，重试即合法前台读。

| 角色 | 谁 | 做什么 |
|---|---|---|
| 调用方进程 | tanya（入口调 `shell.RunSessionHostIfRequested()`） | 起 stdio 直连的宿主进程；跑解释器；interactive 时借 `LendFull` 接 `ttyRelay` 双向泵 |
| 会话宿主 | 同一可执行文件自举（`BecomeSessionLeader`） | 自建虚拟 pty、是它的会话首进程；按作业建进程组并把作业组设为前台组、stdio 按帧搬运 |
| 解释器 | 调用方进程内（`vbash.RunScript`） | 执行语法与内建；前台外部命令经 `vbash.Config.Handler` 交给宿主 |

要点：

- **自举与就绪握手**：宿主经环境变量置位后走 `runSessionHost`，进循环前回一个就绪字节；
  未接自举的可执行文件在 2s 内**明确失败**（`会话宿主不可用` → 报
  `无法借出终端`），不挂死。宿主的 stderr 收进 4 KiB 环形缓冲，握手失败时作为附加
  信息拼进错误（`errors.Is(err, errHostUnavailable)` 仍成立），否则诊断全丢。
  库自身的测试二进制经 `TestMain` 接线（`tools/main_test.go` 与 `tools/shell/main_test.go`，
  **不带平台 tag**——宿主机制在三个平台都启用）。
- **协议里的路径一律宿主形态**（2026-11-19 修）：`reqPayload.path` 是解释器已解析好的
  可执行文件宿主路径、`reqPayload.cwd` 是 `Runner.HostDir()` 的宿主形态。宿主拿到就
  `exec` 并把 `cmd.Dir` 设成它，**不做任何 PATH 查找与形态转换**——宿主的进程环境与
  解释器的 `$PATH`、`cd` 全无关系，让它自己查会得出另一个结果
  （`PATH=/tmp/x:$PATH; tool` 在这种写法下失效）。
  `argv` 保持用户原文，只把 `cmd.Args[0]` 设回它，子进程的 `$0` 才与 bash 一致。
  注意这是**子进程的 cwd**（`cmd.Dir`），与 §9 不变量 4「进程 cwd 不变（全程不 `os.Chdir`）」
  不冲突：宿主不调 `os.Chdir`，它只是把协议里的目录交给 `exec`。
- **命令起不来 ≠ 宿主不可用**（2026-11-19 修）：宿主对 `cmd.Start()` 失败回报
  `frameStart` 的 pgid=0 并把 `err` 写进 stderr，父进程据此直接取退出码 127，
  不再等满 2s 握手超时后误报「会话宿主不可用」。
- **stdio 三种形态如实搬运**：管道读端（`a | b` 的 b 段）、命令替换的内存 buffer、重定向文件，
  由父进程读出经 `frameIn` 灌进宿主为该命令建的管道；未重定向的 stdin 直接接虚拟 tty
  （`tty`/`test -t 0` 与真实 shell 一致，`emptyStdin()` 是「未接输入」的哨兵类型）。
- **取消走宿主**：命令跑在宿主里，父进程没有它的 `*exec.Cmd`，`CancelCmd` 那条路走不通；
  宿主启动后先回报 pgid，父进程超时/中断时按组 `SIGCONT`+`SIGKILL`（先 CONT 唤醒可能被
  `SIGTTIN`/`SIGTTOU` 停住的组）。
- **前台标记不从 stdin 推断**：`runVbash` 只把前台外部命令发给宿主（`reqPayload.front`）。
  `cmd < /dev/null`、`a | cmd` 照样拿得到虚拟 `/dev/tty`；前台管道任意段都能合法读终端。
- **`ctty` 会话原语**：`BecomeSessionLeader`/`SetForeground`/`IgnoreTTOU`/`DefaultTTIN`。
  宿主 `setsid` 后必须 `IgnoreTTOU`，否则自己做 `tcsetpgrp` 会被停住；`SIGTTIN` 则必须
  **恢复默认**——沿 exec 继承来的 `SIG_IGN` 会让后台组读终端立刻 `EIO` 而不是排队等前台
  （`signal.Reset` 清不掉继承来的 `SIG_IGN`，`DefaultTTIN` 走 `Notify`+`Stop` 实测有效）。
- **interactive 的呈现**：`ttyRelay` 把真实终端按键泵进虚拟 tty；输出上屏分两路——
  虚拟 tty 的输出（`frameTTY`）经 `onTTY` 写捕获并上屏，解释器与外部的 stdout/stderr 经
  `mirrorOutput` 写捕获并由 `newVbashDisplay` 直写桥 pty slave 上屏（Linux 起：`liveVbashOutput`）。
  stdout/stderr 是管道，不经虚拟 tty 的 ONLCR，库侧按流各记一个行尾状态补 `\r`（`lineEndings`）；
  虚拟 tty 的输出已由它的行规程整好 CRLF，原样透传。显示是**尽力而为**：设备必须是非阻塞
  （构造期检查/设置，阻塞时返回 nil 回退旧路径），写满 `EAGAIN` 时丢显示不丢捕获、也不阻塞
  工具收尾（`TestVbashLiveOutputSlowTerminalDoesNotBlockCapture`）；每流独立持锁串行写，
  工具轮取消后不再上屏。中间的桥 pty 被 `relayPipeMode` 设为哑管道（关 `ECHO`/`ECHONL`/`ICANON`/
  `ISIG`/`OPOST`），回显与行编辑职责完全交给虚拟 tty——`sudo`/`ssh` 关掉的回显端到端生效，
  密码不上屏。relay 收尾必须能唤醒阻塞读（`os.File.Fd()` 会把 fd 切回阻塞模式的陷阱见
  `ttyrelay_posix.go`）。非 Linux 无实时上屏（`liveVbashOutput=false`），仍是 `frameTTY` 经桥 pty 上屏、
  stdout/stderr 只进工具结果。
- **全屏程序不在支持范围**：虚拟 tty 的尺寸恒为 0×0（协议无 winsize 帧、无 SIGWINCH 转发），
  `top`/`vim` 这类全屏交互程序不获支持；行式应答（sudo/ssh/gpg/read）才是 interactive 的目标场景。

#### 17.2 后台执行与轮次边界

`runVbash` 设置 `vbash.Config.BackgroundLocal`：简单命令、复合命令、函数及管道的后台外部进程都从调用方直接启动，
不进入本轮宿主。POSIX 上每个本地外部进程有独立进程组（后台管道各外部段并不合成一个进程组），仍在调用方会话中；
若调用方有真实控制终端，`/dev/tty` 可能指向它，而不是本轮虚拟 tty。Windows 使用独立进程组，无 POSIX 式虚拟 tty。

默认 stdin 以及继承的默认输入 fd 别名都替换为空读端；显式重定向和管道输入保留。继承已在前台启动的进程替换端点时，
不会迁移其内层进程。后台输出在本轮结果封存后不再追加；需要完整结果时在同轮使用 `wait`。后台进程可跨轮运行，
由调用方围栏管理（平台边界、`$!` 和 `wait` 语义见 `docs/vbash-capability.md` §4）。

直接使用 `vbash` 库时，`BackgroundLocal` 零值保留由 `Handler` 接管复合后台分支的行为；简单后台外部命令仍走本地路径，
以取得实际 PID。开启该选项可让全部后台外部命令走本地路径。

### 18. 调用方接线

前台接入（`tools.ShellRuntime` + `tools.Standard`）：

```go
rt, err := tools.NewShellRuntime(tools.ShellRuntimeConfig{
	Shell:       "vbash",  // 与 "bash"/"zsh" 同级的取值
	Home:        home,
	Workspace:   func() string { return a.Workspace() },
	Console:     con,
	Environ:     os.Environ,   // 内置解释器时必填
	Interactive: true,         // 内置解释器时接 subreaper 与进程围栏，退出时 Reap
})
if err != nil {
	return err
}
defer rt.Close()
list, err := tools.Standard(rt.Config(), tools.ImageConfig{})
```

用例见 `tools/shell/vbash_test.go` 与 `tools/tools_test.go`（经 `ShellOverride` 能开启、
缺 `Environ` 装配期报错、未指定时不走解释器）；解释器侧语义见 `docs/vbash-capability.md`，接入与执行层变更见 `docs/vbash-impl.md` S8、S13。

**宿主自举是调用方的硬接线**（2026-11-10 起）：`runVbash` 的前台外部命令（普通与 interactive）由「当前可执行文件」自举的
会话宿主承载，因此调用方二进制必须在入口第一步调用 `shell.RunSessionHostIfRequested()`——
被自举时它直接进入宿主循环、不返回：

```go
func main() {
	shell.RunSessionHostIfRequested() // 必须在任何业务逻辑、flag 解析、信号接线之前
	...
}
```

宿主在每轮 `runVbash` 开始时创建，因此漏接会让整次工具调用在执行脚本前报 `无法借出终端`；宿主侧有 2s 就绪超时。
不使用工具的直接 `vbash` 调用与 `Invocation.Run` 旁路无需该宿主。
测试二进制漏接则更糟：`os.Executable()` 自举的是它自己，子进程会去**再跑一遍测试**而不是进
宿主循环，表现为递归自举 + 握手超时（`tools/shell` 上曾表现为 600s panic 超时）。
