package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/LaoQi/battlelab/tools/types"
	"path/filepath"
	"strings"
)

const agentModelListLimit = 50

const agentSessionListLimit = 20

var agentKeyNames = []string{"model", "reasoning_effort", "models", "usage", "stat", "sessions", "config_path", "attach"}

var agentWritableKeys = []string{"model", "reasoning_effort"}

func keysLabel(extra []ControlKey) string {
	names := make([]string, 0, len(agentKeyNames)+len(extra))
	names = append(names, agentKeyNames...)
	for _, k := range extra {
		names = append(names, k.Name)
	}
	return strings.Join(names, "、")
}

func writableLabel(extra []ControlKey) string {
	names := make([]string, 0, len(agentWritableKeys)+len(extra))
	names = append(names, agentWritableKeys...)
	for _, k := range extra {
		if k.Writable {
			names = append(names, k.Name)
		}
	}
	return strings.Join(names, "、")
}

func keyNames(extra []ControlKey) []string {
	names := make([]string, 0, len(agentKeyNames)+len(extra))
	names = append(names, agentKeyNames...)
	for _, k := range extra {
		names = append(names, k.Name)
	}
	return names
}

func agentKeysLabel() string { return keysLabel(nil) }

func agentWritableLabel() string { return writableLabel(nil) }

func (t *agentTool) keysLabel() string { return keysLabel(t.extra) }

func (t *agentTool) writableLabel() string { return writableLabel(t.extra) }

var agentDesc = "读取或修改当前 agent 的可控项，并查询运行态统计、可用模型与会话列表。" +
	"改动仅本次会话有效（不写入配置文件，进程退出即恢复），对下一次请求生效。"

type configTarget interface {
	Model() string
	SetModel(string) error
	ReasoningEffort() string
	SetReasoningEffort(string) error
	ListModels() ([]string, error)
	ListSessions() ([]SessionInfo, error)
	ConfigPath() string
	NoSave() bool
	Stats() Stats
	AttachOps() AttachOps
}

type agentTool struct {
	target configTarget
	host   *Agent
	extra  []ControlKey
}

func newAgentTool(t configTarget, extra ...ControlKey) *agentTool {
	host, _ := t.(*Agent)
	if host == nil {
		extra = nil
	}
	return &agentTool{target: t, host: host, extra: extra}
}

func (t *agentTool) Name() string { return "agent_custom" }

func (t *agentTool) Definition() ToolDef {
	return NewToolDef(t.Name(), agentDesc, t.params())
}

type agentArgs struct {
	Action string  `json:"action"`
	Key    string  `json:"key"`
	Value  *string `json:"value"`
}

type keySpec struct {
	writable string
	read     func() string
	guard    func(ctx context.Context, v string) error
	write    func(v string) (string, error)
	prune    func() (string, error)
}

// AttachOps 由宿主注入 attach 发现域能力（本包不感知 attach）：List/Prune 返回现成文本。
type AttachOps interface {
	List() (string, error)
	Prune() (string, error)
}

// ControlKey 是宿主经 WithControlKeys 追加到 agent_custom 的额外键：本包不感知其业务，
// 只按统一契约读写——Write 前先过可选的 Guard（闸门可拒绝，拒绝时不触碰状态）。
type ControlKey struct {
	Name     string
	Writable bool
	Desc     string
	Read     func(a *Agent) string
	Guard    func(ctx context.Context, a *Agent, v string) error
	Write    func(a *Agent, v string) (string, error)
}

func normalizeControlKeys(keys []ControlKey) ([]ControlKey, error) {
	out := make([]ControlKey, 0, len(keys))
	seen := make(map[string]bool, len(agentKeyNames)+len(keys))
	for _, n := range agentKeyNames {
		seen[n] = true
	}
	for _, k := range keys {
		name := strings.ToLower(strings.TrimSpace(k.Name))
		switch {
		case name == "":
			return nil, fmt.Errorf("%s", MsgControlKeyEmptyName)
		case seen[name]:
			return nil, fmt.Errorf(MsgControlKeyDupFmt, k.Name)
		case k.Read == nil:
			return nil, fmt.Errorf(MsgControlKeyNoReadFmt, k.Name)
		case k.Writable && k.Write == nil:
			return nil, fmt.Errorf(MsgControlKeyNoWriteFmt, k.Name)
		}
		seen[name] = true
		k.Name = name
		out = append(out, k)
	}
	return out, nil
}

func (t *agentTool) keys() map[string]keySpec {
	m := map[string]keySpec{
		"model": {
			writable: MsgControlModelSpec,
			read:     func() string { return fmt.Sprintf(MsgControlModel, t.target.Model()) },
			write:    t.writeModel,
		},
		"reasoning_effort": {
			writable: MsgControlEffortSpec,
			read:     func() string { return fmt.Sprintf(MsgControlEffort, effortLabel(t.target.ReasoningEffort())) },
			write:    t.writeEffort,
		},
		"models":      {read: t.readModels},
		"usage":       {read: t.readUsage},
		"stat":        {read: t.readStat},
		"sessions":    {read: t.readSessions},
		"config_path": {read: t.readConfigPath},
		"attach":      {read: t.readAttach, prune: t.pruneAttach},
	}
	for _, k := range t.extra {
		k := k
		spec := keySpec{writable: k.Desc, read: func() string { return k.Read(t.host) }}
		if k.Writable {
			spec.write = func(v string) (string, error) { return k.Write(t.host, v) }
			spec.guard = func(ctx context.Context, v string) error {
				if k.Guard == nil {
					return nil
				}
				return k.Guard(ctx, t.host, v)
			}
		}
		m[k.Name] = spec
	}
	return m
}

func (t *agentTool) Invoke(ctx context.Context, argsJSON string) ToolResult {
	var args agentArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ToolResult{Text: fmt.Sprintf(types.MsgParseArgs, err)}
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action != "get" && action != "set" && action != "prune" {
		return ToolResult{Text: fmt.Sprintf(types.MsgErrPrefix+MsgControlBadAction, args.Action)}
	}
	key := strings.ToLower(strings.TrimSpace(args.Key))
	if key == "" {
		return ToolResult{Text: fmt.Sprintf(types.MsgErrPrefix+MsgControlMissingKey, t.keysLabel())}
	}
	spec, ok := t.keys()[key]
	if !ok {
		return ToolResult{Text: fmt.Sprintf(types.MsgErrPrefix+MsgControlBadKey, args.Key, t.keysLabel())}
	}
	if action == "get" {
		return ToolResult{Text: spec.read()}
	}
	if action == "prune" {
		if spec.prune == nil {
			return ToolResult{Text: fmt.Sprintf(types.MsgErrPrefix+MsgControlPruneKey, key)}
		}
		if args.Value != nil && strings.TrimSpace(*args.Value) != "" {
			return ToolResult{Text: fmt.Sprintf(types.MsgErrPrefix+MsgControlPruneValue, key)}
		}
		out, err := spec.prune()
		if err != nil {
			return ToolResult{Text: types.MsgErrPrefix + err.Error()}
		}
		return ToolResult{Text: out}
	}
	if spec.writable == "" {
		return ToolResult{Text: fmt.Sprintf(types.MsgErrPrefix+MsgControlReadOnlyKey, key, t.writableLabel())}
	}
	if args.Value == nil {
		return ToolResult{Text: fmt.Sprintf(types.MsgErrPrefix+MsgControlNeedValue, spec.writable)}
	}
	if spec.guard != nil {
		if err := spec.guard(ctx, *args.Value); err != nil {
			return ToolResult{Text: types.MsgErrPrefix + err.Error()}
		}
	}
	out, err := spec.write(*args.Value)
	if err != nil {
		return ToolResult{Text: types.MsgErrPrefix + err.Error()}
	}
	return ToolResult{Text: out}
}

func (t *agentTool) writeModel(v string) (string, error) {
	old := t.target.Model()
	if err := t.target.SetModel(v); err != nil {
		return "", err
	}
	return fmt.Sprintf(MsgControlModelSwitch, old, t.target.Model()) + "\n" + MsgControlCacheHint, nil
}

func (t *agentTool) writeEffort(v string) (string, error) {
	old := effortLabel(t.target.ReasoningEffort())
	if err := t.target.SetReasoningEffort(v); err != nil {
		return "", err
	}
	return fmt.Sprintf(MsgControlEffortSwitch, old, effortLabel(t.target.ReasoningEffort())), nil
}

func (t *agentTool) readAttach() string {
	if t.target.AttachOps() == nil {
		return types.MsgErrPrefix + MsgControlAttachAbsent
	}
	out, err := t.target.AttachOps().List()
	if err != nil {
		return types.MsgErrPrefix + err.Error()
	}
	return out
}

func (t *agentTool) pruneAttach() (string, error) {
	ops := t.target.AttachOps()
	if ops == nil {
		return "", fmt.Errorf("%s", MsgControlAttachAbsent)
	}
	return ops.Prune()
}

func (t *agentTool) readConfigPath() string {
	return fmt.Sprintf(MsgControlConfigPath, t.target.ConfigPath())
}

func (t *agentTool) readModels() string {
	models, err := t.target.ListModels()
	if err != nil {
		return types.MsgErrPrefix + err.Error()
	}
	if len(models) == 0 {
		return MsgControlModelsEmpty
	}
	var b strings.Builder
	fmt.Fprintf(&b, MsgControlModelsHead, len(models))
	for _, m := range models[:min(len(models), agentModelListLimit)] {
		fmt.Fprintf(&b, "\n  %s", m)
	}
	if len(models) > agentModelListLimit {
		fmt.Fprintf(&b, "\n"+MsgControlModelsTrim, agentModelListLimit, len(models))
	}
	return b.String()
}

func (t *agentTool) readUsage() string {
	st := t.target.Stats()
	if !st.HasContext {
		return MsgControlContextUnknown
	}
	out := fmt.Sprintf(MsgControlUsageContext, st.ContextTokens)
	if st.ContextTokens > 0 {
		rate := float64(st.ContextHit) / float64(st.ContextTokens) * 100
		out += "\n" + fmt.Sprintf(MsgControlUsageHit, st.ContextHit, fmt.Sprintf("%.2f%%", rate))
	}
	return out
}

func (t *agentTool) readStat() string {
	st := t.target.Stats()
	session := fmt.Sprintf(MsgControlStatSession, strings.TrimSuffix(filepath.Base(st.Session), ".jsonl"))
	switch {
	case st.Archived != "":
		session = fmt.Sprintf(MsgControlStatArchive, st.Archived)
	case t.target.NoSave():
		session = fmt.Sprintf(MsgControlStatSession, MsgControlStatNoSave)
	}
	return session + "\n" +
		fmt.Sprintf(MsgControlMessages, st.Messages) + "\n" +
		fmt.Sprintf(MsgControlTotals, st.PromptTokens, st.CompletionTokens, st.TotalTokens)
}

func (t *agentTool) readSessions() string {
	list, err := t.target.ListSessions()
	if err != nil {
		return types.MsgErrPrefix + err.Error()
	}
	if len(list) == 0 {
		return MsgControlSessionsEmpty
	}
	var b strings.Builder
	fmt.Fprintf(&b, MsgControlSessionsHead, len(list))
	for _, si := range list[:min(len(list), agentSessionListLimit)] {
		fmt.Fprintf(&b, "\n"+MsgControlSessionsLine, si.ID, si.Msgs, si.ModTime.Format("2006-01-02 15:04"), si.Path)
	}
	if len(list) > agentSessionListLimit {
		fmt.Fprintf(&b, "\n"+MsgControlSessionsTrim, len(list), agentSessionListLimit)
	}
	return b.String()
}

func effortLabel(v string) string {
	if v == "" {
		return MsgControlUnset
	}
	return v
}

const msgControlReadOnlyKeys = "只读键 models（服务端可用模型）、usage（上下文与缓存）、stat（会话统计）、sessions（会话列表与文件路径，jsonl 每行一条消息）、config_path（生效配置文件绝对路径，可用 run_shell 读取或修改，改动需重启生效）、attach（当前工作区的运行实例列表，可用 action=prune 清理其中的陈旧残渣）"

func agentParams() string { return agentParamsWith(nil) }

func (t *agentTool) params() string { return agentParamsWith(t.extra) }

func agentParamsWith(extra []ControlKey) string {
	keys, _ := json.Marshal(keyNames(extra))
	desc := fmt.Sprintf("可写键 %s；%s", writableLabel(extra), msgControlReadOnlyKeys)
	for _, k := range extra {
		desc += "；" + k.Desc
	}
	return fmt.Sprintf(`{"type":"object","properties":{`+
		`"action":{"type":"string","enum":["get","set","prune"],"description":"get 读取 key 的当前值；set 写入可写 key（需同时给 value）；prune 只适用于 key=attach，清理该 key 对应的陈旧残渣"},`+
		`"key":{"type":"string","enum":%s,"description":%s},`+
		`"value":{"type":"string","description":"set 的新值（get 时忽略）。reasoning_effort 取 minimal/low/medium/high/max/off，off 表示清空该字段"}},`+
		`"required":["action","key"]}`, keys, jsonString(desc))
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
