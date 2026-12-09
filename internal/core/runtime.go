package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"snowball/internal/memory"
)

type debounceBucket struct {
	events    []Event
	timer     *time.Timer
	addressed bool
}

// Runtime wraps Engine + RhythmGuard in a single-writer event loop with per-channel
// debouncing, burst coalescing, scheduled self-wakes, and daily silent consolidation.
type Runtime struct {
	Engine *Engine
	Guard  *RhythmGuard
	Logger *slog.Logger

	startedAt time.Time
	debMu     sync.Mutex
	pending   map[string]*debounceBucket
	batches   chan []Event
}

// NewRuntime creates the single-writer event runtime.
func NewRuntime(eng *Engine, guard *RhythmGuard, logger *slog.Logger) *Runtime {
	if logger == nil {
		logger = slog.Default()
	}
	rt := &Runtime{
		Engine:    eng,
		Guard:     guard,
		Logger:    logger,
		startedAt: time.Now(),
		pending:   make(map[string]*debounceBucket),
		batches:   make(chan []Event, 128),
	}
	eng.onUnflushed = func(evts []Event) {
		if len(evts) > 0 {
			rt.enqueueBatch(evts)
		}
	}
	return rt
}

// Uptime returns elapsed time since Runtime creation.
func (r *Runtime) Uptime() time.Duration {
	return time.Since(r.startedAt)
}

// Submit ingests any unified Event (QQ message, poke, wake_due, consolidate) into the runtime.
func (r *Runtime) Submit(ev Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.ID == "" {
		ev.ID = fmt.Sprintf("ev-%d", time.Now().UnixNano())
	}
	if r.Guard != nil {
		r.Guard.NoteIncoming(ev, time.Now())
	}

	if ev.Kind != "message" || ev.Source == "cli" {
		r.enqueueBatch([]Event{ev})
		return
	}

	isGroup := strings.Contains(ev.Channel, ":group:")
	if isGroup && !ev.Actor.IsBot && !ev.AddressedToSelf && r.Guard != nil && r.Guard.mentionsAlias(strings.ToLower(ev.Content)) {
		ev.AddressedToSelf = true
	}
	isAddressed := !ev.Actor.IsBot && ev.AddressedToSelf

	r.debMu.Lock()
	b := r.pending[ev.Channel]
	if b == nil {
		b = &debounceBucket{}
		r.pending[ev.Channel] = b
	}
	b.events = append(b.events, ev)
	if isAddressed {
		b.addressed = true
	}

	var delayMs int
	if !isGroup {
		delayMs = r.Engine.Config.Rhythm.PrivateDebounceMs
	} else if b.addressed {
		delayMs = r.Engine.Config.Rhythm.GroupAddressedDebounceMs
	} else {
		delayMs = r.Engine.Config.Rhythm.GroupDebounceMs
	}
	delay := time.Duration(delayMs) * time.Millisecond
	if b.timer != nil {
		b.timer.Stop()
	}
	if delay <= 0 {
		delete(r.pending, ev.Channel)
		evts := b.events
		r.debMu.Unlock()
		r.enqueueBatch(evts)
		return
	}
	ch := ev.Channel
	b.timer = time.AfterFunc(delay, func() {
		r.flushChannel(ch)
	})
	r.debMu.Unlock()
}

// CancelPending clears any buffered debounce events for channel (used by /关闭).
func (r *Runtime) CancelPending(channel string) {
	r.debMu.Lock()
	if b, ok := r.pending[channel]; ok {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(r.pending, channel)
	}
	r.debMu.Unlock()
}

func (r *Runtime) flushChannel(ch string) {
	r.debMu.Lock()
	b := r.pending[ch]
	delete(r.pending, ch)
	r.debMu.Unlock()
	if b != nil && len(b.events) > 0 {
		r.enqueueBatch(b.events)
	}
}

func (r *Runtime) enqueueBatch(batch []Event) {
	if r.Engine.TryInterceptActiveTurn(batch) {
		return
	}
	select {
	case r.batches <- batch:
	default:
		r.Logger.Warn("event queue full, dropping incoming batch", "channel", batch[0].Channel)
	}
}

// Run blocks until ctx is cancelled, driving the wake/consolidation ticker and single-writer loop.
func (r *Runtime) Run(ctx context.Context) error {
	go r.runTicker(ctx)
	r.Logger.Info("snowball runtime started", "name", r.Engine.Config.Name)

	var backlog [][]Event
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var batch []Event
		if len(backlog) > 0 {
			batch = backlog[0]
			backlog = backlog[1:]
		} else {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case batch = <-r.batches:
			}
		}

		// Drain bursts that accumulated during long turns and coalesce same-channel runs.
	drain:
		for {
			select {
			case queued := <-r.batches:
				if len(queued) > 0 {
					backlog = append(backlog, queued)
				}
			default:
				break drain
			}
		}
		if len(batch) == 0 {
			continue
		}
		batch, backlog = CoalesceSameChannelMessages(batch, backlog)
		r.handleBatch(ctx, batch)
	}
}

func (r *Runtime) handleBatch(ctx context.Context, batch []Event) {
	primary := batch[len(batch)-1]
	now := time.Now()

	if primary.Kind == "consolidate" {
		rep, err := r.Engine.RunDailyConsolidation(ctx, 24*time.Hour)
		if err != nil {
			r.Logger.Error("daily consolidation failed", "err", err)
			return
		}
		r.Logger.Info("daily consolidation finished",
			"diaries", rep.DiariesReviewed,
			"tools", rep.ToolCalls,
			"skipped", rep.SkippedReason,
		)
		return
	}

	// Hard gate for inbound/scheduled events that require the target QQ group to be active.
	if primary.RequireActive && r.Guard != nil {
		if gid, ok := extractGroupID(primary.Channel); ok && !r.Guard.IsGroupActive(gid) {
			r.Logger.Info("[INBOUND] skip dormant group", "ch", primary.Channel, "kind", primary.Kind, "source", primary.Source)
			return
		}
	}

	isGroupChat := strings.Contains(primary.Channel, ":group:") && (primary.Kind == "message" || primary.Kind == "poke")
	preview := batchPreview(batch, 48)
	var eval GuardEval
	if isGroupChat && r.Guard != nil {
		// Pre-check lightweight RAG semantic relevance so Yuki's TopicHormone reacts to familiar topics.
		ragInterest := r.probeRAGInterest(ctx, primary.Channel, batch)
		eval = r.Guard.Evaluate(primary.Channel, batch, ragInterest, now)
		if eval.Decision == DecisionStoreOnly {
			r.persistSkippedBatch(batch)
			r.Logger.Info("[GUARD] skip",
				"ch", primary.Channel,
				"who", primary.Actor.Name,
				"reason", eval.Reason,
				"e", fmt.Sprintf("%.0f", eval.Energy),
				"h", fmt.Sprintf("%.0f", eval.Hormone),
				"rag", fmt.Sprintf("%.2f", ragInterest),
				"msg", preview,
			)
			return
		}
		r.Logger.Info("[GUARD] wake",
			"ch", primary.Channel,
			"who", primary.Actor.Name,
			"reason", eval.Reason,
			"e", fmt.Sprintf("%.0f", eval.Energy),
			"h", fmt.Sprintf("%.0f", eval.Hormone),
			"rag", fmt.Sprintf("%.2f", ragInterest),
			"msg", preview,
		)
	} else {
		r.Logger.Info("[IN]",
			"ch", primary.Channel,
			"kind", primary.Kind,
			"who", primary.Actor.Name,
			"msg", preview,
		)
	}

	rep, err := r.Engine.ProcessTurn(ctx, batch)
	if err != nil {
		r.Logger.Error("[TURN] failed", "ch", primary.Channel, "err", err)
		return
	}

	if isGroupChat && r.Guard != nil {
		anyAddressed := eval.Reason == "addressed"
		var partnerIDs []string
		seen := make(map[string]bool)
		for _, ev := range batch {
			if ev.AddressedToSelf {
				anyAddressed = true
			}
			if ev.Actor.ID != "" && !ev.Actor.IsBot && !seen[ev.Actor.ID] {
				seen[ev.Actor.ID] = true
				partnerIDs = append(partnerIDs, ev.Actor.ID)
			}
		}
		if len(rep.SentBubbles) > 0 || len(rep.SentMemes) > 0 || len(rep.SentImages) > 0 || len(rep.SentFiles) > 0 {
			r.Guard.MarkSpoke(primary.Channel, eval, anyAddressed, partnerIDs, time.Now())
		} else {
			r.Guard.MarkSilent(primary.Channel, time.Now())
		}
	}

	hitRate := 0.0
	if rep.PromptTokens > 0 {
		hitRate = float64(rep.CachedTokens) * 100.0 / float64(rep.PromptTokens)
	}
	sentPreview := truncateRunes(strings.Join(rep.SentBubbles, " | "), 80)
	if sentPreview == "" && len(rep.SentImages) > 0 {
		sentPreview = fmt.Sprintf("[image×%d]", len(rep.SentImages))
	}
	if sentPreview == "" && len(rep.SentFiles) > 0 {
		sentPreview = fmt.Sprintf("[file×%d]", len(rep.SentFiles))
	}
	if sentPreview == "" && len(rep.SentMemes) > 0 {
		sentPreview = "[meme:" + strings.Join(rep.SentMemes, ",") + "]"
	}
	attrs := []any{
		"ch", primary.Channel,
		"model", rep.Model,
		"recall", fmt.Sprintf("%d(%.2f)", rep.RecalledCount, rep.TopRecallScore),
		"tok", fmt.Sprintf("%d(hit:%d/%.0f%%)", rep.PromptTokens, rep.CachedTokens, hitRate),
		"ms", rep.Elapsed.Milliseconds(),
		"sent", sentPreview,
	}
	if len(rep.CalledTools) > 0 {
		attrs = append(attrs, "tools", strings.Join(rep.CalledTools, ","))
	}
	if sentPreview == "" && rep.Thought != "" {
		attrs = append(attrs, "silent_thought", truncateRunes(rep.Thought, 60))
	}
	if rep.ArchivedCount > 0 {
		attrs = append(attrs, "archived_diaries", rep.ArchivedCount)
	}
	r.Logger.Info("[TURN] ok", attrs...)
}

func batchPreview(batch []Event, maxRunes int) string {
	var parts []string
	for _, ev := range batch {
		s := strings.TrimSpace(ev.Content)
		if s == "" && len(ev.Media) > 0 {
			s = fmt.Sprintf("[%s]", ev.Media[0].Kind)
		}
		if s != "" {
			parts = append(parts, s)
		}
	}
	return truncateRunes(strings.Join(parts, " / "), maxRunes)
}

func (r *Runtime) probeRAGInterest(ctx context.Context, channel string, batch []Event) float64 {
	var parts []string
	for _, ev := range batch {
		if s := strings.TrimSpace(ev.Content); s != "" {
			parts = append(parts, s)
		}
	}
	q := strings.Join(parts, " ")
	if q == "" {
		return 0
	}
	chatID := strings.TrimPrefix(channel, "qq:group:")
	topK := r.Engine.Config.Memory.RecallTopK
	if topK <= 0 {
		topK = 5
	}
	hits, err := r.Engine.Store.SearchDiaries(ctx, q, memory.SearchOptions{
		ChatID: chatID,
		Limit:  topK,
	})
	if err != nil || len(hits) == 0 {
		return 0
	}
	sum := 0.0
	for _, h := range hits {
		sum += h.Relevance
	}
	return sum / float64(len(hits))
}

func (r *Runtime) persistSkippedBatch(batch []Event) {
	for _, ev := range batch {
		mediaJSON := "[]"
		if len(ev.Media) > 0 {
			if raw, err := json.Marshal(ev.Media); err == nil {
				mediaJSON = string(raw)
			}
		}
		_, _ = r.Engine.Store.AppendEvent(memory.HistoryEvent{
			ID:        ev.ID,
			Source:    ev.Source,
			Channel:   ev.Channel,
			Role:      "user",
			ActorID:   ev.Actor.ID,
			ActorName: ev.Actor.Name,
			Kind:      ev.Kind,
			Content:   ev.Content,
			MediaJSON: mediaJSON,
			Timestamp: ev.Timestamp,
		})
	}
}

func (r *Runtime) runTicker(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			r.checkDueWakes(now)
			r.maybeTriggerConsolidation(now)
		}
	}
}

func (r *Runtime) checkDueWakes(now time.Time) {
	wakes, err := r.Engine.Store.ClaimDueWakes(now)
	if err != nil {
		return
	}
	for _, w := range wakes {
		ch := w.Channel
		if ch == "" {
			ch = "internal"
		}
		r.Submit(Event{
			ID:        "wake-fire-" + w.ID,
			Source:    "wake",
			Channel:   ch,
			Kind:      "wake_due",
			Content:   w.Note,
			Timestamp: now.UTC(),
		})
	}
}

func (r *Runtime) maybeTriggerConsolidation(now time.Time) {
	targetHour := r.Engine.Config.Memory.ConsolidateHour
	if targetHour < 0 || targetHour > 23 {
		return
	}
	localNow := now.In(r.Engine.Config.Location())
	if localNow.Hour() != targetHour {
		return
	}
	today := localNow.Format("2006-01-02")
	if last, ok, _ := r.Engine.Store.GetKV("last_consolidate_date"); ok && last == today {
		return
	}
	_ = r.Engine.Store.SetKV("last_consolidate_date", today)
	r.Submit(Event{
		ID:        "consolidate-" + today,
		Source:    "consolidate",
		Channel:   "internal",
		Kind:      "consolidate",
		Content:   "daily silent consolidation",
		Timestamp: now.UTC(),
	})
}
