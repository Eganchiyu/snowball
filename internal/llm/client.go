package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"snowball/internal/config"
)

// Provider is the minimal chat completion interface consumed by core.
type Provider interface {
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

// Client implements an ordered multi-provider OpenAI-compatible failover queue
// with 120s circuit-breaker cooldown, runtime /切换 switching, and automatic vision fallback.
type Client struct {
	mu               sync.Mutex
	providers        []config.ProviderConfig
	preferredIdx     int
	cooldownUntil    map[int]time.Time
	recoveryDuration time.Duration
	defaultTemp      float64
	defaultMaxTokens int
	httpClient       *http.Client
	nowFn            func() time.Time
}

// NewClient builds a failover LLM client from config.
func NewClient(providers []config.ProviderConfig, opts config.LLMOptions) *Client {
	timeout := time.Duration(opts.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	recovery := time.Duration(opts.CircuitRecoverySeconds) * time.Second
	if recovery <= 0 {
		recovery = 120 * time.Second
	}
	temp := opts.Temperature
	if temp <= 0 {
		temp = 0.7
	}
	maxTok := opts.MaxTokens
	if maxTok <= 0 {
		maxTok = 1024
	}
	copied := make([]config.ProviderConfig, len(providers))
	copy(copied, providers)
	return &Client{
		providers:        copied,
		cooldownUntil:    make(map[int]time.Time),
		recoveryDuration: recovery,
		defaultTemp:      temp,
		defaultMaxTokens: maxTok,
		httpClient:       &http.Client{Timeout: timeout},
		nowFn:            time.Now,
	}
}

// Switch rotates to the next provider when target is empty, or switches to a 1-based index or name.
func (c *Client) Switch(target string) (config.ProviderConfig, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.providers) == 0 {
		return config.ProviderConfig{}, fmt.Errorf("no LLM providers configured")
	}
	t := strings.TrimSpace(target)
	if t == "" {
		c.preferredIdx = (c.preferredIdx + 1) % len(c.providers)
		delete(c.cooldownUntil, c.preferredIdx)
		return c.providers[c.preferredIdx], nil
	}
	if idx, err := strconv.Atoi(t); err == nil && idx >= 1 && idx <= len(c.providers) {
		c.preferredIdx = idx - 1
		delete(c.cooldownUntil, c.preferredIdx)
		return c.providers[c.preferredIdx], nil
	}
	lower := strings.ToLower(t)
	for i, p := range c.providers {
		if strings.ToLower(p.Name) == lower || strings.ToLower(p.Model) == lower {
			c.preferredIdx = i
			delete(c.cooldownUntil, i)
			return c.providers[i], nil
		}
	}
	return config.ProviderConfig{}, fmt.Errorf("unknown provider %q", target)
}

// ResetRouteState clears all circuit-breaker cooldowns.
func (c *Client) ResetRouteState() {
	c.mu.Lock()
	c.cooldownUntil = make(map[int]time.Time)
	c.mu.Unlock()
}

// HasVisionProvider reports whether any configured provider supports native image input.
func (c *Client) HasVisionProvider() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.providers {
		if p.NativeVision && p.BaseURL != "" && p.Model != "" {
			return true
		}
	}
	return false
}

// ActiveSummary returns a compact status string for /查询.
func (c *Client) ActiveSummary() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.providers) == 0 {
		return "未配置线路"
	}
	now := c.nowFn()
	p := c.providers[c.preferredIdx]
	if until, ok := c.cooldownUntil[c.preferredIdx]; ok && now.Before(until) {
		return fmt.Sprintf("降级中(优先:%s/%s)", p.Name, p.Model)
	}
	return fmt.Sprintf("%s(%s)", p.Name, p.Model)
}

// Chat sends a chat completion request across the ordered failover queue.
func (c *Client) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	order := c.candidateOrder()
	if len(order) == 0 {
		return ChatResponse{}, fmt.Errorf("no LLM providers configured")
	}

	var errs []string
	for _, idx := range order {
		p := c.providers[idx]
		resp, err := c.callProvider(ctx, p, req)
		if err == nil {
			resp.ProviderName = p.Name
			resp.Model = p.Model
			c.clearCooldown(idx)
			return resp, nil
		}
		if ctx.Err() != nil {
			return ChatResponse{}, ctx.Err()
		}
		c.tripCooldown(idx)
		errs = append(errs, fmt.Sprintf("%s(%s): %v", p.Name, p.Model, err))
	}
	return ChatResponse{}, fmt.Errorf("all LLM providers failed: %s", strings.Join(errs, " | "))
}

func (c *Client) candidateOrder() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.providers)
	if n == 0 {
		return nil
	}
	now := c.nowFn()
	var healthy, cooling []int
	for offset := 0; offset < n; offset++ {
		idx := (c.preferredIdx + offset) % n
		if until, ok := c.cooldownUntil[idx]; ok && now.Before(until) {
			cooling = append(cooling, idx)
		} else {
			healthy = append(healthy, idx)
		}
	}
	return append(healthy, cooling...)
}

func (c *Client) tripCooldown(idx int) {
	c.mu.Lock()
	c.cooldownUntil[idx] = c.nowFn().Add(c.recoveryDuration)
	c.mu.Unlock()
}

func (c *Client) clearCooldown(idx int) {
	c.mu.Lock()
	delete(c.cooldownUntil, idx)
	c.mu.Unlock()
}

func (c *Client) callProvider(ctx context.Context, p config.ProviderConfig, req ChatRequest) (ChatResponse, error) {
	if p.BaseURL == "" || p.Model == "" {
		return ChatResponse{}, fmt.Errorf("incomplete provider config")
	}
	temp := c.defaultTemp
	if req.Temperature != nil {
		temp = *req.Temperature
	}
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = c.defaultMaxTokens
	}

	if p.UsesResponsesAPI() {
		return c.callResponses(ctx, p, req, maxTok)
	}

	wireMsgs := buildWireMessages(req.SystemPrompt, req.Messages, p.NativeVision)

	body := map[string]any{
		"model":       p.Model,
		"messages":    wireMsgs,
		"temperature": temp,
		"max_tokens":  maxTok,
		"stream":      true,
		"stream_options": map[string]any{
			"include_usage": true,
		},
	}
	if len(req.Tools) > 0 {
		body["tools"] = req.Tools
	}
	if strings.TrimSpace(p.ThinkingEffort) != "" {
		body["reasoning_effort"] = strings.TrimSpace(p.ThinkingEffort)
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return ChatResponse{}, err
	}

	endpoint := p.BaseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return ChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.APIKey)
	}

	httpResp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return ChatResponse{}, err
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(httpResp.Body, 1024))
		return ChatResponse{}, fmt.Errorf("http %d: %s", httpResp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	ct := strings.ToLower(httpResp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return parseSSEStream(httpResp.Body)
	}
	return parseJSONResponse(httpResp.Body)
}

// callResponses sends one step through the OpenAI /v1/responses protocol, which is
// required by reasoning models that reject function tools on /chat/completions.
func (c *Client) callResponses(ctx context.Context, p config.ProviderConfig, req ChatRequest, maxTok int) (ChatResponse, error) {
	body := buildResponsesPayload(p, req, maxTok)
	raw, err := json.Marshal(body)
	if err != nil {
		return ChatResponse{}, err
	}

	endpoint := p.BaseURL + "/responses"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return ChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.APIKey)
	}

	httpResp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return ChatResponse{}, err
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(httpResp.Body, 1024))
		return ChatResponse{}, fmt.Errorf("http %d: %s", httpResp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	ct := strings.ToLower(httpResp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return parseResponsesStream(httpResp.Body)
	}
	return parseResponsesJSON(httpResp.Body)
}

func buildWireMessages(systemPrompt string, msgs []Message, nativeVision bool) []Message {
	out := make([]Message, 0, len(msgs)+1)
	if strings.TrimSpace(systemPrompt) != "" {
		out = append(out, Message{Role: "system", Content: systemPrompt})
	}
	for _, m := range msgs {
		parts, ok := m.Content.([]ContentPart)
		if !ok {
			out = append(out, m)
			continue
		}
		if nativeVision {
			inlined := make([]ContentPart, 0, len(parts))
			for _, pt := range parts {
				if pt.Type == "image_url" && pt.ImageURL != nil {
					url := InlineImageURL(pt.ImageURL.URL, defaultVisionMaxDim)
					if url != "" {
						inlined = append(inlined, ContentPart{
							Type:     "image_url",
							ImageURL: &ImageURL{URL: url},
						})
					}
					continue
				}
				inlined = append(inlined, pt)
			}
			cp := m
			cp.Content = inlined
			out = append(out, cp)
			continue
		}
		// Automatically degrade multimodal image_url parts to plain text on non-vision providers.
		var lines []string
		for _, pt := range parts {
			switch pt.Type {
			case "text":
				if strings.TrimSpace(pt.Text) != "" {
					lines = append(lines, pt.Text)
				}
			case "image_url":
				lines = append(lines, "（附有一张图片，当前线路不支持原生识图）")
			}
		}
		cp := m
		cp.Content = strings.Join(lines, "\n")
		out = append(out, cp)
	}
	return out
}

func parseJSONResponse(r io.Reader) (ChatResponse, error) {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string         `json:"content"`
				ToolCalls []WireToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage Usage `json:"usage"`
	}
	if err := json.NewDecoder(r).Decode(&parsed); err != nil {
		return ChatResponse{}, err
	}
	if len(parsed.Choices) == 0 {
		return ChatResponse{}, fmt.Errorf("empty choices")
	}
	ch := parsed.Choices[0].Message
	calls := make([]ToolCall, 0, len(ch.ToolCalls))
	for _, wc := range ch.ToolCalls {
		calls = append(calls, ToolCall{
			ID:        wc.ID,
			Name:      wc.Function.Name,
			Arguments: json.RawMessage(wc.Function.Arguments),
		})
	}
	return ChatResponse{
		Content:   ch.Content,
		ToolCalls: calls,
		Usage:     parsed.Usage,
	}, nil
}

type sseToolAcc struct {
	id   string
	name string
	args strings.Builder
}

func parseSSEStream(r io.Reader) (ChatResponse, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var content strings.Builder
	var usage Usage
	acc := make(map[int]*sseToolAcc)
	maxIdx := -1

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil && (chunk.Usage.PromptTokens > 0 || chunk.Usage.TotalTokens > 0) {
			usage = *chunk.Usage
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Content != "" {
				content.WriteString(ch.Delta.Content)
			}
			for _, tc := range ch.Delta.ToolCalls {
				slot := acc[tc.Index]
				if slot == nil {
					slot = &sseToolAcc{}
					acc[tc.Index] = slot
					if tc.Index > maxIdx {
						maxIdx = tc.Index
					}
				}
				if tc.ID != "" {
					slot.id = tc.ID
				}
				if tc.Function.Name != "" {
					slot.name += tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					slot.args.WriteString(tc.Function.Arguments)
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return ChatResponse{}, err
	}

	var calls []ToolCall
	for i := 0; i <= maxIdx; i++ {
		slot := acc[i]
		if slot == nil || slot.name == "" {
			continue
		}
		rawArgs := strings.TrimSpace(slot.args.String())
		if rawArgs == "" {
			rawArgs = "{}"
		}
		calls = append(calls, ToolCall{
			ID:        slot.id,
			Name:      slot.name,
			Arguments: json.RawMessage(rawArgs),
		})
	}
	return ChatResponse{
		Content:   content.String(),
		ToolCalls: calls,
		Usage:     usage,
	}, nil
}
