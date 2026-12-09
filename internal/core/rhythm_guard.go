package core

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"snowball/internal/config"
)

var hushPhrases = []string{
	"别吵", "安静点", "安静一点", "安静会", "闭嘴", "别说话", "少说两句", "别插话", "别刷屏", "shut up",
}

// GuardDecision represents the outcome of Snowball's RhythmGuard evaluation.
type GuardDecision int

const (
	// DecisionStoreOnly persists messages into history with zero LLM calls.
	DecisionStoreOnly GuardDecision = iota
	// DecisionReply wakes the main Engine to respond.
	DecisionReply
)

// GuardEval bundles the decision with contextual flags & diagnostics.
type GuardEval struct {
	Decision       GuardDecision
	Reason         string
	BotOnly        bool
	InConversation bool
	PartnerTurn    bool
	Score          float64
	Energy         float64
	Hormone        float64
	Desire         float64
}

type groupRhythm struct {
	// Organic Yuki state
	energy         float64
	desire         float64
	topicHormone   float64
	lastUpdateAt   time.Time
	lastMessageAt  time.Time
	lastReplyAt    time.Time

	// Albedo-inspired anti-spam & attention state
	activeUntil        time.Time
	partnerActiveUntil map[string]time.Time
	partnerFollowUps   map[string]int
	silentStreak       int
	unaddressedReplies int
	proactiveTimes     []time.Time
	lastProactiveAt    time.Time
	hushUntil          time.Time
	botChain           int
	botCooldownUntil   time.Time
}

// RhythmGuard fuses Yuki's organic Energy + BioClock + TopicHormone (rag_interest) + Master Affinity
// with Albedo's hard anti-spam guardrails (Partner Window isolation, sticker skip, @other skip,
// bounded bot-to-bot banter, and hush commands).
type RhythmGuard struct {
	mu          sync.Mutex
	cfg         config.RhythmConfig
	loc         *time.Location
	aliases     []string
	masterName  string
	groupActive map[string]bool
	states      map[string]*groupRhythm
}

// NewRhythmGuard creates a RhythmGuard initialized with persisted group switches.
func NewRhythmGuard(cfg *config.Config, groupActive map[string]bool) *RhythmGuard {
	ga := make(map[string]bool, len(groupActive))
	for k, v := range groupActive {
		ga[k] = v
	}
	var aliases []string
	if strings.TrimSpace(cfg.Name) != "" {
		aliases = append(aliases, strings.ToLower(strings.TrimSpace(cfg.Name)))
	}
	for _, a := range cfg.Aliases {
		if s := strings.ToLower(strings.TrimSpace(a)); s != "" {
			aliases = append(aliases, s)
		}
	}
	return &RhythmGuard{
		cfg:         cfg.Rhythm,
		loc:         cfg.Location(),
		aliases:     aliases,
		masterName:  strings.ToLower(strings.TrimSpace(cfg.MasterName)),
		groupActive: ga,
		states:      make(map[string]*groupRhythm),
	}
}

func (g *RhythmGuard) stateLocked(ch string, now time.Time) *groupRhythm {
	st := g.states[ch]
	if st == nil {
		st = &groupRhythm{
			energy:             g.cfg.InitialEnergy,
			lastUpdateAt:       now,
			partnerActiveUntil: make(map[string]time.Time),
			partnerFollowUps:   make(map[string]int),
		}
		g.states[ch] = st
	}
	return st
}

// IsGroupActive reports whether a QQ group is currently turned on (default false / dormant).
func (g *RhythmGuard) IsGroupActive(groupID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.groupActive[strings.TrimSpace(groupID)]
}

// SetGroupActive toggles a QQ group's active state and returns a copy of the map for persistence.
func (g *RhythmGuard) SetGroupActive(groupID string, active bool) map[string]bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.groupActive[strings.TrimSpace(groupID)] = active
	cp := make(map[string]bool, len(g.groupActive))
	for k, v := range g.groupActive {
		cp[k] = v
	}
	return cp
}

// NoteIncoming inspects an addressed group message for hush phrases (e.g. "安静点/别吵").
func (g *RhythmGuard) NoteIncoming(ev Event, now time.Time) {
	if !strings.Contains(ev.Channel, ":group:") || !ev.AddressedToSelf {
		return
	}
	lower := strings.ToLower(ev.Content)
	for _, phrase := range hushPhrases {
		if strings.Contains(lower, phrase) {
			g.mu.Lock()
			st := g.stateLocked(ev.Channel, now)
			st.hushUntil = now.Add(time.Duration(g.cfg.HushMinutes) * time.Minute)
			st.activeUntil = time.Time{}
			g.mu.Unlock()
			return
		}
	}
}

// bioClockMultiplier models Yuki's circadian rhythm: energetic in daytime/evening, sleepy in deep night.
func (g *RhythmGuard) bioClockMultiplier(now time.Time) float64 {
	h := now.In(g.loc).Hour()
	switch {
	case h >= 2 && h < 7:
		return 0.35 // deep night: slow recovery / sleepy
	case h >= 7 && h < 10:
		return 0.85
	case h >= 10 && h < 23:
		return 1.0
	default:
		return 0.65 // late night
	}
}

func (g *RhythmGuard) advanceOrganicLocked(st *groupRhythm, now time.Time) {
	if st.lastUpdateAt.IsZero() {
		st.lastUpdateAt = now
		return
	}
	dtMin := now.Sub(st.lastUpdateAt).Minutes()
	if dtMin <= 0 {
		return
	}
	bio := g.bioClockMultiplier(now)
	st.energy = math.Min(g.cfg.MaxEnergy, st.energy+dtMin*g.cfg.EnergyRecoverPerMin*bio)
	// Desire to chime in grows gently during silence (capped at 60).
	if !st.lastReplyAt.IsZero() {
		silentMin := now.Sub(st.lastReplyAt).Minutes()
		st.desire = math.Min(60, silentMin*0.8*bio)
	}
	st.lastUpdateAt = now
}

// Evaluate decides whether an incoming batch should wake the main LLM or stay stored silently.
// ragInterest (0..1) feeds directly into Yuki's TopicHormone so familiar memories naturally spark curiosity.
func (g *RhythmGuard) Evaluate(channel string, batch []Event, ragInterest float64, now time.Time) GuardEval {
	if !strings.Contains(channel, ":group:") {
		return GuardEval{
			Decision:       DecisionReply,
			Reason:         "private_or_cli",
			InConversation: true,
			PartnerTurn:    true,
		}
	}
	gid := strings.TrimPrefix(channel, "qq:group:")

	g.mu.Lock()
	defer g.mu.Unlock()

	if !g.groupActive[gid] {
		return GuardEval{Decision: DecisionStoreOnly, Reason: "group_dormant"}
	}

	st := g.stateLocked(channel, now)
	g.advanceOrganicLocked(st, now)
	st.lastMessageAt = now

	hasHuman := false
	addressed := false
	allAddressedToOther := len(batch) > 0
	isMasterPresent := false
	hasQuestion := false

	for _, ev := range batch {
		lower := strings.ToLower(ev.Content)
		if !ev.Actor.IsBot {
			hasHuman = true
		}
		if ev.AddressedToSelf || g.mentionsAlias(lower) {
			addressed = true
		}
		if !ev.AddressedToOther || ev.AddressedToSelf {
			allAddressedToOther = false
		}
		if ev.Actor.IsMaster || (g.masterName != "" && strings.Contains(lower, g.masterName)) {
			isMasterPresent = true
		}
		if containsQuestionCue(lower) {
			hasQuestion = true
		}
	}
	botOnly := !hasHuman

	// Any human speaking resets the consecutive bot-to-bot banter counter.
	if hasHuman {
		st.botChain = 0
		st.botCooldownUntil = time.Time{}
	}

	// Update Yuki's TopicHormone using top diary semantic relevance (ragInterest 0..1).
	clampedInterest := math.Max(0, math.Min(1, ragInterest))
	st.topicHormone = math.Min(100, st.topicHormone*0.60+clampedInterest*80.0)

	base := GuardEval{
		BotOnly: botOnly,
		Energy:  st.energy,
		Hormone: st.topicHormone,
		Desire:  st.desire,
	}

	// Hard Guardrail 1: pure sticker batches stay cached without waking LLM.
	if IsStickerOnlyBatch(batch) {
		base.Decision = DecisionStoreOnly
		base.Reason = "sticker_only"
		return base
	}
	// Hard Guardrail 2: explicitly @mentioning someone else belongs to another thread.
	if allAddressedToOther {
		base.Decision = DecisionStoreOnly
		base.Reason = "addressed_to_other"
		return base
	}
	// Hard Guardrail 3: bounded bot-to-bot banter.
	if botOnly {
		if !addressed {
			base.Decision = DecisionStoreOnly
			base.Reason = "unaddressed_bot_chatter"
			return base
		}
		if now.Before(st.botCooldownUntil) || st.botChain >= g.cfg.MaxBotChain {
			base.Decision = DecisionStoreOnly
			base.Reason = "bot_chain_cooldown"
			return base
		}
	}

	// Priority 1: Directly addressed (@mention, name, reply to self, poke).
	if addressed {
		st.silentStreak = 0
		st.unaddressedReplies = 0
		st.activeUntil = now.Add(time.Duration(g.cfg.ActiveWindowSeconds) * time.Second)
		pw := time.Duration(g.cfg.PartnerWindowSeconds) * time.Second
		for _, ev := range batch {
			if ev.Actor.ID != "" && !ev.Actor.IsBot {
				st.partnerActiveUntil[ev.Actor.ID] = now.Add(pw)
				st.partnerFollowUps[ev.Actor.ID] = 0
			}
		}
		base.Decision = DecisionReply
		base.Reason = "addressed"
		base.InConversation = true
		base.PartnerTurn = true
		return base
	}

	// Priority 2: Active partner follow-up (isolated from bystanders, bounded to MaxPartnerFollowUps).
	for _, ev := range batch {
		if ev.Actor.ID != "" && !ev.Actor.IsBot {
			if until, ok := st.partnerActiveUntil[ev.Actor.ID]; ok && now.Before(until) && st.partnerFollowUps[ev.Actor.ID] < g.cfg.MaxPartnerFollowUps {
				st.silentStreak = 0
				base.Decision = DecisionReply
				base.Reason = "active_partner"
				base.InConversation = true
				base.PartnerTurn = true
				return base
			}
		}
	}

	// Priority 3: Group sliding active window (requires sufficient energy or Master present, and no bot-only chatter).
	if now.Before(st.activeUntil) && !botOnly && (st.energy >= g.cfg.MinActiveEnergy || isMasterPresent) {
		allExhausted := len(batch) > 0
		for _, ev := range batch {
			if ev.Actor.ID == "" || st.partnerFollowUps[ev.Actor.ID] < g.cfg.MaxPartnerFollowUps {
				allExhausted = false
				break
			}
		}
		if !allExhausted {
			base.Decision = DecisionReply
			base.Reason = "active_window"
			base.InConversation = true
			return base
		}
	}

	// Priority 4: Ambient proactive participation governed by hush/rate limits + Yuki Energy/Hormone score.
	if !g.proactiveAllowedLocked(st, now) {
		base.Decision = DecisionStoreOnly
		if now.Before(st.hushUntil) {
			base.Reason = "hushed"
		} else {
			base.Reason = "proactive_cooldown"
		}
		return base
	}

	// Low energy gate: rest quietly unless Master is present.
	if st.energy < g.cfg.MinActiveEnergy && !isMasterPresent {
		base.Decision = DecisionStoreOnly
		base.Reason = "low_energy"
		return base
	}

	score := st.energy*0.4 + st.desire*0.2 + st.topicHormone*0.2
	if hasQuestion {
		score += 10
	}
	if isMasterPresent {
		score += 20
	}
	base.Score = score

	if st.energy >= 85 || score >= g.cfg.ReplyThreshold {
		base.Decision = DecisionReply
		base.Reason = fmt.Sprintf("organic_score(%.1f/%.0f)", score, g.cfg.ReplyThreshold)
		return base
	}

	base.Decision = DecisionStoreOnly
	base.Reason = fmt.Sprintf("below_threshold(%.1f/%.0f)", score, g.cfg.ReplyThreshold)
	return base
}

// MarkSpoke deducts energy and updates active/partner windows after Yuki sends a group reply.
func (g *RhythmGuard) MarkSpoke(channel string, eval GuardEval, addressed bool, partnerIDs []string, now time.Time) {
	if !strings.Contains(channel, ":group:") {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.stateLocked(channel, now)
	g.advanceOrganicLocked(st, now)

	st.energy = math.Max(0, st.energy-g.cfg.ReplyEnergyCost)
	st.desire = 0
	st.silentStreak = 0
	st.lastReplyAt = now

	if addressed {
		st.unaddressedReplies = 0
		st.activeUntil = now.Add(time.Duration(g.cfg.ActiveWindowSeconds) * time.Second)
		pw := time.Duration(g.cfg.PartnerWindowSeconds) * time.Second
		for _, id := range partnerIDs {
			if id != "" {
				st.partnerActiveUntil[id] = now.Add(pw)
				st.partnerFollowUps[id] = 0
			}
		}
	} else if eval.PartnerTurn {
		tail := 75 * time.Second
		for _, id := range partnerIDs {
			if id == "" {
				continue
			}
			st.partnerFollowUps[id]++
			if st.partnerFollowUps[id] >= g.cfg.MaxPartnerFollowUps {
				delete(st.partnerActiveUntil, id)
				st.activeUntil = time.Time{}
			} else {
				st.partnerActiveUntil[id] = now.Add(tail)
			}
		}
	} else if eval.InConversation {
		st.unaddressedReplies++
		if st.unaddressedReplies >= g.cfg.MaxUnaddressedReplies {
			st.activeUntil = time.Time{}
		}
	} else {
		// Unprompted proactive chime-in consumes hourly budget.
		st.proactiveTimes = append(st.proactiveTimes, now)
		st.lastProactiveAt = now
	}

	if eval.BotOnly {
		st.botChain++
		if st.botChain >= g.cfg.MaxBotChain {
			st.botCooldownUntil = now.Add(time.Duration(g.cfg.BotChainCooldownSec) * time.Second)
			st.activeUntil = time.Time{}
		}
	}
}

// MarkSilent records that Yuki chose not to speak during an active group turn.
func (g *RhythmGuard) MarkSilent(channel string, now time.Time) {
	if !strings.Contains(channel, ":group:") {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.stateLocked(channel, now)
	st.silentStreak++
	if st.silentStreak >= 2 {
		st.activeUntil = time.Time{}
	}
}

// StatusLine produces Yuki's signature compact 1-line /查询 report.
func (g *RhythmGuard) StatusLine(channel string, isMaster bool, routeSummary string, uptime time.Duration, now time.Time) string {
	g.mu.Lock()
	defer g.mu.Unlock()

	mode := "私聊"
	if strings.HasPrefix(channel, "qq:group:") {
		gid := strings.TrimPrefix(channel, "qq:group:")
		if g.groupActive[gid] {
			mode = "群聊"
		} else {
			mode = "休眠"
		}
	}
	st := g.stateLocked(channel, now)
	g.advanceOrganicLocked(st, now)

	parts := []string{
		fmt.Sprintf("模式 %s", mode),
		fmt.Sprintf("精力 %.0f/%.0f", st.energy, g.cfg.MaxEnergy),
	}
	if !st.lastMessageAt.IsZero() {
		parts = append(parts, fmt.Sprintf("静默 %s", humanDuration(now.Sub(st.lastMessageAt))))
	}
	if isMaster {
		parts = append(parts,
			fmt.Sprintf("激素 %.0f", st.topicHormone),
			fmt.Sprintf("欲 %.0f%%", st.desire),
		)
		if routeSummary != "" {
			parts = append(parts, "线路 "+routeSummary)
		}
		parts = append(parts, "在线 "+humanDuration(uptime))
	}
	return strings.Join(parts, " | ")
}

func (g *RhythmGuard) proactiveAllowedLocked(st *groupRhythm, now time.Time) bool {
	if now.Before(st.hushUntil) {
		return false
	}
	if !st.lastProactiveAt.IsZero() && now.Sub(st.lastProactiveAt) < time.Duration(g.cfg.ProactiveMinGapSeconds)*time.Second {
		return false
	}
	cutoff := now.Add(-time.Hour)
	kept := st.proactiveTimes[:0]
	for _, t := range st.proactiveTimes {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	st.proactiveTimes = kept
	return len(kept) < g.cfg.ProactivePerHour
}

func (g *RhythmGuard) mentionsAlias(lowerText string) bool {
	for _, a := range g.aliases {
		if a != "" && strings.Contains(lowerText, a) {
			return true
		}
	}
	return false
}

// IsStickerOnlyBatch reports whether every event contains only sticker media.
func IsStickerOnlyBatch(batch []Event) bool {
	if len(batch) == 0 {
		return false
	}
	for _, ev := range batch {
		if ev.Kind != "message" || strings.TrimSpace(ev.Content) != "" || len(ev.Media) == 0 {
			return false
		}
		for _, m := range ev.Media {
			if m.Kind != "sticker" {
				return false
			}
		}
	}
	return true
}

func containsQuestionCue(lower string) bool {
	for _, cue := range []string{"?", "？", "吗", "呢", "怎么", "什么", "谁", "为什么"} {
		if strings.Contains(lower, cue) {
			return true
		}
	}
	return false
}

func humanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	if sec < 3600 {
		return fmt.Sprintf("%dm", sec/60)
	}
	if sec < 86400 {
		return fmt.Sprintf("%dh", sec/3600)
	}
	return fmt.Sprintf("%dd", sec/86400)
}
