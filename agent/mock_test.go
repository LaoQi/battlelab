package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockToolCall struct {
	id   string
	name string
	args string
}

type mockStep struct {
	status        int
	content       string
	toolCalls     []mockToolCall
	usage         *Usage
	reasoning     string
	reasoningDone string
	// reasoningForm 指定 reasoning item 的形态：空值 / "plain" 为明文形态
	// （content[].reasoning_text，GLM / DeepSeek / LongCat），"summary" 为摘要形态
	// （summary[].summary_text，Kimi / 火山方舟 / opencode）。正文始终取 reasoning 字段。
	reasoningForm string
	rawSSE        []string
	hold          time.Duration
	// cutAfter > 0 时只发这么多条 SSE 数据就断连接（Content-Length 声明大于实际写入，
	// 客户端会读到 io.ErrUnexpectedEOF），用于模拟流式期网络中断。
	cutAfter int
}

type mockLLM struct {
	t       *testing.T
	server  *httptest.Server
	mu      sync.Mutex
	steps   []mockStep
	models  []string
	reqs    []chatRequest
	rawReqs []map[string]any
}

func newMockLLM(t *testing.T, steps ...mockStep) *mockLLM {
	t.Helper()
	m := &mockLLM{t: t, steps: steps}
	m.server = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockLLM) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer test-key" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/models") {
		m.handleModels(w)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/responses") {
		m.handleResponses(w, r)
		return
	}
	m.handleChat(w, r)
}

func (m *mockLLM) handleModels(w http.ResponseWriter) {
	m.mu.Lock()
	models := m.models
	m.mu.Unlock()
	if models == nil {
		models = []string{"model-b", "model-a"}
	}
	data := make([]map[string]string, 0, len(models))
	for _, id := range models {
		data = append(data, map[string]string{"id": id})
	}
	b, _ := json.Marshal(map[string]any{"data": data})
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, string(b))
}

func (m *mockLLM) handleChat(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.reqs = append(m.reqs, req)
	if len(m.steps) == 0 {
		m.mu.Unlock()
		http.Error(w, "no more steps", http.StatusInternalServerError)
		return
	}
	step := m.steps[0]
	m.steps = m.steps[1:]
	m.mu.Unlock()

	if step.status != 0 && step.status != http.StatusOK {
		http.Error(w, "mock error", step.status)
		return
	}
	if step.hold > 0 {
		time.Sleep(step.hold)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	if step.cutAfter > 0 {
		w.Header().Set("Content-Length", "1000000")
	}
	flusher, _ := w.(http.Flusher)
	sent, cut := 0, false
	writeChunk := func(delta map[string]any) {
		if cut {
			return
		}
		b, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": delta}}})
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
		sent++
		if step.cutAfter > 0 && sent >= step.cutAfter {
			cut = true
		}
	}

	if step.reasoning != "" {
		runes := []rune(step.reasoning)
		for i := 0; i < len(runes); i += 2 {
			end := i + 2
			if end > len(runes) {
				end = len(runes)
			}
			writeChunk(map[string]any{"reasoning_content": string(runes[i:end])})
		}
	}
	runes := []rune(step.content)
	for i := 0; i < len(runes); i += 2 {
		end := i + 2
		if end > len(runes) {
			end = len(runes)
		}
		writeChunk(map[string]any{"content": string(runes[i:end])})
	}
	for idx, tc := range step.toolCalls {
		writeChunk(map[string]any{"tool_calls": []map[string]any{{
			"index":    idx,
			"id":       tc.id,
			"type":     "function",
			"function": map[string]any{"name": tc.name, "arguments": ""},
		}}})
		argRunes := []rune(tc.args)
		for i := 0; i < len(argRunes); i += 3 {
			end := i + 3
			if end > len(argRunes) {
				end = len(argRunes)
			}
			writeChunk(map[string]any{"tool_calls": []map[string]any{{
				"index":    idx,
				"function": map[string]any{"arguments": string(argRunes[i:end])},
			}}})
		}
	}
	if cut {
		return
	}
	if step.usage != nil {
		b, _ := json.Marshal(map[string]any{"choices": []map[string]any{}, "usage": step.usage})
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func (m *mockLLM) handleResponses(w http.ResponseWriter, r *http.Request) {
	var raw map[string]any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.rawReqs = append(m.rawReqs, raw)
	if len(m.steps) == 0 {
		m.mu.Unlock()
		http.Error(w, "no more steps", http.StatusInternalServerError)
		return
	}
	step := m.steps[0]
	m.steps = m.steps[1:]
	m.mu.Unlock()

	if step.status != 0 && step.status != http.StatusOK {
		http.Error(w, "mock error", step.status)
		return
	}
	if step.hold > 0 {
		time.Sleep(step.hold)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	if step.cutAfter > 0 {
		w.Header().Set("Content-Length", "1000000")
	}
	flusher, _ := w.(http.Flusher)
	sent, cut := 0, false
	send := func(event string, payload map[string]any) {
		if cut {
			return
		}
		payload["type"] = event
		b, _ := json.Marshal(payload)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if flusher != nil {
			flusher.Flush()
		}
		sent++
		if step.cutAfter > 0 && sent >= step.cutAfter {
			cut = true
		}
	}

	if len(step.rawSSE) > 0 {
		for _, line := range step.rawSSE {
			fmt.Fprint(w, line)
		}
		if flusher != nil {
			flusher.Flush()
		}
		return
	}

	if step.reasoning != "" {
		variant := "response.reasoning_text"
		if step.reasoningDone == "summary" {
			variant = "response.reasoning_summary_text"
		}
		if step.reasoningDone == "" && step.reasoningForm == "summary" {
			variant = "response.reasoning_summary_text"
		}
		runes := []rune(step.reasoning)
		for i := 0; i < len(runes); i += 2 {
			end := i + 2
			if end > len(runes) {
				end = len(runes)
			}
			send(variant+".delta", map[string]any{"delta": string(runes[i:end])})
		}
		switch step.reasoningDone {
		case "text", "summary":
			send(variant+".done", map[string]any{"text": step.reasoning})
		case "item":
			send("response.output_item.done", map[string]any{"item": step.reasoningItem()})
		}
	}
	runes := []rune(step.content)
	for i := 0; i < len(runes); i += 2 {
		end := i + 2
		if end > len(runes) {
			end = len(runes)
		}
		send("response.output_text.delta", map[string]any{"delta": string(runes[i:end])})
	}

	var output []map[string]any
	if step.reasoning != "" {
		output = append(output, step.reasoningItem())
	}
	if step.content != "" {
		output = append(output, map[string]any{
			"type": "message",
			"role": "assistant",
			"content": []map[string]any{
				{"type": "output_text", "text": step.content},
			},
		})
	}
	for idx, tc := range step.toolCalls {
		callID := tc.id
		if callID == "" {
			callID = fmt.Sprintf("call_%d", idx+1)
		}
		send("response.output_item.added", map[string]any{
			"item": map[string]any{
				"type": "function_call", "id": "fc_" + callID,
				"call_id": callID, "name": tc.name, "arguments": "",
			},
		})
		argRunes := []rune(tc.args)
		for i := 0; i < len(argRunes); i += 3 {
			end := i + 3
			if end > len(argRunes) {
				end = len(argRunes)
			}
			send("response.function_call_arguments.delta", map[string]any{
				"item_id": "fc_" + callID,
				"delta":   string(argRunes[i:end]),
			})
		}
		output = append(output, map[string]any{
			"type": "function_call", "id": "fc_" + callID,
			"call_id": callID, "name": tc.name, "arguments": tc.args,
		})
	}

	if cut {
		return
	}
	usagePayload := map[string]any{"output": output, "usage": usageToResponses(step.usage)}
	send("response.completed", map[string]any{"response": usagePayload})
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// reasoningItem 按 step 的形态设置造终态 reasoning item。summary 形态模拟
// Kimi / 火山方舟 / opencode（正文在 summary[].summary_text），默认模拟
// GLM / DeepSeek / LongCat（正文在 content[].reasoning_text）。两者都显式给数组，
// 与真实上游一致（另一侧为空数组）。
func (s mockStep) reasoningItem() map[string]any {
	item := map[string]any{"type": "reasoning", "id": "rs_test"}
	if s.reasoningForm == "summary" {
		item["summary"] = []map[string]any{{"type": "summary_text", "text": s.reasoning}}
		item["content"] = []any{}
		return item
	}
	item["content"] = []map[string]any{{"type": "reasoning_text", "text": s.reasoning}}
	item["summary"] = []any{}
	return item
}

func usageToResponses(u *Usage) any {
	if u == nil {
		return nil
	}
	m := map[string]any{
		"input_tokens":  u.PromptTokens,
		"output_tokens": u.CompletionTokens,
		"total_tokens":  u.TotalTokens,
	}
	if u.PromptTokensDetails != nil {
		m["input_tokens_details"] = map[string]any{"cached_tokens": u.PromptTokensDetails.CachedTokens}
	}
	if u.ReasoningTokens > 0 {
		m["output_tokens_details"] = map[string]any{"reasoning_tokens": u.ReasoningTokens}
	}
	return m
}

func (m *mockLLM) config() *Config {
	cfg := defaultConfig()
	cfg.BaseURL = m.server.URL
	cfg.APIKey = "test-key"
	cfg.DataDir = m.t.TempDir()
	cfg.ApiProtocol = "chat"
	return cfg
}

func wireRole(t *testing.T, v any) string {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("wire 消息不是对象: %T", v)
	}
	r, _ := m["role"].(string)
	return r
}

func wireMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("wire 消息不是对象: %T", v)
	}
	return m
}
