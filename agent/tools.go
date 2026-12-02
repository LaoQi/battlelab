package agent

import (
	"context"
	"encoding/json"

	"github.com/LaoQi/battlelab/tools/types"
)

type (
	Tool        = types.Tool
	Interactive = types.Interactive
	ToolResult  = types.ToolResult
)

type toolRegistry struct {
	tools []Tool
}

func newToolRegistry(tools ...Tool) *toolRegistry {
	return &toolRegistry{tools: tools}
}

func (r *toolRegistry) defs() []ToolDef {
	defs := make([]ToolDef, 0, len(r.tools))
	for _, t := range r.tools {
		defs = append(defs, t.Definition())
	}
	return defs
}

func (r *toolRegistry) lookup(name string) (Tool, bool) {
	for _, t := range r.tools {
		if t.Name() == name {
			return t, true
		}
	}
	return nil, false
}

func NewToolDef(name, desc, params string) ToolDef {
	return types.ToolDef{Type: "function", Function: types.ToolFunction{
		Name:        name,
		Description: desc,
		Parameters:  json.RawMessage(params),
	}}
}

func interactiveOf(t Tool, argsJSON string) bool {
	it, ok := t.(Interactive)
	if !ok {
		return false
	}
	return it.Interactive(argsJSON)
}

func NewTool(name, desc, params string, fn func(ctx context.Context, argsJSON string) ToolResult) Tool {
	return types.FuncTool{ToolName: name, ToolDesc: desc, ToolParams: params, Run: fn}
}

func assembleTools(registered []Tool, ctl configTarget, h handoffTarget) []Tool {
	out := make([]Tool, 0, len(registered)+2)
	out = append(out, registered...)
	return append(out, newNextTool(h), newAgentTool(ctl))
}
