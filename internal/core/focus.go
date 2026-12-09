package core

import (
	"fmt"
	"strings"
	"sync"
)

type focusLease struct {
	Group     string
	IdleTurns int
	MaxIdle   int
}

// SoftFocusManager maintains lightweight per-channel sticky tool focus (e.g. "art", "browser")
// without mutating Layer-0 system prompts or eager tool prefixes—preserving upstream KV cache
// while keeping long domain guides transient (delivered once on entry, never persisted to Layer 1).
type SoftFocusManager struct {
	mu      sync.Mutex
	leases  map[string]*focusLease
	onExits map[string]func(channel, reason string)
}

// NewSoftFocusManager creates an empty soft-focus manager.
func NewSoftFocusManager() *SoftFocusManager {
	return &SoftFocusManager{
		leases:  make(map[string]*focusLease),
		onExits: make(map[string]func(channel, reason string)),
	}
}

// RegisterOnExit registers an optional cleanup callback invoked when a group focus ends
// (explicit finish, switch to another group, or idle timeout).
func (m *SoftFocusManager) RegisterOnExit(group string, fn func(channel, reason string)) {
	if m == nil || fn == nil {
		return
	}
	m.mu.Lock()
	m.onExits[strings.ToLower(strings.TrimSpace(group))] = fn
	m.mu.Unlock()
}

// Enter activates or refreshes soft focus for channel+group.
// Returns enteredFresh=true when transitioning from unfocused or a different group
// (caller should deliver the full domain guide once), and false when already focused
// on the same group (caller skips repeating the long guide to save tokens).
func (m *SoftFocusManager) Enter(channel, group string, maxIdle int) (enteredFresh bool) {
	if m == nil {
		return true
	}
	g := strings.ToLower(strings.TrimSpace(group))
	if g == "" {
		return false
	}
	if maxIdle <= 0 {
		maxIdle = 4
	}

	var prevGroup string
	var exitFn func(string, string)

	m.mu.Lock()
	cur := m.leases[channel]
	if cur != nil && cur.Group == g {
		cur.IdleTurns = 0
		if maxIdle > cur.MaxIdle {
			cur.MaxIdle = maxIdle
		}
		m.mu.Unlock()
		return false
	}
	if cur != nil {
		prevGroup = cur.Group
		exitFn = m.onExits[prevGroup]
	}
	m.leases[channel] = &focusLease{
		Group:     g,
		IdleTurns: 0,
		MaxIdle:   maxIdle,
	}
	m.mu.Unlock()

	if exitFn != nil {
		exitFn(channel, "switch_group")
	}
	return true
}

// ActiveGroup returns the currently focused deferred tool group for channel (empty if none).
func (m *SoftFocusManager) ActiveGroup(channel string) string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur := m.leases[channel]; cur != nil {
		return cur.Group
	}
	return ""
}

// Exit explicitly closes soft focus for channel (optionally filtered to expectedGroup).
func (m *SoftFocusManager) Exit(channel, expectedGroup, reason string) bool {
	if m == nil {
		return false
	}
	exp := strings.ToLower(strings.TrimSpace(expectedGroup))
	var exitFn func(string, string)

	m.mu.Lock()
	cur := m.leases[channel]
	if cur == nil || (exp != "" && cur.Group != exp) {
		m.mu.Unlock()
		return false
	}
	exitFn = m.onExits[cur.Group]
	delete(m.leases, channel)
	m.mu.Unlock()

	if exitFn != nil {
		exitFn(channel, reason)
	}
	return true
}

// AfterTurn advances idle tracking at the end of a turn and auto-expires idle focus leases.
func (m *SoftFocusManager) AfterTurn(channel string, usedFocusedTool bool) (expiredGroup string) {
	if m == nil {
		return ""
	}
	var exitFn func(string, string)

	m.mu.Lock()
	cur := m.leases[channel]
	if cur == nil {
		m.mu.Unlock()
		return ""
	}
	if usedFocusedTool {
		cur.IdleTurns = 0
		m.mu.Unlock()
		return ""
	}
	cur.IdleTurns++
	if cur.IdleTurns < cur.MaxIdle {
		m.mu.Unlock()
		return ""
	}
	expiredGroup = cur.Group
	exitFn = m.onExits[expiredGroup]
	delete(m.leases, channel)
	m.mu.Unlock()

	if exitFn != nil {
		exitFn(channel, "idle_timeout")
	}
	return expiredGroup
}

// CompactHint returns a tiny (~45-token) Layer-2 reminder while soft focus is active,
// avoiding repeating the full multi-hundred-token domain guide on every follow-up turn.
func (m *SoftFocusManager) CompactHint(channel string) string {
	g := m.ActiveGroup(channel)
	switch g {
	case "art":
		return "【艺术创作模式保持中】art_draw / art_gacha / art_asset / art_finish 已就绪（无需重复 load_tools；查角色清单调 art_asset(action=\"list\")；收工调 art_finish）。"
	case "browser":
		return "【浏览器模式保持中】mcp_browser_open / mcp_browser_action / mcp_browser_close 已就绪（无需重复 load_tools；看完记得调 mcp_browser_close 收起）。"
	case "":
		return ""
	default:
		return fmt.Sprintf("【聚焦模式保持中:%s】该组工具已就绪（无需重复 load_tools）。", g)
	}
}
