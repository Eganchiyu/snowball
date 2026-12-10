package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"snowball/internal/config"
	"snowball/internal/llm"
	"snowball/internal/memory"
)

type failingInboundLLM struct{ request llm.ChatRequest }

func (f *failingInboundLLM) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	f.request = req
	return llm.ChatResponse{}, errors.New("test provider failure")
}

func TestInboundHistorySurvivesSilentAndFailedTurns(t *testing.T) {
	dir := t.TempDir()
	seed, err := memory.OpenSeed(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := memory.OpenStore(dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := config.Default()
	cfg.Rhythm.GroupDebounceMs = 0
	cfg.Rhythm.GroupAddressedDebounceMs = 0
	provider := &failingInboundLLM{}
	engine := NewEngine(cfg, seed, store, nil, provider, nil)
	guard := NewRhythmGuard(cfg, nil)
	runtime := NewRuntime(engine, guard, nil)
	const ch = "qq:group:1"
	message := func(id, content string) Event {
		return Event{ID: id, Source: "qq", Kind: "message", Channel: ch, Content: content}
	}

	runtime.Submit(message("dormant", "休眠群消息"))
	guard.SetGroupActive("1", true)
	bot := message("bot", "非白名单机器人消息")
	bot.Actor.IsBot = true
	runtime.Submit(bot)
	if len(runtime.takeBatches()) != 0 {
		t.Fatal("dormant and non-whitelisted bot messages must not wake the engine")
	}

	release := runtime.BeginInbound(ch)
	runtime.Submit(message("cancel", "尚未处理就关闭群"))
	runtime.CancelPending(ch)
	release()
	if len(runtime.takeBatches()) != 0 {
		t.Fatal("cancelled batch must not wake the engine")
	}

	request := message("current", "当前对话")
	request.ReplyToSummary = "小明:被引用的消息"
	runtime.Submit(request)
	batch := runtime.takeBatches()[0]
	runtime.Submit(message("future", "下一轮消息"))
	// A reply can finish after the next inbound message has already been recorded.
	if _, err := store.AppendEvent(memory.HistoryEvent{ID: "previous-reply", Channel: ch, Role: "assistant", Content: "上轮回复"}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ProcessTurn(context.Background(), batch); err == nil {
		t.Fatal("expected provider failure")
	}
	var prompt string
	for _, m := range provider.request.Messages {
		prompt += m.Content.(string) + "\n"
	}
	if strings.Count(prompt, "当前对话") != 1 || !strings.Contains(prompt, "上轮回复") || strings.Contains(prompt, "下一轮消息") {
		t.Fatalf("incorrect history snapshot: %q", prompt)
	}

	rows, err := store.ChannelEventsAfter(ch, 0, 20)
	if err != nil || len(rows) != 6 {
		t.Fatalf("expected every accepted input and previous reply in history: %+v, %v", rows, err)
	}
	if rows[3].Content != "(回复:小明:被引用的消息) 当前对话" {
		t.Fatalf("quote lost from history: %+v", rows[3])
	}
}
