package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAskErrorNoOutputKeepsTurn(t *testing.T) {
	m := newMockLLM(t, mockStep{status: 500})
	a := newAgent(t, m)
	if err := a.Ask(context.Background(), "问题", nil); err == nil {
		t.Fatal("应返回错误")
	}
	if len(a.history) != 2 {
		t.Fatalf("无产出错误应保留 user + 错误提示 2 条: %d", len(a.history))
	}
	if a.history[0].Role != "user" || a.history[0].Content != "问题" {
		t.Errorf("首条应保留用户输入: %+v", a.history[0])
	}
	if a.history[1].Role != "user" || !strings.HasPrefix(a.history[1].Content, "[本轮因错误中止") {
		t.Errorf("末条应为错误提示: %+v", a.history[1])
	}
	if n := len(readSession(t, a)); n != 2 {
		t.Fatalf("会话文件也应有 2 条: %d", n)
	}
}

func TestAskErrorKeepsPartialContent(t *testing.T) {
	m := newMockLLM(t, mockStep{content: "半截回答就断了", cutAfter: 2})
	a := newAgent(t, m)
	if err := a.Ask(context.Background(), "问题", nil); err == nil {
		t.Fatal("应返回错误")
	}
	if len(a.history) != 3 {
		t.Fatalf("应保留 user + 半截 assistant + 错误提示 3 条: %d", len(a.history))
	}
	if got := a.history[1]; got.Role != "assistant" || got.Content != "半截回答" {
		t.Errorf("半截回答应入 history: %+v", got)
	}
	if len(a.history[1].ToolCalls) != 0 {
		t.Errorf("半截消息不应带 tool_calls: %+v", a.history[1].ToolCalls)
	}
	if !strings.HasPrefix(a.history[2].Content, "[本轮因错误中止") {
		t.Errorf("末条应为错误提示: %+v", a.history[2])
	}
	msgs := readSession(t, a)
	if len(msgs) != 3 || msgs[1].Content != "半截回答" {
		t.Fatalf("会话文件应含半截回答: %+v", msgs)
	}
}

func TestAskErrorKeepsPartialReasoning(t *testing.T) {
	m := newMockLLM(t, mockStep{reasoning: "想到一半", cutAfter: 1})
	a := newAgent(t, m)
	if err := a.Ask(context.Background(), "问题", nil); err == nil {
		t.Fatal("应返回错误")
	}
	if len(a.history) != 3 {
		t.Fatalf("仅有思考也算产出，应 3 条: %d", len(a.history))
	}
	if got := a.history[1]; got.Role != "assistant" || len(got.ReasoningItems) == 0 {
		t.Errorf("思考应入 history: %+v", got)
	}
}

func TestAskErrorPartialToolCallsDropped(t *testing.T) {
	m := newMockLLM(t, mockStep{
		content:   "准备调用",
		toolCalls: []mockToolCall{{id: "c1", name: "run_shell", args: `{"command":"touch /tmp/x"}`}},
		cutAfter:  1,
	})
	a := newAgent(t, m)
	if err := a.Ask(context.Background(), "问题", nil); err == nil {
		t.Fatal("应返回错误")
	}
	if len(a.history) != 3 {
		t.Fatalf("应 3 条: %d", len(a.history))
	}
	if len(a.history[1].ToolCalls) != 0 {
		t.Errorf("残缺 tool_calls 必须丢弃（否则下一请求 400）: %+v", a.history[1].ToolCalls)
	}
	if a.history[1].Content != "准备" {
		t.Errorf("正文应保留: %+v", a.history[1])
	}
}

func TestAskErrorKeepsPartialContentResponses(t *testing.T) {
	m := newMockLLM(t, mockStep{content: "半截回答就断了", cutAfter: 2})
	cfg := m.config()
	cfg.ApiProtocol = "responses"
	a := newAgentWithCfg(t, cfg)
	if err := a.Ask(context.Background(), "问题", nil); err == nil {
		t.Fatal("应返回错误")
	}
	if len(a.history) != 3 {
		t.Fatalf("responses 协议同样应保留半截: %d", len(a.history))
	}
	if got := a.history[1]; got.Role != "assistant" || got.Content == "" {
		t.Errorf("半截正文应入 history: %+v", got)
	}
	if len(a.history[1].ToolCalls) != 0 {
		t.Errorf("半截消息不应带 tool_calls: %+v", a.history[1].ToolCalls)
	}
}

func TestRequestRetryDropsAbandonedAttempt(t *testing.T) {
	m := newMockLLM(t,
		mockStep{status: 500},
		mockStep{content: "半截回答就断了", cutAfter: 2},
	)
	cfg := m.config()
	cfg.MaxRetries = 1
	a := newAgentWithCfg(t, cfg)
	if err := a.Ask(context.Background(), "问题", nil); err == nil {
		t.Fatal("应返回错误")
	}
	if len(a.history) != 3 {
		t.Fatalf("作废的首次尝试不应留下消息，应 3 条: %d", len(a.history))
	}
	if got := a.history[1]; got.Role != "assistant" || got.Content != "半截回答" {
		t.Errorf("只应保留最后一次尝试的半截内容: %+v", got)
	}
}

func TestAskErrorSaveFailureVisible(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("/dev/full 仅 linux 可用")
	}
	m := newMockLLM(t, mockStep{status: 500})
	a := newAgent(t, m)
	a.store.file = "/dev/full"
	err := a.Ask(context.Background(), "问题", nil)
	if err == nil {
		t.Fatal("应返回错误")
	}
	if !strings.Contains(err.Error(), "本轮未能落盘") {
		t.Errorf("落盘失败应并入返回错误: %v", err)
	}
}

func TestAskErrorKeepsPartialTurn(t *testing.T) {
	m := newMockLLM(t,
		mockStep{toolCalls: []mockToolCall{{id: "c1", name: "get_time", args: `{}`}}},
		mockStep{status: 500},
	)
	a := newAgent(t, m)
	err := a.Ask(context.Background(), "问题", nil)
	if err == nil {
		t.Fatal("应返回错误")
	}
	if len(a.history) != 4 {
		t.Fatalf("应保留 user+assistant+tool+错误提示 共4条: %d", len(a.history))
	}
	last := a.history[3]
	if last.Role != "user" || !strings.HasPrefix(last.Content, "[本轮因错误中止") {
		t.Errorf("末条应为错误提示: %+v", last)
	}
}

func TestAskInterruptKeepsPartialTurn(t *testing.T) {
	m := newMockLLM(t, mockStep{toolCalls: []mockToolCall{{id: "c1", name: "run_shell", args: `{"command":"sleep 30"}`}}})
	a := newAgent(t, m)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	err := a.Ask(ctx, "问题", nil)
	var ie *InterruptError
	if !errors.As(err, &ie) {
		t.Fatalf("应返回中断错误: %v", err)
	}
	if !ie.Kept {
		t.Fatal("有工具产出应保留")
	}
	if ie.Error() != MsgInterruptedBare {
		t.Errorf("中断错误文案不应带前缀: %q", ie.Error())
	}
	if !errors.Is(err, context.Canceled) {
		t.Error("中断错误应可解包为 context.Canceled")
	}
	if len(a.history) != 4 {
		t.Fatalf("应保留 user+assistant+tool+中断提示 共4条: %d", len(a.history))
	}
	if a.history[3].Role != "user" || a.history[3].Content != MsgInterruptNotice {
		t.Errorf("末条应为中断提示: %+v", a.history[3])
	}
}

func TestAskInterruptNoOutputRollsBack(t *testing.T) {
	m := newMockLLM(t, mockStep{content: "回复", hold: 300 * time.Millisecond})
	a := newAgent(t, m)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	err := a.Ask(ctx, "问题", nil)
	var ie *InterruptError
	if !errors.As(err, &ie) {
		t.Fatalf("应返回中断错误: %v", err)
	}
	if ie.Kept {
		t.Fatal("无产出不应保留")
	}
	if len(a.history) != 0 {
		t.Fatalf("无产出中断后 history 应回滚为空: %d", len(a.history))
	}
}

func TestAskErrorKeepsPreviousTurn(t *testing.T) {
	m := newMockLLM(t,
		mockStep{content: "第一轮回答"},
		mockStep{status: 500},
	)
	a := newAgent(t, m)
	if err := a.Ask(context.Background(), "第一问", nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Ask(context.Background(), "第二问", nil); err == nil {
		t.Fatal("第二轮应返回错误")
	}
	if len(a.history) != 4 {
		t.Fatalf("失败轮也应保留（user+错误提示），共 4 条: %d", len(a.history))
	}
	if a.history[1].Content != "第一轮回答" {
		t.Errorf("第一轮回答被破坏: %+v", a.history[1])
	}
	if a.history[2].Content != "第二问" {
		t.Errorf("失败轮的用户输入应保留: %+v", a.history[2])
	}
}

func TestNoticeTurnPersisted(t *testing.T) {
	m := newMockLLM(t, mockStep{toolCalls: []mockToolCall{{id: "c1", name: "run_shell", args: `{"command":"sleep 30"}`}}})
	cfg := m.config()
	a := newAgentWithCfg(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	if err := a.Ask(ctx, "问题", nil); err == nil {
		t.Fatal("中断应返回错误")
	}
	data, err := os.ReadFile(a.store.path())
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	var msgs []Message
	for {
		var msg Message
		if err := dec.Decode(&msg); err != nil {
			break
		}
		msgs = append(msgs, msg)
	}
	if len(msgs) != 4 {
		t.Fatalf("空提示词下不应落快照行，会话文件应为 4 条消息: %d", len(msgs))
	}
	for _, m := range msgs {
		if m.Role == "system" {
			t.Errorf("空提示词不应写入 system 快照行: %+v", m)
		}
	}
	if msgs[3].Content != MsgInterruptNotice {
		t.Errorf("文件末条应为中断提示: %+v", msgs[3])
	}
	a2 := newAgentWithCfg(t, cfg)
	if err := a2.LoadSession(strings.TrimSuffix(filepath.Base(a.store.path()), ".jsonl")); err != nil {
		t.Fatal(err)
	}
	if len(a2.history) != 4 {
		t.Fatalf("载入后应为 4 条: %d", len(a2.history))
	}
	if a2.history[3].Content != MsgInterruptNotice {
		t.Errorf("载入后末条应为中断提示: %+v", a2.history[3])
	}
}

func TestSaveWriteFailureKeepsCursor(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("/dev/full 仅 linux 可用")
	}
	m := newMockLLM(t)
	a := newAgent(t, m)
	a.store.file = "/dev/full"
	a.history = []Message{{Role: "user", Content: "x"}}
	if err := a.save(); err == nil {
		t.Fatal("写入 /dev/full 应失败")
	}
	if a.store.saved != 0 {
		t.Fatalf("失败时 saved 不应推进: %d", a.store.saved)
	}
	if a.store.systemSaved {
		t.Fatal("失败时 systemSaved 不应置位")
	}
}

func TestAskInterruptMultiToolPartial(t *testing.T) {
	m := newMockLLM(t, mockStep{toolCalls: []mockToolCall{
		{id: "c1", name: "run_shell", args: `{"command":"sleep 30"}`},
		{id: "c2", name: "run_shell", args: `{"command":"sleep 30"}`},
	}})
	a := newAgent(t, m)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	err := a.Ask(ctx, "跑两个", nil)
	var ie *InterruptError
	if !errors.As(err, &ie) || !ie.Kept {
		t.Fatalf("应中断并保留产出: %v", err)
	}
	if len(a.history) != 5 {
		t.Fatalf("应保留 user+assistant+tool+tool+中断提示 共5条: %d", len(a.history))
	}
	if !strings.Contains(a.history[2].Content, "输出可能不完整") {
		t.Errorf("首个工具应标记运行中中断: %q", a.history[2].Content)
	}
	if !strings.Contains(a.history[3].Content, "命令未执行") {
		t.Errorf("后续工具应标记未执行: %q", a.history[3].Content)
	}
}

// readSession 读出会话文件里的全部消息（含 system 快照行）。
func readSession(t *testing.T, a *Agent) []Message {
	t.Helper()
	data, err := os.ReadFile(a.store.path())
	if err != nil {
		t.Fatal(err)
	}
	var msgs []Message
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for {
		var m Message
		if err := dec.Decode(&m); err != nil {
			break
		}
		msgs = append(msgs, m)
	}
	return msgs
}
