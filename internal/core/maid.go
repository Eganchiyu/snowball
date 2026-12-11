package core

import (
	"strings"
	"time"
)

// MaidRequest describes a task delegated from Yuki to her head maid (Mio).
type MaidRequest struct {
	Channel      string
	ActorName    string
	ActorID      string
	IsMaster     bool
	Goal         string
	Context      string
	WorkDir      string   // optional working directory or target repo path
	ToolGroups   []string // optional deferred tool groups to pre-mount (e.g. ["browser", "art"])
	RecentImages []string // local image paths from the triggering turn
	RecentNotes  []string // compact tool fold notes already taken in the triggering turn
}

// MaidTaskView is a read-only summary snapshot of one Maid job exposed to Yuki and tools.
type MaidTaskView struct {
	UID          string
	Seq          int
	Channel      string
	Goal         string
	WorkDir      string
	Status       string // "queued" | "running" | "waiting_input" | "done" | "failed" | "cancelled" | "interrupted"
	Progress     string
	PendingAsk   string
	ReportPath   string
	Deliverables []string
	StartedAt    time.Time
}

// MaidService is the domain contract between Engine/Tools and the integrated Maid executor (internal/maid).
type MaidService interface {
	Dispatch(req MaidRequest) (*MaidTaskView, error)
	Reply(channel string, taskSeq int, keyword, message string) (*MaidTaskView, error)
	Peek(channel string, taskSeq int, keyword string) (string, error)
	Detail(channel string, taskSeq int, keyword string) (string, error)
	Stop(channel string, taskSeq int, keyword string) []string
	ActiveSummary(channel string, now time.Time) string
	ActiveCount() int
	Close() error
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[:max]) + "…"
}
