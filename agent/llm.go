package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

type ReasoningItem struct {
	ID      string `json:"id,omitempty"`
	Content string `json:"content,omitempty"`
}

type Message struct {
	Role             string          `json:"role"`
	Content          string          `json:"content,omitempty"`
	Images           []ImageRef      `json:"images,omitempty"`
	ToolCalls        []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	Name             string          `json:"name,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ReasoningItems   []ReasoningItem `json:"reasoning_items,omitempty"`
	Usage            *Usage          `json:"-"`
	Duration         time.Duration   `json:"-"`

	// TS 落盘时间戳（毫秒）。私有键以 _ 开头：仅写会话 jsonl，不进上游请求体
	// （由 chatWireMessages 清除，见 docs 与 TestSessionStampsMessages）。
	TS int64 `json:"_ts,omitempty"`
}

type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatImageURL `json:"image_url,omitempty"`
}

type chatImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	CacheHitTokens   int `json:"prompt_cache_hit_tokens,omitempty"`
	CacheMissTokens  int `json:"prompt_cache_miss_tokens,omitempty"`
	ReasoningTokens  int `json:"reasoning_tokens,omitempty"`

	PromptTokensDetails     *promptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *completionTokensDetails `json:"completion_tokens_details,omitempty"`
}

type promptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type completionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

func (u *Usage) normalize() {
	if u.ReasoningTokens == 0 && u.CompletionTokensDetails != nil {
		u.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
}

func (u *Usage) CacheHit() int {
	if u.CacheHitTokens > 0 {
		return u.CacheHitTokens
	}
	if u.PromptTokensDetails != nil {
		return u.PromptTokensDetails.CachedTokens
	}
	return 0
}

type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// LLMRequest 是一次请求的完整形态：除链路配置（BaseURL/APIKey/模型/协议/重试）
// 外，一次请求需要什么都在这里。零值 Tools 即「本次不带工具」——不带工具是请求
// 自身的形状，不是开关参数，调用方按需构造一份全新的请求即可。
type LLMRequest struct {
	Messages []Message
	Tools    []ToolDef
}

// Client 是 LLM 链路：端点、鉴权、协议选择、SSE 解析与重试。
// 它不持有任何请求形态（不含工具集），每个请求由调用方显式给出。
type Client struct {
	cfg  *Config
	http *http.Client
}

func NewClient(cfg *Config) *Client {
	return &Client{cfg: cfg, http: &http.Client{}}
}

type chatRequest struct {
	Model           string         `json:"model"`
	Messages        []any          `json:"messages"`
	Temperature     *float64       `json:"temperature,omitempty"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	Tools           []ToolDef      `json:"tools,omitempty"`
	Stream          bool           `json:"stream"`
	StreamOptions   *streamOptions `json:"stream_options,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
}

func (c *Client) ListModels() ([]string, error) {
	if c.cfg.APIKey == "" {
		return nil, fmt.Errorf(MsgAPIKey)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := c.newRequest(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf(MsgModelList, err)
	}
	ids := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// Request 发一次请求（流式），失败按配置重试；已向上屏输出过内容的请求不重试。
func (c *Client) Request(ctx context.Context, req LLMRequest, sink EventSink) (*Message, error) {
	if c.cfg.APIKey == "" {
		return nil, fmt.Errorf(MsgAPIKey)
	}
	max := c.cfg.MaxRetries
	if max < 0 {
		max = 0
	}
	track := &retrySink{sink: sink}
	for attempt := 1; ; attempt++ {
		msg, err := c.exchange(ctx, req, track.Emit)
		if err == nil {
			return msg, nil
		}
		retryAfter, ok := retryableErr(err)
		if !ok || attempt > max || track.produced {
			return msg, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		delay := retryDelay(attempt, retryAfter)
		sink.Emit(Event{Kind: EventRetry, Retry: RetryInfo{
			Attempt: attempt,
			Max:     max,
			Delay:   delay,
			Err:     err.Error(),
		}})
		if err := sleepCtx(ctx, delay); err != nil {
			return nil, err
		}
	}
}

// exchange 按协议把一份请求发出去（单次，不含重试）。
func (c *Client) exchange(ctx context.Context, req LLMRequest, sink EventSink) (*Message, error) {
	if c.cfg.ApiProtocol == "chat" {
		return c.chatStream(ctx, req, sink)
	}
	return c.responsesStream(ctx, req, sink)
}

// retrySink 记录本次请求是否已向上屏输出过内容：一旦有输出就无法回滚，后续失败不再重试。
type retrySink struct {
	sink     EventSink
	produced bool
}

func (s *retrySink) Emit(e Event) {
	switch e.Kind {
	case EventContent, EventReasoning, EventToolCall:
		s.produced = true
	}
	s.sink.Emit(e)
}

func temperatureParam(cfg *Config) *float64 {
	if cfg.ReasoningEffort != "" {
		return nil
	}
	return &cfg.Temperature
}

func chatWireMessages(messages []Message, detail string) []any {
	wire := make([]any, len(messages))
	for i, m := range messages {
		wm := m
		wm.TS = 0 // 私有键（_）不外发：时间戳只落盘
		wm.ReasoningItems = nil
		wm.ReasoningContent = ""
		if m.Role == "assistant" {
			wm.ReasoningContent = joinReasoning(m.ReasoningItems)
		}
		if m.Role == "user" && hasImages(m.Images) {
			wire[i] = newChatPartsMessage(wm, m.Images, detail)
			continue
		}
		wm.Images = nil
		wire[i] = wm
	}
	return wire
}

func hasImages(images []ImageRef) bool {
	for _, img := range images {
		if imagePresent(img) {
			return true
		}
	}
	return false
}

type chatPartsMessage struct {
	Role    string            `json:"role"`
	Content []chatContentPart `json:"content"`
	Name    string            `json:"name,omitempty"`
}

func newChatPartsMessage(m Message, images []ImageRef, detail string) chatPartsMessage {
	parts := make([]chatContentPart, 0, len(images)+1)
	if m.Content != "" {
		parts = append(parts, chatContentPart{Type: "text", Text: m.Content})
	}
	for _, img := range images {
		url := imageURLValue(img)
		if url == "" {
			continue
		}
		parts = append(parts, chatContentPart{
			Type:     "image_url",
			ImageURL: &chatImageURL{URL: url, Detail: imageDetailValue(img, detail)},
		})
	}
	return chatPartsMessage{Role: m.Role, Content: parts, Name: m.Name}
}

func joinReasoning(items []ReasoningItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	for _, r := range items {
		b.WriteString(r.Content)
	}
	return b.String()
}

func (c *Client) chatStream(ctx context.Context, req LLMRequest, sink EventSink) (*Message, error) {
	wire := chatWireMessages(req.Messages, c.cfg.ImageDetail)
	msg := &Message{Role: "assistant"}
	var usage *Usage
	var reasoning strings.Builder
	type toolAcc struct {
		id, typ, name, args string
	}
	accs := map[int]*toolAcc{}
	start := time.Now()

	reasonOpen := false
	endReason := func() {
		if reasonOpen {
			reasonOpen = false
			sink.Emit(Event{Kind: EventReasoningEnd})
		}
	}

	err := c.streamSSE(ctx, "/chat/completions", chatRequest{
		Model:           c.cfg.Model,
		Messages:        wire,
		Temperature:     temperatureParam(c.cfg),
		ReasoningEffort: c.cfg.ReasoningEffort,
		Tools:           req.Tools,
		Stream:          true,
		StreamOptions:   &streamOptions{IncludeUsage: true},
	}, func(data string) error {
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil
		}
		if chunk.Usage != nil {
			usage = chunk.Usage
			usage.normalize()
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.ReasoningContent != "" {
				reasonOpen = true
				reasoning.WriteString(ch.Delta.ReasoningContent)
				sink.Emit(Event{Kind: EventReasoning, Text: ch.Delta.ReasoningContent})
			}
			if ch.Delta.Content != "" {
				endReason()
				msg.Content += ch.Delta.Content
				sink.Emit(Event{Kind: EventContent, Text: ch.Delta.Content})
			}
			if len(ch.Delta.ToolCalls) > 0 {
				endReason()
			}
			for _, tc := range ch.Delta.ToolCalls {
				a := accs[tc.Index]
				if a == nil {
					a = &toolAcc{}
					accs[tc.Index] = a
				}
				if tc.ID != "" {
					a.id = tc.ID
				}
				if tc.Type != "" {
					a.typ = tc.Type
				}
				if tc.Function.Name != "" {
					a.name = tc.Function.Name
				}
				a.args += tc.Function.Arguments
				sink.Emit(Event{Kind: EventToolCall, ToolIndex: tc.Index, ToolID: tc.ID, ToolName: tc.Function.Name, ToolArgs: tc.Function.Arguments})
			}
		}
		return nil
	})
	if err != nil {
		return partialChat(msg, reasoning.String(), start), err
	}
	endReason()
	if reasoning.Len() > 0 {
		msg.ReasoningItems = append(msg.ReasoningItems, ReasoningItem{Content: reasoning.String()})
	}
	msg.Usage = usage
	msg.Duration = time.Since(start)
	if len(accs) > 0 {
		idxs := make([]int, 0, len(accs))
		for i := range accs {
			idxs = append(idxs, i)
		}
		sort.Ints(idxs)
		for _, i := range idxs {
			a := accs[i]
			var tc ToolCall
			tc.ID = a.id
			tc.Type = a.typ
			if tc.Type == "" {
				tc.Type = "function"
			}
			tc.Function.Name = a.name
			tc.Function.Arguments = a.args
			msg.ToolCalls = append(msg.ToolCalls, tc)
		}
	}
	return msg, nil
}

// partialChat 是流中断时的结算：只带出已经上屏的正文与思考，残缺的 tool_calls 一律丢弃
// （没有对应 tool 消息的 tool_calls 会让下一次请求被上游拒绝）。无内容时返回 nil。
func partialChat(msg *Message, reasoning string, start time.Time) *Message {
	if reasoning != "" {
		msg.ReasoningItems = append(msg.ReasoningItems, ReasoningItem{Content: reasoning})
	}
	if msg.Content == "" && len(msg.ReasoningItems) == 0 {
		return nil
	}
	msg.Duration = time.Since(start)
	return msg
}
