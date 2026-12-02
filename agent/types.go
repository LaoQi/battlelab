package agent

import "github.com/LaoQi/battlelab/tools/types"

type (
	Tool       = types.Tool
	ToolResult = types.ToolResult
	ToolDef    = types.ToolDef
	ImageRef   = types.ImageRef
	Output     = types.Output
	Stream     = types.Stream
	Chunk      = types.Chunk
)

const (
	DefaultImageMaxBytes = types.DefaultImageMaxBytes
	MsgParseArgs         = types.MsgParseArgs
)
