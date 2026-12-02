package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LaoQi/battlelab/agent"
	"github.com/LaoQi/battlelab/tools/shell"
)

func stubLookPath(name string) (string, error) { return "/usr/bin/" + name, nil }

func toolNames(list []agent.Tool) []string {
	out := make([]string, len(list))
	for i, tool := range list {
		out[i] = tool.Name()
	}
	return out
}

func TestStandardOrderAndDefs(t *testing.T) {
	list, err := Standard(ShellConfig{LookPath: stubLookPath}, ImageConfig{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run_shell", "read_image", "get_time", "get_env", "calc"}
	got := toolNames(list)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("标准工具集顺序应为 %v: %v", want, got)
	}
	for _, tool := range list {
		def := tool.Definition()
		if def.Type != "function" || def.Function.Name != tool.Name() {
			t.Errorf("%s definition 头异常: %+v", tool.Name(), def)
		}
		if def.Function.Description == "" || len(def.Function.Parameters) == 0 {
			t.Errorf("%s definition 不完整: %+v", tool.Name(), def)
		}
	}
}

func TestShellResolvesOverride(t *testing.T) {
	notFound := func(string) (string, error) { return "", errors.New("not found") }
	if _, err := shell.New(shell.Config{Override: "/no/such/shell-missing", LookPath: notFound}); err == nil {
		t.Error("不可用的 shell 覆盖应报错")
	}
	tool, err := shell.New(shell.Config{Override: "zsh", LookPath: stubLookPath})
	if err != nil {
		t.Fatal(err)
	}
	if tool.Name() != "run_shell" {
		t.Errorf("工具名: %q", tool.Name())
	}
}

func testAgentConfig(t *testing.T) *agent.Config {
	t.Helper()
	dir := t.TempDir()
	return &agent.Config{
		BaseURL:          "http://127.0.0.1:1/v1",
		APIKey:           "test-key",
		Model:            "test-model",
		ApiProtocol:      "responses",
		UserAgent:        "demo/dev",
		DataDir:          dir,
		SessionMode:      "global",
		AutoArchive:      true,
		ArchiveThreshold: agent.DefaultArchiveThreshold,
		ArchiveKeep:      agent.DefaultArchiveKeep,
		ConfigPath:       filepath.Join(dir, "config.yaml"),
	}
}

func evalDir(t *testing.T, p string) string {
	t.Helper()
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func tailPath(p string) string {
	p = strings.ToLower(filepath.ToSlash(p))
	if len(p) > 2 && p[1] == ':' {
		p = p[2:]
	} else if len(p) > 2 && p[0] == '/' && p[2] == '/' {
		p = p[2:]
	}
	return p
}

func TestStandardToolsFollowWorkspace(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("当前环境无 bash: %v", err)
	}
	home, _ := os.UserHomeDir()
	var ag *agent.Agent
	list, err := Standard(ShellConfig{
		Override:  shell.BuiltinShellName,
		Home:      home,
		Workspace: func() string { return ag.Workspace() },
		LookPath:  exec.LookPath,
		Environ:   os.Environ,
	}, ImageConfig{})
	if err != nil {
		t.Fatal(err)
	}
	ag, err = agent.New(testAgentConfig(t), agent.WithTools(list...))
	if err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if err := ag.SwitchWorkspace(target); err != nil {
		t.Fatal(err)
	}
	res := list[0].Invoke(context.Background(), `{"command":"pwd"}`)
	if res.Output == nil {
		t.Fatalf("run_shell 应携带结构化结果: %+v", res)
	}
	if strings.Contains(res.Text, "cwd:") {
		t.Errorf("默认目录不应回显 cwd: %q", res.Text)
	}
	var out strings.Builder
	for _, s := range res.Output.Streams {
		if s.Stderr {
			continue
		}
		for _, c := range s.Chunks {
			out.WriteString(c.Data)
		}
	}
	if got, want := tailPath(evalDir(t, strings.TrimSpace(out.String()))), tailPath(evalDir(t, target)); got != want {
		t.Errorf("run_shell 默认目录应跟随 /switch 后的工作区: got %q want %q", got, want)
	}
}

func TestStandardVbashReachesShellTool(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("当前环境无 bash: %v", err)
	}
	home, _ := os.UserHomeDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	list, err := Standard(ShellConfig{
		Home:      home,
		Workspace: func() string { return cwd },
		LookPath:  exec.LookPath,
		Override:  shell.BuiltinShellName,
		Environ:   os.Environ,
	}, ImageConfig{})
	if err != nil {
		t.Fatal(err)
	}
	sh := list[0]
	if !strings.Contains(sh.Definition().Function.Description, "内置 bash 解释器") {
		t.Fatalf("经 Standard 开启 Vbash 后描述应说明解释器: %q", sh.Definition().Function.Description)
	}
	res := sh.Invoke(context.Background(), `{"command":"echo $((1+2)) vb"}`)
	if res.Output == nil {
		t.Fatalf("run_shell 应携带结构化结果: %+v", res)
	}
	var out strings.Builder
	for _, s := range res.Output.Streams {
		for _, c := range s.Chunks {
			out.WriteString(c.Data)
		}
	}
	if strings.TrimSpace(out.String()) != "3 vb" {
		t.Errorf("命令应由解释器执行并给出内建展开结果: %q", out.String())
	}
}

func TestStandardVbashRequiresEnviron(t *testing.T) {
	if _, err := shell.New(shell.Config{LookPath: stubLookPath, Override: shell.BuiltinShellName}); err == nil {
		t.Fatal("shell 配置为 vbash 但缺 Environ 时应装配期报错")
	}
}

func TestStandardVbashOffByDefault(t *testing.T) {
	list, err := Standard(ShellConfig{LookPath: stubLookPath}, ImageConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(list[0].Definition().Function.Description, "内置 bash 解释器") {
		t.Error("未开启 Vbash 时描述不应提及解释器")
	}
}
