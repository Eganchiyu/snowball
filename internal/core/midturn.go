package core

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"snowball/internal/llm"
)

// activeTurnInbox buffers same-channel chat events that arrive while a multi-step
// ProcessTurn is executing, enabling mid-turn steering without breaking privilege boundaries.
type activeTurnInbox struct {
	channel         string
	isGroup         bool
	masterOnly      bool
	requesterActors map[string]bool
	stash           []Event
	flushPending    bool
}

func (e *Engine) attachActiveTurn(channel string, isGroup bool, requesterActors []string, masterOnly bool) *activeTurnInbox {
	if channel == "" || channel == "internal" {
		return nil
	}
	req := make(map[string]bool, len(requesterActors))
	for _, id := range requesterActors {
		if id != "" {
			req[id] = true
		}
	}
	inbox := &activeTurnInbox{
		channel:         channel,
		isGroup:         isGroup,
		masterOnly:      masterOnly,
		requesterActors: req,
	}
	e.activeMu.Lock()
	e.activeTurn = inbox
	e.activeMu.Unlock()
	return inbox
}

func (e *Engine) detachActiveTurn(inbox *activeTurnInbox) []Event {
	if inbox == nil {
		return nil
	}
	e.activeMu.Lock()
	if e.activeTurn == inbox {
		e.activeTurn = nil
	}
	unflushed := inbox.stash
	inbox.stash = nil
	inbox.flushPending = false
	e.activeMu.Unlock()
	return unflushed
}

func isChatEvent(ev Event) bool {
	return ev.Kind == "message" || ev.Kind == "poke"
}

// TryInterceptActiveTurn captures same-channel message batches into the running turn's inbox.
func (e *Engine) TryInterceptActiveTurn(batch []Event) bool {
	if len(batch) == 0 {
		return false
	}
	ch := batch[0].Channel
	if ch == "" || ch == "internal" {
		return false
	}
	for _, ev := range batch {
		// Keep a poke batch intact for the next turn, including across the
		// master-only mid-turn steering boundary.
		if ev.Channel != ch || ev.Kind != "message" {
			return false
		}
	}

	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	inbox := e.activeTurn
	if inbox == nil || inbox.channel != ch {
		return false
	}
	inbox.stash = append(inbox.stash, batch...)
	if !inbox.isGroup {
		inbox.flushPending = true
		return true
	}
	if IsStickerOnlyBatch(batch) {
		return true
	}
	for _, ev := range batch {
		// In a Master-started group turn, only Master's steering messages inject mid-turn;
		// bystanders stay stashed for replay after this turn ends.
		if inbox.masterOnly {
			if ev.Actor.IsMaster && !ev.AddressedToOther {
				inbox.flushPending = true
				break
			}
			continue
		}
		if ev.AddressedToSelf || (!ev.AddressedToOther && (ev.Actor.IsMaster || inbox.requesterActors[ev.Actor.ID])) {
			inbox.flushPending = true
			break
		}
	}
	return true
}

func (e *Engine) takeFlushedActiveTurn(inbox *activeTurnInbox) []Event {
	if inbox == nil {
		return nil
	}
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	if !inbox.flushPending || len(inbox.stash) == 0 {
		return nil
	}
	inbox.flushPending = false
	if inbox.masterOnly && inbox.isGroup {
		var flushed, kept []Event
		for _, ev := range inbox.stash {
			if ev.Actor.IsMaster {
				flushed = append(flushed, ev)
			} else {
				kept = append(kept, ev)
			}
		}
		inbox.stash = kept
		return flushed
	}
	flushed := inbox.stash
	inbox.stash = nil
	return flushed
}

func (e *Engine) injectMidTurnMessages(inbox *activeTurnInbox, messages *[]llm.Message, lastAssistantContent string) bool {
	flushed := e.takeFlushedActiveTurn(inbox)
	if len(flushed) == 0 {
		return false
	}
	var lines strings.Builder
	lines.WriteString("[刚收到补充消息]")
	for _, ev := range flushed {
		if ev.historySeq == 0 && e.RecordIncoming(&ev) != nil {
			// Replay the event after this turn instead of consuming an unrecorded input.
			e.activeMu.Lock()
			inbox.stash = append(inbox.stash, ev)
			e.activeMu.Unlock()
			continue
		}
		who := ev.Actor.Name
		if who == "" {
			who = ev.Actor.ID
		}
		lines.WriteString(fmt.Sprintf("\n%s: %s", who, strings.TrimSpace(ev.Content)))
	}
	if strings.TrimSpace(lastAssistantContent) != "" {
		*messages = append(*messages, llm.Message{
			Role:    "assistant",
			Content: lastAssistantContent,
		})
	}
	*messages = append(*messages, llm.Message{
		Role:    "user",
		Content: lines.String(),
	})
	return true
}

// SplitBatchByMaster splits mixed group batches into contiguous Master vs non-Master runs
// so bystander chatter in the same debounce window never strips Master privileges.
func SplitBatchByMaster(batch []Event) [][]Event {
	if len(batch) <= 1 || !strings.Contains(batch[0].Channel, ":group:") {
		return [][]Event{batch}
	}
	var out [][]Event
	for _, ev := range batch {
		if len(out) == 0 || out[len(out)-1][0].Actor.IsMaster != ev.Actor.IsMaster {
			out = append(out, []Event{ev})
		} else {
			last := len(out) - 1
			out[last] = append(out[last], ev)
		}
	}
	return out
}

func batchAllMaster(batch []Event) bool {
	if len(batch) == 0 {
		return false
	}
	for _, ev := range batch {
		if !ev.Actor.IsMaster {
			return false
		}
	}
	return true
}

// CoalesceSameChannelMessages merges queued same-channel message batches into a single
// natural catch-up turn instead of splitting Master and group members into back-to-back replies.
func CoalesceSameChannelMessages(current []Event, backlog [][]Event) ([]Event, [][]Event) {
	if len(current) == 0 || len(backlog) == 0 {
		return current, backlog
	}
	ch := current[0].Channel
	if ch == "" || ch == "internal" || !isChatEvent(current[0]) {
		return current, backlog
	}
	var kept [][]Event
	for _, next := range backlog {
		if len(next) > 0 && next[0].Channel == ch && isChatEvent(next[0]) {
			current = append(current, next...)
		} else {
			kept = append(kept, next)
		}
	}
	// A running turn can release older buffered messages after a poke has
	// already queued. Recover the order in which the inputs were recorded.
	allRecorded := true
	for _, ev := range current {
		allRecorded = allRecorded && ev.historySeq != 0
	}
	if allRecorded {
		sort.SliceStable(current, func(i, j int) bool {
			return current[i].historySeq < current[j].historySeq
		})
	}
	return current, kept
}

// formatWakeTime formats local timestamps consistently.
func formatWakeTime(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("01-02 15:04")
}
