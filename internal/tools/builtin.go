package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/memory"
)

// RegisterBuiltin installs Snowball's M1 eager core tools onto the engine.
func RegisterBuiltin(e *core.Engine) {
	e.Tools.Register(&sendMessageTool{})
	e.Tools.Register(&searchDiaryTool{})
	e.Tools.Register(&memoryListTool{})
	e.Tools.Register(&memoryReadTool{})
	e.Tools.Register(&memoryWriteTool{})
	e.Tools.Register(&loadToolsTool{})
}

type sendMessageTool struct{}

func (*sendMessageTool) ConcurrentSafe() bool { return false }

func (*sendMessageTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "send_message",
			Description: "向当前频道发送一条或多条自然气泡消息（只有调用此工具才会真正发出去；普通正文仅作内心思考）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"bubbles": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "要发送的气泡列表，每条像真人 QQ 发言一样简短自然。",
					},
					"text": map[string]any{
						"type":        "string",
						"description": "单条消息简写（与 bubbles 二选一）。",
					},
					"meme": map[string]any{
						"type":        "string",
						"description": "可选：附带的情绪表情包名称（如 开心、害羞、吐槽、委屈）。",
					},
				},
			},
		},
	}
}

func (*sendMessageTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	if !tc.AllowOutbound {
		return core.ToolResult{Output: "当前为静默模式，禁止外发消息。", IsError: true}
	}
	var args struct {
		Bubbles []string `json:"bubbles"`
		Text    string   `json:"text"`
		Meme    string   `json:"meme"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	var bubbles []string
	for _, b := range args.Bubbles {
		if s := strings.TrimSpace(b); s != "" {
			bubbles = append(bubbles, s)
		}
	}
	if len(bubbles) == 0 && strings.TrimSpace(args.Text) != "" {
		bubbles = append(bubbles, strings.TrimSpace(args.Text))
	}
	meme := strings.TrimSpace(args.Meme)
	if len(bubbles) == 0 && meme == "" {
		return core.ToolResult{Output: "bubbles/text 和 meme 不能同时为空。", IsError: true}
	}
	if tc.Engine.Sender != nil {
		if err := tc.Engine.Sender.Send(ctx, core.OutboundMessage{
			Channel: tc.Channel,
			Bubbles: bubbles,
			Meme:    meme,
		}); err != nil {
			return core.ToolResult{Output: "发送失败: " + err.Error(), IsError: true}
		}
	}
	tc.SentBubbles = append(tc.SentBubbles, bubbles...)
	if meme != "" {
		tc.SentMemes = append(tc.SentMemes, meme)
	}
	tc.SentCount++
	return core.ToolResult{
		Output:  fmt.Sprintf("已发送 %d 条气泡", len(bubbles)),
		EndTurn: true,
	}
}

type searchDiaryTool struct{}

func (*searchDiaryTool) ConcurrentSafe() bool { return true }

func (*searchDiaryTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "search_diary",
			Description: "主动检索 Yuki 过去的全部日记（语义+关键词双池），用于回忆更久远或具体的往事。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "想回忆的关键词、事件或人物。"},
					"limit": map[string]any{"type": "integer", "description": "返回条数（1-10，默认 5）。"},
				},
				"required": []string{"query"},
			},
		},
	}
}

func (*searchDiaryTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	if args.Limit <= 0 || args.Limit > 10 {
		args.Limit = 5
	}
	hits, err := tc.Engine.Store.SearchDiaries(ctx, args.Query, memory.SearchOptions{
		ChatID: tc.Channel,
		Limit:  args.Limit,
	})
	if err != nil {
		return core.ToolResult{Output: "检索失败: " + err.Error(), IsError: true}
	}
	if len(hits) == 0 {
		return core.ToolResult{Output: "没有找到相关日记。"}
	}
	var b strings.Builder
	for i, h := range hits {
		title := ""
		if h.Entry.Title != "" {
			title = fmt.Sprintf("《%s》", h.Entry.Title)
		}
		b.WriteString(fmt.Sprintf("%d. %s%s\n", i+1, title, strings.TrimSpace(h.Entry.Content)))
	}
	return core.ToolResult{Output: strings.TrimSpace(b.String())}
}

type memoryListTool struct{}

func (*memoryListTool) ConcurrentSafe() bool { return true }

func (*memoryListTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "memory_list",
			Description: "列出当前全部 Markdown 记忆档案路径（NOTEBOOK.md、memory/groups/*.md、memory/people/*.md、memory/ongoing.md）。",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

func (*memoryListTool) Execute(_ context.Context, tc *core.TurnContext, _ json.RawMessage) core.ToolResult {
	notes := tc.Engine.Seed.ListNotes()
	if len(notes) == 0 {
		return core.ToolResult{Output: "当前暂无 Markdown 记忆档案。"}
	}
	return core.ToolResult{Output: strings.Join(notes, "\n")}
}

type memoryReadTool struct{}

func (*memoryReadTool) ConcurrentSafe() bool { return true }

func (*memoryReadTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "memory_read",
			Description: "读取指定 Markdown 记忆档案（如 NOTEBOOK.md、memory/groups/1057020972.md、memory/people/master.md）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "相对路径。"},
				},
				"required": []string{"path"},
			},
		},
	}
}

func (*memoryReadTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	text, err := tc.Engine.Seed.ReadNote(args.Path)
	if err != nil {
		return core.ToolResult{Output: "读取失败: " + err.Error(), IsError: true}
	}
	return core.ToolResult{Output: text}
}

type memoryWriteTool struct{}

func (*memoryWriteTool) ConcurrentSafe() bool { return false }

func (*memoryWriteTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "memory_write",
			Description: "覆盖更新指定 Markdown 记忆档案（NOTEBOOK.md 限 1200 字，memory/**/*.md 限 1000 字；SOUL.md 禁止修改；写前自动备份快照）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string", "description": "相对路径，如 NOTEBOOK.md 或 memory/groups/1057020972.md。"},
					"content": map[string]any{"type": "string", "description": "更新后的完整 Markdown 内容（精炼不冗余）。"},
				},
				"required": []string{"path", "content"},
			},
		},
	}
}

func (*memoryWriteTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	if err := tc.Engine.Seed.WriteNote(args.Path, args.Content); err != nil {
		return core.ToolResult{Output: "写入被拒绝: " + err.Error(), IsError: true}
	}
	return core.ToolResult{Output: fmt.Sprintf("已更新 %s（已自动留存旧版快照）", args.Path)}
}

type loadToolsTool struct{}

func (*loadToolsTool) ConcurrentSafe() bool { return false }

func (*loadToolsTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "load_tools",
			Description: "按需挂载延迟加载的扩展工具组（如 browser、phone、art）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"groups": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string"},
					},
				},
				"required": []string{"groups"},
			},
		},
	}
}

func (*loadToolsTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Groups []string `json:"groups"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	matched, unknown := tc.Engine.Tools.ResolveGroups(args.Groups)
	for _, g := range matched {
		tc.LoadedGroups[g] = true
	}
	return core.ToolResult{
		Output: fmt.Sprintf("已挂载工具组: %v；未识别: %v", matched, unknown),
	}
}
