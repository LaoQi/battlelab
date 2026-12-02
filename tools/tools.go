package tools

import (
	"github.com/LaoQi/battlelab/tools/builtin"
	"github.com/LaoQi/battlelab/tools/image"
	"github.com/LaoQi/battlelab/tools/shell"
	"github.com/LaoQi/battlelab/tools/types"
)

func NewShellRuntime(cfg ShellRuntimeConfig) (*ShellRuntime, error) {
	return shell.NewShellRuntime(cfg)
}

func ProtectTerminalSignals() { shell.ProtectTerminalSignals() }

func IsSessionHost() bool { return shell.IsSessionHost() }

func RunSessionHostIfRequested() { shell.RunSessionHostIfRequested() }

func Standard(sh ShellConfig, im ImageConfig) ([]types.Tool, error) {
	shTool, err := shell.New(sh)
	if err != nil {
		return nil, err
	}
	list := []types.Tool{shTool, image.New(im)}
	return append(list, builtin.Tools()...), nil
}
