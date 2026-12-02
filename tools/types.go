package tools

import (
	"github.com/LaoQi/battlelab/tools/image"
	"github.com/LaoQi/battlelab/tools/shell"
	"github.com/LaoQi/battlelab/tools/types"
)

// 工具契约在此转出口：实现工具、读工具结果与渲染层用这些名字，不必直接引 tools/types。
type (
	Tool         = types.Tool
	Interactive  = types.Interactive
	ToolDef      = types.ToolDef
	ToolFunction = types.ToolFunction
	ToolResult   = types.ToolResult
	Output       = types.Output
	Stream       = types.Stream
	Chunk        = types.Chunk
	ImageRef     = types.ImageRef
	FuncTool     = types.FuncTool
	Console      = types.Console
	Lease        = types.Lease

	ShellRuntime       = shell.ShellRuntime
	ShellRuntimeConfig = shell.ShellRuntimeConfig
	ShellConfig        = shell.Config
	ImageConfig        = image.Config
)

const (
	MsgErrPrefix         = types.MsgErrPrefix
	MsgParseArgs         = types.MsgParseArgs
	DefaultImageMaxBytes = types.DefaultImageMaxBytes
)
