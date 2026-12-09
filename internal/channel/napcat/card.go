package napcat

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strings"
)

// ParseJSONCard extracts readable title/desc/url from QQ OneBot json share cards
// (Bilibili, Zhihu, WeChat, mini-programs, news links, etc.).
func ParseJSONCard(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(raw), &root); err != nil {
		return "[卡片消息]"
	}

	prompt := strings.TrimSpace(strVal(root["prompt"]))
	var title, desc, url, source string

	if meta, ok := root["meta"].(map[string]any); ok {
		for _, k := range []string{"detail_1", "news", "music", "video", "miniapp", "contact", "troop"} {
			if sub, ok := meta[k].(map[string]any); ok {
				if title == "" {
					title = firstNonEmpty(strVal(sub["title"]), strVal(sub["desc"]))
				}
				if desc == "" {
					desc = firstNonEmpty(strVal(sub["desc"]), strVal(sub["tag"]))
				}
				if url == "" {
					url = firstNonEmpty(strVal(sub["qqdocurl"]), strVal(sub["jumpUrl"]), strVal(sub["url"]), strVal(sub["musicUrl"]))
				}
				if source == "" {
					source = firstNonEmpty(strVal(sub["title"]), strVal(sub["tag"]), strVal(sub["appid"]))
				}
			}
		}
		// Fallback: scan first nested map under meta.
		if title == "" && desc == "" {
			for _, v := range meta {
				if sub, ok := v.(map[string]any); ok {
					title = firstNonEmpty(strVal(sub["title"]), strVal(sub["desc"]))
					desc = firstNonEmpty(strVal(sub["desc"]), strVal(sub["tag"]))
					url = firstNonEmpty(strVal(sub["qqdocurl"]), strVal(sub["jumpUrl"]), strVal(sub["url"]))
					if title != "" || desc != "" {
						break
					}
				}
			}
		}
	}

	if title == "" {
		title = prompt
	}
	if desc == title {
		desc = ""
	}
	var parts []string
	if title != "" {
		parts = append(parts, truncateStr(title, 80))
	}
	if desc != "" {
		parts = append(parts, truncateStr(desc, 100))
	}
	if url != "" {
		parts = append(parts, truncateStr(url, 180))
	}
	if len(parts) == 0 {
		if source != "" {
			return fmt.Sprintf("[卡片:%s]", truncateStr(source, 40))
		}
		return "[卡片消息]"
	}
	return "[卡片: " + strings.Join(parts, " | ") + "]"
}

// ParseXMLCard extracts readable brief/title/url from QQ XML share cards.
func ParseXMLCard(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var msg struct {
		Brief string `xml:"brief,attr"`
		URL   string `xml:"url,attr"`
		Item  struct {
			Title   string `xml:"title"`
			Summary string `xml:"summary"`
		} `xml:"item"`
	}
	if err := xml.Unmarshal([]byte(raw), &msg); err != nil {
		return "[XML卡片]"
	}
	title := firstNonEmpty(strings.TrimSpace(msg.Item.Title), strings.TrimSpace(msg.Brief))
	summary := strings.TrimSpace(msg.Item.Summary)
	if summary == title {
		summary = ""
	}
	var parts []string
	if title != "" {
		parts = append(parts, truncateStr(title, 80))
	}
	if summary != "" {
		parts = append(parts, truncateStr(summary, 100))
	}
	if u := strings.TrimSpace(msg.URL); u != "" {
		parts = append(parts, truncateStr(u, 180))
	}
	if len(parts) == 0 {
		return "[XML卡片]"
	}
	return "[卡片: " + strings.Join(parts, " | ") + "]"
}

var qqFaceNames = map[string]string{
	"0":   "惊讶",
	"1":   "撇嘴",
	"2":   "色",
	"3":   "发呆",
	"4":   "得意",
	"5":   "流泪",
	"6":   "害羞",
	"7":   "闭嘴",
	"8":   "睡",
	"9":   "大哭",
	"10":  "尴尬",
	"11":  "发怒",
	"12":  "调皮",
	"13":  "呲牙",
	"14":  "微笑",
	"15":  "难过",
	"16":  "酷",
	"18":  "抓狂",
	"19":  "吐",
	"20":  "偷笑",
	"21":  "可爱",
	"22":  "白眼",
	"23":  "傲慢",
	"24":  "饥饿",
	"25":  "困",
	"26":  "惊恐",
	"27":  "流汗",
	"28":  "憨笑",
	"29":  "悠闲",
	"30":  "奋斗",
	"31":  "咒骂",
	"32":  "疑问",
	"33":  "嘘",
	"34":  "晕",
	"36":  "衰",
	"37":  "骷髅",
	"38":  "敲打",
	"39":  "再见",
	"49":  "拥抱",
	"53":  "蛋糕",
	"60":  "咖啡",
	"63":  "玫瑰",
	"66":  "爱心",
	"74":  "太阳",
	"75":  "月亮",
	"76":  "赞",
	"77":  "踩",
	"78":  "握手",
	"79":  "胜利",
	"89":  "西瓜",
	"96":  "冷汗",
	"97":  "擦汗",
	"98":  "抠鼻",
	"99":  "鼓掌",
	"100": "糗大了",
	"101": "坏笑",
	"102": "左哼哼",
	"103": "右哼哼",
	"104": "哈欠",
	"105": "鄙视",
	"106": "委屈",
	"107": "快哭了",
	"108": "阴险",
	"109": "亲亲",
	"110": "吓",
	"111": "可怜",
	"172": "眨眼睛",
	"173": "泪奔",
	"174": "无奈",
	"175": "卖萌",
	"176": "小纠结",
	"177": "喷血",
	"178": "斜眼笑",
	"179": "doge",
	"180": "惊喜",
	"181": "骚扰",
	"182": "笑哭",
	"183": "我最美",
	"212": "托腮",
	"264": "捂脸",
	"265": "辣眼睛",
	"266": "哦哟",
	"267": "头秃",
	"268": "问号脸",
	"269": "暗中观察",
	"270": "emm",
	"271": "吃瓜",
	"272": "呵呵哒",
	"277": "汪汪",
	"281": "无眼笑",
	"282": "敬礼",
	"284": "面无表情",
	"285": "摸鱼",
	"287": "哦",
	"289": "睁眼",
	"293": "摸锦鲤",
	"294": "期待",
	"295": "拿到红包",
	"297": "拜谢",
	"305": "右亲亲",
	"307": "喵喵",
	"311": "打call",
	"312": "变形",
	"314": "仔细分析",
	"317": "菜汪",
	"318": "崇拜",
	"319": "比心",
	"320": "庆祝",
	"323": "嫌弃",
	"324": "吃糖",
	"325": "惊吓",
	"326": "生气",
}

// QQFaceLabel maps OneBot face IDs to compact Chinese names.
func QQFaceLabel(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "[QQ表情]"
	}
	if name, ok := qqFaceNames[id]; ok {
		return "[" + name + "]"
	}
	return "[QQ表情#" + id + "]"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func truncateStr(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes]) + "…"
}
