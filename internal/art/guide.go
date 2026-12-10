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
   - 多参考图：一次传 2 张以上参考图时，prompt 里必须写明哪张图对应哪个角色（如 image 1 = yuki、image 2 = master），并按各自参考图写发色瞳色与服饰；混用角色与临时图时优先用一份有序 references（每项可写 ref 和 role），系统按实际上传顺序编号；推荐按角色名和用途写描述，不猜编号。
4. 异步出图与自检：art_draw 是异步的，提交任务后立刻返回，**不要空等**——这期间可以继续聊天或准备下一张；画好后成品会自动发到会话里，并在下一轮把成品预览交给你看一眼，那时先看一眼构图/文字/手指；若局部瑕疵可用 art_draw(image_paths=[该file_path], prompt="Keep everything else identical, only fix...", input_fidelity="high") 精修；自动发出的成品不要再用 send_message(images=...) 重复发一遍。
（注：上述括号内仅为示例，实际创作请按具体想法自由发挥，勿照搬示例词。）`

// referenceLegend uses the same ordered reference slice as the transport.
func referenceLegend(refs []Reference) string {
	if len(refs) == 0 {
		return ""
	}
	var lines []string
	for i, ref := range refs {
		label := strings.TrimSpace(ref.Label)
		if label == "" {
			label = tempRefLabel
		}
		lines = append(lines, fmt.Sprintf("- image %d = %s", i+1, label))
	}
	return fmt.Sprintf(
		"【参考图对应关系（按实际上传顺序）】共 %d 张，每张只用于下列指定主体或用途：\n%s\n"+
			"不要互换或融合不同图里的人物特征。身份特征以对应图为准；如果下方明确要求改衣着、姿势、画风或局部，只改指定内容。",
		len(refs), strings.Join(lines, "\n"))
}

// BuildArtStartGuide builds the complete one-shot onboarding block delivered when entering art mode.
func BuildArtStartGuide(store *AssetStore) string {
	overview := "（暂无已登记角色立绘资产）"
	if store != nil {
		overview = store.FormatSummary()
	}
	return "【已进入艺术创作模式】已展开 art_draw / art_gacha / art_asset / art_finish（后台还可用 art_job）。\n" +
		"- 画图用 `art_draw`：通过 `assets=[\"yuki\", \"master\"]` 直接选用已登记角色参考图（单张或多张同框），也可只传有序 `references` 混用角色、群聊图与成品，第一张可作为蒙版编辑底图；提交后后台异步生图并自动发图，不用干等。\n" +
		"- 抽灵感用 `art_gacha`（无参数随机抽卡，不直接生图）；管理立绘用 `art_asset`（`list`/`get`/`register`/`update`/`delete`）；全部画完调 `art_finish` 收起画板释放上下文。\n\n" +
		ArtDirectorGuide + "\n\n【已登记角色立绘参考库】\n" + overview
}
