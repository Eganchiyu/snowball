package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/poster"
)

// RegisterPosterTools registers Yuki's daily diary poster renderer under the lazy "poster" deferred group.
func RegisterPosterTools(e *core.Engine) {
	const summary = "渲染今日当群初雪晚安海报（纯 Go 数据图表 + 可嵌手绘插画 + 日记总结）并发送到当前群"
	e.Tools.RegisterDeferred("poster", summary, &renderDiaryPosterTool{})
}

type renderDiaryPosterTool struct{}

func (*renderDiaryPosterTool) ConcurrentSafe() bool { return false }

func (*renderDiaryPosterTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "render_diary_poster",
			Description: "基于今天本群的真实聊天数据（24小时活跃脉搏曲线 + 活跃榜Top5，纯Go自动分析绘制）与今日当群日记，将你的总结文案和可选配图合成一张精美高清的「初雪晚安海报」PNG，默认直接发送到当前群。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{
						"type":        "string",
						"description": "海报主标题（8~20字，如「初雪夜谈 · 今日份群聊纪念」）。",
					},
					"summary": map[string]any{
						"type":        "string",
						"description": "Yuki 用第一人称写的今日当群晚安总结（80~220字，结合今天本群日记里的真实趣事与情绪，可分1~2段）。",
					},
					"mood": map[string]any{
						"type":        "string",
						"description": "2~6字今日心情徽章（如「微甜带暖」「元气满满」）。",
					},
					"keywords": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：2~5个今日话题关键词标签（如 [\"初雪\", \"写代码\", \"夜宵\"]）。",
					},
					"illustration_path": map[string]any{
						"type":        "string",
						"description": "可选：刚刚用 art_draw 画出的本地图片路径，将嵌在海报顶部作为主视觉插画；不传则使用内置星空初雪视觉头图。",
					},
					"group_name": map[string]any{
						"type":        "string",
						"description": "可选：展示在海报右上角的群名（留空默认显示群号）。",
					},
					"date": map[string]any{
						"type":        "string",
						"description": "可选：统计日期 YYYY-MM-DD（留空默认今天）。",
					},
					"auto_send": map[string]any{
						"type":        "boolean",
						"description": "可选：默认 true（生成后自动把海报图片发到当前频道，无需再重复调 send_message 发同一张图）。",
					},
				},
				"required": []string{"title", "summary"},
			},
		},
	}
}

func (*renderDiaryPosterTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Title            string   `json:"title"`
		Summary          string   `json:"summary"`
		Mood             string   `json:"mood"`
		Keywords         []string `json:"keywords"`
		IllustrationPath string   `json:"illustration_path"`
		GroupName        string   `json:"group_name"`
		Date             string   `json:"date"`
		AutoSend         *bool    `json:"auto_send"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	if strings.TrimSpace(args.Summary) == "" {
		return core.ToolResult{Output: "缺少今日总结文案 summary。", IsError: true}
	}

	loc := tc.Engine.Config.Location()
	targetDay := time.Now().In(loc)
	if ds := strings.TrimSpace(args.Date); ds != "" {
		if parsed, err := time.ParseInLocation("2006-01-02", ds, loc); err == nil {
			targetDay = parsed
		}
	}
	dayStart, dayEnd := poster.DayWindow(targetDay, loc)

	chatID := tc.Channel
	if strings.HasPrefix(tc.Channel, "qq:group:") {
		chatID = strings.TrimPrefix(tc.Channel, "qq:group:")
	} else if strings.HasPrefix(tc.Channel, "qq:private:") {
		chatID = strings.TrimPrefix(tc.Channel, "qq:private:")
	}

	events, err := tc.Engine.Store.ChannelEventsBetween(tc.Channel, dayStart, dayEnd, 3000)
	if err != nil {
		return core.ToolResult{Output: "读取当日消息失败: " + err.Error(), IsError: true}
	}
	diaries, err := tc.Engine.Store.ChannelDiariesBetween(chatID, dayStart, dayEnd, 30)
	if err != nil {
		return core.ToolResult{Output: "读取当日当群日记失败: " + err.Error(), IsError: true}
	}

	rep := poster.AnalyzeGroupDay(chatID, args.GroupName, tc.Engine.Config.Name, events, diaries, targetDay, loc)
	posterDir := strings.TrimSpace(tc.Engine.Config.Inbound.PosterDir)
	if posterDir == "" {
		posterDir = "./workspace/posters"
	}
	safeChat := strings.NewReplacer(":", "_", "/", "_", " ", "_").Replace(chatID)
	outPath := filepath.Join(posterDir, fmt.Sprintf("poster_%s_%s.png", safeChat, rep.DateStr))

	absPath, err := poster.RenderPosterPNG(ctx, tc.Engine.Config.NapCat.CardPython, poster.RenderInput{
		PersonaName:      tc.Engine.Config.Name,
		Title:            strings.TrimSpace(args.Title),
		Summary:          strings.TrimSpace(args.Summary),
		Mood:             strings.TrimSpace(args.Mood),
		Keywords:         args.Keywords,
		IllustrationPath: strings.TrimSpace(args.IllustrationPath),
		Report:           rep,
		GeneratedAt:      time.Now().In(loc),
	}, outPath)
	if err != nil {
		return core.ToolResult{Output: "海报渲染失败: " + err.Error(), IsError: true}
	}

	autoSend := args.AutoSend == nil || *args.AutoSend
	sent := false
	if autoSend && tc.Engine.Sender != nil {
		if serr := tc.Engine.Sender.Send(ctx, core.OutboundMessage{
			Channel: tc.Channel,
			Images:  []string{absPath},
		}); serr == nil {
			sent = true
			tc.SentImages = append(tc.SentImages, absPath)
		}
	}

	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[已生成今日初雪海报 %s]", filepath.Base(absPath)))
	if sent {
		return core.ToolResult{
			Output: fmt.Sprintf("今日初雪日记海报已生成并自动发送到当前频道！\n- 文件: %s\n- 统计范围: %s · 本群消息 %d 条 · 活跃 %d 人 · 当群日记 %d 则\n- 请不要再用 send_message(images=...) 重复发这张图，可以自然补一句短短的晚安气泡即可（或直接 [SILENT]）。",
				absPath, rep.DateStr, rep.TotalMessages, rep.ActiveMembers, len(rep.Diaries)),
		}
	}
	return core.ToolResult{
		Output: fmt.Sprintf("今日初雪日记海报已生成（未自动发送）：%s\n可用 send_message(images=[%q], bubbles=[...]) 发出去。", absPath, absPath),
	}
}
