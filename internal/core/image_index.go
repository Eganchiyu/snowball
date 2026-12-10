package core

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

var imgRefRe = regexp.MustCompile(`^\[img:(\d{1,3})\]$`)

// ImageIndex maintains a thread-safe ring buffer mapping short [img:001]..[img:999]
// handles to local image file paths so the LLM can reference inbound QQ images
// or tool outputs in art_draw, art_asset, and send_message.
type ImageIndex struct {
	mu      sync.RWMutex
	counter int
	byID    map[string]string
	byPath  map[string]string
}

// NewImageIndex creates an empty ImageIndex.
func NewImageIndex() *ImageIndex {
	return &ImageIndex{
		byID:   make(map[string]string),
		byPath: make(map[string]string),
	}
}

// Register stores a local image path and returns its 3-digit index ("001".."999").
// Identical paths already in the ring reuse their existing index.
func (idx *ImageIndex) Register(path string) string {
	if idx == nil {
		return ""
	}
	clean := strings.TrimSpace(path)
	if clean == "" || strings.HasPrefix(clean, "data:") ||
		strings.HasPrefix(clean, "http://") || strings.HasPrefix(clean, "https://") {
		return ""
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()

	if existing, ok := idx.byPath[clean]; ok && idx.byID[existing] == clean {
		return existing
	}

	idx.counter = (idx.counter % 999) + 1
	id := fmt.Sprintf("%03d", idx.counter)
	if oldPath, occupied := idx.byID[id]; occupied && oldPath != clean {
		if idx.byPath[oldPath] == id {
			delete(idx.byPath, oldPath)
		}
	}
	idx.byID[id] = clean
	idx.byPath[clean] = id
	return id
}

// Tag registers path and returns "[img:XXX]", or "" if path cannot be indexed.
func (idx *ImageIndex) Tag(path string) string {
	id := idx.Register(path)
	if id == "" {
		return ""
	}
	return "[img:" + id + "]"
}

// Resolve translates "[img:XXX]" into its underlying local file path.
func (idx *ImageIndex) Resolve(ref string) (string, bool) {
	if idx == nil {
		return "", false
	}
	clean := strings.TrimSpace(strings.Trim(ref, "`'\""))
	m := imgRefRe.FindStringSubmatch(strings.ToLower(clean))
	if len(m) != 2 {
		return "", false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 || n > 999 {
		return "", false
	}
	id := fmt.Sprintf("%03d", n)

	idx.mu.RLock()
	p, ok := idx.byID[id]
	idx.mu.RUnlock()
	if !ok || p == "" {
		return "", false
	}
	if _, err := os.Stat(p); err != nil {
		return "", false
	}
	return p, true
}

// ResolveOrKeep resolves "[img:XXX]" if present and valid; otherwise returns trimmed ref unchanged.
func (idx *ImageIndex) ResolveOrKeep(ref string) string {
	if p, ok := idx.Resolve(ref); ok {
		return p
	}
	return strings.TrimSpace(ref)
}
