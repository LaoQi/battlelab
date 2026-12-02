// Package types 是工具与核心之间的契约：接口、结果结构、图像引用与双方共用的常量。
// 只放类型与数据；归一化、裁剪缩放、取值这类行为留在各自包里实现。
package types

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"time"
)

// Tool 是可被核心调用的工具。
type Tool interface {
	Name() string
	Definition() ToolDef
	Invoke(ctx context.Context, argsJSON string) ToolResult
}

// Console 是终端所有权：工具执行需要读取或独占终端时，向调用方借出。
type Console interface {
	LendStdin() (Lease, error)
	LendFull(cmd *exec.Cmd, capture io.Writer) (Lease, error)
}

// Lease 是借出的终端；Release 必须幂等（同一租约可安全地多次调用）。
type Lease interface {
	Stdin() *os.File
	Release()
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

// ToolResult 是一次工具调用的产出：给模型的文本、结构化执行结果与图像。
type ToolResult struct {
	Text   string
	Output *Output
	Images []ImageRef
}

// Output 是一次工具执行的结构化事实：输出流、退出码、耗时与结束原因。
type Output struct {
	Streams     []Stream
	ExitCode    int
	Duration    time.Duration
	Interrupted bool
	NotStarted  bool
	TimedOut    bool
	Err         string
}

// Stream 是一条输出流的连续片段：Stderr 标记来自错误流，Chunks 按捕获顺序排列。
type Stream struct {
	Stderr bool
	Chunks []Chunk
}

// Chunk 是一段输出：Data 是保留的正文，Truncated 是被省略的字节数。
type Chunk struct {
	Data      string
	Truncated int64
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
