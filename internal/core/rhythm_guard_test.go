package core

import (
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
		{{Channel: ch, Kind: "message", Content: "哥哥2", Actor: Actor{ID: "m1", IsMaster: true}}},
	}
	merged, kept := CoalesceSameChannelMessages(cur, backlog)
	if len(merged) != 2 || len(kept) != 1 {
		t.Fatalf("expected only same-tier master coalesced, got merged=%d kept=%d", len(merged), len(kept))
	}
}
