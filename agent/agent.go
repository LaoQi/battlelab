package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Agent struct {
	cfg          *Config
	client       *Client
	tools        *toolRegistry
	workspace    string
	home         string
	registered   []Tool
	runDir       string
	history      []Message
	basePrompt   string
	globalAgents string
	prompt       *promptBuilder
	store        *sessionStore
	stats        usageStats
	handoffPend  *pendingHandoff
	lastHandoff  *Handoff
	turning      bool
	toolRound    bool
	noticeQueue  []string
	attachOps    AttachOps
	controlKeys  []ControlKey
	hooks        *hookSet
}

type ResponseInfo struct {
	Duration      time.Duration
	Usage         *Usage
	ContextTokens int
}

type Options struct {
	noSave           bool
	systemPrompt     string
	registered       []Tool
	globalAgentsPath *string
	attachOps        AttachOps
	controlKeys      []ControlKey
	hooks            []Hook
}

type Option func(*Options)

func NoSave(v bool) Option {
	return func(o *Options) { o.noSave = v }
}

func WithSystemPrompt(s string) Option {
	return func(o *Options) { o.systemPrompt = s }
}

func WithTools(tools ...Tool) Option {
	return func(o *Options) { o.registered = append(o.registered, tools...) }
}

// WithGlobalAgentsPath 指定全局说明（AGENTS.md）文件，空串表示不读全局说明。
// 不指定时同样不读全局说明（库不预设路径，由调用方决定）。
func WithGlobalAgentsPath(path string) Option {
	return func(o *Options) { o.globalAgentsPath = &path }
}

// WithControlKeys 追加 agent_custom 的额外键（装配期固定）：键的读写与写前闸门由宿主实现，
// 本包只按契约转发；重名、缺 Read、可写却缺 Write 时 New 报错。
func WithControlKeys(keys ...ControlKey) Option {
	return func(o *Options) { o.controlKeys = append(o.controlKeys, keys...) }
}

// WithAttachOps 注入 attach 发现域能力（agent_custom 的 attach key）；
// 不注入时该 key 报告能力不可用，agent 侧不感知 attach 实现。
func WithAttachOps(ops AttachOps) Option {
	return func(o *Options) { o.attachOps = ops }
}

func New(cfg *Config, opts ...Option) (*Agent, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	var o Options
	for _, opt := range opts {
		opt(&o)
	}
	hooks, err := newHookSet(o.hooks)
	if err != nil {
		return nil, err
	}
	controlKeys, err := normalizeControlKeys(o.controlKeys)
	if err != nil {
		return nil, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	globalPath := ""
	if o.globalAgentsPath != nil {
		globalPath = *o.globalAgentsPath
	}
	a := &Agent{cfg: cfg, workspace: cwd, home: home, basePrompt: o.systemPrompt,
		registered: o.registered, globalAgents: globalPath, attachOps: o.attachOps,
		controlKeys: controlKeys, hooks: &hookSet{}}
	if err := a.loadWorkspace(cwd, o.noSave); err != nil {
		return nil, err
	}
	a.hooks = hooks
	return a, nil
}

func (a *Agent) loadWorkspace(dir string, noSave bool) error {
	sessionDir, archiveDir, runDir := resolveWorkspaceDirs(a.cfg, dir)
	if !noSave {
		if err := os.MkdirAll(sessionDir, 0o755); err != nil {
			return err
		}
	} else {
		runDir = ""
	}
	a.runDir = runDir
	a.workspace = dir
	a.prompt = newPromptBuilder(a.basePrompt, dir, a.globalAgents, a.home, readAgentsFile)
	a.store = newSessionStore(sessionDir, archiveDir, dir, noSave)
	a.tools = newToolRegistry(assembleTools(a.registered, a, a, a.controlKeys...)...)
	a.client = NewClient(a.cfg)
	a.newSession()
	a.store.refresh()
	return nil
}

func (a *Agent) SwitchWorkspace(dir string) error {
	target, err := a.resolveWorkspace(dir)
	if err != nil {
		return err
	}
	if target == a.workspace {
		return fmt.Errorf(MsgSameWorkspace, shortPath(target))
	}
	if err := a.loadWorkspace(target, a.store.disabled); err != nil {
		return err
	}
	a.fireSession(SessionSwitchWorkspace, nil)
	return nil
}

func (a *Agent) resolveWorkspace(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", errors.New(MsgEmptyWorkspace)
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		if a.home == "" {
			return "", fmt.Errorf(MsgBadWorkspace, dir)
		}
		if dir == "~" {
			dir = a.home
		} else {
			dir = filepath.Join(a.home, dir[2:])
		}
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(a.workspace, dir)
	}
	dir = filepath.Clean(dir)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf(MsgBadWorkspace, dir)
	}
	return dir, nil
}

func (a *Agent) Workspace() string { return a.workspace }

// RunDir 返回本实例的接管注册目录；不落盘模式下为空（不入发现域）。
func (a *Agent) RunDir() (string, bool) {
	if a.runDir == "" {
		return "", false
	}
	return a.runDir, true
}

func (a *Agent) ArchiveDir() (string, bool) {
	if a.store == nil || a.store.disabled || a.store.archiveDir == "" {
		return "", false
	}
	return a.store.archiveDir, true
}

func (a *Agent) ApiProtocol() string { return a.cfg.ApiProtocol }

func (a *Agent) SessionDir() (string, bool) {
	if a.store == nil || a.store.disabled {
		return "", false
	}
	return a.store.dir, true
}

func (a *Agent) systemPrompt() string {
	return a.prompt.system()
}

func (a *Agent) LegacyPrompt() bool {
	return a.prompt.legacyPrompt()
}

func (a *Agent) NewSession() {
	a.newSession()
	a.fireSession(SessionNew, nil)
}

func (a *Agent) newSession() {
	a.history = nil
	a.stats.reset()
	a.prompt.reset()
	a.handoffPend = nil
	a.lastHandoff = nil
	a.store.rotate()
}

func (a *Agent) save() error {
	err := a.store.append(a.history, a.prompt.system())
	session := a.store.path()
	if a.store.disabled {
		session = ""
	}
	a.hooks.fireAfterSave(a.hookCtx(context.Background()), SaveInfo{Session: session, Messages: len(a.history), Err: err})
	return err
}

func (a *Agent) LoadSession(id string) error {
	history, system, err := a.store.load(id)
	if err != nil {
		return err
	}
	a.prompt.adopt(system)
	a.history = history
	a.stats.reset()
	a.handoffPend = nil
	a.lastHandoff = nil
	a.fireSession(SessionLoad, nil)
	return nil
}

// AdoptSession 接管一个既存会话文件（另一进程移交）：历史载入、目录随之、
// 首行 system 快照沿用，后续 append 续写同一文件。
func (a *Agent) AdoptSession(file string) error {
	history, system, err := a.store.adopt(file)
	if err != nil {
		return err
	}
	a.prompt.adopt(system)
	a.history = history
	a.stats.reset()
	a.handoffPend = nil
	a.lastHandoff = nil
	a.fireSession(SessionAdopt, nil)
	return nil
}

// FreezeSession 停止落盘（移交给接管方前调用）；UnfreezeSession 在接管未成立时回滚。
func (a *Agent) FreezeSession()   { a.store.held = true }
func (a *Agent) UnfreezeSession() { a.store.held = false }

// AppendNotice 追加一条 user 事实行并落盘（接管事实、接管未成立等）。
// 工具调用轮内调用时排队，等该轮工具结果全部入历史后补写，避免夹在 assistant(tool_calls) 与 tool 消息之间。
func (a *Agent) AppendNotice(text string) error {
	if a.toolRound {
		a.noticeQueue = append(a.noticeQueue, text)
		return nil
	}
	a.history = append(a.history, Message{Role: "user", Content: text})
	return a.save()
}

func (a *Agent) flushToolRound() {
	if !a.toolRound {
		return
	}
	a.toolRound = false
	for _, text := range a.noticeQueue {
		a.history = append(a.history, Message{Role: "user", Content: text})
	}
	a.noticeQueue = nil
}

func (a *Agent) ListSessions() ([]SessionInfo, error) { return a.store.list() }

func (a *Agent) AutoArchiveKeep() int { return a.cfg.ArchiveKeep }

func (a *Agent) ArchiveSessions(opt ArchiveOptions) (ArchiveReport, error) {
	return a.store.archive(opt)
}

type ArchiveSuggestion struct {
	Threshold  int
	Keep       int
	Active     int
	Candidates int
	Bytes      int64
}

func (a *Agent) SuggestArchive() (ArchiveSuggestion, bool) {
	sug := ArchiveSuggestion{Threshold: a.cfg.ArchiveThreshold, Keep: a.cfg.ArchiveKeep}
	if !a.cfg.AutoArchive || a.store.disabled {
		return sug, false
	}
	list, err := a.store.list()
	if err != nil {
		return sug, false
	}
	cur := a.SessionID()
	active, kept := 0, 0
	for _, si := range list {
		if si.Archived {
			continue
		}
		active++
		if kept < a.cfg.ArchiveKeep {
			kept++
			continue
		}
		if si.ID == cur {
			continue
		}
		sug.Candidates++
		sug.Bytes += si.Size
	}
	if active < a.cfg.ArchiveThreshold {
		return sug, false
	}
	sug.Active = active
	return sug, true
}

func (a *Agent) ArchiveReadOnly() (string, bool) { return a.store.archivedID() }

func (a *Agent) Fork() (string, error) {
	a.store.rotate()
	a.prompt.reset()
	a.stats.reset()
	a.handoffPend = nil
	a.lastHandoff = nil
	if err := a.save(); err != nil {
		return "", err
	}
	a.fireSession(SessionFork, nil)
	return a.store.id(), nil
}

// nowMS 是落盘时间戳的口径（毫秒）。会话 jsonl 的 _ts 一律经它取。
func nowMS() int64 { return time.Now().UnixMilli() }

const noticeLimit = 200

type InterruptError struct {
	Kept bool
}

func (e *InterruptError) Error() string { return MsgInterruptedBare }

func (e *InterruptError) Unwrap() error { return context.Canceled }

func briefErr(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	r := []rune(s)
	if len(r) > noticeLimit {
		return string(r[:noticeLimit]) + "…"
	}
	return s
}

func (a *Agent) Ask(ctx context.Context, input string, sink EventSink) error {
	if _, ok := a.ArchiveReadOnly(); ok {
		return ErrArchiveReadOnly
	}
	a.turning = true
	defer func() { a.turning = false }()
	start := time.Now()
	base := len(a.history)
	a.history = append(a.history, Message{Role: "user", Content: input, TS: nowMS()})
	a.hooks.fireBeforeTurn(a.hookCtx(ctx), a.turnStart(false, input))
	err := a.ask(ctx, sink, base, base+1)
	a.settleTurn(ctx, start, err, sink)
	return err
}

// Continue 不追加 user 消息直接跑一轮（交接后的自动续跑由表现层发起）。
func (a *Agent) Continue(ctx context.Context, sink EventSink) error {
	if _, ok := a.ArchiveReadOnly(); ok {
		return ErrArchiveReadOnly
	}
	a.turning = true
	defer func() { a.turning = false }()
	start := time.Now()
	base := len(a.history)
	a.hooks.fireBeforeTurn(a.hookCtx(ctx), a.turnStart(true, ""))
	err := a.ask(ctx, sink, base, base)
	a.settleTurn(ctx, start, err, sink)
	return err
}

func (a *Agent) settleTurn(ctx context.Context, start time.Time, err error, sink EventSink) {
	var ie *InterruptError
	interrupted := errors.As(err, &ie)
	info := TurnInfo{
		Duration:    time.Since(start),
		Failed:      err != nil && !interrupted,
		Interrupted: interrupted,
	}
	sink.Emit(Event{Kind: EventTurnEnd, Turn: info})
	a.hooks.fireAfterTurn(a.hookCtx(ctx), info)
	if err == nil {
		a.applyHandoff()
		return
	}
	a.handoffPend = nil
}

func (a *Agent) ask(ctx context.Context, sink EventSink, rollback, producedFrom int) error {
	err := a.runTurn(ctx, sink)
	if err == nil {
		return a.save()
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		kept := len(a.history) > producedFrom
		if kept {
			a.history = append(a.history, Message{Role: "user", Content: MsgInterruptNotice})
			_ = a.save()
		} else {
			a.history = a.history[:rollback]
		}
		return &InterruptError{Kept: kept}
	}
	a.history = append(a.history, Message{Role: "user", Content: fmt.Sprintf(MsgErrorNoticeFmt, briefErr(err))})
	if saveErr := a.save(); saveErr != nil {
		return fmt.Errorf(MsgErrorSaveFmt, err, saveErr)
	}
	return err
}

func (a *Agent) runTurn(ctx context.Context, sink EventSink) error {
	defer func() {
		a.toolRound = false
		a.noticeQueue = nil
	}()
	for turn := 0; ; turn++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		sink.Emit(Event{Kind: EventRequestStart})
		a.hooks.fireBeforeRequest(a.hookCtx(ctx), a.requestInfo(turn))
		start := time.Now()
		resp, err := a.client.Request(ctx, LLMRequest{Messages: a.buildMessages(), Tools: a.tools.defs()}, sink)
		info := ResponseInfo{Duration: time.Since(start)}
		if err == nil {
			if resp.Duration > 0 {
				info.Duration = resp.Duration
			}
			info.Usage = resp.Usage
			if resp.Usage != nil {
				info.ContextTokens = resp.Usage.PromptTokens
			} else {
				info.ContextTokens = a.totalTokens()
			}
		}
		sink.Emit(Event{Kind: EventResponse, Response: info})
		if err != nil {
			if resp != nil {
				resp.TS = start.UnixMilli()
				a.history = append(a.history, *resp)
			}
			return err
		}
		resp.TS = start.UnixMilli()
		a.history = append(a.history, *resp)
		if len(resp.ToolCalls) > 0 {
			a.toolRound = true
		}
		if resp.Usage != nil {
			a.stats.record(resp.Usage)
		}
		a.hooks.fireAfterResponse(a.hookCtx(ctx), a.requestInfo(turn), info)
		if len(resp.ToolCalls) == 0 {
			break
		}
		var roundImages []ImageRef
		var roundImageTools []string
		for _, tc := range resp.ToolCalls {
			interactive := false
			if tool, ok := a.tools.lookup(tc.Function.Name); ok {
				interactive = interactiveOf(tool, tc.Function.Arguments)
			}
			sink.Emit(Event{Kind: EventToolStart, ToolName: tc.Function.Name, ToolArgs: tc.Function.Arguments, Interactive: interactive})
			a.hooks.fireBeforeTool(a.hookCtx(ctx), tc)
			res := a.dispatch(ctx, tc.Function.Name, tc.Function.Arguments)
			sink.Emit(Event{Kind: EventToolEnd, ToolName: tc.Function.Name, ToolArgs: tc.Function.Arguments, Result: res, Interactive: interactive})
			a.hooks.fireAfterTool(a.hookCtx(ctx), tc, res)
			a.history = append(a.history, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
				Content:    res.Text,
				TS:         nowMS(),
			})
			if len(res.Images) > 0 {
				roundImageTools = append(roundImageTools, tc.Function.Name)
				roundImages = append(roundImages, res.Images...)
			}
		}
		if len(roundImages) > 0 {
			a.history = append(a.history, Message{
				Role:    "user",
				Content: fmt.Sprintf(MsgToolImageNoteFmt, strings.Join(roundImageTools, MsgImageNameSep), ImageNames(roundImages)),
				Images:  roundImages,
			})
		}
		a.flushToolRound()
		if err := a.save(); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) dispatch(ctx context.Context, name, args string) ToolResult {
	tool, ok := a.tools.lookup(name)
	if !ok {
		return ToolResult{Text: fmt.Sprintf(MsgUnknownTool, name)}
	}
	return tool.Invoke(ctx, args)
}

func (a *Agent) buildMessages() []Message {
	msgs := make([]Message, 0, len(a.history)+1)
	msgs = append(msgs, Message{Role: "system", Content: a.prompt.system()})
	msgs = append(msgs, a.history...)
	return msgs
}

func estimateTokens(s string) int {
	n := 0.0
	for _, r := range s {
		if r > 127 {
			n += 1
		} else {
			n += 0.3
		}
	}
	return int(n + 0.5)
}

func (a *Agent) totalTokens() int {
	t := estimateTokens(a.prompt.system())
	for _, m := range a.history {
		t += estimateTokens(m.Content)
		for _, img := range m.Images {
			t += estimateImageTokens(img.Width, img.Height)
		}
		for _, tc := range m.ToolCalls {
			t += estimateTokens(tc.Function.Arguments)
		}
		for _, r := range m.ReasoningItems {
			t += estimateTokens(r.Content)
		}
	}
	return t
}

func (a *Agent) Stats() Stats {
	st := a.stats.view()
	st.Workspace = a.workspace
	st.Session = a.store.path()
	if id, ok := a.ArchiveReadOnly(); ok {
		st.Archived = id
	}
	st.Messages = len(a.history)
	st.Est = a.totalTokens()
	return st
}

func (a *Agent) Model() string { return a.cfg.Model }

func (a *Agent) SetModel(m string) error {
	m = strings.TrimSpace(m)
	if m == "" {
		return errors.New(MsgEmptyModel)
	}
	a.cfg.Model = m
	return nil
}

func (a *Agent) ReasoningEffort() string { return a.cfg.ReasoningEffort }

func (a *Agent) SetReasoningEffort(level string) error {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "off" {
		a.cfg.ReasoningEffort = ""
		return nil
	}
	v := NormalizeEffort(level)
	if v == "" {
		return fmt.Errorf(MsgBadEffort, level)
	}
	a.cfg.ReasoningEffort = v
	return nil
}

func (a *Agent) History() []Message { return a.history }

func (a *Agent) NoSave() bool { return a.store.disabled }

// AttachOps 返回宿主注入的 attach 能力（未注入为 nil）。
func (a *Agent) AttachOps() AttachOps { return a.attachOps }

func (a *Agent) SessionID() string {
	if a.store.disabled {
		return ""
	}
	return a.store.id()
}

func (a *Agent) SessionFile() string {
	if a.store.disabled || a.store.frozen {
		return ""
	}
	p := a.store.path()
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

// ExportSession 把内存中的完整历史（system 首行 + 全部消息）写成同构 jsonl 到 path，
// 返回导出的消息条数。只读内存、不触碰会话文件；写盘走 tmp + rename，失败不留半截文件。
func (a *Agent) ExportSession(path string) (int, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, fmt.Errorf(MsgExportNoPath)
	}
	path = filepath.Clean(path)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	if err := encodeMessages(f, a.history, a.prompt.system()); err != nil {
		f.Close()
		os.Remove(tmp)
		return 0, err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return 0, err
	}
	return len(a.history), nil
}

func (a *Agent) ListModels() ([]string, error) { return a.client.ListModels() }

func (a *Agent) ConfigPath() string {
	if a.cfg.ConfigPath == "" {
		return MsgControlUnset
	}
	return a.cfg.ConfigPath
}
