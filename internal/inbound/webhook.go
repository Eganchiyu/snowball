package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"snowball/internal/core"
)

// WebhookEventRequest is the JSON payload accepted by POST /event to construct arbitrary inbound Events
// or manually trigger a configured subscription.
type WebhookEventRequest struct {
	// Optional: trigger a configured subscription by ID (e.g. "daily-diary-poster") instead of raw event.
	TriggerSubscription string `json:"trigger_subscription,omitempty"`

	// Arbitrary inbound Event fields:
	Channel         string                 `json:"channel"`
	Source          string                 `json:"source,omitempty"`          // default "webhook"
	Kind            string                 `json:"kind,omitempty"`            // default "subscription"
	ActorID         string                 `json:"actor_id,omitempty"`        // default "webhook"
	ActorName       string                 `json:"actor_name,omitempty"`      // default "外部订阅"
	IsMaster        bool                   `json:"is_master,omitempty"`
	Content         string                 `json:"content,omitempty"`
	HistorySummary  string                 `json:"history_summary,omitempty"`
	Media           []core.MediaAttachment `json:"media,omitempty"`
	AddressedToSelf *bool                  `json:"addressed_to_self,omitempty"` // default true
	RequireActive   bool                   `json:"require_active,omitempty"`
	PreloadGroups   []string               `json:"preload_groups,omitempty"`
}

// RunWebhook starts the local loopback HTTP inbound server and shuts it down cleanly on ctx cancel.
func (b *Bus) RunWebhook(ctx context.Context) error {
	addr := strings.TrimSpace(b.Config.Inbound.WebhookAddr)
	if addr == "" {
		return nil
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           b.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	b.Logger.Info("inbound webhook listening", "addr", addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// Handler returns the HTTP handler for /health and /event (also used directly in unit tests).
func (b *Bus) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", b.handleHealth)
	mux.HandleFunc("/event", b.handleEvent)
	return mux
}

func (b *Bus) authorize(r *http.Request) bool {
	tok := strings.TrimSpace(b.Config.Inbound.WebhookToken)
	if tok == "" {
		return true
	}
	if strings.TrimSpace(r.Header.Get("X-Snowball-Token")) == tok {
		return true
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") && strings.TrimSpace(auth[7:]) == tok {
		return true
	}
	return false
}

func (b *Bus) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !b.authorize(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	var activeGroups []string
	if b.Runtime.Guard != nil {
		activeGroups = b.Runtime.Guard.ActiveGroupIDs()
	}
	subs := make([]map[string]any, 0, len(b.Config.Inbound.Subscriptions))
	for _, s := range b.Config.Inbound.Subscriptions {
		subs = append(subs, map[string]any{
			"id":             s.ID,
			"enabled":        s.Enabled,
			"kind":           s.Kind,
			"schedule":       s.Schedule,
			"target":         s.Target,
			"require_active": s.RequireActive,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"active_groups": activeGroups,
		"subscriptions": subs,
	})
}

func (b *Bus) handleEvent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	if !b.authorize(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}

	var req WebhookEventRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error()})
		return
	}

	if subID := strings.TrimSpace(req.TriggerSubscription); subID != "" {
		chOverride := strings.TrimSpace(req.Channel)
		if !b.hasSubscription(subID) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("subscription %q not found", subID)})
			return
		}
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			res, err := b.TriggerByID(bgCtx, subID, chOverride)
			if err != nil {
				b.Logger.Warn("[INBOUND] async trigger failed", "sub", subID, "err", err)
				return
			}
			b.Logger.Info("[INBOUND] async trigger completed",
				"sub", subID,
				"dispatched", len(res.Dispatched),
				"skipped", len(res.Skipped),
				"errors", len(res.Errors),
			)
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":          "queued",
			"subscription_id": subID,
			"channel":         chOverride,
		})
		return
	}

	ch := strings.TrimSpace(req.Channel)
	if ch == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "channel is required"})
		return
	}
	if strings.TrimSpace(req.Content) == "" && len(req.Media) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "content or media is required"})
		return
	}
	if req.RequireActive && !b.isChannelActive(ch) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "skipped",
			"reason":  "group_dormant",
			"channel": ch,
		})
		return
	}

	src := strings.TrimSpace(req.Source)
	if src == "" {
		src = "webhook"
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "subscription"
	}
	actorID := strings.TrimSpace(req.ActorID)
	if actorID == "" {
		actorID = "webhook"
	}
	actorName := strings.TrimSpace(req.ActorName)
	if actorName == "" {
		actorName = "外部订阅"
	}
	addressed := true
	if req.AddressedToSelf != nil {
		addressed = *req.AddressedToSelf
	}
	summary := strings.TrimSpace(req.HistorySummary)
	if summary == "" {
		summary = fmt.Sprintf("[%s:%s]", src, actorName)
	}

	ev := core.Event{
		ID:              fmt.Sprintf("wh-%d", time.Now().UnixNano()),
		Source:          src,
		Channel:         ch,
		Actor:           core.Actor{ID: actorID, Name: actorName, IsMaster: req.IsMaster},
		Kind:            kind,
		Content:         req.Content,
		HistorySummary:  summary,
		Media:           req.Media,
		AddressedToSelf: addressed,
		RequireActive:   req.RequireActive,
		PreloadGroups:   req.PreloadGroups,
		Timestamp:       time.Now().UTC(),
	}
	b.Runtime.Submit(ev)
	b.Logger.Info("[INBOUND] webhook event accepted", "ch", ch, "source", src, "kind", kind)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":   "accepted",
		"event_id": ev.ID,
		"channel":  ch,
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
