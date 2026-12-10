package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/LaoQi/battlelab/tools/types"
)

func extraControlAgent(t *testing.T, extra ...ControlKey) *Agent {
	t.Helper()
	isolatePromptEnv(t)
	cfg := defaultConfig()
	cfg.DataDir = t.TempDir()
	a, err := New(cfg, WithControlKeys(extra...))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func planStubKey(state *string, guard func(context.Context, *Agent, string) error, w *string) ControlKey {
	return ControlKey{
		Name:     "plan",
		Writable: true,
		Desc:     "plan：取值 on/off（桩）",
		Read:     func(*Agent) string { return "plan: " + *state },
		Guard:    guard,
		Write: func(_ *Agent, v string) (string, error) {
			*w = v
			*state = v
			return "plan: " + v, nil
		},
	}
}

func TestControlKeyInjectedIntoDefinition(t *testing.T) {
	state := "off"
	a := extraControlAgent(t, planStubKey(&state, nil, new(string)))
	def, ok := a.tools.lookup("agent_custom")
	if !ok {
		t.Fatal("未注册 agent_custom")
	}
	tool, ok := def.(*agentTool)
	if !ok {
		t.Fatalf("agent_custom 类型异常: %T", def)
	}
	params := string(tool.Definition().Function.Parameters)
	for _, want := range []string{`"plan"`, "plan：取值 on/off（桩）", "可写键 model、reasoning_effort、plan"} {
		if !strings.Contains(params, want) {
			t.Errorf("params 缺 %q:\n%s", want, params)
		}
	}
	if got := tool.keysLabel(); !strings.HasSuffix(got, "attach、plan") {
		t.Errorf("keysLabel 应含 plan: %q", got)
	}
}

func TestControlKeyWithoutInjectionUnchanged(t *testing.T) {
	a := extraControlAgent(t)
	tool := newAgentTool(a)
	if _, ok := tool.keys()["plan"]; ok {
		t.Error("未注入时 keys() 不应含 plan")
	}
	if got := string(tool.Definition().Function.Parameters); got != agentParams() {
		t.Errorf("未注入时 params 应与 agentParams() 一致")
	}
}

func TestControlKeyReadWrite(t *testing.T) {
	state := "off"
	var written string
	a := extraControlAgent(t, planStubKey(&state, nil, &written))
	tool := newAgentTool(a, a.controlKeys...)

	if got := tool.Invoke(context.Background(), `{"action":"get","key":"plan"}`).Text; got != "plan: off" {
		t.Errorf("get = %q", got)
	}
	if got := tool.Invoke(context.Background(), `{"action":"set","key":"plan","value":"on"}`).Text; got != "plan: on" {
		t.Errorf("set = %q", got)
	}
	if written != "on" || state != "on" {
		t.Errorf("Write 未生效: written=%q state=%q", written, state)
	}
	if got := tool.Invoke(context.Background(), `{"action":"get","key":"model"}`).Text; !strings.Contains(got, "model:") {
		t.Errorf("内置键应照旧: %q", got)
	}
}

func TestControlKeyGuardBlocksWrite(t *testing.T) {
	state := "on"
	var written string
	guard := func(context.Context, *Agent, string) error { return errors.New("guard said no") }
	a := extraControlAgent(t, planStubKey(&state, guard, &written))
	tool := newAgentTool(a, a.controlKeys...)

	got := tool.Invoke(context.Background(), `{"action":"set","key":"plan","value":"off"}`).Text
	if !strings.HasPrefix(got, types.MsgErrPrefix) || !strings.Contains(got, "guard said no") {
		t.Errorf("Guard 拒绝应回错误文本: %q", got)
	}
	if written != "" || state != "on" {
		t.Errorf("Guard 拒绝后不得写: written=%q state=%q", written, state)
	}
}

func TestControlKeyGuardSeesContext(t *testing.T) {
	state := "on"
	type ctxKey struct{}
	var seen bool
	guard := func(ctx context.Context, _ *Agent, _ string) error {
		seen = ctx.Value(ctxKey{}) == "v"
		return nil
	}
	a := extraControlAgent(t, planStubKey(&state, guard, new(string)))
	tool := newAgentTool(a, a.controlKeys...)
	ctx := context.WithValue(context.Background(), ctxKey{}, "v")
	tool.Invoke(ctx, `{"action":"set","key":"plan","value":"off"}`)
	if !seen {
		t.Error("Guard 应收到工具调用的 ctx")
	}
}

func TestControlKeyValidation(t *testing.T) {
	cases := []struct {
		name string
		key  ControlKey
		want string
	}{
		{"空名", ControlKey{Read: func(*Agent) string { return "" }}, MsgControlKeyEmptyName},
		{"重名", ControlKey{Name: "model", Read: func(*Agent) string { return "" }}, "重名"},
		{"缺 Read", ControlKey{Name: "plan"}, "缺少 Read"},
		{"可写缺 Write", ControlKey{Name: "plan", Writable: true, Read: func(*Agent) string { return "" }}, "缺少 Write"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := defaultConfig()
			cfg.DataDir = t.TempDir()
			_, err := New(cfg, WithControlKeys(c.key))
			if err == nil {
				t.Fatal("应报错")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("错误 %q 应含 %q", err.Error(), c.want)
			}
		})
	}
}
