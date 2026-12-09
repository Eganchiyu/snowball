package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/llm"
	"snowball/internal/memory"
)

func TestSoftFocusLeaseAndAutoExpire(t *testing.T) {
	m := NewSoftFocusManager()
	var exits []string
	m.RegisterOnExit("art", func(ch, reason string) {
		exits = append(exits, ch+":"+reason)
	})

	// First entry delivers fresh=true; second entry on same group returns fresh=false (skip duplicate guide).
	if !m.Enter("qq:group:1", "art", 3) {
		t.Fatalf("expected fresh entry on first Enter")
	}
	if m.Enter("qq:group:1", "art", 3) {
		t.Fatalf("expected non-fresh on duplicate Enter to avoid burning duplicate guide tokens")
	}
	if m.ActiveGroup("qq:group:1") != "art" {
		t.Fatalf("expected active group art")
	}

	// Two idle turns keep lease alive; using tool resets idle counter.
	if exp := m.AfterTurn("qq:group:1", false); exp != "" {
		t.Fatalf("should not expire after 1 idle turn, got %q", exp)
	}
	if exp := m.AfterTurn("qq:group:1", true); exp != "" {
		t.Fatalf("using tool should reset idle counter")
	}
	// Three consecutive idle turns expire lease automatically.
	m.AfterTurn("qq:group:1", false)
	m.AfterTurn("qq:group:1", false)
	if exp := m.AfterTurn("qq:group:1", false); exp != "art" {
		t.Fatalf("expected auto-expire on 3rd idle turn, got %q", exp)
	}
	if m.ActiveGroup("qq:group:1") != "" {
		t.Fatalf("expected empty active group after expire")
	}
	if len(exits) != 1 || exits[0] != "qq:group:1:idle_timeout" {
		t.Fatalf("unexpected exit callbacks: %v", exits)
	}
}

type noopLLM struct{}

func (noopLLM) Chat(_ context.Context, _ llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{Content: "[SILENT]", Model: "mock"}, nil
}

func TestHistorySummaryPreventsLongGuideResidueInLayer1(t *testing.T) {
	dir := t.TempDir()
	seed, err := memory.OpenSeed(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := memory.OpenStore(seed.Dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.SeedDir = seed.Dir
	eng := NewEngine(cfg, seed, st, nil, noopLLM{}, nil)

	verbosePrompt := "【二次元艺术总监生图指南】" + strings.Repeat("很长的指南内容", 100)
	_, err = eng.ProcessTurn(context.Background(), []Event{{
		ID:              "gacha-test-1",
		Source:          "qq",
		Channel:         "qq:group:100",
		Actor:           Actor{ID: "737337230", Name: "哥哥", IsMaster: true},
		Kind:            "message",
		Content:         verbosePrompt,
		HistorySummary:  "/抽图 画一只雪球",
		AddressedToSelf: true,
		Timestamp:       time.Now().UTC(),
	}})
	if err != nil {
		t.Fatal(err)
	}

	evts, err := st.ChannelEventsAfter("qq:group:100", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(evts) != 1 {
		t.Fatalf("expected 1 persisted event, got %d", len(evts))
	}
	if evts[0].Content != "/抽图 画一只雪球" {
		t.Fatalf("expected compact HistorySummary in Layer-1 events, got %q", evts[0].Content)
	}
	if strings.Contains(evts[0].Content, "艺术总监") {
		t.Fatalf("long art director guide leaked into Layer-1 history!")
	}
}
