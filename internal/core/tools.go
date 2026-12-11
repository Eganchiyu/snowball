package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"snowball/internal/llm"
)

// ToolResult is returned by a single tool execution.
type ToolResult struct {
	Output     string
	ImagePaths []string
	IsError    bool
	EndTurn    bool
}

// TurnContext carries per-turn metadata and side-effect collectors.
type TurnContext struct {
	Engine        *Engine
	Channel       string
	ActorName     string
	ActorID       string
	IsMaster      bool
	LoadedGroups  map[string]bool
	SentBubbles   []string
	SentMemes     []string
	SentImages    []string
	SentFiles     []string
	SentCount     int
	AllowOutbound bool
	ToolFoldNotes []string // compact 1-line tool summaries (never raw dumps)
	RecentImages  []string // local image paths received in the current turn batch
}

// Tool is a callable capability exposed to the LLM.
type Tool interface {
	Definition() llm.ToolDefinition
	ConcurrentSafe() bool
	Execute(ctx context.Context, tc *TurnContext, rawArgs json.RawMessage) ToolResult
}

// DeferredGroupSummary renders one concise line in Layer 0 without attaching full schemas.
type DeferredGroupSummary struct {
	Name      string
	Summary   string
	ToolNames []string
}

type deferredGroup struct {
	name      string
	summary   string
	guideFn   func() string
	toolOrder []string
}

// ToolRegistry supports eager core tools, lazy deferred tool groups, and parallel read-only batches.
type ToolRegistry struct {
	mu         sync.RWMutex
	order      []string
	tools      map[string]Tool
	groupOrder []string
	groups     map[string]*deferredGroup
}

// NewToolRegistry creates an empty registry.
func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{
		tools:  make(map[string]Tool),
		groups: make(map[string]*deferredGroup),
	}
}

// Register adds an eager core tool included in every turn.
func (r *ToolRegistry) Register(t Tool) {
	name := t.Definition().Function.Name
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[name]; !exists {
		r.order = append(r.order, name)
	}
	r.tools[name] = t
}

// RegisterDeferred puts a tool into a named lazy group activated on demand via load_tools.
func (r *ToolRegistry) RegisterDeferred(group, summary string, t Tool) {
	group = strings.TrimSpace(group)
	if group == "" {
		r.Register(t)
		return
	}
	name := t.Definition().Function.Name
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.groups[group]
	if g == nil {
		g = &deferredGroup{name: group, summary: strings.TrimSpace(summary)}
		r.groups[group] = g
		r.groupOrder = append(r.groupOrder, group)
	} else if g.summary == "" && strings.TrimSpace(summary) != "" {
		g.summary = strings.TrimSpace(summary)
	}
	if _, exists := r.tools[name]; !exists {
		g.toolOrder = append(g.toolOrder, name)
	}
	r.tools[name] = t
}

// SetGroupGuide attaches a lazy guide generator delivered once when a deferred group is loaded.
func (r *ToolRegistry) SetGroupGuide(group string, fn func() string) {
	group = strings.TrimSpace(group)
	if group == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if g := r.groups[group]; g != nil {
		g.guideFn = fn
	}
}

// GroupGuide returns the on-demand domain guide for a deferred group (empty if none).
func (r *ToolRegistry) GroupGuide(group string) string {
	r.mu.RLock()
	g := r.groups[strings.TrimSpace(group)]
	var fn func() string
	if g != nil {
		fn = g.guideFn
	}
	r.mu.RUnlock()
	if fn == nil {
		return ""
	}
	return strings.TrimSpace(fn())
}

// GroupOfTool returns the deferred group name owning toolName, or "" for eager/unknown tools.
func (r *ToolRegistry) GroupOfTool(toolName string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for gn, g := range r.groups {
		for _, tn := range g.toolOrder {
			if tn == toolName {
				return gn
			}
		}
	}
	return ""
}

// DeferredGroups lists all lazy groups in deterministic order.
func (r *ToolRegistry) DeferredGroups() []DeferredGroupSummary {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]DeferredGroupSummary, 0, len(r.groupOrder))
	for _, gn := range r.groupOrder {
		g := r.groups[gn]
		if len(g.toolOrder) == 0 {
			continue
		}
		out = append(out, DeferredGroupSummary{
			Name:      g.name,
			Summary:   g.summary,
			ToolNames: append([]string(nil), g.toolOrder...),
		})
	}
	return out
}

// ResolveGroups matches requested group names case-insensitively.
func (r *ToolRegistry) ResolveGroups(requested []string) (matched, unknown []string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := make(map[string]bool)
	for _, raw := range requested {
		q := strings.ToLower(strings.TrimSpace(raw))
		if q == "" {
			continue
		}
		found := ""
		for _, gn := range r.groupOrder {
			if strings.ToLower(gn) == q {
				found = gn
				break
			}
		}
		if found != "" {
			if !seen[found] {
				seen[found] = true
				matched = append(matched, found)
			}
		} else {
			unknown = append(unknown, raw)
		}
	}
	return matched, unknown
}

// DefinitionsFor returns eager tools plus any active deferred groups, optionally restricted to an allowlist.
func (r *ToolRegistry) DefinitionsFor(loadedGroups map[string]bool, allowOnly map[string]bool) []llm.ToolDefinition {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var defs []llm.ToolDefinition
	add := func(name string) {
		if allowOnly != nil && !allowOnly[name] {
			return
		}
		if t, ok := r.tools[name]; ok {
			defs = append(defs, t.Definition())
		}
	}
	for _, name := range r.order {
		add(name)
	}
	for _, gn := range r.groupOrder {
		if loadedGroups[gn] {
			for _, name := range r.groups[gn].toolOrder {
				add(name)
			}
		}
	}
	return defs
}

// Execute runs a single tool by name.
func (r *ToolRegistry) Execute(ctx context.Context, tc *TurnContext, name string, rawArgs json.RawMessage, allowOnly map[string]bool) ToolResult {
	if allowOnly != nil && !allowOnly[name] {
		return ToolResult{Output: fmt.Sprintf("当前模式禁止调用工具 %q", name), IsError: true}
	}
	r.mu.RLock()
	t, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return ToolResult{Output: fmt.Sprintf("未知工具 %q", name), IsError: true}
	}
	return t.Execute(ctx, tc, rawArgs)
}

// ExecuteBatch runs contiguous runs of concurrent-safe read-only tools in parallel
// while preserving strict serial execution for stateful/side-effect calls and exact result order.
func (r *ToolRegistry) ExecuteBatch(ctx context.Context, tc *TurnContext, calls []llm.ToolCall, allowOnly map[string]bool) []ToolResult {
	results := make([]ToolResult, len(calls))
	if len(calls) == 0 {
		return results
	}
	isSafe := func(name string) bool {
		r.mu.RLock()
		t, ok := r.tools[name]
		r.mu.RUnlock()
		return ok && t.ConcurrentSafe()
	}

	for i := 0; i < len(calls); {
		if !isSafe(calls[i].Name) {
			results[i] = r.Execute(ctx, tc, calls[i].Name, calls[i].Arguments, allowOnly)
			i++
			continue
		}
		j := i + 1
		for j < len(calls) && isSafe(calls[j].Name) {
			j++
		}
		if j-i == 1 {
			results[i] = r.Execute(ctx, tc, calls[i].Name, calls[i].Arguments, allowOnly)
		} else {
			var wg sync.WaitGroup
			for k := i; k < j; k++ {
				idx := k
				call := calls[idx]
				wg.Add(1)
				go func() {
					defer wg.Done()
					results[idx] = r.Execute(ctx, tc, call.Name, call.Arguments, allowOnly)
				}()
			}
			wg.Wait()
		}
		i = j
	}
	return results
}
