# Snowball 架构设计文档（Yuki v2 Clean-Room Go 重构）

> **核心宣言**：连续独一的第一人称记忆即个体。只要便携目录 `seed/` 不丢失，Yuki 就能以极简的 Go 心脏继续活下去。

---

## 1. 设计目标与非等价取舍

Snowball 是面向 Yuki 的 **非等价 Clean-Room Go 重构**：吸收 `Albedo` 的极简事件物理原语与透明 Markdown 记忆柜，完整保留 Yuki 独一无二的 **7,114+ 条第一人称日记、精力值/话题激素有机节律、多渠道故障转移、群黑话与核心外设**，同时砍掉历史包袱。

| 维度 | 保留 / 升级 | 舍弃 |
| :--- | :--- | :--- |
| **记忆系统** | 双轨记忆：`SOUL.md` / `NOTEBOOK.md` / `memory/groups/<gid>.md` / `memory/people/*.md` + `state.db`（7,114+ 日记、本地 10ms 向量 + FTS5 双池）+ 凌晨定时沉淀 | 旧 L2–L5 五层冗余记忆、ChromaDB / PyTorch 运行时巨石 |
| **日记范式** | 保留 Yuki 第一人称温度；升级为「水位线防复读 + 按自然时段切分 + 1~3 则 80~150 字主题短记（附 title/people/mood）」 | 250 字多话题大杂烩流水账、套话开头、重复总结 |
| **群聊节律** | `RhythmGuard`：Albedo 双态防刷屏（Active Window / 搭档隔离 / 闭麦 / Bot 防循环） × Yuki 精力值 + 生物钟 + 话题激素（`rag_interest`）+ 主人偏爱 | 机械高涨脚本、全局互斥 `ModeAwarePipeline` |
| **语言与表达** | 保留群黑话（`jargons`，零 LLM 机械匹配）+ 表情包情绪抽样 + 显式 `send_message`（正文即内心思考，天然替代 `<layout>`） | 表达习惯 `style_habits`（防梗小鬼化） |
| **工具与外设** | `DeferredTools` 懒加载 + 回合内过程自动折叠（替代重型 Focus 状态机）+ `spawn_task` 后台分身 + `capture_frame`（8779）+ MCP Sidecar（browser / phone / art） | 跨轮重型 `FocusManager` 状态机、跨进程文件 IPC `maid_runner` |
| **可观测性** | 轻量结构化日志 + `/查询` 精简状态行 | 初期不做 WebUI |

---

## 2. 便携个体目录 `seed/`

```text
seed/
├── SOUL.md                  # [只读] 核心人设、口吻铁律、与哥哥的关系（工具禁止写入）
├── NOTEBOOK.md              # [小本本] 信念、感动瞬间、教诲、长期心愿（软上限 1,200 字）
├── memory/
│   ├── groups/<gid>.md      # 每个群独立的永久上下文（软上限 1,000 字，群间物理隔离）
│   ├── people/<name>.md     # 重要人物档案（master.md 及重要群友）
│   └── ongoing.md           # 短期挂念与进行中事项（完成后由凌晨整理划掉）
├── state.db                 # 单文件 SQLite (WAL + FTS5, modernc.org/sqlite 零 CGO)
│                            #   events / diaries / diaries_fts / jargons /
│                            #   wakes / jobs / channel_epochs / kv / sticker_cache
└── assets/
    └── stickers/            # 表情包图片资源
```

---

## 3. Prefix-Safe 三层上下文与 KV Cache 经济模型

```text
Layer 0 · 按频道静态前缀 (System + 核心 Tools)    [KV Cache 命中率 ~99%]
  ├─ SOUL.md (~800 字)
  ├─ NOTEBOOK.md (~600 字)
  ├─ memory/groups/<当前群>.md (~600 字；私聊换 people/master.md)
  ├─ memory/ongoing.md (~200 字)
  └─ 核心 Tool Schema（browser/phone/art 仅列 1 行 Deferred 摘要）
  → 稳定在 ~2,000–2,500 tokens，绝不包含时间戳或每轮变化的召回内容。

Layer 1 · Epoch 冻结历史 (纯对话消息)             [KV Cache 命中率 ~85%]
  ├─ 禁止逐条滑窗踢头；消息持续追加，前 K 条字节级稳定。
  ├─ 达到水位线（~30 条或 10k tokens）→ 异步写 1~3 则微切片日记 → 一次性截断留最近 8 条。
  └─ 工具调用过程在入库前自动折叠为单行摘要，绝不污染持久历史。

Layer 2 · 当轮临时尾注 (挂在最后一条 User)        [每轮仅此全价 ~1.2k tokens]
  ├─ 当前时间戳
  ├─ 本轮双池召回 Top 5 日记 (~700 tokens)
  ├─ 本轮机械匹配群黑话 Top 6 (~150 tokens)
  └─ 当前新消息 + 图片附件（多步回合内仅保留最近 2 步原图）
  ★ 回合结束后丢弃尾注，只将纯净原话与回复 append 到 Layer 1。
```

---

## 4. 零远程延迟双池记忆检索

- **向量池（~1.5ms）**：启动时将 `state.db::diaries` 中的 768 维 `float32` 向量全量载入 Go 内存切片（~22 MB），纯 CPU 暴力余弦点积取 Top-30。
- **编码端（~10ms）**：抽象为 `memory.Embedder` 接口；默认连接本地极轻 ONNX Sidecar（`sidecars/embed_onnx`，基于现有 `text2vec-base-chinese` INT8 量化，~100 MB、0 PyTorch、0 网络延迟）；Sidecar 不可用时自动优雅降级为纯 FTS5。
- **关键词池**：SQLite FTS5（CJK bigram 分词）按词权覆盖率打捞。
- **重排公式**（沿用旧版验证参数）：
  `final = (relevance + keyword_boost + chat_boost + speaker_boost) * recency_decay`
  - 同群相对加成 `+15%`，发言者命中每个 `+5%`（上限 `+15%`），关键词相对加成上限 `+30%`；
  - 时间衰减半衰期 `180 天`，下限 `0.55`。

---

## 5. 代码目录与分阶段里程碑

```text
snowball/
├── cmd/snowball/            # run | chat | migrate | search-bench
├── internal/
│   ├── config/              # YAML + 多 Provider 故障转移配置
│   ├── llm/                 # OpenAI-Compat 流式客户端 + 多渠道熔断顺延 + /切换 + Vision 降级
│   ├── memory/              # Seed Markdown + state.db + 内存双池检索 + Embedder 接口
│   ├── jargon/              # 群黑话存储、零 LLM 机械匹配、后台静默学习
│   ├── core/                # Event / RhythmGuard / Loop / MidTurn / Tools / VisionPrune / Subtask / Diary / Consolidate
│   ├── channel/             # Channel 接口 + CLI + NapCat OneBot v11
│   ├── mcp/                 # stdio / HTTP MCP 客户端
│   └── tools/               # send_message, memory_*, search_diary, load_tools, spawn_task, schedule_wake, qq_action, capture_frame
├── sidecars/embed_onnx/     # ~80 行本地 INT8 ONNX Embedding 极轻服务
└── scripts/                 # 一次性迁移与模型量化脚本
```

### 里程碑
- **M0**：Go 1.24 工具链 + 仓库骨架 + `state.db` 与内存双池检索实现 + 从旧 Yuki 无损迁移 7,114 条日记/小本本/黑话 + 本地 INT8 ONNX 导出与毫秒级检索实测。
- **M1**：多 Provider LLM 客户端 + 三层 Prefix-Safe 上下文 + 微切片 Epoch 写日记 + 凌晨整理引擎 + `send_message` + `snowball chat` 终端实测。
- **M2**：NapCat OneBot v11 适配器 + 群开关持久化 + `/开启 /关闭 /切换 /查询` + `RhythmGuard`（精力 × 激素 × 防刷屏）+ `activeTurnInbox` + 黑话与表情包。
- **M3**：`DeferredTools` + `spawn_task` 后台分身 + `capture_frame`（8779）+ 外设 MCP Sidecar（browser / phone / art_gacha）。
