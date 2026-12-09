package llm

import "encoding/json"

// ContentPart represents one multimodal block inside a user message.
type ContentPart struct {
	Type     string    `json:"type"` // "text" | "image_url"
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL holds an inline data URI or HTTP image URL.
type ImageURL struct {
	URL string `json:"url"`
}

// WireToolCall matches the OpenAI tool_calls wire schema.
type WireToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function WireToolFunction `json:"function"`
}

// WireToolFunction carries function name and JSON-encoded arguments.
type WireToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCall is the parsed tool invocation returned by an LLM step.
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

// ToWire converts ToolCall back to OpenAI assistant message wire format.
func (c ToolCall) ToWire() WireToolCall {
	args := string(c.Arguments)
	if args == "" {
		args = "{}"
	}
	return WireToolCall{
		ID:   c.ID,
		Type: "function",
		Function: WireToolFunction{
			Name:      c.Name,
			Arguments: args,
		},
	}
}

// Message is one OpenAI-compatible chat message.
// Content may be string or []ContentPart.
type Message struct {
	Role       string         `json:"role"`
	Content    any            `json:"content,omitempty"`
	Name       string         `json:"name,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	ToolCalls  []WireToolCall `json:"tool_calls,omitempty"`
}

// ToolDefinition describes one function tool exposed to the LLM.
type ToolDefinition struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function"`
}

// FunctionDefinition carries function name, description, and JSON Schema parameters.
type FunctionDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// Usage captures prompt/completion token counts plus vendor-normalized prompt cache hits.
type Usage struct {
	PromptTokens        int                  `json:"prompt_tokens"`
	CompletionTokens    int                  `json:"completion_tokens"`
	TotalTokens         int                  `json:"total_tokens"`
	PromptCacheHit      int                  `json:"prompt_cache_hit_tokens,omitempty"`  // DeepSeek
	PromptTokensDetails *PromptTokensDetails `json:"prompt_tokens_details,omitempty"`    // OpenAI / Gemini / Qwen
}

// PromptTokensDetails holds cached prompt tokens from OpenAI-style responses.
type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

// CachedPromptTokens returns the vendor-normalized cached prompt token count.
func (u Usage) CachedPromptTokens() int {
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	if u.PromptCacheHit > 0 {
		return u.PromptCacheHit
	}
	return 0
}

// ChatRequest is passed to Client.Chat.
type ChatRequest struct {
	SystemPrompt string
	Messages     []Message
	Tools        []ToolDefinition
	Temperature  *float64
	MaxTokens    int
}

// ChatResponse is the aggregated response from one LLM step.
type ChatResponse struct {
	Content      string
	ToolCalls    []ToolCall
	Usage        Usage
	ProviderName string
	Model        string
}
