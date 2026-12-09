package poster

import (
	"strings"
	"testing"
	"time"

	"snowball/internal/memory"
)

func TestAnalyzeGroupDayAndRenderHTML(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	day := time.Date(2026, 12, 9, 23, 30, 0, 0, loc)

	events := []memory.HistoryEvent{
		{Role: "user", ActorID: "1001", ActorName: "哥哥", Kind: "message", Content: "早上好", Timestamp: time.Date(2026, 12, 9, 9, 10, 0, 0, loc)},
		{Role: "assistant", ActorID: "yuki", ActorName: "Yuki", Kind: "message", Content: "早安呀", Timestamp: time.Date(2026, 12, 9, 9, 11, 0, 0, loc)},
		{Role: "user", ActorID: "1002", ActorName: "阿明", Kind: "message", Content: "看图", MediaJSON: `[{"kind":"image"}]`, Timestamp: time.Date(2026, 12, 9, 21, 5, 0, 0, loc)},
		{Role: "user", ActorID: "1001", ActorName: "哥哥", Kind: "message", Content: "晚上继续写代码", Timestamp: time.Date(2026, 12, 9, 21, 20, 0, 0, loc)},
		{Role: "user", ActorID: "1001", ActorName: "哥哥", Kind: "message", Content: "搞定啦", Timestamp: time.Date(2026, 12, 9, 21, 35, 0, 0, loc)},
		{Role: "user", ActorID: "system", ActorName: "system", Kind: "subscription", Content: "ignored", Timestamp: day},
	}
	diaries := []memory.DiaryEntry{
		{
			ID:        "d1",
			ChatID:    "1057020972",
			Title:     "初雪夜写代码大作战",
			Mood:      "充实微甜",
			People:    []string{"哥哥", "阿明"},
			Content:   "晚上大家一起聊到九点多，哥哥把新功能顺利跑通啦。",
			CreatedTS: float64(day.Unix()),
		},
	}

	rep := AnalyzeGroupDay("1057020972", "测试小窝", "Yuki", events, diaries, day, loc)
	if rep.TotalMessages != 5 {
		t.Fatalf("expected 5 total messages, got %d", rep.TotalMessages)
	}
	if rep.HumanMessages != 4 || rep.YukiMessages != 1 {
		t.Fatalf("unexpected human/yuki split: %d/%d", rep.HumanMessages, rep.YukiMessages)
	}
	if rep.ActiveMembers != 3 {
		t.Fatalf("expected 3 active members, got %d", rep.ActiveMembers)
	}
	if rep.PeakHour != 21 || rep.PeakCount != 3 {
		t.Fatalf("expected peak 21:00 with 3 msgs, got %d (%d)", rep.PeakHour, rep.PeakCount)
	}
	if rep.MediaCount != 1 {
		t.Fatalf("expected 1 media item, got %d", rep.MediaCount)
	}
	if len(rep.TopSpeakers) == 0 || rep.TopSpeakers[0].Name != "哥哥" || rep.TopSpeakers[0].Count != 3 {
		t.Fatalf("unexpected top speakers: %+v", rep.TopSpeakers)
	}

	htmlStr := RenderPosterHTML(RenderInput{
		PersonaName: "Yuki",
		Title:       "雪夜小窝日报",
		Summary:     "今天大家聊得超级开心，尤其是晚上九点那波冲刺！",
		Mood:        "暖乎乎",
		Keywords:    []string{"初雪", "夜谈"},
		Report:      rep,
		GeneratedAt: day,
	})
	for _, want := range []string{`id="yuki-poster"`, "雪夜小窝日报", "24 小时活跃脉搏", "今日活跃榜 Top 5", "哥哥", "21点 · 3条", "# 初雪", "「初雪夜写代码大作战」"} {
		if !strings.Contains(htmlStr, want) {
			t.Errorf("poster HTML missing expected fragment %q", want)
		}
	}
}
