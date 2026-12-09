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

// RegisterArtTools registers Yuki's native Go drawing, character asset, and prompt gacha tools
// under the lazy "art" deferred group (0 schema tokens during normal chat).
func RegisterArtTools(e *core.Engine) {
	if !e.Config.Art.Enabled {
		return
	}
	assets := art.NewAssetStore(e.Seed.Dir)
	gacha := art.NewGacha(e.Seed.Dir, e.Config.Art)
	gen := art.NewGenerator(e.Config.Art)

	const summary = "画二次元插画/按角色立绘参考图生图改图、抽随机灵感提示词、查看或登记角色人设参考图"
	e.Tools.RegisterDeferred("art", summary, &generateImageTool{assets: assets, gen: gen})
	e.Tools.RegisterDeferred("art", summary, &artGachaTool{gacha: gacha, assets: assets})
	e.Tools.RegisterDeferred("art", summary, &artAssetTool{assets: assets})
}

type generateImageTool struct {
	assets *art.AssetStore
	gen    *art.Generator
}

func (*generateImageTool) ConcurrentSafe() bool { return false }

func (*generateImageTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "generate_image",
			Description: "原生画图/参考图改图：根据详细英文或中英文画面描述生成二次元插画并落盘，支持在 references 里直接传角色名（如 yuki、主人、临雀、月白、柚子 等，最多 4 张）或本地图片路径保持画风与人设一致。生成后会把成品画面展示给你检查，确认满意后调用 send_message(images=[file_path], ...) 发到 QQ。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt": map[string]any{
						"type":        "string",
						"description": "完整细致的画面描述（建议英文或中英混合，涵盖人物动作、构图、服饰细节、场景光影与画风）。",
					},
					"references": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：参考图列表（最多 4 张），可直接填已登记的角色名/别名（如 [\"yuki\"]、[\"yuki\", \"主人\"]）或本地图片路径。",
					},
					"aspect_ratio": map[string]any{
						"type":        "string",
						"enum":        []string{"1:1", "3:4", "4:3", "2:3", "3:2", "9:16", "16:9"},
						"description": "可选：画幅比例，默认 1:1（立绘/竖图推荐 3:4，横屏风景推荐 4:3 或 16:9）。",
					},
					"quality": map[string]any{
						"type":        "string",
						"enum":        []string{"high", "medium", "low"},
						"description": "可选：画质档位，默认 high。",
					},
					"background": map[string]any{
						"type":        "string",
						"enum":        []string{"opaque", "transparent", "auto"},
						"description": "可选：背景透明设置（仅画贴纸/立绘抠图时传 transparent）。",
					},
				},
				"required": []string{"prompt"},
			},
		},
	}
}

func (t *generateImageTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Prompt      string   `json:"prompt"`
		References  []string `json:"references"`
		AspectRatio string   `json:"aspect_ratio"`
		Size        string   `json:"size"`
		Quality     string   `json:"quality"`
		Background  string   `json:"background"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}

	var refPaths []string
	var matchedNames []string
	seen := make(map[string]bool)
	for _, rawRef := range args.References {
		p, asset, err := t.assets.ResolveReference(rawRef)
		if err != nil {
			return core.ToolResult{Output: "参考图解析失败: " + err.Error(), IsError: true}
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		refPaths = append(refPaths, p)
		if asset != nil {
			matchedNames = append(matchedNames, asset.Key)
		}
	}

	res, err := t.gen.Generate(ctx, art.GenerateRequest{
		Prompt:         args.Prompt,
		ReferencePaths: refPaths,
		Size:           args.Size,
		AspectRatio:    args.AspectRatio,
		Quality:        args.Quality,
		Background:     args.Background,
	})
	if err != nil {
		return core.ToolResult{Output: "生图失败: " + err.Error(), IsError: true}
	}

	refNote := ""
	if len(matchedNames) > 0 {
		refNote = fmt.Sprintf("（参考人设：%s）", strings.Join(matchedNames, "、"))
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[画了一张图%s：%s]", refNote, res.FilePath))
	return core.ToolResult{
		Output: fmt.Sprintf("画好啦！已保存至：%s（尺寸 %s，%d 字节）%s。\n请先看一眼成品效果，满意的话调用 send_message(images=[%q], bubbles=[...]) 发给大家～",
			res.FilePath, res.Size, res.Bytes, refNote, res.FilePath),
		ImagePaths: []string{res.FilePath},
	}
}

type artGachaTool struct {
	gacha  *art.Gacha
	assets *art.AssetStore
}

func (*artGachaTool) ConcurrentSafe() bool { return true }

func (*artGachaTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "art_gacha",
			Description: "无参数随机抽一张二次元画图灵感卡（自动融合外部 Danbooru 语料库与内置词条池），抽完可直接结合角色立绘调用 generate_image 创作。",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

func (t *artGachaTool) Execute(_ context.Context, _ *core.TurnContext, _ json.RawMessage) core.ToolResult {
	res := t.gacha.Draw()
	return core.ToolResult{
		Output: fmt.Sprintf("【随机灵感卡】（来源:%s / 分级:%s）\n%s\n\n【已登记角色参考库】\n%s",
			res.Source, res.Rating, res.Prompt, t.assets.FormatSummary()),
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
			Description: "查看、登记或删除角色立绘/参考图资产（画 Yuki、主人或群友前可先 list 查看有哪些现成参考图）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": []string{"list", "get", "save", "delete"}, "description": "操作类型。"},
					"key":         map[string]any{"type": "string", "description": "角色名/资产键（get/save/delete 使用）。"},
					"owner":       map[string]any{"type": "string", "description": "save 时角色归属称呼。"},
					"description": map[string]any{"type": "string", "description": "save 时外貌特征简述。"},
					"image_path":  map[string]any{"type": "string", "description": "save 时本地参考图路径（会复制到 seed/assets/character/）。"},
					"aliases":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：别名列表。"},
					"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：标签列表。"},
				},
				"required": []string{"action"},
			},
		},
	}
}

func (t *artAssetTool) Execute(_ context.Context, _ *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Action      string   `json:"action"`
		Key         string   `json:"key"`
		Owner       string   `json:"owner"`
		Description string   `json:"description"`
		ImagePath   string   `json:"image_path"`
		Aliases     []string `json:"aliases"`
		Tags        []string `json:"tags"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "list":
		return core.ToolResult{Output: "【已登记角色立绘参考库】\n" + t.assets.FormatSummary()}
	case "get":
		a, p, ok := t.assets.Find(args.Key)
		if !ok {
			return core.ToolResult{Output: fmt.Sprintf("未找到角色 %q 的参考图资产。", args.Key), IsError: true}
		}
		return core.ToolResult{
			Output: fmt.Sprintf("角色: %s (%s)\n外貌: %s\n参考图: %s\n别名: %v", a.Key, a.Owner, a.Description, p, a.Aliases),
		}
	case "save":
		saved, err := t.assets.Save(args.Key, args.Owner, args.Description, args.ImagePath, args.Tags, args.Aliases)
		if err != nil {
			return core.ToolResult{Output: "保存资产失败: " + err.Error(), IsError: true}
		}
		return core.ToolResult{Output: fmt.Sprintf("已登记角色参考图 %s -> %s", saved.Key, saved.Reference)}
	case "delete":
		ok, err := t.assets.Delete(args.Key)
		if err != nil {
			return core.ToolResult{Output: "删除失败: " + err.Error(), IsError: true}
		}
		if !ok {
			return core.ToolResult{Output: fmt.Sprintf("未找到资产 %q。", args.Key)}
		}
		return core.ToolResult{Output: fmt.Sprintf("已删除角色资产 %s。", args.Key)}
	default:
		return core.ToolResult{Output: "不支持的 action: " + args.Action, IsError: true}
	}
}
