// Package types 是工具与核心之间的契约：接口、结果结构、图像引用与双方共用的常量。
// 只放类型与数据；归一化、裁剪缩放、取值这类行为留在各自包里实现。
package types

import (
	"context"
	"encoding/json"
)

// Tool 是可被核心调用的工具。
type Tool interface {
	Name() string
	Definition() ToolDef
	Invoke(ctx context.Context, argsJSON string) ToolResult
}

// Interactive 由需要独占终端的工具实现。
type Interactive interface {
	Interactive(argsJSON string) bool
}

// ToolDef 是工具在请求里的定义形态（OpenAI function 结构）。
type ToolDef struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction 是 ToolDef 的函数体。
type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// ToolResult 是一次工具调用的产出：给模型的文本、给前台的元数据与图像。
type ToolResult struct {
	Text   string
	Meta   any
	Images []ImageRef
}

// ImageRef 是一张内联或远程的图像。
type ImageRef struct {
	MIME   string `json:"mime,omitempty"`
	Data   string `json:"data,omitempty"`
	URL    string `json:"url,omitempty"`
	Name   string `json:"name,omitempty"`
	Bytes  int    `json:"bytes,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// FuncTool 把闭包适配成 Tool。
type FuncTool struct {
	ToolName   string
	ToolDesc   string
	ToolParams string
	Run        func(ctx context.Context, argsJSON string) ToolResult
}

func (f FuncTool) Name() string { return f.ToolName }

func (f FuncTool) Definition() ToolDef {
	return ToolDef{
		Type: "function",
		Function: ToolFunction{
			Name:        f.ToolName,
			Description: f.ToolDesc,
			Parameters:  json.RawMessage(f.ToolParams),
		},
	}
}

func (f FuncTool) Invoke(ctx context.Context, argsJSON string) ToolResult {
	return f.Run(ctx, argsJSON)
}

const (
	MsgErrPrefix = "error: "
	MsgParseArgs = MsgErrPrefix + "参数解析失败: %v"

	DefaultImageMaxBytes = 10 << 20
)

var ImageDetails = []string{"low", "high", "original", "auto"}
