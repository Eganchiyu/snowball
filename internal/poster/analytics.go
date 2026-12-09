package poster

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"snowball/internal/memory"
)

// SpeakerStat summarizes one member's message count and share for the day.
type SpeakerStat struct {
	Name  string
	Count int
	Share float64
}

// DayReport holds pure-Go analytics computed strictly from one group's events and diaries on a single local day.
type DayReport struct {
	GroupID        string
	GroupName      string
	Date           time.Time
	DateStr        string
	TotalMessages  int
	HumanMessages  int
	YukiMessages   int
	ActiveMembers  int
	MediaCount     int
	HourlyCounts   [24]int
	PeakHour       int
	PeakCount      int
	TopSpeakers    []SpeakerStat
	Diaries        []memory.DiaryEntry
	DiaryTitles    []string
	Moods          []string
	People         []string
}

// DayWindow returns [00:00:00, next 00:00:00) in loc for the given local date.
func DayWindow(day time.Time, loc *time.Location) (time.Time, time.Time) {
	if loc == nil {
		loc = time.Local
	}
	t := day.In(loc)
	start := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	return start, start.AddDate(0, 0, 1)
}

// AnalyzeGroupDay computes structured daily analytics from one group's events and diaries.
func AnalyzeGroupDay(groupID, groupName, personaName string, events []memory.HistoryEvent, diaries []memory.DiaryEntry, day time.Time, loc *time.Location) DayReport {
	if loc == nil {
		loc = time.Local
	}
	if strings.TrimSpace(personaName) == "" {
		personaName = "Yuki"
	}
	localDay := day.In(loc)
	rep := DayReport{
		GroupID:   strings.TrimSpace(groupID),
		GroupName: strings.TrimSpace(groupName),
		Date:      localDay,
		DateStr:   localDay.Format("2006-01-02"),
		Diaries:   diaries,
	}

	speakerCounts := make(map[string]int)
	memberSet := make(map[string]bool)

	for _, ev := range events {
		// Skip internal/subscription meta events from chat statistics.
		if ev.Kind == "subscription" || ev.Kind == "wake_due" || ev.Kind == "consolidate" {
			continue
		}
		rep.TotalMessages++
		h := ev.Timestamp.In(loc).Hour()
		if h >= 0 && h < 24 {
			rep.HourlyCounts[h]++
		}

		if ev.MediaJSON != "" && ev.MediaJSON != "[]" {
			var media []map[string]any
			if err := json.Unmarshal([]byte(ev.MediaJSON), &media); err == nil {
				rep.MediaCount += len(media)
			}
		}

		if ev.Role == "assistant" {
			rep.YukiMessages++
			speakerCounts[personaName]++
			memberSet["__yuki__"] = true
			continue
		}

		rep.HumanMessages++
		name := strings.TrimSpace(ev.ActorName)
		if name == "" {
			name = strings.TrimSpace(ev.ActorID)
		}
		if name == "" || name == "system" {
			continue
		}
		memberKey := strings.TrimSpace(ev.ActorID)
		if memberKey == "" {
			memberKey = name
		}
		memberSet[memberKey] = true
		speakerCounts[name]++
	}

	rep.ActiveMembers = len(memberSet)
	for h, c := range rep.HourlyCounts {
		if c > rep.PeakCount {
			rep.PeakCount = c
			rep.PeakHour = h
		}
	}

	// Build Top 5 speakers sorted by count desc, then name asc.
	speakers := make([]SpeakerStat, 0, len(speakerCounts))
	for name, cnt := range speakerCounts {
		share := 0.0
		if rep.TotalMessages > 0 {
			share = float64(cnt) / float64(rep.TotalMessages)
		}
		speakers = append(speakers, SpeakerStat{Name: name, Count: cnt, Share: share})
	}
	sort.Slice(speakers, func(i, j int) bool {
		if speakers[i].Count != speakers[j].Count {
			return speakers[i].Count > speakers[j].Count
		}
		return speakers[i].Name < speakers[j].Name
	})
	if len(speakers) > 5 {
		speakers = speakers[:5]
	}
	rep.TopSpeakers = speakers

	// Collect unique diary titles, moods, and people mentioned.
	seenMood := make(map[string]bool)
	seenPerson := make(map[string]bool)
	for _, d := range diaries {
		if t := strings.TrimSpace(d.Title); t != "" {
			rep.DiaryTitles = append(rep.DiaryTitles, t)
		}
		if m := strings.TrimSpace(d.Mood); m != "" && !seenMood[m] {
			seenMood[m] = true
			rep.Moods = append(rep.Moods, m)
		}
		for _, p := range d.People {
			p = strings.TrimSpace(p)
			if p != "" && !seenPerson[p] {
				seenPerson[p] = true
				rep.People = append(rep.People, p)
			}
		}
	}
	return rep
}

// FormatBriefForPrompt formats a concise summary of today's group analytics and diaries for Yuki's prompt.
func (r DayReport) FormatBriefForPrompt() string {
	var b strings.Builder
	title := r.GroupID
	if r.GroupName != "" {
		title = fmt.Sprintf("%s (%s)", r.GroupName, r.GroupID)
	}
	b.WriteString(fmt.Sprintf("【今日当群数据概览 · %s · 群 %s】\n", r.DateStr, title))
	b.WriteString(fmt.Sprintf("- 今日总消息：%d 条（群友 %d 条，Yuki 参与 %d 条），活跃人数：%d 人，图片/表情互动：%d 次\n",
		r.TotalMessages, r.HumanMessages, r.YukiMessages, r.ActiveMembers, r.MediaCount))
	if r.PeakCount > 0 {
		b.WriteString(fmt.Sprintf("- 最热闹时段：%02d:00–%02d:59（%d 条消息）\n", r.PeakHour, r.PeakHour, r.PeakCount))
	}
	if len(r.TopSpeakers) > 0 {
		parts := make([]string, 0, len(r.TopSpeakers))
		for _, sp := range r.TopSpeakers {
			parts = append(parts, fmt.Sprintf("%s(%d条)", sp.Name, sp.Count))
		}
		b.WriteString("- 今日活跃榜：" + strings.Join(parts, "、") + "\n")
	}
	if len(r.Moods) > 0 {
		b.WriteString("- 今日心情关键词：" + strings.Join(r.Moods, " / ") + "\n")
	}
	if len(r.Diaries) > 0 {
		b.WriteString(fmt.Sprintf("\n【今天本群写下的 %d 则日记】\n", len(r.Diaries)))
		for i, d := range r.Diaries {
			head := fmt.Sprintf("%d. ", i+1)
			if strings.TrimSpace(d.Title) != "" {
				head += fmt.Sprintf("《%s》", strings.TrimSpace(d.Title))
			}
			if strings.TrimSpace(d.Mood) != "" {
				head += fmt.Sprintf(" [%s]", strings.TrimSpace(d.Mood))
			}
			b.WriteString(head + "\n")
			content := strings.TrimSpace(d.Content)
			if rs := []rune(content); len(rs) > 360 {
				content = string(rs[:360]) + "…"
			}
			b.WriteString(content + "\n")
		}
	} else {
		b.WriteString("\n【今日日记】今天本群暂无归档长日记，可结合上面的活跃数据写一段轻松的晚安小记。\n")
	}
	return strings.TrimSpace(b.String())
}
