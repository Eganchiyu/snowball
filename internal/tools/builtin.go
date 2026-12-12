package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"snowball/internal/art"
	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/memory"
)

// Poker is optionally implemented by transports (e.g. NapCat) that support QQ poke actions.
type Poker interface {
	Poke(ctx context.Context, channel, targetUserID string) error
}

// UserResolver optionally resolves a group nickname/card or numeric QQ ID into a concrete user_id.
type UserResolver interface {
	ResolveUserID(ctx context.Context, channel, target string) (string, error)
}

// MasterMessenger optionally sends a direct private message to Master's primary QQ.
type MasterMessenger interface {
	SendMasterPrivate(ctx context.Context, text string, images []string) error
}

// QQActionExecutor optionally executes native QQ queries/actions (members, files, history, like).
type QQActionExecutor interface {
	ExecuteQQAction(ctx context.Context, action string, params map[string]any) (string, error)
}

// RegisterBuiltin installs Snowball's eager core tools onto the engine.
func RegisterBuiltin(e *core.Engine) {
	RegisterBuiltinWithArtPool(e, nil)
}

// RegisterBuiltinWithArtPool installs core tools and optionally wires an async art.JobPool.
func RegisterBuiltinWithArtPool(e *core.Engine, artPool *art.JobPool) {
	e.Tools.Register(&sendMessageTool{})
	e.Tools.Register(&sendMasterPrivateTool{})
	e.Tools.Register(&searchDiaryTool{})
	e.Tools.Register(&memoryListTool{})
	e.Tools.Register(&memoryReadTool{})
	e.Tools.Register(&memoryWriteTool{})
	e.Tools.Register(&scheduleWakeTool{})
	e.Tools.Register(&cancelWakeTool{})
	e.Tools.Register(&qqPokeTool{})
	e.Tools.Register(&qqActionTool{})
	e.Tools.Register(&webSearchTool{})
	e.Tools.Register(&webFetchTool{})
	e.Tools.Register(&readDocumentTool{})
	if e.Maid != nil {
		e.Tools.Register(&maidDispatchTool{})
		e.Tools.Register(&maidReplyTool{})
		e.Tools.Register(&maidControlTool{})
	}
	if strings.TrimSpace(e.Config.CameraBridgeURL) != "" {
		e.Tools.RegisterDeferred("vision", "瞄一眼哥哥宿舍桌面外置摄像头与电脑当前画面（仅自己看，严禁发群原图）", &captureFrameTool{})
	}
	RegisterArtTools(e, artPool)
	RegisterPosterTools(e)
	if len(e.Tools.DeferredGroups()) > 0 || len(e.Config.MCP) > 0 {
		e.Tools.Register(&loadToolsTool{})
	}
}

type sendMessageTool struct{}

func (*sendMessageTool) ConcurrentSafe() bool { return false }

func (*sendMessageTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "send_message",
			Description: "向当前频道发送自然气泡消息，并可附带表情包、本地图片、文件、引用回复或艾特群友（只有调用此工具才会真正发出去；普通正文仅作内心思考）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"bubbles": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "要发送的气泡列表：日常闲聊简短自然纯口语；若需发代码/表格/长篇整理，整段用 Markdown 放进单条气泡即可自动渲染为手账卡片与合并转发。",
					},
					"text": map[string]any{
						"type":        "string",
						"description": "单条消息简写（与 bubbles 二选一）。",
					},
					"meme": map[string]any{
						"type":        "string",
						"description": "可选：附带的情绪表情包名称（如 开心、害羞、吐槽、委屈）。",
					},
					"images": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：要发送的本地图片路径列表（如画出的画作或网页截图）。",
					},
					"files": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：要上传发送的本地文件路径列表。",
					},
					"reply_to": map[string]any{
						"type":        "string",
						"description": "可选：要引用回复的消息 ID（来自本轮消息前的 [#msg_id]）。",
					},
					"at": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：在首条气泡开头艾特的群友 QQ 号或昵称列表。",
					},
					"continue_turn": map[string]any{
						"type":        "boolean",
						"description": "可选：发完消息后是否还要继续在本轮调用其他工具（默认 false，发完即结束本轮；例如先说“稍等我查一下”再紧接着调 web_search/art_draw 时传 true）。",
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
		Bubbles      []string `json:"bubbles"`
		Text         string   `json:"text"`
		Meme         string   `json:"meme"`
		Images       []string `json:"images"`
		Files        []string `json:"files"`
		ReplyTo      string   `json:"reply_to"`
		At           []string `json:"at"`
		ContinueTurn bool     `json:"continue_turn"`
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
	var images []string
	for _, p := range args.Images {
		if s := strings.TrimSpace(p); s != "" {
			if tc != nil && tc.Engine != nil && tc.Engine.Images != nil {
				s = tc.Engine.Images.ResolveOrKeep(s)
			}
			images = append(images, s)
		}
	}
	var files []string
	for _, p := range args.Files {
		if s := strings.TrimSpace(p); s != "" {
			files = append(files, s)
		}
	}
	var atIDs []string
	for _, a := range args.At {
		if s := strings.TrimSpace(a); s != "" {
			atIDs = append(atIDs, s)
		}
	}
	if len(bubbles) == 0 && meme == "" && len(images) == 0 && len(files) == 0 {
		return core.ToolResult{Output: "bubbles/text、meme、images、files 不能全部为空。", IsError: true}
	}
	if tc.Engine.Sender != nil {
		if err := tc.Engine.Sender.Send(ctx, core.OutboundMessage{
			Channel: tc.Channel,
			Bubbles: bubbles,
			Meme:    meme,
			Images:  images,
			Files:   files,
			ReplyTo: strings.TrimSpace(args.ReplyTo),
			AtIDs:   atIDs,
		}); err != nil {
			return core.ToolResult{Output: "发送失败: " + err.Error(), IsError: true}
		}
	}
	tc.SentBubbles = append(tc.SentBubbles, bubbles...)
	if meme != "" {
		tc.SentMemes = append(tc.SentMemes, meme)
	}
	tc.SentImages = append(tc.SentImages, images...)
	tc.SentFiles = append(tc.SentFiles, files...)
	tc.SentCount++
	var summary []string
	if len(bubbles) > 0 {
		summary = append(summary, fmt.Sprintf("%d 条气泡", len(bubbles)))
	}
	if meme != "" {
		summary = append(summary, "1 个表情包")
	}
	if len(images) > 0 {
		summary = append(summary, fmt.Sprintf("%d 张图片", len(images)))
	}
	if len(files) > 0 {
		summary = append(summary, fmt.Sprintf("%d 个文件", len(files)))
	}
	return core.ToolResult{
		Output:  "已发送 " + strings.Join(summary, "、"),
		EndTurn: !args.ContinueTurn,
	}
}

type sendMasterPrivateTool struct{}

func (*sendMasterPrivateTool) ConcurrentSafe() bool { return false }

func (*sendMasterPrivateTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "send_master_private",
			Description: "悄悄给主人哥哥主号发送私聊消息（可附带图片），适合在群聊中遇到私密事、异常提醒或想单独跟哥哥撒娇汇报时使用。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text":   map[string]any{"type": "string", "description": "要私聊发给主人的内容。"},
					"images": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：附带的本地图片路径列表。"},
				},
				"required": []string{"text"},
			},
		},
	}
}

func (*sendMasterPrivateTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	if !tc.AllowOutbound {
		return core.ToolResult{Output: "当前为静默模式，禁止外发消息。", IsError: true}
	}
	mm, ok := tc.Engine.Sender.(MasterMessenger)
	if !ok {
		return core.ToolResult{Output: "当前通道不支持私聊通知主人。", IsError: true}
	}
	var args struct {
		Text   string   `json:"text"`
		Images []string `json:"images"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	if strings.TrimSpace(args.Text) == "" && len(args.Images) == 0 {
		return core.ToolResult{Output: "text 和 images 不能同时为空。", IsError: true}
	}
	var resolvedImgs []string
	for _, p := range args.Images {
		if s := strings.TrimSpace(p); s != "" {
			if tc != nil && tc.Engine != nil && tc.Engine.Images != nil {
				s = tc.Engine.Images.ResolveOrKeep(s)
			}
			resolvedImgs = append(resolvedImgs, s)
		}
	}
	if err := mm.SendMasterPrivate(ctx, args.Text, resolvedImgs); err != nil {
		return core.ToolResult{Output: "私聊发送失败: " + err.Error(), IsError: true}
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, "[已悄悄私聊通知哥哥]")
	return core.ToolResult{Output: "已私聊发送给主人哥哥～"}
}

// Diary recall soft ratio (mirrors Yuki's DIARY_LOCAL_QUOTA / DIARY_OTHER_QUOTA).
const (
	diaryLocalQuota = 6
	diaryOtherQuota = 2
)

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

type searchDiaryTool struct{}

func (*searchDiaryTool) ConcurrentSafe() bool { return true }

func (*searchDiaryTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "search_diary",
			Description: "主动检索 Yuki 过去的全部日记（语义+关键词双池），用于回忆更久远或具体的往事。返回结果带来源标注：[本群]/[本对话] 是本频道的事，[群:xxx] 是别的群发生过的事。",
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
	// Fetch a wider candidate set so the soft-ratio sampler can favour this conversation
	// (本群 6 : 别的群 2, like Yuki) instead of handing back raw global top-K.
	fetchLimit := args.Limit * 8
	if fetchLimit < 48 {
		fetchLimit = 48
	}
	hits, err := tc.Engine.Store.SearchDiaries(ctx, args.Query, memory.SearchOptions{
		ChatID: tc.Channel,
		Limit:  fetchLimit,
	})
	if err != nil {
		return core.ToolResult{Output: "检索失败: " + err.Error(), IsError: true}
	}
	if len(hits) == 0 {
		return core.ToolResult{Output: "没有找到相关日记。"}
	}
	var local, other []memory.SearchHit
	for _, h := range hits {
		tag := tc.Engine.RecallOriginTag(tc.Channel, h.Entry.ChatID)
		if tag == "[本群]" || tag == "[本对话]" {
			local = append(local, h)
			continue
		}
		other = append(other, h)
	}
	localCap := (args.Limit*3 + 3) / 4 // ≈75% of the requested slots, mirrors Yuki's 6:2 soft ratio
	if localCap > diaryLocalQuota {
		localCap = diaryLocalQuota
	}
	if localCap < 0 {
		localCap = 0
	}
	otherCap := args.Limit - localCap
	if otherCap > diaryOtherQuota {
		otherCap = diaryOtherQuota
	}
	pickedLocal := local[:minInt(len(local), localCap)]
	pickedOther := other[:minInt(len(other), otherCap)]
	// Soft top-up: leftover slots go to whoever still has records.
	leftover := args.Limit - len(pickedLocal) - len(pickedOther)
	if leftover > 0 {
		if extra := minInt(len(local)-len(pickedLocal), leftover); extra > 0 {
			pickedLocal = local[:len(pickedLocal)+extra]
			leftover -= extra
		}
	}
	if leftover > 0 {
		if extra := minInt(len(other)-len(pickedOther), leftover); extra > 0 {
			pickedOther = other[:len(pickedOther)+extra]
		}
	}

	var b strings.Builder
	switch {
	case len(local) == 0:
		b.WriteString(fmt.Sprintf("本群没有相关记录，以下是别的群的日记（共 %d 条候选）：\n", len(other)))
	case len(other) == 0:
		b.WriteString(fmt.Sprintf("成功找到 %d 条本群记录，抽取 %d 条展示：\n", len(local), len(pickedLocal)))
	default:
		b.WriteString(fmt.Sprintf("找到 %d 条候选（本群 %d 条 / 别的群 %d 条），抽取本群 %d 条 + 别的群 %d 条展示：\n",
			len(hits), len(local), len(other), len(pickedLocal), len(pickedOther)))
	}
	idx := 0
	writeHit := func(h memory.SearchHit) {
		idx++
		title := ""
		if h.Entry.Title != "" {
			title = fmt.Sprintf("《%s》", h.Entry.Title)
		}
		body := strings.ReplaceAll(strings.TrimSpace(h.Entry.Content), "\n", " ")
		b.WriteString(fmt.Sprintf("[%d] %s %s%s\n", idx, tc.Engine.RecallOriginTag(tc.Channel, h.Entry.ChatID), title, body))
	}
	for _, h := range pickedLocal {
		writeHit(h)
	}
	for _, h := range pickedOther {
		writeHit(h)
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

type scheduleWakeTool struct{}

func (*scheduleWakeTool) ConcurrentSafe() bool { return false }

func (*scheduleWakeTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "schedule_wake",
			Description: "给自己预约一个未来的自唤醒提醒（到点会以 wake_due 事件叫醒你）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"after_minutes": map[string]any{"type": "integer", "description": "多少分钟后醒来（1-1440）。"},
					"note":          map[string]any{"type": "string", "description": "醒来时要记得做什么。"},
				},
				"required": []string{"after_minutes", "note"},
			},
		},
	}
}

func (*scheduleWakeTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		AfterMinutes int    `json:"after_minutes"`
		Note         string `json:"note"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	if args.AfterMinutes < 1 || args.AfterMinutes > 1440 {
		return core.ToolResult{Output: "after_minutes 必须在 1 到 1440 之间。", IsError: true}
	}
	due := time.Now().Add(time.Duration(args.AfterMinutes) * time.Minute)
	w := memory.Wake{
		ID:      fmt.Sprintf("w-%d", time.Now().UnixNano()),
		DueAt:   due,
		Channel: tc.Channel,
		Note:    strings.TrimSpace(args.Note),
	}
	if err := tc.Engine.Store.SaveWake(w); err != nil {
		return core.ToolResult{Output: "预约失败: " + err.Error(), IsError: true}
	}
	return core.ToolResult{
		Output: fmt.Sprintf("已预约自唤醒 [%s]，将在 %s 提醒：%s", w.ID, due.In(tc.Engine.Config.Location()).Format("01-02 15:04"), w.Note),
	}
}

type cancelWakeTool struct{}

func (*cancelWakeTool) ConcurrentSafe() bool { return false }

func (*cancelWakeTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "cancel_wake",
			Description: "取消一条尚未触发的自唤醒预约。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "description": "预约 ID。"},
				},
				"required": []string{"id"},
			},
		},
	}
}

func (*cancelWakeTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	ok, err := tc.Engine.Store.CancelWake(strings.TrimSpace(args.ID))
	if err != nil {
		return core.ToolResult{Output: "取消失败: " + err.Error(), IsError: true}
	}
	if !ok {
		return core.ToolResult{Output: "未找到待触发的预约 ID：" + args.ID}
	}
	return core.ToolResult{Output: "已取消预约：" + args.ID}
}

type qqPokeTool struct{}

func (*qqPokeTool) ConcurrentSafe() bool { return false }

func (*qqPokeTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "qq_poke",
			Description: "在当前 QQ 群或私聊里戳一戳指定群友或主人（支持传昵称/群名片或 QQ 号；留空则戳当前发言者）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"target":  map[string]any{"type": "string", "description": "目标群友昵称/群名片或 QQ 号；留空则戳当前发言者。"},
					"user_id": map[string]any{"type": "string", "description": "可选：目标 QQ 号（兼容参数）。"},
				},
			},
		},
	}
}

func (*qqPokeTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	poker, ok := tc.Engine.Sender.(Poker)
	if !ok {
		return core.ToolResult{Output: "当前通道不支持戳一戳。", IsError: true}
	}
	var args struct {
		Target string `json:"target"`
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	target := strings.TrimSpace(args.Target)
	if target == "" {
		target = strings.TrimSpace(args.UserID)
	}
	if target == "" {
		target = tc.ActorID
	}
	if target == "" {
		return core.ToolResult{Output: "缺少目标 target 或 user_id。", IsError: true}
	}
	resolvedID := target
	if resolver, ok := tc.Engine.Sender.(UserResolver); ok {
		if uid, err := resolver.ResolveUserID(ctx, tc.Channel, target); err == nil && uid != "" {
			resolvedID = uid
		} else if err != nil {
			return core.ToolResult{Output: "解析戳一戳目标失败: " + err.Error(), IsError: true}
		}
	}
	if err := poker.Poke(ctx, tc.Channel, resolvedID); err != nil {
		return core.ToolResult{Output: "戳一戳失败: " + err.Error(), IsError: true}
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[戳了戳 %s]", target))
	return core.ToolResult{Output: "已戳一戳 " + target}
}

type qqActionTool struct{}

func (*qqActionTool) ConcurrentSafe() bool { return true }

func (*qqActionTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "qq_action",
			Description: "执行 QQ 原生查询与常用互动：查群成员列表/查 QQ 号、查用户信息、浏览与下载群文件、拉取群近期历史记录、给好友点赞。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"group_members", "user_info", "group_files", "download_group_file", "group_history", "send_like"},
						"description": "操作类型。",
					},
					"group_id":  map[string]any{"type": "string", "description": "群号（群聊中留空自动填当前群）。"},
					"user_id":   map[string]any{"type": "string", "description": "目标 QQ 号或群内昵称（user_info / send_like 需要）。"},
					"query":     map[string]any{"type": "string", "description": "可选：group_members 昵称/QQ 筛选词。"},
					"folder_id": map[string]any{"type": "string", "description": "可选：group_files 子目录 ID。"},
					"file_id":   map[string]any{"type": "string", "description": "download_group_file 的文件 ID。"},
					"busid":     map[string]any{"type": "string", "description": "可选：download_group_file 的 busid。"},
					"file_name": map[string]any{"type": "string", "description": "可选：保存文件名。"},
					"count":     map[string]any{"type": "integer", "description": "group_history 拉取条数（默认 15，最大 30）。"},
					"times":     map[string]any{"type": "integer", "description": "send_like 点赞次数（1-10）。"},
				},
				"required": []string{"action"},
			},
		},
	}
}

func (*qqActionTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	exec, ok := tc.Engine.Sender.(QQActionExecutor)
	if !ok {
		return core.ToolResult{Output: "当前通道不支持 QQ 原生查询操作。", IsError: true}
	}
	var params map[string]any
	if err := json.Unmarshal(rawArgs, &params); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	action, _ := params["action"].(string)
	if strings.TrimSpace(action) == "" {
		return core.ToolResult{Output: "action 不能为空。", IsError: true}
	}
	if gid, _ := params["group_id"].(string); strings.TrimSpace(gid) == "" && strings.HasPrefix(tc.Channel, "qq:group:") {
		params["group_id"] = strings.TrimPrefix(tc.Channel, "qq:group:")
	}
	// Resolve nickname -> user_id automatically for user_info / send_like if non-numeric.
	if rawUID, _ := params["user_id"].(string); strings.TrimSpace(rawUID) != "" {
		if resolver, ok := tc.Engine.Sender.(UserResolver); ok {
			if uid, err := resolver.ResolveUserID(ctx, tc.Channel, rawUID); err == nil && uid != "" {
				params["user_id"] = uid
			}
		}
	}
	out, err := exec.ExecuteQQAction(ctx, action, params)
	if err != nil {
		return core.ToolResult{Output: "QQ 操作失败: " + err.Error(), IsError: true}
	}
	return core.ToolResult{Output: out}
}

type captureFrameTool struct{}

func (*captureFrameTool) ConcurrentSafe() bool { return true }

func (*captureFrameTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "capture_frame",
			Description: "瞄一眼哥哥宿舍桌面外置摄像头与电脑屏幕当前画面（隐私护栏：严禁把原图发到群里，只能自己看并口头回应）。",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

func (*captureFrameTool) Execute(ctx context.Context, tc *core.TurnContext, _ json.RawMessage) core.ToolResult {
	base := strings.TrimRight(strings.TrimSpace(tc.Engine.Config.CameraBridgeURL), "/")
	if base == "" {
		return core.ToolResult{Output: "未配置宿主机摄像头桥接地址。", IsError: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/capture", nil)
	if err != nil {
		return core.ToolResult{Output: "构造请求失败: " + err.Error(), IsError: true}
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return core.ToolResult{Output: "摄像头桥接不可达: " + err.Error(), IsError: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return core.ToolResult{Output: fmt.Sprintf("抓拍失败(%d): %s", resp.StatusCode, strings.TrimSpace(string(body))), IsError: true}
	}
	var parsed struct {
		CameraB64 string `json:"camera_b64"`
		ScreenB64 string `json:"screen_b64"`
		Camera    string `json:"camera"`
		Screen    string `json:"screen"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return core.ToolResult{Output: "解析抓拍结果失败: " + err.Error(), IsError: true}
	}
	var imgs []string
	for _, b64 := range []string{parsed.CameraB64, parsed.Camera, parsed.ScreenB64, parsed.Screen} {
		if s := strings.TrimSpace(b64); s != "" && isLikelyBase64(s) {
			if !strings.HasPrefix(s, "data:") {
				s = "data:image/jpeg;base64," + s
			}
			imgs = append(imgs, s)
		}
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, "[瞄了一眼哥哥的宿舍桌面与屏幕]")
	return core.ToolResult{
		Output:     fmt.Sprintf("已抓拍 %d 张画面（第一张宿舍摄像头、第二张电脑屏幕；隐私护栏：严禁发群原图）。", len(imgs)),
		ImagePaths: imgs,
	}
}

func isLikelyBase64(s string) bool {
	if strings.HasPrefix(s, "data:image/") {
		return true
	}
	if len(s) < 64 {
		return false
	}
	_, err := base64.StdEncoding.DecodeString(s[:64])
	return err == nil
}

type maidDispatchTool struct{}

func (*maidDispatchTool) ConcurrentSafe() bool { return false }

func (*maidDispatchTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "maid_dispatch",
			Description: "把耗时或需要操作电脑的任务交给小女仆 Mio 并行异步执行（持久终端、改代码、跑脚本、多源调研、处理文件、操作浏览器等，不阻塞聊天；系统会自动同步近期对话与图片，不必手抄前情）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"goal":        map[string]any{"type": "string", "description": "给 Mio 的任务目标。"},
					"context":     map[string]any{"type": "string", "description": "可选：额外强调的细节、验收标准或偏好。"},
					"workdir":     map[string]any{"type": "string", "description": "可选：目标项目或工作目录路径（如 /home/asumi/snowball；留空则使用独立任务目录）。"},
					"tool_groups": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：预先挂载的扩展工具组名（如 [\"browser\"]、[\"biandan\"]、[\"art\"]）。"},
				},
				"required": []string{"goal"},
			},
		},
	}
}

func (*maidDispatchTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	if tc.Engine.Maid == nil {
		return core.ToolResult{Output: "后台任务执行器未启用。", IsError: true}
	}
	var args struct {
		Goal       string   `json:"goal"`
		Context    string   `json:"context"`
		WorkDir    string   `json:"workdir"`
		ToolGroups []string `json:"tool_groups"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	task, err := tc.Engine.Maid.Dispatch(core.MaidRequest{
		Channel:      tc.Channel,
		ActorName:    tc.ActorName,
		ActorID:      tc.ActorID,
		IsMaster:     tc.IsMaster,
		Goal:         args.Goal,
		Context:      args.Context,
		WorkDir:      args.WorkDir,
		ToolGroups:   args.ToolGroups,
		RecentImages: append([]string(nil), tc.RecentImages...),
		RecentNotes:  append([]string(nil), tc.ToolFoldNotes...),
	})
	if err != nil {
		return core.ToolResult{Output: "派发失败: " + err.Error(), IsError: true}
	}
	maidName := tc.Engine.Config.Maid.Name
	if strings.TrimSpace(maidName) == "" {
		maidName = "Mio"
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[已交给 %s #%d 处理：%s]", maidName, task.Seq, args.Goal))
	return core.ToolResult{
		Output: fmt.Sprintf("已交给 %s（#%d），已同步现场语境；后台异步执行中，完成后会自动汇报，有疑问会暂停询问。", maidName, task.Seq),
	}
}

type maidReplyTool struct{}

func (*maidReplyTool) ConcurrentSafe() bool { return false }

func (*maidReplyTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "maid_reply",
			Description: "回复 Mio 的暂停询问（唤醒任务从断点继续），或在任务运行中途补充细节、调整要求（无需中止重来）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "integer", "description": "可选：任务编号（如 1、2；留空自动匹配当前待确认或最新在跑任务）。"},
					"keyword": map[string]any{"type": "string", "description": "可选：按任务关键词匹配。"},
					"message": map[string]any{"type": "string", "description": "要转达给 Mio 的确认答复或补充要求。"},
				},
				"required": []string{"message"},
			},
		},
	}
}

func (*maidReplyTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	if tc.Engine.Maid == nil {
		return core.ToolResult{Output: "后台任务执行器未启用。", IsError: true}
	}
	var args struct {
		TaskID  int    `json:"task_id"`
		Keyword string `json:"keyword"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	view, err := tc.Engine.Maid.Reply(tc.Channel, args.TaskID, args.Keyword, args.Message)
	if err != nil {
		return core.ToolResult{Output: "发送失败: " + err.Error(), IsError: true}
	}
	if view.Status == "waiting_input" {
		return core.ToolResult{Output: fmt.Sprintf("已回复 #%d，任务已从断点继续执行。", view.Seq)}
	}
	return core.ToolResult{Output: fmt.Sprintf("已把补充信息发给正在执行的 #%d，下一步即可生效。", view.Seq)}
}

type maidControlTool struct{}

func (*maidControlTool) ConcurrentSafe() bool { return false }

func (*maidControlTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "maid_control",
			Description: "管理小女仆 Mio 的后台任务：peek 查看实时进度与步数、detail 读取已完成任务的完整报告、stop 强制叫停并终止终端进程组（叫停后不汇报）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"peek", "detail", "stop"}, "description": "操作类型。"},
					"task_id": map[string]any{"type": "integer", "description": "可选：任务编号（如 1、2；stop 时不传 task_id 与 keyword 代表全停）。"},
					"keyword": map[string]any{"type": "string", "description": "可选：任务关键词。"},
				},
				"required": []string{"action"},
			},
		},
	}
}

func (*maidControlTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	if tc.Engine.Maid == nil {
		return core.ToolResult{Output: "后台任务执行器未启用。", IsError: true}
	}
	var args struct {
		Action  string `json:"action"`
		TaskID  int    `json:"task_id"`
		Keyword string `json:"keyword"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "peek":
		out, err := tc.Engine.Maid.Peek(tc.Channel, args.TaskID, args.Keyword)
		if err != nil {
			return core.ToolResult{Output: "查询进度失败: " + err.Error(), IsError: true}
		}
		return core.ToolResult{Output: out}
	case "detail":
		out, err := tc.Engine.Maid.Detail(tc.Channel, args.TaskID, args.Keyword)
		if err != nil {
			return core.ToolResult{Output: "读取详单失败: " + err.Error(), IsError: true}
		}
		return core.ToolResult{Output: out}
	case "stop":
		stopped := tc.Engine.Maid.Stop(tc.Channel, args.TaskID, args.Keyword)
		if len(stopped) == 0 {
			return core.ToolResult{Output: "当前会话没有匹配的在跑任务。"}
		}
		return core.ToolResult{Output: "已强制叫停：" + strings.Join(stopped, "、")}
	default:
		return core.ToolResult{Output: fmt.Sprintf("未知 action %q（可用 peek / detail / stop）。", args.Action), IsError: true}
	}
}

type loadToolsTool struct{}

func (*loadToolsTool) ConcurrentSafe() bool { return false }

func (*loadToolsTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "load_tools",
			Description: "按需挂载延迟加载的扩展工具组（如 vision、browser、phone、art）。",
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
	var guides []string
	for _, g := range matched {
		tc.LoadedGroups[g] = true
		guide := tc.Engine.Tools.GroupGuide(g)
		if g == "art" || g == "browser" {
			fresh := true
			if tc.Engine.Focus != nil {
				fresh = tc.Engine.Focus.Enter(tc.Channel, g, 4)
			}
			if fresh && guide != "" {
				guides = append(guides, guide)
			}
		} else if guide != "" {
			guides = append(guides, guide)
		}
	}
	var out strings.Builder
	out.WriteString(fmt.Sprintf("已挂载工具组: %v；未识别: %v", matched, unknown))
	if len(guides) > 0 {
		out.WriteString("\n\n" + strings.Join(guides, "\n\n"))
	}
	return core.ToolResult{Output: out.String()}
}
