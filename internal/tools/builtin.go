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

	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/memory"
)

// Poker is optionally implemented by transports (e.g. NapCat) that support QQ poke actions.
type Poker interface {
	Poke(ctx context.Context, channel, targetUserID string) error
}

// RegisterBuiltin installs Snowball's eager core tools onto the engine.
func RegisterBuiltin(e *core.Engine) {
	e.Tools.Register(&sendMessageTool{})
	e.Tools.Register(&searchDiaryTool{})
	e.Tools.Register(&memoryListTool{})
	e.Tools.Register(&memoryReadTool{})
	e.Tools.Register(&memoryWriteTool{})
	e.Tools.Register(&scheduleWakeTool{})
	e.Tools.Register(&cancelWakeTool{})
	e.Tools.Register(&qqPokeTool{})
	if e.Maid != nil {
		e.Tools.Register(&delegateMaidTool{})
		e.Tools.Register(&stopMaidTool{})
	}
	if len(e.Tools.DeferredGroups()) > 0 || strings.TrimSpace(e.Config.CameraBridgeURL) != "" || len(e.Config.MCP) > 0 {
		e.Tools.Register(&loadToolsTool{})
	}
	if strings.TrimSpace(e.Config.CameraBridgeURL) != "" {
		e.Tools.RegisterDeferred("vision", "瞄一眼哥哥宿舍桌面外置摄像头与电脑当前画面（仅自己看，严禁发群原图）", &captureFrameTool{})
	}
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
			Description: "在当前 QQ 群或私聊里戳一戳指定 QQ 号的群友或主人。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"user_id": map[string]any{"type": "string", "description": "目标 QQ 号；留空则戳当前发言者。"},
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
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	target := strings.TrimSpace(args.UserID)
	if target == "" {
		target = tc.ActorID
	}
	if target == "" {
		return core.ToolResult{Output: "缺少目标 user_id。", IsError: true}
	}
	if err := poker.Poke(ctx, tc.Channel, target); err != nil {
		return core.ToolResult{Output: "戳一戳失败: " + err.Error(), IsError: true}
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[戳了戳 %s]", target))
	return core.ToolResult{Output: "已戳一戳 " + target}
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

type delegateMaidTool struct{}

func (*delegateMaidTool) ConcurrentSafe() bool { return false }

func (*delegateMaidTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "delegate_to_maid",
			Description: "把耗时重活派给后台小女仆并行异步处理（自动编号 #1 #2，不阻塞当前聊天，完成后自动汇报）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"goal":        map[string]any{"type": "string", "description": "清晰的任务目标。"},
					"context":     map[string]any{"type": "string", "description": "可选：补充背景信息。"},
					"backend":     map[string]any{"type": "string", "enum": []string{"auto", "subagent", "dsh"}, "description": "执行后端：subagent（轻量工具分身）或 dsh（宿主机工程重活）。"},
					"tool_groups": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：为 subagent 预挂载的扩展工具组名。"},
				},
				"required": []string{"goal"},
			},
		},
	}
}

func (*delegateMaidTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	if tc.Engine.Maid == nil {
		return core.ToolResult{Output: "后台小女仆池未初始化。", IsError: true}
	}
	var args struct {
		Goal       string   `json:"goal"`
		Context    string   `json:"context"`
		Backend    string   `json:"backend"`
		ToolGroups []string `json:"tool_groups"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	task, err := tc.Engine.Maid.Dispatch(core.MaidRequest{
		Channel:    tc.Channel,
		ActorName:  tc.ActorName,
		ActorID:    tc.ActorID,
		IsMaster:   tc.IsMaster,
		Goal:       args.Goal,
		Context:    args.Context,
		Backend:    args.Backend,
		ToolGroups: args.ToolGroups,
	})
	if err != nil {
		return core.ToolResult{Output: "派发失败: " + err.Error(), IsError: true}
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[已派小女仆 #%d(%s) 处理：%s]", task.Seq, task.Backend, args.Goal))
	return core.ToolResult{
		Output: fmt.Sprintf("已派发小女仆 #%d（后端：%s），后台并行执行中，完成后会自动汇报。", task.Seq, task.Backend),
	}
}

type stopMaidTool struct{}

func (*stopMaidTool) ConcurrentSafe() bool { return false }

func (*stopMaidTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "stop_maid",
			Description: "强制叫停当前会话正在跑的小女仆任务（不传参数=全停；传 task_id 或 keyword 精准停止；叫停后不会再汇报）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "integer", "description": "可选：小女仆编号（如 1、2）。"},
					"keyword": map[string]any{"type": "string", "description": "可选：任务关键词匹配。"},
				},
			},
		},
	}
}

func (*stopMaidTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	if tc.Engine.Maid == nil {
		return core.ToolResult{Output: "后台小女仆池未初始化。", IsError: true}
	}
	var args struct {
		TaskID  int    `json:"task_id"`
		Keyword string `json:"keyword"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	stopped := tc.Engine.Maid.Stop(tc.Channel, args.TaskID, args.Keyword)
	if len(stopped) == 0 {
		return core.ToolResult{Output: "当前会话没有匹配的在跑小女仆任务。"}
	}
	return core.ToolResult{Output: "已强制叫停：" + strings.Join(stopped, "、")}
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
	for _, g := range matched {
		tc.LoadedGroups[g] = true
	}
	return core.ToolResult{
		Output: fmt.Sprintf("已挂载工具组: %v；未识别: %v", matched, unknown),
	}
}
