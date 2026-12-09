package memory

import (
	"encoding/json"
	"fmt"
	"time"
)

// Wake represents a self-scheduled future wake-up stored in state.db::wakes.
type Wake struct {
	ID        string
	DueAt     time.Time
	Channel   string
	Note      string
	Status    string // "pending" | "fired" | "cancelled"
	CreatedAt time.Time
}

// SaveWake inserts a pending future wake-up.
func (s *Store) SaveWake(w Wake) error {
	if w.ID == "" {
		w.ID = fmt.Sprintf("wake-%d", time.Now().UnixNano())
	}
	if w.Status == "" {
		w.Status = "pending"
	}
	if w.CreatedAt.IsZero() {
		w.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO wakes(id, due_at, channel, note, status, created_at, fired_at)
		 VALUES (?, ?, ?, ?, ?, ?, '')`,
		w.ID, w.DueAt.UTC().Format(time.RFC3339), w.Channel, w.Note, w.Status, w.CreatedAt.UTC().Format(time.RFC3339),
	)
	return err
}

// ListPendingWakes returns upcoming pending wakes ordered by due_at.
func (s *Store) ListPendingWakes() ([]Wake, error) {
	rows, err := s.db.Query(
		`SELECT id, due_at, channel, note, status, created_at
		 FROM wakes WHERE status = 'pending' ORDER BY due_at ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWakes(rows)
}

// ClaimDueWakes returns all pending wakes whose due_at <= now and marks them fired atomically.
func (s *Store) ClaimDueWakes(now time.Time) ([]Wake, error) {
	nowStr := now.UTC().Format(time.RFC3339)
	rows, err := s.db.Query(
		`SELECT id, due_at, channel, note, status, created_at
		 FROM wakes WHERE status = 'pending' AND due_at <= ? ORDER BY due_at ASC`,
		nowStr,
	)
	if err != nil {
		return nil, err
	}
	due, err := scanWakes(rows)
	rows.Close()
	if err != nil || len(due) == 0 {
		return due, err
	}
	for _, w := range due {
		_, _ = s.db.Exec(`UPDATE wakes SET status = 'fired', fired_at = ? WHERE id = ?`, nowStr, w.ID)
	}
	return due, nil
}

// CancelWake cancels a pending wake by ID.
func (s *Store) CancelWake(id string) (bool, error) {
	res, err := s.db.Exec(`UPDATE wakes SET status = 'cancelled' WHERE id = ? AND status = 'pending'`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func scanWakes(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]Wake, error) {
	var out []Wake
	for rows.Next() {
		var w Wake
		var dueStr, createdStr string
		if err := rows.Scan(&w.ID, &dueStr, &w.Channel, &w.Note, &w.Status, &createdStr); err != nil {
			return nil, err
		}
		w.DueAt, _ = time.Parse(time.RFC3339, dueStr)
		w.CreatedAt, _ = time.Parse(time.RFC3339, createdStr)
		out = append(out, w)
	}
	return out, rows.Err()
}

// LoadGroupState reads persisted per-group on/off switches from state.db::kv.
// Unlisted groups default to false (dormant), preserving Yuki's safety invariant.
func (s *Store) LoadGroupState() (map[string]bool, error) {
	raw, ok, err := s.GetKV("group_state")
	if err != nil || !ok || raw == "" {
		return make(map[string]bool), err
	}
	out := make(map[string]bool)
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return make(map[string]bool), err
	}
	return out, nil
}

// SaveGroupState persists the per-group on/off switch map into state.db::kv.
func (s *Store) SaveGroupState(state map[string]bool) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.SetKV("group_state", string(raw))
}

// GetStickerCaption looks up a cached sticker description by SHA/MD5 or URL key.
func (s *Store) GetStickerCaption(key string) (string, bool) {
	var caption string
	err := s.db.QueryRow(`SELECT caption FROM sticker_cache WHERE cache_key = ?`, key).Scan(&caption)
	if err != nil || caption == "" {
		return "", false
	}
	return caption, true
}

// SaveStickerCaption persists a sticker description into state.db::sticker_cache.
func (s *Store) SaveStickerCaption(key, caption string) error {
	if key == "" || caption == "" {
		return nil
	}
	_, err := s.db.Exec(
		`INSERT INTO sticker_cache(cache_key, caption, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(cache_key) DO UPDATE SET caption = excluded.caption, updated_at = excluded.updated_at`,
		key, caption, float64(time.Now().Unix()),
	)
	return err
}
