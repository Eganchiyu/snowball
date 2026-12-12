package llm

import (
	"strings"
	"testing"

	"snowball/internal/config"
)

func TestBuildResponsesInputMapsRolesAndTools(t *testing.T) {
	msgs := []Message{
		{Role: "user", Content: "你好"},
		{Role: "assistant", Content: "我看看", ToolCalls: []WireToolCall{
			{ID: "call_1", Type: "function", Function: WireToolFunction{Name: "send_message", Arguments: `{"content":"hi"}`}},
		}},
		{Role: "tool", Name: "send_message", ToolCallID: "call_1", Content: "发送成功"},
		{Role: "user", Content: ""},
	}
	instr, input := buildResponsesInput("系统提示", msgs, true)
	if instr != "系统提示" {
		t.Fatalf("instructions = %q", instr)
	}
	// 空 user 消息应被丢弃：user + assistant + function_call + function_call_output
	if len(input) != 4 {
		t.Fatalf("input len = %d: %#v", len(input), input)
	}
	call, ok := input[2].(map[string]any)
	if !ok || call["type"] != "function_call" || call["call_id"] != "call_1" || call["name"] != "send_message" {
		t.Fatalf("function_call item = %#v", input[2])
	}
	tool, ok := input[3].(map[string]any)
	if !ok || tool["type"] != "function_call_output" || tool["call_id"] != "call_1" || tool["output"] != "发送成功" {
		t.Fatalf("function_call_output item = %#v", input[3])
	}
}

func TestBuildResponsesPayloadShape(t *testing.T) {
	p := config.ProviderConfig{Model: "gpt-6.3-astra", NativeVision: true, API: "responses", ThinkingEffort: "low"}
	req := ChatRequest{
		SystemPrompt: "sys",
		Messages:     []Message{{Role: "user", Content: "hi"}},
		Tools: []ToolDefinition{{Type: "function", Function: FunctionDefinition{
			Name: "t", Description: "desc", Parameters: map[string]any{"type": "object"},
		}}},
	}
	body := buildResponsesPayload(p, req, 512)
	if body["stream"] != true || body["max_output_tokens"] != 512 || body["instructions"] != "sys" {
		t.Fatalf("body = %#v", body)
	}
	if _, ok := body["temperature"]; ok {
		t.Fatalf("responses payload must not carry temperature: %#v", body)
	}
	tools, ok := body["tools"].([]map[string]any)
	if !ok || len(tools) != 1 || tools[0]["name"] != "t" || tools[0]["type"] != "function" {
		t.Fatalf("tools = %#v", body["tools"])
	}
	if r, ok := body["reasoning"].(map[string]any); !ok || r["effort"] != "low" {
		t.Fatalf("reasoning = %#v", body["reasoning"])
	}
}

func TestParseResponsesStreamTextAndToolCalls(t *testing.T) {
	stream := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","output_index":0,"delta":"好"}`,
		`data: {"type":"response.output_text.delta","output_index":0,"delta":"的"}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"content\":"}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"\"hi\"}"}`,
		`data: {"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_9","name":"send_message","arguments":"{\"content\":\"hi\"}"}}`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"output_tokens":4,"total_tokens":14,"input_tokens_details":{"cached_tokens":6}}}}`,
		`data: [DONE]`,
	}, "\n")

	resp, err := parseResponsesStream(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if resp.Content != "好的" {
		t.Fatalf("content = %q", resp.Content)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("calls = %#v", resp.ToolCalls)
	}
	call := resp.ToolCalls[0]
	if call.ID != "call_9" || call.Name != "send_message" || string(call.Arguments) != `{"content":"hi"}` {
		t.Fatalf("call = %#v args=%s", call, call.Arguments)
	}
	if resp.Usage.PromptTokens != 10 || resp.Usage.CompletionTokens != 4 || resp.Usage.CachedPromptTokens() != 6 {
		t.Fatalf("usage = %#v", resp.Usage)
	}
}

func TestParseResponsesStreamFailure(t *testing.T) {
	stream := `data: {"type":"response.failed","response":{"status":"failed","error":{"message":"boom"}}}`
	if _, err := parseResponsesStream(strings.NewReader(stream)); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}
