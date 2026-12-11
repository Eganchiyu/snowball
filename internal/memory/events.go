package memory

import (
	"encoding/json"
	"fmt"
	"time"
)

// HistoryEvent is one persisted clean dialogue/system record in state.db::events.
// Transient per-turn RAG/jargon injections and verbose tool dumps are never stored here.
type HistoryEvent struct {
	Seq       int64
	ID        string
	Source    string
	Channel   string
	Role      string // "user" | "assistant" | "system" | "event"
	ActorID   string
	ActorName string
	Kind      string
	Content   string
	MediaJSON string
	Timestamp time.Time
}

// AppendEvent inserts one clean event and returns its monotonic seq.
func (s *Store) AppendEvent(ev HistoryEvent) (int64, error) {
	if ev.ID == "" {
		ev.ID = fmt.Sprintf("ev-%d", time.Now().UnixNano())
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.MediaJSON == "" {
		ev.MediaJSON = "[]"
	}
	if ev.Kind == "" {
		ev.Kind = "message"
	}
	res, err := s.db.Exec(
		`INSERT OR IGNORE INTO events
		 (id, source, channel, role, actor_id, actor_name, kind, content, media_json, ts)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.Source, ev.Channel, ev.Role, ev.ActorID, ev.ActorName,
		ev.Kind, ev.Content, ev.MediaJSON, ev.Timestamp.UTC().Format(time.RFC3339Nano),
	)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n != 0 {
		return res.LastInsertId()
	}
	var seq int64
	err = s.db.QueryRow(`SELECT seq FROM events WHERE id = ?`, ev.ID).Scan(&seq)
	return seq, err
}

// ChannelEventsAfter returns chronological dialogue events in channel with seq > afterSeq.
func (s *Store) ChannelEventsAfter(channel string, afterSeq int64, limit int) ([]HistoryEvent, error) {
	return s.ChannelEventsThrough(channel, afterSeq, 0, limit)
}

// RecentChannelEvents returns the latest limit dialogue events in channel in chronological order.
func (s *Store) RecentChannelEvents(channel string, limit int) ([]HistoryEvent, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(
		`SELECT seq, id, source, channel, role, actor_id, actor_name, kind, content, media_json, ts
		 FROM (
		     SELECT seq, id, source, channel, role, actor_id, actor_name, kind, content, media_json, ts
		     FROM events
		     WHERE channel = ? AND role IN ('user', 'assistant')
		     ORDER BY seq DESC
		     LIMIT ?
		 ) ORDER BY seq ASC`,
		channel, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []HistoryEvent
	for rows.Next() {
		var ev HistoryEvent
		var tsStr string
		if err := rows.Scan(
			&ev.Seq, &ev.ID, &ev.Source, &ev.Channel, &ev.Role,
			&ev.ActorID, &ev.ActorName, &ev.Kind, &ev.Content, &ev.MediaJSON, &tsStr,
		); err != nil {
			return nil, err
		}
		if t, perr := time.Parse(time.RFC3339Nano, tsStr); perr == nil {
			ev.Timestamp = t
		} else if t2, perr2 := time.Parse(time.RFC3339, tsStr); perr2 == nil {
			ev.Timestamp = t2
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// ChannelEventsThrough excludes user messages received after the current batch
// while retaining assistant replies completed before the turn starts.
func (s *Store) ChannelEventsThrough(channel string, afterSeq, userThrough int64, limit int) ([]HistoryEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(
		`SELECT seq, id, source, channel, role, actor_id, actor_name, kind, content, media_json, ts
		 FROM events
		 WHERE channel = ? AND seq > ? AND role IN ('user', 'assistant')
		 AND (? = 0 OR role = 'assistant' OR seq <= ?)
		 ORDER BY seq ASC
		 LIMIT ?`,
		channel, afterSeq, userThrough, userThrough, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []HistoryEvent
	for rows.Next() {
		var ev HistoryEvent
		var tsStr string
		if err := rows.Scan(
			&ev.Seq, &ev.ID, &ev.Source, &ev.Channel, &ev.Role,
			&ev.ActorID, &ev.ActorName, &ev.Kind, &ev.Content, &ev.MediaJSON, &tsStr,
		); err != nil {
			return nil, err
		}
		if t, perr := time.Parse(time.RFC3339Nano, tsStr); perr == nil {
			ev.Timestamp = t
		} else if t2, perr2 := time.Parse(time.RFC3339, tsStr); perr2 == nil {
			ev.Timestamp = t2
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// RecentDiariesSince returns diaries created at or after sinceTS in chronological order.
func (s *Store) RecentDiariesSince(sinceTS float64, limit int) ([]DiaryEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT id, chat_id, title, content, people_json, mood, memory_type, importance, created_ts
		 FROM diaries
		 WHERE created_ts >= ?
		 ORDER BY created_ts ASC
		 LIMIT ?`,
		sinceTS, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DiaryEntry
	for rows.Next() {
		var d DiaryEntry
		var peopleJSON string
		if err := rows.Scan(
			&d.ID, &d.ChatID, &d.Title, &d.Content, &peopleJSON,
			&d.Mood, &d.MemoryType, &d.Importance, &d.CreatedTS,
		); err != nil {
			return nil, err
		}
		if peopleJSON != "" && peopleJSON != "[]" {
			_ = json.Unmarshal([]byte(peopleJSON), &d.People)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ChannelEventsBetween returns chronological dialogue events in channel within [start, end).
func (s *Store) ChannelEventsBetween(channel string, start, end time.Time, limit int) ([]HistoryEvent, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := s.db.Query(
		`SELECT seq, id, source, channel, role, actor_id, actor_name, kind, content, media_json, ts
		 FROM events
		 WHERE channel = ? AND role IN ('user', 'assistant') AND ts >= ? AND ts < ?
		 ORDER BY seq ASC
		 LIMIT ?`,
		channel, start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []HistoryEvent
	for rows.Next() {
		var ev HistoryEvent
		var tsStr string
		if err := rows.Scan(
			&ev.Seq, &ev.ID, &ev.Source, &ev.Channel, &ev.Role,
			&ev.ActorID, &ev.ActorName, &ev.Kind, &ev.Content, &ev.MediaJSON, &tsStr,
		); err != nil {
			return nil, err
		}
		if t, perr := time.Parse(time.RFC3339Nano, tsStr); perr == nil {
			ev.Timestamp = t
		} else if t2, perr2 := time.Parse(time.RFC3339, tsStr); perr2 == nil {
			ev.Timestamp = t2
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// ChannelDiariesBetween returns diaries belonging specifically to chatID created within [start, end).
func (s *Store) ChannelDiariesBetween(chatID string, start, end time.Time, limit int) ([]DiaryEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT id, chat_id, title, content, people_json, mood, memory_type, importance, created_ts
		 FROM diaries
		 WHERE chat_id = ? AND created_ts >= ? AND created_ts < ?
		 ORDER BY created_ts ASC
		 LIMIT ?`,
		chatID, float64(start.UTC().Unix()), float64(end.UTC().Unix()), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DiaryEntry
	for rows.Next() {
		var d DiaryEntry
		var peopleJSON string
		if err := rows.Scan(
			&d.ID, &d.ChatID, &d.Title, &d.Content, &peopleJSON,
			&d.Mood, &d.MemoryType, &d.Importance, &d.CreatedTS,
		); err != nil {
			return nil, err
		}
		if peopleJSON != "" && peopleJSON != "[]" {
			_ = json.Unmarshal([]byte(peopleJSON), &d.People)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetKV reads a raw value from state.db::kv.
func (s *Store) GetKV(key string) (string, bool, error) {
	var val string
	err := s.db.QueryRow(`SELECT v FROM kv WHERE k = ?`, key).Scan(&val)
	if err != nil {
		return "", false, nil
	}
	return val, true, nil
}

// SetKV atomically writes a key-value pair into state.db::kv.
func (s *Store) SetKV(key, val string) error {
	_, err := s.db.Exec(
		`INSERT INTO kv(k, v) VALUES (?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`,
		key, val,
	)
	return err
}
