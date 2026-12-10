package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"snowball/internal/art"
	"snowball/internal/core"
	"snowball/internal/llm"
)

// RegisterArtTools registers Yuki's complete native Go art suite under the lazy "art"
// deferred group (0 schema / guide tokens in normal chat; delivered once on soft-focus entry).
// Pass a non-nil pool for async non-blocking generation with auto-delivery & preview self-check;
// pass nil (e.g. CLI chat) for synchronous generation.
func RegisterArtTools(e *core.Engine, pool *art.JobPool) {
	if !e.Config.Art.Enabled {
		return
	}
	assets := art.NewAssetStore(e.Seed.Dir)
	gacha := art.NewGacha(e.Seed.Dir, e.Config.Art)
	gen := art.NewGenerator(e.Config.Art)

	const summary = "进入艺术创作模式：按二次元艺术总监指南与已登记角色立绘参考图异步画图/改图、抽提示词灵感、管理角色立绘"
	e.Tools.RegisterDeferred("art", summary, &artDrawTool{assets: assets, gen: gen, pool: pool})
	e.Tools.RegisterDeferred("art", summary, &artGachaTool{gacha: gacha})
	e.Tools.RegisterDeferred("art", summary, &artAssetTool{assets: assets})
	e.Tools.RegisterDeferred("art", summary, &artFinishTool{})
	e.Tools.SetGroupGuide("art", func() string {
		return art.BuildArtStartGuide(assets)
	})

	if pool != nil {
		e.StatusProviders = append(e.StatusProviders, pool.ActiveSummary)
	}
}

type artDrawTool struct {
	assets *art.AssetStore
	gen    *art.Generator
	pool   *art.JobPool
}

func (*artDrawTool) ConcurrentSafe() bool { return false }

func (*artDrawTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "art_draw",
			Description: "原生二次元画图/参考图改图（后台异步生成不阻塞聊天，画完自动发图并把成品预览回传给你自检）。支持在 assets 传角色名（如 yuki、master、临雀、月白 等，最多 4 张，多图自动绑定防串脸）与 image_paths 传群聊图片索引（如 [\"[img:001]\"]）、本地临时图或成品精修。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt": map[string]any{
						"type":        "string",
						"description": "完整细致的四段式画面描述（画面描述优先用英文，需渲染的中文/日文台词用引号保留原文）。",
					},
					"assets": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：已登记的角色名/别名列表（如 [\"yuki\"]、[\"yuki\", \"master\"]，最多 4 张；多张时系统自动附参考图对应关系防串脸）。",
					},
					"image_paths": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：参考图列表，支持群聊/工具图片短索引（如 [\"[img:001]\"]）、本地临时图路径或上一步成品路径（也兼容传角色名）。",
					},
					"references": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：assets/image_paths 合并兼容字段。",
					},
					"aspect_ratio": map[string]any{
						"type":        "string",
						"enum":        []string{"1:1", "3:4", "4:3", "2:3", "3:2", "9:16", "16:9"},
						"description": "可选：画幅比例，默认 1:1（立绘竖图推荐 3:4，横屏风景推荐 4:3 或 16:9）。",
					},
					"size": map[string]any{
						"type":        "string",
						"description": "可选：显式尺寸（如 1024x1024、1024x1536、1536x1024）。",
					},
					"quality": map[string]any{
						"type":        "string",
						"enum":        []string{"high", "medium", "low"},
						"description": "可选：画质档位，默认 high。",
					},
					"background": map[string]any{
						"type":        "string",
						"enum":        []string{"opaque", "transparent"},
						"description": "可选：默认 opaque（实底/完整背景）；仅在用户明确要求透明背景/免抠贴纸时传 transparent。",
					},
					"input_fidelity": map[string]any{
						"type":        "string",
						"enum":        []string{"high", "low"},
						"description": "可选：有参考图时默认 high（锁定五官发饰）；跨画风重绘如转 Q 版表情包可设 low。",
					},
					"note": map[string]any{
						"type":        "string",
						"description": "可选：一句简短中文创作意图备注（用于进度显示与完成后回忆）。",
					},
					"auto_send": map[string]any{
						"type":        "boolean",
						"description": "可选：默认 true（画完自动发到当前会话）。若画的是要嵌进日记海报的配图，请传 false，等画完回调后把路径传给 render_diary_poster 合成发整张海报。",
					},
				},
				"required": []string{"prompt"},
			},
		},
	}
}

func (t *artDrawTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Prompt        string   `json:"prompt"`
		Assets        []string `json:"assets"`
		ImagePaths    []string `json:"image_paths"`
		References    []string `json:"references"`
		AspectRatio   string   `json:"aspect_ratio"`
		Size          string   `json:"size"`
		Quality       string   `json:"quality"`
		Background    string   `json:"background"`
		InputFidelity string   `json:"input_fidelity"`
		Note          string   `json:"note"`
		AutoSend      *bool    `json:"auto_send"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	prompt := strings.TrimSpace(args.Prompt)
	if prompt == "" {
		return core.ToolResult{Output: "缺少图像描述 prompt。", IsError: true}
	}

	// Merge assets + references + image_paths in deterministic order with deduplication.
	var combinedRaw []string
	combinedRaw = append(combinedRaw, args.Assets...)
	combinedRaw = append(combinedRaw, args.References...)
	combinedRaw = append(combinedRaw, args.ImagePaths...)

	var refPaths []string
	refLabels := make(map[string]string)
	var usedKeys []string
	seenPath := make(map[string]bool)
	for _, rawRef := range combinedRaw {
		if strings.TrimSpace(rawRef) == "" {
			continue
		}
		if tc != nil && tc.Engine != nil && tc.Engine.Images != nil {
			rawRef = tc.Engine.Images.ResolveOrKeep(rawRef)
		}
		p, asset, err := t.assets.ResolveReference(rawRef)
		if err != nil {
			return core.ToolResult{
				Output:  fmt.Sprintf("参考图解析失败: %v\n可用角色清单请调 art_asset(action=\"list\") 查看。", err),
				IsError: true,
			}
		}
		if seenPath[p] {
			continue
		}
		seenPath[p] = true
		refPaths = append(refPaths, p)
		if asset != nil {
			refLabels[p] = asset.Label()
			usedKeys = append(usedKeys, asset.Key)
		}
	}
	if len(refPaths) > 4 {
		return core.ToolResult{Output: fmt.Sprintf("参考图最多支持 4 张，当前传入 %d 张。", len(refPaths)), IsError: true}
	}

	bgMode := "opaque"
	if strings.EqualFold(strings.TrimSpace(args.Background), "transparent") {
		bgMode = "transparent"
	}
	qualMode := strings.ToLower(strings.TrimSpace(args.Quality))
	if qualMode != "low" && qualMode != "medium" && qualMode != "high" {
		qualMode = "high"
	}
	fidMode := strings.ToLower(strings.TrimSpace(args.InputFidelity))
	if fidMode != "low" && fidMode != "high" {
		fidMode = "high"
	}
	outFmt := ""
	if bgMode == "transparent" {
		outFmt = "png"
	}

	legend := art.BuildReferenceLegend(refPaths, refLabels)
	genPrompt := prompt
	if legend != "" {
		genPrompt = legend + "\n\n" + prompt
	}
	targetSize := art.ResolveImageSize(args.Size, args.AspectRatio)

	req := art.GenerateRequest{
		Prompt:         genPrompt,
		ReferencePaths: refPaths,
		Size:           targetSize,
		AspectRatio:    args.AspectRatio,
		Quality:        qualMode,
		Background:     bgMode,
		InputFidelity:  fidMode,
		OutputFormat:   outFmt,
	}

	// Async path (daemon / QQ): submit and return immediately so group chat never stalls.
	if t.pool != nil {
		skipAutoSend := args.AutoSend != nil && !*args.AutoSend
		var preload []string
		if skipAutoSend {
			preload = []string{"poster"}
		}
		job := t.pool.Submit(req, art.JobMeta{
			Channel:       tc.Channel,
			Actor:         core.Actor{ID: tc.ActorID, Name: tc.ActorName, IsMaster: tc.IsMaster},
			UsedAssets:    usedKeys,
			Note:          strings.TrimSpace(args.Note),
			AspectRatio:   args.AspectRatio,
			Background:    bgMode,
			Quality:       qualMode,
			Prompt:        prompt,
			SkipAutoSend:  skipAutoSend,
			PreloadGroups: preload,
		})
		refInfo := ""
		if len(usedKeys) > 0 {
			refInfo = fmt.Sprintf("，参考资产：%s", strings.Join(usedKeys, "、"))
		}
		tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[已提交后台画图 %s%s]", job.ID, refInfo))
		if skipAutoSend {
			return core.ToolResult{
				Output: fmt.Sprintf(
					"已提交后台配图生成（任务 %s，不单独发出原图）：画幅 %s，背景 %s%s。\n"+
						"画好后会回调唤醒你并附文件路径，届时直接把文件路径传给 render_diary_poster(illustration_path=...) 合成整张海报发送即可；现在直接输出 [SILENT] 安静等待画图完成即可。",
					job.ID, targetSize, bgMode, refInfo,
				),
			}
		}
		return core.ToolResult{
			Output: fmt.Sprintf(
				"已提交后台生成（任务 %s）：画幅 %s，背景 %s%s。\n"+
					"不用干等——画好后会自动发到当前会话，并在下一轮把成品预览图交给你自检；现在先自然回一句（如“画板开工啦，等我一下下～”），无需自己重复发图。",
				job.ID, targetSize, bgMode, refInfo,
			),
		}
	}

	// Synchronous fallback (CLI chat without background runtime).
	res, err := t.gen.Generate(ctx, req)
	if err != nil {
		return core.ToolResult{Output: "生图失败: " + err.Error(), IsError: true}
	}
	refNote := ""
	if len(usedKeys) > 0 {
		refNote = fmt.Sprintf("（参考人设：%s）", strings.Join(usedKeys, "、"))
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[画了一张图%s：%s]", refNote, res.FilePath))
	return core.ToolResult{
		Output: fmt.Sprintf("画好啦！已保存至：%s（尺寸 %s，%d 字节）%s。\n请先看一眼成品，满意后调用 send_message(images=[%q], bubbles=[...]) 发送。",
			res.FilePath, res.Size, res.Bytes, refNote, res.FilePath),
		ImagePaths: []string{res.FilePath},
	}
}

type artGachaTool struct {
	gacha *art.Gacha
}

func (*artGachaTool) ConcurrentSafe() bool { return true }

func (*artGachaTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "art_gacha",
			Description: "无参数随机抽一张二次元提示词灵感卡（90% Zako Danbooru 语料库 + 10% 内置池），只抽灵感不直接生图，润色后再调 art_draw。",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

func (t *artGachaTool) Execute(_ context.Context, _ *core.TurnContext, _ json.RawMessage) core.ToolResult {
	res := t.gacha.Draw()
	return core.ToolResult{
		Output: fmt.Sprintf("【随机灵感卡】（来源:%s / 分级:%s）\n%s", res.Source, res.Rating, res.Prompt),
	}
}

type artAssetTool struct {
	assets *art.AssetStore
}

func (*artAssetTool) ConcurrentSafe() bool { return false }

func (*artAssetTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "art_asset",
			Description: "管理角色立绘/参考图资产：查看列表(list)、查单人(get)、登记新角色(register)、修改(update)、删除(delete)。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": []string{"list", "get", "register", "update", "save", "delete"}, "description": "操作类型。"},
					"key":         map[string]any{"type": "string", "description": "角色名/资产键（get/register/update/delete 使用）。"},
					"owner":       map[string]any{"type": "string", "description": "register/update 时角色归属称呼。"},
					"description": map[string]any{"type": "string", "description": "外貌特征简述（发色、瞳色、发饰、服装）。"},
					"image_path":  map[string]any{"type": "string", "description": "参考图来源（支持 \"[img:001]\" 短索引或本地路径，兼容参数名 reference）。"},
					"reference":   map[string]any{"type": "string", "description": "同 image_path。"},
					"aliases":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：别名列表。"},
					"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：标签列表。"},
				},
				"required": []string{"action"},
			},
		},
	}
}

func (t *artAssetTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Action      string   `json:"action"`
		Key         string   `json:"key"`
		Owner       string   `json:"owner"`
		Description string   `json:"description"`
		ImagePath   string   `json:"image_path"`
		Reference   string   `json:"reference"`
		Aliases     []string `json:"aliases"`
		Tags        []string `json:"tags"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	imgPath := strings.TrimSpace(args.ImagePath)
	if imgPath == "" {
		imgPath = strings.TrimSpace(args.Reference)
	}
	if imgPath != "" && tc != nil && tc.Engine != nil && tc.Engine.Images != nil {
		imgPath = tc.Engine.Images.ResolveOrKeep(imgPath)
	}
	key := strings.TrimSpace(args.Key)
	if key == "" {
		key = strings.TrimSpace(args.Owner)
	}

	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "list":
		return core.ToolResult{Output: "【已登记角色立绘参考库】\n" + t.assets.FormatSummary()}
	case "get":
		a, p, ok := t.assets.Find(key)
		if !ok {
			return core.ToolResult{Output: fmt.Sprintf("未找到角色 %q 的参考图资产。", key), IsError: true}
		}
		return core.ToolResult{
			Output: fmt.Sprintf("角色: %s (%s)\n外貌: %s\n参考图: %s\n别名: %v", a.Key, a.Owner, a.Description, p, a.Aliases),
		}
	case "register", "update", "save":
		saved, err := t.assets.Save(key, args.Owner, args.Description, imgPath, args.Tags, args.Aliases)
		if err != nil {
			return core.ToolResult{Output: "保存资产失败: " + err.Error(), IsError: true}
		}
		return core.ToolResult{Output: fmt.Sprintf("已保存角色立绘 %s -> %s", saved.Key, saved.Reference)}
	case "delete":
		ok, err := t.assets.Delete(key)
		if err != nil {
			return core.ToolResult{Output: "删除失败: " + err.Error(), IsError: true}
		}
		if !ok {
			return core.ToolResult{Output: fmt.Sprintf("未找到资产 %q。", key)}
		}
		return core.ToolResult{Output: fmt.Sprintf("已删除角色资产 %s。", key)}
	default:
		return core.ToolResult{Output: "不支持的 action: " + args.Action, IsError: true}
	}
}

type artFinishTool struct{}

func (*artFinishTool) ConcurrentSafe() bool { return false }

func (*artFinishTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "art_finish",
			Description: "结束本轮艺术创作并收起画板（释放 art 聚焦租约，恢复常态精简工具集省 Token；若预期还要连续抽图或改图可先不调用）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"summary": map[string]any{"type": "string", "description": "可选：一句简短的本轮创作总结。"},
				},
			},
		},
	}
}

func (*artFinishTool) Execute(_ context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Summary string `json:"summary"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	if tc.Engine.Focus != nil {
		tc.Engine.Focus.Exit(tc.Channel, "art", "art_finish")
	}
	delete(tc.LoadedGroups, "art")
	if s := strings.TrimSpace(args.Summary); s != "" {
		tc.ToolFoldNotes = append(tc.ToolFoldNotes, "[收起画板："+s+"]")
	}
	return core.ToolResult{Output: "已收起画板并退出艺术创作模式，恢复常态精简上下文。"}
}
