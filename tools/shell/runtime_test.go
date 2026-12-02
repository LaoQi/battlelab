package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testRuntime(t *testing.T, cfg ShellRuntimeConfig) *ShellRuntime {
	t.Helper()
	if cfg.Shell == "" {
		cfg.Shell = BuiltinShellName
	}
	if cfg.Environ == nil {
		cfg.Environ = os.Environ
	}
	rt, err := NewShellRuntime(cfg)
	if err != nil {
		t.Fatalf("NewShellRuntime: %v", err)
	}
	return rt
}

func TestShellRuntimeConfigCarriesRuntimeFields(t *testing.T) {
	dir := t.TempDir()
	con := nullConsole{}
	rt := testRuntime(t, ShellRuntimeConfig{Home: dir, Workspace: func() string { return dir }, Console: con})
	cfg := rt.Config()
	if cfg.Override != BuiltinShellName || cfg.Home != dir || cfg.Workspace() != dir {
		t.Fatalf("Config 映射不完整: %+v", cfg)
	}
	if cfg.Fence != nil {
		t.Error("未开 Interactive 时不应创建围栏")
	}
}

func TestShellRuntimeRunnerUsesWorkspace(t *testing.T) {
	dir := t.TempDir()
	rt := testRuntime(t, ShellRuntimeConfig{Workspace: func() string { return dir }})
	if err := rt.Runner()(context.Background(), "echo hi > out.txt"); err != nil {
		t.Fatalf("Runner: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatalf("脚本未在工作区执行: %v", err)
	}
	if strings.TrimSpace(string(data)) != "hi" {
		t.Fatalf("输出内容 = %q", data)
	}
}

func TestShellRuntimeEnvLines(t *testing.T) {
	rt := testRuntime(t, ShellRuntimeConfig{})
	lines := rt.EnvLines()
	if len(lines) != 2 {
		t.Fatalf("环境段应为两行: %v", lines)
	}
	if !strings.HasPrefix(lines[0], "TIMEOUT: ") || !strings.HasPrefix(lines[1], "OUTPUT: ") {
		t.Fatalf("环境段顺序或前缀不符: %v", lines)
	}
}

func TestShellRuntimeCloseIdempotent(t *testing.T) {
	rt := testRuntime(t, ShellRuntimeConfig{})
	rt.Close()
	rt.Close()
}

func TestShellRuntimeQuoteAndName(t *testing.T) {
	rt := testRuntime(t, ShellRuntimeConfig{})
	if rt.ShellName() != BuiltinShellName {
		t.Fatalf("ShellName = %q", rt.ShellName())
	}
	if got := rt.Quote("a'b"); got != `'a'\''b'` {
		t.Fatalf("Quote = %q", got)
	}
}
