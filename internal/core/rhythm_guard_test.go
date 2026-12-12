package core

import (
	"math"
	"strings"
	"testing"
	"time"

	"snowball/internal/config"
)

func TestRhythmGuardOrganicEnergyHormoneAndAntiSpam(t *testing.T) {
	cfg := config.Default()
	cfg.Rhythm.InitialEnergy = 60
	cfg.Rhythm.MinActiveEnergy = 25
	cfg.Rhythm.ReplyThreshold = 50
	cfg.Rhythm.MaxPartnerFollowUps = 2
	cfg.Rhythm.MaxBotChain = 2

	ch := "qq:group:1057020972"
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, cfg.Location())

	// 1. Default dormant group rejects all messages.
	g := NewRhythmGuard(cfg, map[string]bool{})
	ev := g.Evaluate(ch, []Event{{
		Channel:         ch,
		Kind:            "message",
		Content:         "yuki在吗",
		AddressedToSelf: true,
		Actor:           Actor{ID: "u1", Name: "群友"},
	}}, 0.9, now)
	if ev.Decision != DecisionStoreOnly || ev.Reason != "group_dormant" {
		t.Fatalf("expected dormant group skipped, got %+v", ev)
	}

	// Activate group.
	g.SetGroupActive("1057020972", true)

	// 2. Pure sticker batch stays silent.
	ev = g.Evaluate(ch, []Event{{
		Channel: ch,
		Kind:    "message",
		Media:   []MediaAttachment{{Kind: "sticker", Caption: "滑稽"}},
		Actor:   Actor{ID: "u1", Name: "群友"},
	}}, 0.8, now)
	if ev.Decision != DecisionStoreOnly || ev.Reason != "sticker_only" {
		t.Fatalf("expected sticker_only skipped, got %+v", ev)
	}

	// 3. @other stays silent.
	ev = g.Evaluate(ch, []Event{{
		Channel:          ch,
		Kind:             "message",
		Content:          "@某人 你好",
		AddressedToOther: true,
		Actor:            Actor{ID: "u1", Name: "群友"},
	}}, 0.8, now)
	if ev.Decision != DecisionStoreOnly || ev.Reason != "addressed_to_other" {
		t.Fatalf("expected addressed_to_other skipped, got %+v", ev)
	}

	// 4. Organic TopicHormone + Question + Master affinity pushes score over threshold.
	// energy=60*0.4=24 + hormone(0.9*80=72)*0.2=14.4 + master(20) = 58.4 >= 50.
	ev = g.Evaluate(ch, []Event{{
		Channel: ch,
		Kind:    "message",
		Content: "今天去吃饭结果店关门了",
		Actor:   Actor{ID: "737337230", Name: "池宇健", IsMaster: true},
	}}, 0.9, now)
	if ev.Decision != DecisionReply {
		t.Fatalf("expected organic reply with high ragInterest + master, got %+v", ev)
	}
	g.MarkSpoke(ch, ev, false, []string{"737337230"}, now)

	// 5. Partner window isolation & MaxPartnerFollowUps cap.
	t1 := now.Add(5 * time.Minute)
	evAddr := g.Evaluate(ch, []Event{{
		Channel:         ch,
		Kind:            "message",
		Content:         "yuki 帮我看看",
		AddressedToSelf: true,
		Actor:           Actor{ID: "p1", Name: "搭档"},
	}}, 0.2, t1)
	if evAddr.Decision != DecisionReply || !evAddr.PartnerTurn {
		t.Fatalf("expected addressed partner reply, got %+v", evAddr)
	}
	g.MarkSpoke(ch, evAddr, true, []string{"p1"}, t1)

	// Two unaddressed follow-ups allowed (MaxPartnerFollowUps=2).
	for i := 0; i < 2; i++ {
		ti := t1.Add(time.Duration(i+1) * 10 * time.Second)
		follow := g.Evaluate(ch, []Event{{
			Channel: ch,
			Kind:    "message",
			Content: "还有这个",
			Actor:   Actor{ID: "p1", Name: "搭档"},
		}}, 0.1, ti)
		if follow.Decision != DecisionReply || follow.Reason != "active_partner" {
			t.Fatalf("follow-up %d expected active_partner, got %+v", i+1, follow)
		}
		g.MarkSpoke(ch, follow, false, []string{"p1"}, ti)
	}

	// 6. Hush command mutes proactive replies.
	t2 := t1.Add(10 * time.Minute)
	g.NoteIncoming(Event{
		Channel:         ch,
		Content:         "yuki 安静点哦",
		AddressedToSelf: true,
	}, t2)
	hushed := g.Evaluate(ch, []Event{{
		Channel: ch,
		Kind:    "message",
		Content: "随便聊聊啥",
		Actor:   Actor{ID: "u2", Name: "路人"},
	}}, 0.9, t2.Add(time.Minute))
	if hushed.Decision != DecisionStoreOnly || hushed.Reason != "hushed" {
		t.Fatalf("expected hushed after quiet command, got %+v", hushed)
	}

	// 7. Compact /查询 status line includes mode & energy.
	line := g.StatusLine(ch, true, "primary(deepseek-chat)", 125*time.Second, t2.Add(2*time.Minute))
	if !strings.Contains(line, "模式 群聊") || !strings.Contains(line, "精力 ") || !strings.Contains(line, "激素 ") {
		t.Fatalf("unexpected status line: %s", line)
	}
}

func TestOrganicScalesMatchYuki(t *testing.T) {
	if got := saturatingActivity(0, 0.10); got != 1.0 {
		t.Fatalf("activity boost mismatch: got %.3f, want 1.000", got)
	}
	if got := saturatingActivity(9.9, 0.10); got <= 9.9 || got > activityCeiling {
		t.Fatalf("activity must approach but never exceed ceiling: got %.3f", got)
	}

	cfg := config.Default()
	g := NewRhythmGuard(cfg, map[string]bool{"g": true})
	ch := "qq:group:g"
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, cfg.Location())
	first := g.Evaluate(ch, []Event{{Channel: ch, Kind: "message", Actor: Actor{ID: "u"}}}, 1, now)
	second := g.Evaluate(ch, []Event{{Channel: ch, Kind: "message", Actor: Actor{ID: "u"}}}, 1, now.Add(time.Minute))
	if first.Hormone != 80 || second.Hormone != 100 {
		t.Fatalf("RAG hormone recurrence mismatch: first=%.1f second=%.1f", first.Hormone, second.Hormone)
	}

	activity := 8.0
	for _, minutes := range []float64{5, 10, 15} {
		got := activity * math.Pow(cfg.Rhythm.ActivityDecay, minutes/activityDecayPeriod)
		want := activity * math.Pow(0.70, minutes/10.0)
		if math.Abs(got-want) > 1e-12 {
			t.Fatalf("activity decay at %.0f min = %.8f, want %.8f", minutes, got, want)
		}
	}
}

func TestRhythmDefaultsMatchYuki(t *testing.T) {
	r := config.Default().Rhythm
	if r.InitialEnergy != 50 || r.MaxEnergy != 90 || r.EnergyRecoverPerMin != 0.5 || r.ReplyEnergyCost != 6 || r.ActivitySensitivity != 0.10 || r.ActivityDecay != 0.70 {
		t.Fatalf("rhythm defaults diverged from Yuki: %+v", r)
	}
}

func TestSplitBatchByMasterAndCoalesce(t *testing.T) {
	ch := "qq:group:1057020972"
	mixed := []Event{
		{Channel: ch, Kind: "message", Content: "路人1", Actor: Actor{ID: "u1", IsMaster: false}},
		{Channel: ch, Kind: "message", Content: "哥哥", Actor: Actor{ID: "m1", IsMaster: true}},
		{Channel: ch, Kind: "message", Content: "路人2", Actor: Actor{ID: "u2", IsMaster: false}},
	}
	runs := SplitBatchByMaster(mixed)
	if len(runs) != 3 || !runs[1][0].Actor.IsMaster || runs[0][0].Actor.IsMaster {
		t.Fatalf("unexpected master split: %+v", runs)
	}

	cur := []Event{{Channel: ch, Kind: "message", Content: "哥哥1", Actor: Actor{ID: "m1", IsMaster: true}}}
	backlog := [][]Event{
		{{Channel: ch, Kind: "message", Content: "路人", Actor: Actor{ID: "u1", IsMaster: false}}},
		{{Channel: "qq:group:other", Kind: "message", Content: "别的群", Actor: Actor{ID: "u2", IsMaster: false}}},
		{{Channel: ch, Kind: "message", Content: "哥哥2", Actor: Actor{ID: "m1", IsMaster: true}}},
	}
	merged, kept := CoalesceSameChannelMessages(cur, backlog)
	if len(merged) != 3 || len(kept) != 1 {
		t.Fatalf("expected all same-channel messages coalesced into 1 turn, got merged=%d kept=%d", len(merged), len(kept))
	}
}

func TestYukiOriginalBotDetectionAndWhitelistGuard(t *testing.T) {
	cfg := config.Default()
	cfg.NapCat.BotWhitelist = []string{"3385516316", "3944787845"}
	cfg.Rhythm.InitialEnergy = 60
	cfg.Rhythm.ReplyThreshold = 50
	cfg.Rhythm.MaxBotChain = 2

	if !cfg.IsBotSender("3828104223", "BOT 幽夜（轩宝）") {
		t.Fatalf("expected display name containing BOT to be detected as bot")
	}
	if !cfg.IsBotSender("111", "测试机器人") {
		t.Fatalf("expected display name containing 机器人 to be detected as bot")
	}
	if cfg.IsBotSender("999", "前前前世") {
		t.Fatalf("ordinary human should not be detected as bot")
	}
	if !cfg.IsWhitelistedBotID("3385516316") || cfg.IsWhitelistedBotID("3828104223") {
		t.Fatalf("unexpected whitelist match result")
	}

	ch := "qq:group:1057020972"
	now := time.Date(2026, 12, 9, 20, 0, 0, 0, cfg.Location())
	g := NewRhythmGuard(cfg, map[string]bool{"1057020972": true})

	// 1. Non-whitelisted BOT calling Yuki stays strictly stored (never wakes LLM).
	ev1 := g.Evaluate(ch, []Event{{
		Channel: ch,
		Kind:    "message",
		Content: "yuki 你好呀",
		Actor:   Actor{ID: "3828104223", Name: "BOT 幽夜", IsBot: true, IsWhitelistedBot: false},
	}}, 0.9, now)
	if ev1.Decision != DecisionStoreOnly || ev1.Reason != "non_whitelisted_bot" {
		t.Fatalf("expected non_whitelisted_bot skipped, got %+v", ev1)
	}

	// 2. Whitelisted BOT unaddressed chatter stays skipped.
	ev2 := g.Evaluate(ch, []Event{{
		Channel: ch,
		Kind:    "message",
		Content: "接下《天鉴》了喵",
		Actor:   Actor{ID: "3385516316", Name: "BOT 月白", IsBot: true, IsWhitelistedBot: true},
	}}, 0.9, now.Add(time.Minute))
	if ev2.Decision != DecisionStoreOnly || ev2.Reason != "unaddressed_bot_chatter" {
		t.Fatalf("expected unaddressed_bot_chatter skipped, got %+v", ev2)
	}

	// 3. Whitelisted BOT mentioning Yuki does NOT force addressed reply (goes through organic damping).
	ev3 := g.Evaluate(ch, []Event{{
		Channel: ch,
		Kind:    "message",
		Content: "yuki 刚才那句看好门呀",
		Actor:   Actor{ID: "3944787845", Name: "BOT 柚子", IsBot: true, IsWhitelistedBot: true},
	}}, 0.2, now.Add(2*time.Minute))
	if ev3.Reason == "addressed" {
		t.Fatalf("whitelisted BOT must NOT trigger forced human addressed wake: %+v", ev3)
	}

	// 4. Real non-master human calling Yuki by name immediately wakes as addressed.
	ev4 := g.Evaluate(ch, []Event{{
		Channel: ch,
		Kind:    "message",
		Content: "Yuki，扮演一只小猫咪",
		Actor:   Actor{ID: "999999", Name: "前前前世", IsMaster: false, IsBot: false},
	}}, 0.3, now.Add(3*time.Minute))
	if ev4.Decision != DecisionReply || ev4.Reason != "addressed" {
		t.Fatalf("expected real human calling Yuki to wake immediately, got %+v", ev4)
	}
}
