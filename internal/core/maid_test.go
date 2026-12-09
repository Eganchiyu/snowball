package core_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/memory"
	"snowball/internal/tools"
)

type blockingLLM struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingLLM) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	// Verify subagent never receives send_message or delegate_to_maid.
	for _, td := range req.Tools {
		if td.Function.Name == "send_message" || td.Function.Name == "delegate_to_maid" {
			panic("forbidden tool exposed to maid subagent: " + td.Function.Name)
		}
	}
	if b.started != nil {
		select {
		case b.started <- struct{}{}:
		default:
		}
	}
	if b.release != nil {
		select {
		case <-ctx.Done():
			return llm.ChatResponse{}, ctx.Err()
		case <-b.release:
		}
	}
	return llm.ChatResponse{Content: "已完成调研，结论是 Snowball 很快。"}, nil
}

func TestMaidPoolNumberingCompletionAndSilentCancel(t *testing.T) {
	dir := t.TempDir()
	seed, _ := memory.OpenSeed(dir)
	st, _ := memory.OpenStore(dir, memory.NoopEmbedder{})
	defer st.Close()

	events := make(chan core.Event, 4)
	fastLLM := &blockingLLM{}
	eng := core.NewEngine(config.Default(), seed, st, nil, fastLLM, &recordedSender{})
	tools.RegisterBuiltin(eng)
	pool := core.NewMaidPool(eng, func(ev core.Event) { events <- ev })
	eng.Maid = pool

	// 1. Subagent task completes asynchronously and reports job_done with #1 numbering.
	t1, err := pool.Dispatch(core.MaidRequest{
		Channel: "qq:group:1057020972",
		Goal:    "查一下 Go 编译速度",
		Backend: "subagent",
	})
	if err != nil || t1.Seq != 1 {
		t.Fatalf("Dispatch #1 failed: %v %+v", err, t1)
	}
	select {
	case ev := <-events:
		if ev.Kind != "job_done" || !strings.Contains(ev.Content, "#1") || !strings.Contains(ev.Content, "Snowball 很快") {
			t.Fatalf("unexpected job_done event: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for maid #1 report")
	}

	// 2. Cancelled task #2 stops immediately and NEVER reports back.
	slowLLM := &blockingLLM{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	eng.LLM = slowLLM

	t2, err := pool.Dispatch(core.MaidRequest{
		Channel: "qq:group:1057020972",
		Goal:    "漫长的爬虫任务",
		Backend: "subagent",
	})
	if err != nil || t2.Seq != 2 {
		t.Fatalf("Dispatch #2 failed: %v %+v", err, t2)
	}
	<-slowLLM.started

	if summary := pool.ActiveSummary("qq:group:1057020972", time.Now()); !strings.Contains(summary, "#2") {
		t.Fatalf("expected #2 in ActiveSummary, got: %s", summary)
	}

	stopped := pool.Stop("qq:group:1057020972", 2, "")
	if len(stopped) != 1 || !strings.Contains(stopped[0], "#2") {
		t.Fatalf("expected #2 stopped, got: %v", stopped)
	}

	select {
	case ev := <-events:
		t.Fatalf("cancelled maid must never report back, got: %+v", ev)
	case <-time.After(120 * time.Millisecond):
	}
}
