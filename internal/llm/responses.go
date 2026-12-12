package llm

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"snowball/internal/config"
)

// buildResponsesPayload converts Snowball's chat-completions style request into
// an OpenAI /v1/responses payload. System prompts become `instructions`,
// tool results become function_call_output items, and the model's own tool
// invocations are replayed as function_call items.
func buildResponsesPayload(p config.ProviderConfig, req ChatRequest, maxTokens int) map[string]any {
	instructions, input := buildResponsesInput(req.SystemPrompt, req.Messages, p.NativeVision)

	body := map[string]any{
		"model":             p.Model,
		"input":             input,
		"max_output_tokens": maxTokens,
		"stream":            true,
	}
	if instructions != "" {
		body["instructions"] = instructions
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			params := td.Function.Parameters
			if len(params) == 0 {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        td.Function.Name,
				"description": td.Function.Description,
				"parameters":  params,
			})
		}
		body["tools"] = tools
	}
	// The responses API rejects tuned sampling on reasoning models
	// (e.g. gpt-6.3-astra: "Unsupported parameter: 'temperature'"), so the
	// configured temperature is intentionally not forwarded here.
	if effort := strings.TrimSpace(p.ThinkingEffort); effort != "" {
		body["reasoning"] = map[string]any{"effort": effort}
	}
	return body
}

func buildResponsesInput(systemPrompt string, msgs []Message, nativeVision bool) (string, []any) {
	var sysParts []string
	if strings.TrimSpace(systemPrompt) != "" {
		sysParts = append(sysParts, systemPrompt)
	}
	input := make([]any, 0, len(msgs))
	for _, m := range msgs {
		switch strings.ToLower(strings.TrimSpace(m.Role)) {
		case "system", "developer":
			if text := flattenText(m.Content); strings.TrimSpace(text) != "" {
				sysParts = append(sysParts, text)
			}
		case "tool":
			output := flattenText(m.Content)
			if output == "" {
				output = "（空结果）"
			}
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": m.ToolCallID,
				"output":  output,
			})
		case "assistant":
			if strings.TrimSpace(flattenText(m.Content)) != "" {
				input = append(input, map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []map[string]any{
						{"type": "output_text", "text": flattenText(m.Content)},
					},
				})
			}
			for _, tc := range m.ToolCalls {
				args := tc.Function.Arguments
				if strings.TrimSpace(args) == "" {
					args = "{}"
				}
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      tc.Function.Name,
					"arguments": args,
				})
			}
		default: // user and anything unknown
			parts := responsesContentParts(m.Content, nativeVision)
			if len(parts) == 0 {
				continue
			}
			input = append(input, map[string]any{
				"type":    "message",
				"role":    "user",
				"content": parts,
			})
		}
	}
	if len(input) == 0 {
		input = append(input, map[string]any{
			"type": "message",
			"role": "user",
			"content": []map[string]any{
				{"type": "input_text", "text": "（无新消息）"},
			},
		})
	}
	return strings.Join(sysParts, "\n\n"), input
}

func responsesContentParts(content any, nativeVision bool) []map[string]any {
	parts := make([]map[string]any, 0, 2)
	switch v := content.(type) {
	case nil:
		return nil
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return append(parts, map[string]any{"type": "input_text", "text": v})
	case []ContentPart:
		var placeholder bool
		for _, pt := range v {
			switch pt.Type {
			case "text":
				if strings.TrimSpace(pt.Text) != "" {
					parts = append(parts, map[string]any{"type": "input_text", "text": pt.Text})
				}
			case "image_url":
				if pt.ImageURL == nil {
					continue
				}
				if !nativeVision {
					placeholder = true
					continue
				}
				url := InlineImageURL(pt.ImageURL.URL, defaultVisionMaxDim)
				if url == "" {
					continue
				}
				parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
			}
		}
		if placeholder {
			parts = append(parts, map[string]any{"type": "input_text", "text": "（附有一张图片，当前线路不支持原生识图）"})
		}
		return parts
	default:
		if text := flattenText(content); strings.TrimSpace(text) != "" {
			return append(parts, map[string]any{"type": "input_text", "text": text})
		}
	}
	return parts
}

func flattenText(content any) string {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	case []ContentPart:
		var b strings.Builder
		for _, pt := range v {
			if pt.Type == "text" && pt.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(pt.Text)
			}
		}
		return b.String()
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(raw)
	}
}

type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

func (u *responsesUsage) toUsage() Usage {
	if u == nil {
		return Usage{}
	}
	out := Usage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.TotalTokens,
	}
	if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens > 0 {
		out.PromptTokensDetails = &PromptTokensDetails{CachedTokens: u.InputTokensDetails.CachedTokens}
	}
	return out
}

type responsesItem struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Content   []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type responsesEvent struct {
	Type        string         `json:"type"`
	Delta       string         `json:"delta"`
	ItemID      string         `json:"item_id"`
	OutputIndex int            `json:"output_index"`
	Text        string         `json:"text"`
	Arguments   string         `json:"arguments"`
	Item        *responsesItem `json:"item"`
	Response    *struct {
		Status            string `json:"status"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Usage *responsesUsage `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"response"`
	Error *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
}

type responsesCallAcc struct {
	id      string
	name    string
	args    strings.Builder
	final   bool
	argDone string
}

func parseResponsesStream(r io.Reader) (ChatResponse, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	var content strings.Builder
	var usage Usage
	acc := make(map[int]*responsesCallAcc)
	maxIdx := -1

	pendingErr := ""

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev responsesEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "response.output_text.delta":
			content.WriteString(ev.Delta)
		case "response.function_call_arguments.delta":
			slot := acc[ev.OutputIndex]
			if slot == nil {
				slot = &responsesCallAcc{}
				acc[ev.OutputIndex] = slot
				if ev.OutputIndex > maxIdx {
					maxIdx = ev.OutputIndex
				}
			}
			slot.args.WriteString(ev.Delta)
		case "response.output_item.done":
			if ev.Item == nil || ev.Item.Type != "function_call" {
				continue
			}
			slot := acc[ev.OutputIndex]
			if slot == nil {
				slot = &responsesCallAcc{}
				acc[ev.OutputIndex] = slot
				if ev.OutputIndex > maxIdx {
					maxIdx = ev.OutputIndex
				}
			}
			slot.final = true
			slot.argDone = ev.Item.Arguments
			if ev.Item.CallID != "" {
				slot.id = ev.Item.CallID
			}
			if ev.Item.Name != "" {
				slot.name = ev.Item.Name
			}
		case "response.completed", "response.incomplete":
			if ev.Response != nil {
				usage = ev.Response.Usage.toUsage()
				if ev.Response.Status == "incomplete" && ev.Response.IncompleteDetails != nil &&
					ev.Response.IncompleteDetails.Reason == "content_filter" {
					pendingErr = "response incomplete: content_filter"
				}
			}
		case "response.failed", "error":
			if ev.Response != nil && ev.Response.Error != nil && ev.Response.Error.Message != "" {
				pendingErr = ev.Response.Error.Message
			} else if ev.Error != nil && ev.Error.Message != "" {
				pendingErr = ev.Error.Message
			} else {
				pendingErr = "responses stream failed"
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return ChatResponse{}, err
	}

	calls := make([]ToolCall, 0, len(acc))
	for i := 0; i <= maxIdx; i++ {
		slot := acc[i]
		if slot == nil || slot.name == "" {
			continue
		}
		rawArgs := strings.TrimSpace(slot.args.String())
		if slot.final && strings.TrimSpace(slot.argDone) != "" {
			rawArgs = strings.TrimSpace(slot.argDone)
		}
		if rawArgs == "" {
			rawArgs = "{}"
		}
		calls = append(calls, ToolCall{
			ID:        slot.id,
			Name:      slot.name,
			Arguments: json.RawMessage(rawArgs),
		})
	}

	if content.Len() == 0 && len(calls) == 0 && pendingErr != "" {
		return ChatResponse{}, fmt.Errorf("%s", pendingErr)
	}
	return ChatResponse{
		Content:   content.String(),
		ToolCalls: calls,
		Usage:     usage,
	}, nil
}

func parseResponsesJSON(r io.Reader) (ChatResponse, error) {
	var parsed struct {
		Status string `json:"status"`
		Output []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage *responsesUsage `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(r).Decode(&parsed); err != nil {
		return ChatResponse{}, err
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return ChatResponse{}, fmt.Errorf("%s", parsed.Error.Message)
	}
	var content strings.Builder
	var calls []ToolCall
	for _, item := range parsed.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" {
					content.WriteString(part.Text)
				}
			}
		case "function_call":
			args := strings.TrimSpace(item.Arguments)
			if args == "" {
				args = "{}"
			}
			calls = append(calls, ToolCall{
				ID:        item.CallID,
				Name:      item.Name,
				Arguments: json.RawMessage(args),
			})
		}
	}
	if content.Len() == 0 && len(calls) == 0 {
		return ChatResponse{}, fmt.Errorf("empty responses output (status=%s)", parsed.Status)
	}
	return ChatResponse{
		Content:   content.String(),
		ToolCalls: calls,
		Usage:     parsed.Usage.toUsage(),
	}, nil
}
