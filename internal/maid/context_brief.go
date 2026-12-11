package maid

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"snowball/internal/core"
	"snowball/internal/memory"
)

var imgTagExtractRe = regexp.MustCompile(`\[img:\d{1,3}\]`)

// ContextBrief holds the automatically assembled situational context passed to Mio
// on turn 1 so she immediately understands Yuki's colloquial delegation without drift.
type ContextBrief struct {
	Text       string
	ImagePaths []string
}

// BuildContextBrief captures recent channel dialogue, referenced images, Yuki's channel/master
// archives, Top-3 recalled diaries, and matching Layer-2 project memory in ~40ms.
func BuildContextBrief(
	ctx context.Context,
	eng *core.Engine,
	memStore *MemoryStore,
	req core.MaidRequest,
	jobDir string,
	workDir string,
	maxImages int,
) ContextBrief {
	loc := eng.Config.Location()
	var b strings.Builder

	b.WriteString(fmt.Sprintf("【任务简报 | 时间：%s | 来源频道：%s】\n", time.Now().In(loc).Format("2006-01-02 15:04 Mon"), req.Channel))
	b.WriteString(fmt.Sprintf("- 发起者上下文：%s (is_master=%v)\n", displayActor(req.ActorName, req.ActorID), req.IsMaster))
	b.WriteString(fmt.Sprintf("- 默认工作目录：%s\n", workDir))
	b.WriteString(fmt.Sprintf("- 本单产物目录（托盘/临时文件/日志建议放这里）：%s\n", jobDir))

	b.WriteString("\n## 小姐（Yuki）的吩咐\n")
	b.WriteString(strings.TrimSpace(req.Goal) + "\n")
	if strings.TrimSpace(req.Context) != "" {
		b.WriteString("\n### 小姐补充说明\n")
		b.WriteString(strings.TrimSpace(req.Context) + "\n")
	}
	if len(req.RecentNotes) > 0 {
		b.WriteString("\n### 小姐刚做过的动作\n")
		for _, n := range req.RecentNotes {
			b.WriteString("- " + strings.TrimSpace(n) + "\n")
		}
	}

	// 1. Project / Workspace Memory (Layer 2)
	if memStore != nil {
		if projContent, projPath, projLabel := memStore.ReadProjectMemory(workDir); projContent != "" {
			b.WriteString(fmt.Sprintf("\n## 当前工作区项目记忆（%s | %s）\n%s\n", projLabel, projPath, projContent))
		}
	}

	// 2. Recent channel transcript so Mio understands pronouns ("刚才那个东西/报错/链接/图片").
	seenImgs := make(map[string]bool)
	var imgs []string
	addImage := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seenImgs[p] {
			return
		}
		if st, err := os.Stat(p); err != nil || st.IsDir() || st.Size() <= 0 {
			return
		}
		seenImgs[p] = true
		imgs = append(imgs, p)
	}
	for _, p := range req.RecentImages {
		addImage(p)
	}
	// Attach images explicitly referenced by [img:XXX] in Yuki's goal or context.
	if eng.Images != nil {
		for _, tag := range imgTagExtractRe.FindAllString(req.Goal+" "+req.Context, 4) {
			if p, ok := eng.Images.Resolve(tag); ok {
				addImage(p)
			}
		}
	}

	if eng.Store != nil && req.Channel != "" {
		hist, err := eng.Store.RecentChannelEvents(req.Channel, 18)
		if err == nil && len(hist) > 0 {
			b.WriteString("\n## 当前频道近期对话现场（供精准理解语境，切勿外传）\n")
			for _, h := range hist {
				ts := h.Timestamp.In(loc).Format("01-02 15:04")
				who := h.ActorName
				if who == "" {
					who = h.ActorID
				}
				if h.Role == "assistant" {
					who = eng.Config.Name + "(小姐)"
				} else if eng.Config.IsMasterID(h.ActorID) {
					who += "(主人)"
				}
				line := strings.TrimSpace(h.Content)
				line, _ = SanitizeText(line)
				if rs := []rune(line); len(rs) > 400 {
					line = string(rs[:400]) + "…"
				}
				// Resolve [img:XXX] paths in text for Mio's reference without auto-attaching unrelated past photos.
				if eng.Images != nil {
					for _, tag := range imgTagExtractRe.FindAllString(line, 4) {
						if p, ok := eng.Images.Resolve(tag); ok {
							line += fmt.Sprintf(" (%s=%s)", tag, p)
						}
					}
				}
				// Also inspect persisted media_json for downloaded local images/files.
				if h.MediaJSON != "" && h.MediaJSON != "[]" {
					var medias []core.MediaAttachment
					if jerr := json.Unmarshal([]byte(h.MediaJSON), &medias); jerr == nil {
						for _, m := range medias {
							switch m.Kind {
							case "image":
								if m.Path != "" {
									tag := ""
									if eng.Images != nil {
										tag = eng.Images.Tag(m.Path)
									}
									line += fmt.Sprintf(" [本地图:%s %s]", tag, m.Path)
								}
							case "file":
								if m.Name != "" || m.FileID != "" {
									line += fmt.Sprintf(" [群文件:%s file_id=%s]", m.Name, m.FileID)
								}
							}
						}
					}
				}
				b.WriteString(fmt.Sprintf("[%s] %s: %s\n", ts, who, line))
			}
		}
	}

	// 3. Yuki's relevant Seed archives (channel group doc / master doc / ongoing).
	if eng.Seed != nil {
		var seedBits []string
		if strings.HasPrefix(req.Channel, "qq:group:") {
			gid := strings.TrimPrefix(req.Channel, "qq:group:")
			if gdoc := eng.Seed.ReadGroupMemory(gid); gdoc != "" {
				seedBits = append(seedBits, "### 本群档案\n"+gdoc)
			}
		}
		if masterDoc := eng.Seed.ReadPersonMemory("master"); masterDoc != "" {
			seedBits = append(seedBits, "### 主人档案\n"+masterDoc)
		}
		if ongoing := eng.Seed.ReadOngoing(); ongoing != "" {
			seedBits = append(seedBits, "### 小姐近期挂念 (ongoing.md)\n"+ongoing)
		}
		if len(seedBits) > 0 {
			b.WriteString("\n## 小姐记忆柜摘要（只读参考）\n")
			b.WriteString(strings.Join(seedBits, "\n\n") + "\n")
		}
	}

	// 4. Fast local dual-pool diary recall (Top-3, ~40ms, 0 LLM cost).
	if eng.Store != nil && strings.TrimSpace(req.Goal) != "" {
		chatID := req.Channel
		if strings.HasPrefix(chatID, "qq:group:") {
			chatID = strings.TrimPrefix(chatID, "qq:group:")
		}
		hits, err := eng.Store.SearchDiaries(ctx, req.Goal, memory.SearchOptions{
			ChatID: chatID,
			Limit:  3,
			Now:    time.Now(),
		})
		if err == nil && len(hits) > 0 {
			b.WriteString("\n## 相关往事参考（只读）\n")
			for _, h := range hits {
				title := strings.TrimSpace(h.Entry.Title)
				body := strings.ReplaceAll(strings.TrimSpace(h.Entry.Content), "\n", " ")
				if rs := []rune(body); len(rs) > 220 {
					body = string(rs[:220]) + "…"
				}
				if title != "" {
					b.WriteString(fmt.Sprintf("- 《%s》%s\n", title, body))
				} else {
					b.WriteString(fmt.Sprintf("- %s\n", body))
				}
			}
		}
	}

	// Keep only the latest maxImages images so initial turn stays lean & safe.
	if maxImages <= 0 {
		maxImages = defaultMaxVisionImages
	}
	if len(imgs) > maxImages {
		imgs = imgs[len(imgs)-maxImages:]
	}
	if len(imgs) > 0 {
		b.WriteString("\n## 现场关联图片路径\n")
		for _, p := range imgs {
			tag := ""
			if eng.Images != nil {
				tag = eng.Images.Tag(p)
			}
			b.WriteString(fmt.Sprintf("- %s %s\n", tag, p))
		}
	}

	return ContextBrief{
		Text:       b.String(),
		ImagePaths: imgs,
	}
}

func displayActor(name, id string) string {
	n := strings.TrimSpace(name)
	i := strings.TrimSpace(id)
	if n != "" && i != "" && n != i {
		return fmt.Sprintf("%s (%s)", n, i)
	}
	if n != "" {
		return n
	}
	if i != "" {
		return i
	}
	return "unknown"
}
