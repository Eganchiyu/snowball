package inbound

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/memory"
)

func TestMatchesSchedule(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	// 2026-12-09 is Wednesday
	wed2330 := time.Date(2026, 12, 9, 23, 30, 15, 0, loc)
	if !matchesSchedule("23:30", nil, wed2330) {
		t.Fatal("expected 23:30 to match")
	}
	if matchesSchedule("23:31", nil, wed2330) {
		t.Fatal("expected 23:31 not to match")
	}
	if !matchesSchedule("23:30", []string{"mon", "wed", "fri"}, wed2330) {
		t.Fatal("expected weekday wed to match")
	}
	if matchesSchedule("23:30", []string{"sun"}, wed2330) {
		t.Fatal("expected weekday sun not to match")
	}
}

func TestWebhookRequireActiveAndArbitraryEvent(t *testing.T) {
	dir := t.TempDir()
	seed, err := memory.OpenSeed(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.SeedDir = dir
	cfg.Inbound.WebhookToken = "secret-tok"

	eng := core.NewEngine(cfg, seed, st, nil, nil, nil)
	guard := core.NewRhythmGuard(cfg, map[string]bool{
		"111": true,
		"222": false,
	})
	rt := core.NewRuntime(eng, guard, nil)
	bus := NewBus(rt, cfg, nil)
	h := bus.Handler()

	// 1. Unauthorized should fail
	req0 := httptest.NewRequest(http.MethodPost, "/event", bytes.NewBufferString(`{"channel":"qq:group:111","content":"hi"}`))
	w0 := httptest.NewRecorder()
	h.ServeHTTP(w0, req0)
	if w0.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w0.Code)
	}

	// 2. Dormant group with require_active=true should skip with 200 and 0 dispatch
	bodyDormant, _ := json.Marshal(WebhookEventRequest{
		Channel:       "qq:group:222",
		Content:       "hello dormant",
		RequireActive: true,
	})
	req1 := httptest.NewRequest(http.MethodPost, "/event", bytes.NewReader(bodyDormant))
	req1.Header.Set("Authorization", "Bearer secret-tok")
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK || !bytes.Contains(w1.Body.Bytes(), []byte("group_dormant")) {
		t.Fatalf("expected dormant skip, got code=%d body=%s", w1.Code, w1.Body.String())
	}

	// 3. Active group should be accepted
	bodyActive, _ := json.Marshal(WebhookEventRequest{
		Channel:       "qq:group:111",
		Content:       "hello active",
		RequireActive: true,
		PreloadGroups: []string{"poster"},
	})
	req2 := httptest.NewRequest(http.MethodPost, "/event", bytes.NewReader(bodyActive))
	req2.Header.Set("X-Snowball-Token", "secret-tok")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusAccepted || !bytes.Contains(w2.Body.Bytes(), []byte("accepted")) {
		t.Fatalf("expected 202 accepted, got code=%d body=%s", w2.Code, w2.Body.String())
	}

	// 4. Subscription on dormant group skips cleanly with zero LLM calls
	res := bus.ExecuteSubscription(context.Background(), config.SubscriptionConfig{
		ID:            "daily-diary-poster",
		Enabled:       true,
		Kind:          "daily_diary_poster",
		Target:        "qq:group:222",
		RequireActive: true,
	}, "", time.Now())
	if len(res.Dispatched) != 0 || len(res.Skipped) != 1 {
		t.Fatalf("expected dormant group skipped, got %+v", res)
	}
}
