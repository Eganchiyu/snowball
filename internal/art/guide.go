package art

import (
	"fmt"
	"strings"
)

const tempRefLabel = "临时参考图（对话里的图片或本地路径，未登记资产）"

// ArtDirectorGuide is Yuki's full anime art director prompt.
// It is NEVER placed in Layer-0 static system prompts; it is delivered transiently on entry
// into "art" soft-focus (first load_tools / first /抽图) and never persisted into Layer-1 history.
const ArtDirectorGuide = `【二次元艺术总监生图指南（发挥模型全实力）】
1. Prompt 写法（四段式导演指令，画面描述优先用英文，画面内需渲染的中文/日文台词与标题用引号保留原文）：
   - 景别与时代画风锚点：先定机位与细分流派，勿只写 anime style。
   - 主体与精确计数：写清动作、神态、服饰、发饰并尽量给数量词（如 2 cat ears, 1 black choker, exactly 1 floating question mark），显著压低多饰品/崩坏。
   - 光影与色板脚本：指定光源方向、边缘光与色彩基调（如 golden-hour backlighting, warm rim light along hair and shoulders, pastel mauve & pearl white palette）。
   - 版面文字与减法约束：有字时写明字色/排向/气泡位置；极简图结尾加 no extra objects, no detailed background。
2. 背景铁律（极其重要）：默认必须使用 background="opaque" 生成完整实底/纯色背景；仅在用户明确要求“透明背景/免抠/透明贴纸”时才传 background="transparent"。
3. 角色一致性与换装：用 assets 时默认 input_fidelity="high" 锁定五官与发饰；换装时在 prompt 明写保留参考图的脸型、发色瞳色与标志性发饰并替换服装；若要跨画风重绘（如精绘转极简 Q 版表情包）可设 input_fidelity="low"。
   - 多参考图：一次传 2 张以上参考图时，prompt 里必须写明哪张图对应哪个角色（如 image 1 = yuki、image 2 = master），并按各自参考图写发色瞳色与服饰；系统会自动在 prompt 前附上「参考图对应关系」，你按它来写即可，别把两人的特征写串。
4. 异步出图与自检：art_draw 是异步的，提交任务后立刻返回，**不要空等**——这期间可以继续聊天或准备下一张；画好后成品会自动发到会话里，并在下一轮把成品预览交给你看一眼，那时先看一眼构图/文字/手指；若局部瑕疵可用 art_draw(image_paths=[该file_path], prompt="Keep everything else identical, only fix...", input_fidelity="high") 精修；自动发出的成品不要再用 send_message(images=...) 重复发一遍。
（注：上述括号内仅为示例，实际创作请按具体想法自由发挥，勿照搬示例词。）`

// BuildReferenceLegend builds the explicit image-index-to-character binding header
// prepended to the generation prompt whenever 2+ reference images are supplied.
func BuildReferenceLegend(refs []string, labels map[string]string) string {
	if len(refs) < 2 {
		return ""
	}
	var lines []string
	for i, ref := range refs {
		lbl := strings.TrimSpace(labels[ref])
		if lbl == "" {
			lbl = tempRefLabel
		}
		lines = append(lines, fmt.Sprintf("- image %d = %s", i+1, lbl))
	}
	return fmt.Sprintf(
		"【参考图对应关系（务必遵守）】本次共传入 %d 张输入参考图，顺序如下：\n%s\n"+
			"画图时每个角色必须严格保持「自己那一张」参考图的脸型、发色瞳色、发饰与服饰，"+
			"禁止把不同参考图里的人物特征互换或融合；prompt 里描述角色时也按上面的 image 序号对应写。"+
			"若 prompt 的文字描写与某张参考图实际外观冲突，一律以参考图为准。",
		len(refs), strings.Join(lines, "\n"),
	)
}

// BuildArtStartGuide builds the complete one-shot onboarding block delivered when entering art mode.
func BuildArtStartGuide(store *AssetStore) string {
	overview := "（暂无已登记角色立绘资产）"
	if store != nil {
		overview = store.FormatSummary()
	}
	return "【已进入艺术创作模式】已展开 art_draw / art_gacha / art_asset / art_finish。\n" +
		"- 画图用 `art_draw`：通过 `assets=[\"yuki\", \"master\"]` 直接选用已登记角色参考图（单张或多张同框），也可传 `image_paths` 混用群聊临时图或成品精修；提交后后台异步生图并自动发图，不用干等。\n" +
		"- 抽灵感用 `art_gacha`（无参数随机抽卡，不直接生图）；管理立绘用 `art_asset`（`list`/`get`/`register`/`update`/`delete`）；全部画完调 `art_finish` 收起画板释放上下文。\n\n" +
		ArtDirectorGuide + "\n\n【已登记角色立绘参考库】\n" + overview
}
