# battlelab

tanya 与 ivan 共用的 agent 核心库（Go）。模块路径 `github.com/LaoQi/battlelab`。
本文件只记现行约束，细节见 `docs/`；变更记录一律写根目录 `CHANGELOG.md`（新条目置顶）。

## 设计约束

- **定位是库**：只收「多个前台都要用」的东西；表现层（REPL、行编辑、终端视图、通知行为）与终端所有权一律留在调用方
- **库内不预设品牌**：全局说明（AGENTS.md）路径、本地会话目录名（`Config.LocalDir`）、User-Agent 文本都由调用方注入；库不读 yaml、不读环境变量、无配置加载机制
- **库内不提供具体通知实现**：通知载荷与外部程序调用属于前台；库只在 `ctty` 提供终端原语（`Bell`/`NotifyOSC` 是写控制终端的原语，不是通知语义）
- 依赖极简：仅 `golang.org/x/sys`，新增依赖需先讨论
- `agent`/`tools`/`ctty` 之间：`agent` 零内部依赖，`tools → agent + ctty`，`ctty` 零内部依赖；`tools` 不依赖任何 `render/*`
- `agent` 的两条硬约束（沿用 tanya 口径）：事件扇出只有 `agent.Sinks`（装配期固定、同步串行、消费者不得阻塞/panic/反向调用）；会话文件 append-only + system 快照冻结是**优化手段**、非红线，不构成设计取舍依据
- 交接有两条路，别混：模型自驱动的 `next_session`/`RequestHandoff`（回合内置 pending、仅正常回合出口落地）与外部强制的 `ForceHandoff`（回合外同步复位，库里用 `turning` 拒绝回合内调用）；落地共用 `settleHandoff`，`TakeHandoff` 只服务前者。见 `docs/session-handoff.md`、`docs/force-handoff.md`
- 生命周期钩子只有 `agent.WithHooks`：**只认接口实现**（八个切点接口，一实例可同时实现多个、同切点顺序 = 注册顺序、`nil` 忽略、一个切点都没命中则 `New` 报错），装配期固定、无运行期注册；钩子**无返回值、不参与控制流**——通知/转段等写入一律走 `Agent` 公开方法，校验与时机由各方法自负（事件 = 出站观察面，钩子 = 入站时机面）；钩子**经 `agent.FromContext(ctx)` 取驱动它的实例**调公开方法（值只在钩子边界的 ctx 里、工具与 LLM 请求的 ctx 不带）；可阻塞（库不加超时）、不得 panic 逃逸、不得调 `NewSession`/`LoadSession`/`Fork`/`SwitchWorkspace` 等撕碎回合假设的方法。见 `docs/agent-hooks.md`
- 工具 = 调用方注入（`agent.WithTools` 保序在前）+ 自带 `next_session`/`agent_custom`（恒末两位）；装配期一次合成、运行期冻结，无运行期注册 API
- 工具契约类型与工具侧常量在 `tools/types`，`agent` 与 `tools/*` 都只依赖它：判据是 `go list -deps ./tools/... | grep battlelab/agent` 为空。该包只放接口、结构体与常量/数据；归一化、裁剪缩放这类行为留在各自包实现。`agent` 的别名集中在 `agent/types.go`，只保留包外有引用的名字（包内自用的一律写 `types.X`）
- 平台分片一律白名单：`linux`/`darwin`/`windows` 各一个装配文件，posix 共享实现落 `linux || darwin`，其余平台 stub；`make cross` 逐包编译测试二进制拦漏标
- 测试包边界：需要上层包（如 `readline`）的集成用例放**调用方仓库**（tanya 的 `integration/`），不得在本库引入反向依赖
- 代码不添加注释，除非用户明确要求

## 结构

```
agent/   回合核心：Config 校验 / LLM 双协议（chat、responses）/ 回合循环 / prompt 组装（基座 + 全局说明 + 项目说明）/
         会话存储与归档 / 交接（next_session、Continue）/ 统计 / 工具注册与 agent_custom / 图像引用取值与 token 估算
tools/   标准工具集的门面：契约类型与常量（`Tool`/`ToolResult`/`Output`/`Console`/`Lease` 等）在 `types.go` 转出口，`Standard(ShellConfig, ImageConfig)` 装配标准集与顺序，`NewShellRuntime` 与进程级函数（`ProtectTerminalSignals`/`IsSessionHost`/`RunSessionHostIfRequested`）各一行转发；shell/ = run_shell（借出终端经注入的 Console 窄接口；`shell` 取值写 `vbash` 即走进程内 vbash 解释器，无独立开关；`interactive` 的外部命令由会话宿主进程承载，调用方入口须调 `RunSessionHostIfRequested`；`ShellRuntime` 收拢 Resolve/围栏/旁路执行/引号/环境段/退出收割）；image/ = read_image 与图像原语（魔数识别、尺寸、裁剪、缩放、EXIF 方向）；
         builtin/ = get_time/get_env/calc；types/ = 工具契约（Tool/Interactive/ToolDef/ToolResult/Output/Stream/Chunk/ImageRef/FuncTool 与工具侧文案常量），零内部依赖，只放类型与数据
vbash/   虚拟 bash 解释器（实验特性）：词法/解析/内建执行，外部程序透传；不依赖 tools/。
         解析一次到底：$()/${…}/$(( ))/heredoc 体都在 `Parse` 期解析完，执行期不再解析源码
         （见 `docs/vbash-impl.md` S10 的四条不变量）
ctty/    控制终端原语：/dev/tty、termios、模式复位/光标锚点、探测器、信号面（SIGTERM/SIGHUP/SIGINT/SIGWINCH/SIGQUIT）
```

各模块行为细节见 `docs/`：

- `agent-control-tool.md` — `agent_custom` 契约（含 schema golden，测试守护）
- `ctty.md` — 控制终端统一抽象与平台收敛
- `shell-tool.md` — `run_shell` 组件化
- `agent-event-seams.md` — 事件词汇表与消费者接缝
- `agent-hooks.md` — 生命周期钩子（`WithHooks`：八切点表、装配与调用契约、入参、典型用法）
- `force-handoff.md` — 外部强制复位（`ForceHandoff`：三指标、摘要请求形态、失败面、与两条交接路径的关系）
- `session-archive.md` — 会话归档卷
- `session-handoff.md` — 会话交接（`/next` + `next_session`）
- `cache-probe.md` — prompt cache 实测与台阶
- `reasoning-replay.md` — `responses` 协议思维链回传：兼容面实测、计费矩阵与双写形态决策
- `extraction.md` — 本文库的抽取边界与判据
- `vbash.md` — 虚拟 bash 方向的语料分析（分层/引号/heredoc/外部程序边界）
- `vbash-bench.md` — 虚拟 bash 回归基准（`testdata/vbash-bench/`，离线手动运行）
- `vbash-plan.md` — 虚拟 bash 的特性范围与实施规划（边界、特性矩阵、跨平台归一、分步门槛）
- `vbash-impl.md` — 虚拟 bash 的实施记录（按阶段记偏差与自定决策）
- `vbash-capability.md` — 虚拟 bash 的能力清单（已支持/不支持/与真 bash 的已知差异）
- `vbash-open-issues.md` — 虚拟 bash 的遗留问题清单（接入前必须决策/修复的条目，修完即删）

这些文档 2026-10-22 随 `agent`/`tools`/`ctty` 从 tanya 迁入；文中 `tanya 的 …` 前缀指 tanya 仓库的同名文档。

## 构建与测试

```bash
go build ./... && go vet ./...          # 构建 + 静态检查
go test ./... && go test -race ./...    # 全量测试 + 竞态
make cross                              # darwin/windows 的 vet + 测试编译
make vbash-check                        # 虚拟 bash 基准自检（需 bash + python3，非 Go 测试）
```

调用方：`tanya`（终端前台）、`ivan`（常驻后台），依赖已发布版本；本地联调时临时写 `replace ../battlelab`。

**跨实现差分必须在隔离环境内做**：把真实命令同时交给两个实现执行（如 vbash 与宿主 bash 对比输出）
属于**执行未知代码**，一律在容器 / mount namespace / 只读 bind mount 内跑，或退一步只跑不触达文件系统的
纯内建用例。**不得以「子进程 cwd 指向临时目录」代替隔离**——命令内部的 `cd` 不受 `exec.Cmd.Dir` 约束；
只读命令也可能带写标志（`sed -i`/`sort -o`/`find -delete`/`date -s`/`awk 'print > f'`）或触达外部介质。
背景见 `docs/vbash-capability.md` §5.2。
