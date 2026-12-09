package core

import (
	"context"
	"time"
)

// Actor identifies who originated an Event.
type Actor struct {
	ID       string
	Name     string
	IsMaster bool
	IsBot    bool
}

// MediaAttachment represents a local image/sticker/file attached to an Event.
type MediaAttachment struct {
	Kind     string `json:"kind"` // "image" | "sticker" | "file"
	Path     string `json:"path"`
	Name     string `json:"name,omitempty"`
	Caption  string `json:"caption,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
}

// Event is the single unified input primitive for Snowball.
type Event struct {
	ID               string
	Source           string // "cli" | "qq" | "wake" | "job" | "consolidate"
	Channel          string // e.g. "cli:master" | "qq:group:123" | "qq:private:456" | "internal"
	Actor            Actor
	Kind             string // "message" | "poke" | "wake_due" | "job_done" | "consolidate"
	Content          string
	Media            []MediaAttachment
	PlatformMsgID    string
	ReplyToSummary   string
	AddressedToSelf  bool
	AddressedToOther bool
	Timestamp        time.Time
}

// OutboundMessage is one explicit outward communication emitted via send_message.
type OutboundMessage struct {
	Channel string
	Bubbles []string
	Meme    string // optional sticker emotion name
	ReplyTo string
}

// Sender delivers explicit outbound messages to a concrete transport (CLI, NapCat, etc.).
type Sender interface {
	Send(ctx context.Context, msg OutboundMessage) error
}
