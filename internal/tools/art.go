package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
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
		e.Tools.RegisterDeferred("art", summary, &artJobTool{pool: pool})
		e.StatusProviders = append(e.StatusProviders, pool.ActiveSummary)
	}
}

type artDrawTool struct {
	assets *art.AssetStore
	gen    *art.Generator
	pool   *art.JobPool
}

func (*artDrawTool) ConcurrentSafe() bool { return false }

func (t *artDrawTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "art_draw",
			Description: "原生二次元画图/参考图改图（后台异步生成不阻塞聊天，画完自动发图并把成品预览回传给你自检）。支持在 assets 传角色名（如 yuki、master）与 image_paths 传群聊图片索引（如 [\"[img:001]\"]）、本地临时图或成品精修。",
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
						"description": "可选：已登记的角色名/别名列表（如 [\"yuki\"]、[\"yuki\", \"master\"]；多张时系统自动附参考图对应关系防串脸）。",
					},
					"image_paths": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：参考图列表，支持群聊/工具图片短索引（如 [\"[img:001]\"]）、本地临时图路径或上一步成品路径（也兼容传角色名）。",
					},
					"references": map[string]any{
						"type":     "array",
						"maxItems": t.gen.ReferenceLimit(),
						"items": map[string]any{"anyOf": []any{
							map[string]any{"type": "string"},
							map[string]any{"type": "object", "required": []string{"ref"}, "properties": map[string]any{
								"ref":  map[string]any{"type": "string"},
								"role": map[string]any{"type": "string", "description": "此图用途，如底图、替换角色、服装或构图参考。"},
							}},
						}},
						"description": fmt.Sprintf("推荐：单独使用此字段，严格按列出顺序上传，最多 %d 张。可混用资产名、[img:XXX] 或图路径；指定用途示例 {\"ref\":\"[img:001]\",\"role\":\"底图\"}。若同时使用其他字段，则全局顺序为 assets、references、image_paths。", t.gen.ReferenceLimit()),
					},
					"aspect_ratio": map[string]any{
						"type":        "string",
						"enum":        []string{"1:1", "3:4", "4:3", "2:3", "3:2", "9:16", "16:9"},
						"description": "可选：画幅比例，默认 1:1（立绘竖图推荐 3:4，横屏风景推荐 4:3 或 16:9）。",
					},
					"size": map[string]any{
						"type":        "string",
						"description": "可选：显式尺寸或 auto，优先于 aspect_ratio；不支持时不会换尺寸重试。",
					},
					"quality": map[string]any{
						"type":        "string",
						"enum":        []string{"high", "medium", "low", "auto"},
						"description": "可选：画质档位，默认 high。",
					},
					"background": map[string]any{
						"type":        "string",
						"enum":        []string{"opaque", "transparent", "auto"},
						"description": "可选：默认 opaque（实底/完整背景）；仅在用户明确要求透明背景/免抠贴纸时传 transparent。",
					},
					"input_fidelity": map[string]any{
						"type":        "string",
						"enum":        []string{"high", "low"},
						"description": "可选：有参考图时默认 high（锁定五官发饰）；跨画风重绘如转 Q 版表情包可设 low。",
					},
					"output_format": map[string]any{"type": "string", "enum": []string{"png", "webp", "jpeg"}, "description": "可选：成图编码；透明背景不可用 JPEG。"},
					"seed":          map[string]any{"type": "integer", "description": "可选：固定随机种子；仅端点支持时有效，不会自动丢弃。"},
					"n":             map[string]any{"type": "integer", "minimum": 1, "maximum": 4, "description": "默认 1 张；只有用户明确要多张才提高。"},
					"mask_path":     map[string]any{"type": "string", "description": "可选：PNG 蒙版路径或图片索引，须与第一张参考图尺寸一致；透明区域重画。"},
					"note": map[string]any{
						"type":        "string",
						"description": "可选：一句简短中文创作意图备注（用于进度显示与完成后回忆）。",
					},
					"auto_send": map[string]any{
						"type":        "boolean",
						"description": "可选：默认 true（画完自动发到当前会话）。内部配图或只想自检时传 false；仍回传预览，不单发原图。",
					},
				},
				"required": []string{"prompt"},
			},
		},
	}
}

type artReferenceArg struct {
	Ref  string `json:"ref"`
	Role string `json:"role"`
}

func (r *artReferenceArg) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '"' {
		return json.Unmarshal(raw, &r.Ref)
	}
	type value artReferenceArg
	return json.Unmarshal(raw, (*value)(r))
}

func (t *artDrawTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Prompt        string            `json:"prompt"`
		Assets        []string          `json:"assets"`
		ImagePaths    []string          `json:"image_paths"`
		References    []artReferenceArg `json:"references"`
		AspectRatio   string            `json:"aspect_ratio"`
		Size          string            `json:"size"`
		Quality       string            `json:"quality"`
		Background    string            `json:"background"`
		InputFidelity string            `json:"input_fidelity"`
		OutputFormat  string            `json:"output_format"`
		MaskPath      string            `json:"mask_path"`
		Seed          *int64            `json:"seed"`
		Count         *int              `json:"n"`
		Note          string            `json:"note"`
		AutoSend      *bool             `json:"auto_send"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return artError("参数解析失败：" + err.Error())
	}
	if strings.TrimSpace(args.Prompt) == "" {
		return artError("缺少图像描述 prompt。")
	}
	if args.Count != nil && (*args.Count < 1 || *args.Count > 4) {
		return artError("n 必须在 1–4 之间")
	}
	req := art.GenerateRequest{Prompt: args.Prompt, Size: args.Size, AspectRatio: args.AspectRatio, Quality: args.Quality,
		Background: args.Background, InputFidelity: args.InputFidelity, OutputFormat: args.OutputFormat, Seed: args.Seed}
	if args.Count != nil {
		req.Count = *args.Count
	}
	var ordered []artReferenceArg
	for _, a := range args.Assets {
		ordered = append(ordered, artReferenceArg{Ref: a})
	}
	ordered = append(ordered, args.References...)
	for _, a := range args.ImagePaths {
		ordered = append(ordered, artReferenceArg{Ref: a})
	}
	seen := make(map[string]int)
	var usedKeys []string
	for i, ref := range ordered {
		if strings.TrimSpace(ref.Ref) == "" {
			return artError(fmt.Sprintf("第 %d 条参考图缺少引用", i+1))
		}
		p, a, err := t.resolve(tc, ref.Ref)
		if err != nil {
			return artError(fmt.Sprintf("第 %d 条参考图解析失败：%v", i+1, err))
		}
		label := strings.Join(strings.Fields(ref.Role), " ")
		if a != nil {
			if label != "" {
				label += " — "
			}
			label += a.Label()
			if !slices.Contains(usedKeys, a.Key) {
				usedKeys = append(usedKeys, a.Key)
			}
		} else if label == "" {
			label = "临时参考图 " + strings.Join(strings.Fields(ref.Ref), " ")
			// Do not reveal host directories in upstream prompt bindings.
			if filepath.Base(ref.Ref) != ref.Ref {
				label = "临时参考图 " + filepath.Base(ref.Ref)
			}
		}
		if _, duplicate := seen[p]; duplicate {
			return artError(fmt.Sprintf("第 %d 条参考图与第 %d 条指向同一张图，保留一条并把用途写在 role 即可（不会暗中改编号）", i+1, seen[p]))
		}
		seen[p] = i + 1
		req.References = append(req.References, art.Reference{Path: p, Label: label})
	}
	if strings.TrimSpace(args.MaskPath) != "" {
		mask, _, err := t.resolve(tc, args.MaskPath)
		if err != nil {
			return artError("蒙版解析失败：" + err.Error())
		}
		req.MaskPath = mask
	}
	targetSize, err := t.gen.Check(req)
	if err != nil {
		return artError(err.Error())
	}
	if t.pool != nil {
		skip := args.AutoSend != nil && !*args.AutoSend
		var preload []string
		if skip && tc.LoadedGroups["poster"] {
			preload = []string{"poster"}
		}
		job, err := t.pool.Submit(req, art.JobMeta{
			Channel: tc.Channel, Actor: core.Actor{ID: tc.ActorID, Name: tc.ActorName, IsMaster: tc.IsMaster}, UsedAssets: usedKeys,
			Note: strings.TrimSpace(args.Note), SkipAutoSend: skip, PreloadGroups: preload,
		})
		if err != nil {
			return artError(err.Error())
		}
		tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[已提交后台画图 %s]", job.ID))
		delivery := "画完自动发送并回传预览，不用轮询或重复发图。"
		if skip {
			delivery = "画完回传文件和预览，不自动发送；本轮无需等待。"
		}
		if len(preload) > 0 {
			delivery += "配图完成后使用 render_diary_poster 合成，不单发原图。"
		}
		return core.ToolResult{Output: fmt.Sprintf("已提交画图任务 %s（%s；请求画幅 %s）。%s", job.ID, job.Status, targetSize, delivery)}
	}
	res, err := t.gen.Generate(ctx, req)
	if err != nil {
		return artError("生图失败：" + err.Error())
	}
	out := describeArtResult(res)
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[画图完成 %d 张]", len(res.Images)))
	paths := make([]string, 0, len(res.Images))
	for _, img := range res.Images {
		paths = append(paths, img.FilePath)
	}
	return core.ToolResult{Output: out, ImagePaths: paths}
}

func (t *artDrawTool) resolve(tc *core.TurnContext, raw string) (string, *art.Asset, error) {
	if tc != nil && tc.Engine != nil {
		raw = tc.Engine.Images.ResolveOrKeep(raw)
	}
	p, a, err := t.assets.ResolveReference(raw)
	if err != nil {
		return "", nil, err
	}
	p, err = filepath.Abs(p)
	if err != nil {
		return "", nil, err
	}
	p, err = filepath.EvalSymlinks(p)
	return p, a, err
}

func artError(s string) core.ToolResult { return core.ToolResult{Output: s, IsError: true} }

func describeArtResult(res art.GenerateResult) string {
	var lines []string
	for i, img := range res.Images {
		lines = append(lines, fmt.Sprintf("图 %d：%s（%s %s，%d 字节）", i+1, img.FilePath, img.Size, img.Format, img.Bytes))
	}
	return strings.Join(append(lines, res.Warnings...), "\n")
}

type artJobTool struct{ pool *art.JobPool }

func (*artJobTool) ConcurrentSafe() bool { return false }
func (*artJobTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{Type: "function", Function: llm.FunctionDefinition{Name: "art_job",
		Description: "按任务号查看本会话画图状态，或取消自己提交、尚未发送的任务。完成自动回调，不要轮询；取消本地等待不保证上游撤销或免扣费。",
		Parameters: map[string]any{"type": "object", "required": []string{"action", "job_id"}, "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"status", "cancel"}},
			"job_id": map[string]any{"type": "string"},
		}},
	}}
}
func (t *artJobTool) Execute(_ context.Context, tc *core.TurnContext, raw json.RawMessage) core.ToolResult {
	var args struct {
		Action string `json:"action"`
		ID     string `json:"job_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return artError(err.Error())
	}
	switch args.Action {
	case "status":
		j, ok := t.pool.Get(tc.Channel, args.ID)
		if !ok {
			return artError("当前会话没有该画图任务，或记录已过期")
		}
		msg := "任务 " + j.ID + "：" + j.Status
		if j.Error != "" {
			msg += "；" + j.Error
		}
		if j.Status == "done" {
			msg += "\n" + describeArtResult(j.Result)
			for i, sent := range j.Sent {
				if sent {
					msg += fmt.Sprintf("\n图 %d 已自动发送。", i+1)
				}
			}
		}
		return core.ToolResult{Output: msg}
	case "cancel":
		if err := t.pool.Cancel(tc.Channel, tc.ActorID, args.ID, tc.IsMaster); err != nil {
			return artError(err.Error())
		}
		return core.ToolResult{Output: "已停止本地任务，不会发图；上游若已开始处理，未必能撤销或免扣费。"}
	default:
		return artError("action 必须为 status 或 cancel")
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
