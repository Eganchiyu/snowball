# Snowball Architecture Guide

This is the short code-navigation guide. The detailed current design specification remains [`docs/architecture.md`](docs/architecture.md); update it when a system contract changes. Operational procedures are in [`docs/operations.md`](docs/operations.md), and cross-session progress is in [`docs/HANDOFF.md`](docs/HANDOFF.md).

## Module Boundaries

| Area | Responsibility |
| --- | --- |
| `cmd/snowball` | CLI commands, dependency wiring, process lifecycle |
| `internal/config` | Config loading, environment expansion, defaults |
| `internal/channel/napcat` | OneBot parsing, media adaptation, QQ delivery and cards |
| `internal/inbound` | Scheduled subscriptions, webhook and external event injection |
| `internal/core` | Event contracts, runtime ordering, rhythm guard, prompt/context, LLM turns, diary, maid contract and soft focus |
| `internal/maid` | Integrated head-maid ("Mio") executor: pure-Go persistent PTY shell, file/search tools, two-layer memory, context briefing, input/base64 guards, ask/steer jobs |
| `internal/tools` | Adapt memory, messaging, web, documents, art and other capabilities into model tools |
| `internal/memory` | Seed Markdown protections, SQLite persistence, vector/FTS retrieval |
| `internal/jargon` | Group jargon matching and background mining |
| `internal/llm` | Provider protocol, failover, streaming and image preprocessing |
| `internal/art`, `internal/poster` | Image generation jobs, diary analytics and rendering |
| `internal/mcp`, `sidecars/` | MCP client and separately hosted external capabilities |

`core` owns domain contracts; channel, inbound and tools adapt external systems around them. `cmd` assembles concrete implementations. Engine model turns are serialized; some background subscription preparation also reads data and archives diaries before event delivery, so not every database write is routed through the runtime loop.

## Main Data Flow

```text
NapCat / webhook / scheduler / CLI
                 -> core.Event -> Runtime debounce and guard
                 -> Engine context assembly -> LLM and tool loop
                 -> Sender / channel adapter -> external service
```

Scheduled work may prepare data before emitting an event. Maid and image jobs run asynchronously and report completion through events/callbacks; their cancellation and shared-state boundaries must remain explicit.

## State Boundaries

- `seed/` contains portable identity and long-lived Markdown. `SOUL.md` is read-only; mutable notes are size-limited and snapshotted.
- `seed/state.db` stores events, diaries, epochs, wakes, jobs, stickers and runtime key/value state.
- `RhythmGuard` holds ephemeral per-channel energy, activity, topic hormone and anti-spam windows.
- Prompt context has a stable channel prefix, frozen epoch history and disposable per-turn tail. Dynamic recall belongs only in the tail.

## Rhythm Mathematics

Snowball uses the active Yuki configuration values (`initial=50`, `max=90`, recovery `0.5/min`, reply cost `6`, activity sensitivity `0.10`, decay `0.70`), not Yuki's schema-only fallback defaults. Its activity decay is continuous in elapsed time, `a *= decay^(minutes/10)`, and therefore agrees with Yuki's discrete heartbeat at each 10-minute boundary while smoothing intermediate intervals.

The desire curve uses the same activity reference (5 of 10), follow/break-out equations, three-peak circadian Gaussian and sigmoid. Topic hormone follows `h' = min(100, 0.60h + 80r)`; its uncapped steady state is `200r`, so values at `r >= 0.5` saturate at 100 under sustained input. The ambient score is `0.4*energy + 0.2*desire + 0.2*hormone + bonuses`. BOT damping is applied to the score-driving desire in Snowball; this corrects the original Yuki implementation's stale local-variable behavior and is not bit-for-bit behavioral parity.

## Change Rules

1. Keep protocol parsing in adapters and domain decisions in `internal/core`.
2. Preserve stable tool registration order and keep dynamic recall/guides out of the static prompt prefix.
3. Persist clean messages and compact summaries, not raw tool output or long temporary guides.
4. Route identity Markdown writes through the snapshot/size guard; never mutate `SOUL.md`.
5. Keep long jobs cancellable and define their completion callback and shared-state access.
6. Add focused tests for formula, state-transition and guardrail changes. Update [`docs/architecture.md`](docs/architecture.md) when a contract changes.
