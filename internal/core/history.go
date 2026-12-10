package core

import (
	"encoding/json"
	"fmt"
	"strings"

	"snowball/internal/memory"
)

// RecordIncoming stores one clean input before debounce, commands, or reply policy.
func (e *Engine) RecordIncoming(ev *Event) error {
	if ev.historySeq != 0 {
		return nil
	}
	persistContent := ev.Content
	if strings.TrimSpace(ev.HistorySummary) != "" {
		persistContent = strings.TrimSpace(ev.HistorySummary)
	}
	if ev.ReplyToSummary != "" {
		persistContent = strings.TrimSpace(fmt.Sprintf("(回复:%s) %s", ev.ReplyToSummary, persistContent))
	}
	mediaJSON := "[]"
	if len(ev.Media) > 0 {
		for _, m := range ev.Media {
			if m.Kind == "image" && m.Path != "" && e.Images != nil {
				if tag := e.Images.Tag(m.Path); tag != "" && !strings.Contains(persistContent, tag) {
					if persistContent == "" {
						persistContent = "[图片 " + tag + "]"
					} else {
						persistContent += " [图片 " + tag + "]"
					}
				}
			}
		}
		if raw, merr := json.Marshal(ev.Media); merr == nil {
			mediaJSON = string(raw)
		}
	}
	seq, err := e.Store.AppendEvent(memory.HistoryEvent{
		ID:        ev.ID,
		Source:    ev.Source,
		Channel:   ev.Channel,
		Role:      "user",
		ActorID:   ev.Actor.ID,
		ActorName: ev.Actor.Name,
		Kind:      ev.Kind,
		Content:   persistContent,
		MediaJSON: mediaJSON,
		Timestamp: ev.Timestamp,
	})
	if err != nil {
		return fmt.Errorf("persist inbound event %s on %s: %w", ev.ID, ev.Channel, err)
	}
	ev.historySeq = seq
	return nil
}
