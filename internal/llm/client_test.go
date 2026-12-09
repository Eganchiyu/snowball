package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"snowball/internal/config"
)

func TestFailoverVisionDowngradeAndCachedTokens(t *testing.T) {
	primaryHits := 0
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits++
		http.Error(w, "upstream overloaded", http.StatusServiceUnavailable)
	}))
	defer primary.Close()

	var capturedBody string
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b, _ := json.Marshal(body)
		capturedBody = string(b)

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"思考中\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"send_message\",\"arguments\":\"{\\\"bubbles\\\":[\\\"哼~\\\"]}\"}}]}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3000,\"completion_tokens\":20,\"total_tokens\":3020,\"prompt_cache_hit_tokens\":2400}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer backup.Close()

	client := NewClient([]config.ProviderConfig{
		{Name: "primary", BaseURL: primary.URL, Model: "m1", NativeVision: true},
		{Name: "backup", BaseURL: backup.URL, Model: "m2", NativeVision: false},
	}, config.LLMOptions{TimeoutSeconds: 5, CircuitRecoverySeconds: 120})

	resp, err := client.Chat(context.Background(), ChatRequest{
		SystemPrompt: "SOUL",
		Messages: []Message{
			{
				Role: "user",
				Content: []ContentPart{
					{Type: "text", Text: "看这张图"},
					{Type: "image_url", ImageURL: &ImageURL{URL: "data:image/png;base64,AAA"}},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if resp.ProviderName != "backup" || resp.Usage.CachedPromptTokens() != 2400 {
		t.Fatalf("unexpected resp: %+v", resp)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "send_message" {
		t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
	}
	if strings.Contains(capturedBody, "data:image/png") {
		t.Fatalf("expected non-vision backup to strip image_url, got: %s", capturedBody)
	}

	// Second call should skip cooled-down primary immediately.
	_, err = client.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("second Chat failed: %v", err)
	}
	if primaryHits != 1 {
		t.Fatalf("expected primary circuit-broken after 1 failure, got hits=%d", primaryHits)
	}

	// /切换 explicitly activates target and clears its cooldown.
	sw, err := client.Switch("primary")
	if err != nil || sw.Name != "primary" {
		t.Fatalf("Switch failed: %v %+v", err, sw)
	}
}
