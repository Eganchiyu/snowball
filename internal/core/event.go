package core

import (
	"context"
	"time"
)

// Actor identifies who originated an Event.
type Actor struct {
	ID               string
	Name             string
	IsMaster         bool
	IsBot            bool
	IsWhitelistedBot bool
}

// MediaAttachment represents a local image/sticker/file/video/record attached to an Event.
type MediaAttachment struct {
	Kind     string `json:"kind"` // "image" | "sticker" | "file" | "video" | "record"
	Path     string `json:"path"`
	Name     string `json:"name,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	Size     int64  `json:"size,omitempty"`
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
	HistorySummary   string // optional compact 1-line text persisted into Layer-1 events instead of verbose Content (prevents long guide/system prompt residue)
	Media            []MediaAttachment
	PlatformMsgID    string
	ReplyToSummary   string
	AddressedToSelf  bool
	AddressedToOther bool
	RequireActive    bool     // if true and Channel is a QQ group, skip with 0 LLM cost when the group switch is off
	PreloadGroups    []string // optional deferred tool groups pre-activated for this turn (e.g. /抽图 -> ["art"])
	Timestamp        time.Time
	historySeq       int64 // set after durable ingestion, before routing
}

// OutboundMessage is one explicit outward communication emitted via send_message.
type OutboundMessage struct {
	Channel      string
	Bubbles      []string
	Meme         string   // optional sticker emotion name
	StickerFiles []string // optional local image paths sent as QQ stickers (sub_type=1)
	Images       []string // optional local image paths or URLs sent as normal QQ photos
	Files        []string // optional local file paths uploaded via upload_group_file / upload_private_file
	ReplyTo      string   // optional QQ message_id to quote-reply
	AtIDs        []string // optional QQ user_ids or nicknames to @mention on first bubble
}

// Sender delivers explicit outbound messages to a concrete transport (CLI, NapCat, etc.).
type Sender interface {
	Send(ctx context.Context, msg OutboundMessage) error
}
