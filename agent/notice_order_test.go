package agent

import (
	"context"
	"strings"
	"testing"
)

func assertToolPairing(t *testing.T, msgs []any) {
	t.Helper()
	for i := 0; i < len(msgs); i++ {
		m, ok := msgs[i].(map[string]any)
		if !ok {
			t.Fatalf("消息形态异常: %#v", msgs[i])
		}
		if m["role"] != "assistant" {
			continue
		}
		calls, _ := m["tool_calls"].([]any)
		for j, c := range calls {
			call, _ := c.(map[string]any)
			id, _ := call["id"].(string)
			idx := i + 1 + j
			if idx >= len(msgs) {
				t.Fatalf("assistant#%d 的 tool_call %s 缺少 tool 消息", i, id)
			}
			next, _ := msgs[idx].(map[string]any)
			if next["role"] != "tool" || next["tool_call_id"] != id {
				t.Fatalf("assistant#%d 的 tool_call %s 后紧跟 role=%v tool_call_id=%v，不是对应 tool 消息", i, id, next["role"], next["tool_call_id"])
			}
		}
	}
}

func assertNoticeAfterTool(t *testing.T, msgs []any, notice string) {
	t.Helper()
	for i, v := range msgs {
		if hookMessageText(t, v) != notice {
			continue
		}
		if i == 0 {
			t.Fatalf("事实行位置异常: %d", i)
		}
		prev, _ := msgs[i-1].(map[string]any)
		if prev["role"] != "tool" {
			t.Errorf("事实行之前应是 tool 消息, got %v", prev["role"])
		}
		return
	}
	t.Errorf("请求中缺少事实行 %q", notice)
}

func TestControlKeyNoticeDeferredAfterToolResult(t *testing.T) {
	m := newMockLLM(t,
		mockStep{toolCalls: []mockToolCall{{id: "call_1", name: "agent_custom", args: `{"action":"set","key":"plan","value":"on"}`}}},
		mockStep{content: "done"},
	)
	key := ControlKey{
		Name:     "plan",
		Writable: true,
		Desc:     "plan：取值 on/off",
		Read:     func(*Agent) string { return "plan: on" },
		Write: func(ag *Agent, v string) (string, error) {
			if err := ag.AppendNotice("系统提示：已进入 plan 模式"); err != nil {
				return "", err
			}
			return "plan 模式已开启", nil
		},
	}
	a := newHandoffAgent(t, m, WithControlKeys(key))
	if err := a.Ask(context.Background(), "开始", nil); err != nil {
		t.Fatal(err)
	}
	if len(m.reqs) != 2 {
		t.Fatalf("请求数 = %d", len(m.reqs))
	}
	assertToolPairing(t, m.reqs[1].Messages)
	assertNoticeAfterTool(t, m.reqs[1].Messages, "系统提示：已进入 plan 模式")
	var roles []string
	for _, msg := range a.History() {
		roles = append(roles, msg.Role)
	}
	if got, want := strings.Join(roles, ","), "user,assistant,tool,user,assistant"; got != want {
		t.Errorf("历史顺序 = %s，期望 %s", got, want)
	}
}

type afterToolAppendHook struct {
	agent *Agent
}

func (h *afterToolAppendHook) AfterTool(ctx context.Context, in ToolCall, result ToolResult) {
	_ = h.agent.AppendNotice("钩子提醒")
}

func TestHookAfterToolNoticeDeferredAfterToolResult(t *testing.T) {
	m := newMockLLM(t,
		mockStep{toolCalls: []mockToolCall{{id: "call_1", name: "agent_custom", args: `{"action":"get","key":"model"}`}}},
		mockStep{content: "done"},
	)
	h := &afterToolAppendHook{}
	a := newHandoffAgent(t, m, WithHooks(h))
	h.agent = a
	if err := a.Ask(context.Background(), "查一下", nil); err != nil {
		t.Fatal(err)
	}
	if len(m.reqs) != 2 {
		t.Fatalf("请求数 = %d", len(m.reqs))
	}
	assertToolPairing(t, m.reqs[1].Messages)
	assertNoticeAfterTool(t, m.reqs[1].Messages, "钩子提醒")
}
