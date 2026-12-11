# Snowball 架构文档（现态唯一事实源）

> **核心宣言**：连续独一的第一人称记忆即个体。只要便携目录 `seed/` 不丢失，Yuki 就能以极简的 Go 心脏在任何环境延续完整的生命史。

---

## 1. 项目定位与非等价 Clean-Room 取舍

**Snowball**（`~/snowball`）是面向 Yuki 的 **非等价 Clean-Room Go 重构**（`CGO_ENABLED=0` 静态单文件，~11 MB）：
- 吸收 `Albedo` 的极简事件物理原语、透明 Markdown 记忆柜与渐进式工具披露；
- 完整保留 Yuki 独一无二的 **7,116+ 条第一人称日记、精力值/生物钟/话题激素有机节律、多 Provider 故障转移队列、群黑话、表情包语义库与小女仆并行叫停机制**；
- 彻底剔除历史耦合包袱。

| 维度 | 保留 / 升级 | 舍弃 |
| :--- | :--- | :--- |
| **记忆系统** | 双轨记忆：明文 Markdown 永久档案（`SOUL.md` / `NOTEBOOK.md` / `memory/groups/<gid>.md` / `memory/people/*.md` / `ongoing.md`）× `state.db`（7,116+ 条日记、本地无损 ONNX + Go 内存向量点积 + FTS5 双池）+ 凌晨定时静默沉淀 | 旧 L2–L5 五层冗余记忆、ChromaDB & PyTorch 运行时巨石 |
| **日记范式** | 保留 Yuki 第一人称温度；升级为「水位线防复读 + 超 4h 自动切段 + 1~3 则 80~150 字主题微切片短记（附 `title`/`people`/`mood`）」 | 250 字多话题杂糅流水账、模板套话开头、重复总结 |
| **群聊节律** | `RhythmGuard`：Yuki 精力值 + 生物钟 + `rag_interest` 话题激素 + 主人偏爱 × Albedo 硬护栏（群休眠、搭档窗口隔离、纯表情包/`@别人`/Bot 防套娃/闭麦）+ 两档防抖（普通 30s / 召唤 1.8s） | 全局互斥 `ModeAwarePipeline`（冻结全群） |
| **语言与表达** | 保留群黑话（`jargons`，0 LLM 机械匹配 + 后台挖掘）、66 张标注表情包语义选图（`sub_type=1`，双兼容 `meme` 参数与 `[MEME:xxx]`）、显式 `send_message` + `<thought>`/`[SILENT]` 协议 | 表达习惯 `style_habits`（防梗小鬼化） |
| **工具与外设** | `DeferredTools` 懒加载 + 回合内工具过程单行折叠 + `PruneOldVisionMessages` 看图防雪球 + 双模小女仆 `MaidPool`（内置分身 + 宿主机直连 `dsh`）+ 标准 MCP 客户端（stdio/HTTP） | 跨轮重型 `FocusManager` 状态机、跨容器文件 IPC `maid_runner.py` |
| **可观测性** | 精简结构化单行落盘日志（`logs/snowball.log`）+ `/查询` 一行状态简报 | 初期不做 WebUI |

---

## 2. 便携个体目录 `seed/`

所有个人状态全部收口在 `seed/`（不入 git）：

```text
seed/
├── SOUL.md                    # [只读] 原版 Yuki 核心人格与边界（工具严禁改写）
├── NOTEBOOK.md                # [小本本] 信念、感动瞬间、教诲、长期规划（软上限 1,200 字）
├── memory/
│   ├── groups/<gid>.md        # 每个群独立的永久上下文档案（软上限 1,000 字，群间物理隔离）
│   ├── people/master.md       # 主人（池宇健）与重要人物档案（软上限 1,000 字）
│   └── ongoing.md             # 短期挂念与进行中事项（凌晨整理自动划掉已完成项）
├── .snapshots/                # 写前自动留存的历史 Markdown 快照（防误改一键回滚）
├── state.db                   # 单文件 SQLite (WAL + FTS5, modernc.org/sqlite 零 CGO)：
│                              #   events / diaries / diaries_fts / stickers / sticker_cache /
│                              #   jargons / wakes / jobs / channel_epochs / kv
└── assets/
    └── stickers/              # 66+ 张本地表情包原图
```

---

## 3. Prefix-Safe 三层上下文与 KV Cache 经济模型

```text
┌────────────────────────────────────────────────────────────────────┐
│ Layer 0 · 按频道绝对静态前缀 (System + 核心 Tools)   【命中 ~99%】  │
│  1. SOUL.md                                                        │
│  2. NOTEBOOK.md                                                    │
│  3. 当前频道专属 memory/groups/<gid>.md（私聊换 people/master.md）  │
│  4. memory/ongoing.md                                              │
│  5. 静态运行约定 + 可用表情包情绪清单 + Deferred 工具组 1 行摘要     │
│  ★ 严禁放入时间戳或每轮变化的召回内容，稳定控制在 ~2,200 tokens。    │
├────────────────────────────────────────────────────────────────────┤
│ Layer 1 · Epoch 冻结历史 (中性 user 时间轴)          【命中 ~80%】  │
│  - 严禁逐条滑窗踢头；消息持续追加，前 K 条字节级稳定。               │
│  - 关键实战防坑：Yuki 自己的过往发言以 `[HH:MM] Yuki(你): ...`      │
│    的中性 `role="user"` 观察消息呈现，杜绝纯文本 `assistant` 示范    │
│    触发 In-Context Few-Shot 模仿导致模型 2 轮后忘记调 send_message。 │
│  - 达到水位线（默认 30 条未归档）→ 写 1~3 则微切片日记 → 推进 Epoch  │
│    一次性截断保留最近 8 条，开启新一个 Cache 周期。                  │
├────────────────────────────────────────────────────────────────────┤
│ Layer 2 · 当轮临时尾注 (仅挂在最后一条 User)        【仅此全价】     │
│  - 当前时间戳                                                       │
│  - 本轮双池召回 Top 5 日记（~700 tokens）                           │
│  - 本轮零 LLM 匹配群黑话（≤450 字）                                 │
│  - 在跑小女仆进度提示（若有）                                       │
│  - 本轮新消息 + 多模态附件（主人自动标 `(主人)`）                    │
│  ★ 回合结束后丢弃尾注，仅把纯净新消息与实发气泡/单行折叠写入 events。│
└────────────────────────────────────────────────────────────────────┘
```

实测线上 DeepSeek 连续多轮对话，Prompt Cache 命中率稳定在 **64%–83%**。

---

## 4. 零远程延迟双池记忆检索与微切片日记

### 4.1 毫秒级本地双池检索（`internal/memory/`）
- **语义向量池（~1.5 ms）**：启动时将 `state.db::diaries` 全部 768 维 `float32` 向量载入 Go 内存切片（~22 MB，热启动加载 ~44 ms），纯 CPU 4× 展开点积取 Top-30。
- **本地无损编码端（~15 ms）**：`sidecars/embed_onnx/server.py` 仅依赖 `onnxruntime + tokenizers + numpy`（零 PyTorch 运行时），运行由旧 `text2vec-base-chinese` 导出的 **无损 FP32 ONNX**（与原始 PyTorch 余弦一致性 `1.000000`；注：实测该模型动态 INT8 量化会产生 ~0.09 余弦漂移，故锁定 FP32）。Sidecar 未启动时自动优雅降级为纯 FTS5。
- **关键词池**：SQLite FTS5（CJK bigram + 高权 ASCII 专词）按词权覆盖率打捞。
- **重排公式**：
  $$\text{score} = (\text{relevance} + \text{kw\_boost} + \text{chat\_boost} + \text{speaker\_boost}) \times \text{recency\_decay}$$
  同群 `+15%`，发言者每个 `+5%`（上限 `+15%`），关键词上限 `+30%`，180 天半衰期时间衰减（下限 `0.55`）。端到端检索 7,100+ 条日记耗时 **37–47 ms**。

### 4.2 水位线微切片日记与凌晨静默整理（`internal/core/diary.go`）
- **严格增量水位线**：仅总结 `seq > channel_epochs.last_diary_event_seq` 的新消息，彻底消除旧版重复复读。
- **双门控低频触发**：非手动触发时需同时满足「未归档消息 ≥ 60 条」且「距上次写日记 ≥ 30 分钟」（极端刷屏达 120 条硬上限时提前收口防爆上下文）；归档后 Epoch 推进保留最近 10 条。
- **自然时段切分**：相邻消息间隔超 4 小时自动分段，日记标题精确标注起止时间（如 `2026-12-09 17:12–17:18`）。
- **按主线聚拢微切片**：输出 1~2 则（多无关大话题最多 3 则）、每则 150~260 字结构化 JSON（`title` / `people` / `mood` / `entry`），禁用空泛套话，兼顾日记厚度与向量纯度。
- **每日凌晨静默整理（`consolidate_hour: 3`）**：只审阅过去 24h 新写的日记（极省 token），工具白名单严格锁定 `memory_list`/`memory_read`/`memory_write`（硬排除 `send_message`），按需沉淀到 `memory/groups/*.md`、`memory/people/*.md`、`NOTEBOOK.md` 与 `ongoing.md`。

---

## 5. `RhythmGuard` 与单写者事件循环

1. **两档群防抖（`internal/core/runtime.go`）**：
   - 普通群聊：`group_debounce_ms = 30000`（30 秒攒批，新消息重置倒计时）；
   - 被 `@` / 叫名字（`yuki`/`雪球`/`小雪`）或回复 Yuki：`group_addressed_debounce_ms = 1800`（1.8 秒快回）；
   - 刷新出桶前执行 `SplitBatchByMaster` 信任切片，防止路人混入主人权限回合。
2. **两道省钱关卡与原版 Yuki BOT/有机节律对齐（`internal/core/rhythm_guard.go`）**：
   - **原版 BOT 识别与白名单**：群名片/昵称含 `"BOT"` 或 `"机器人"` 自动判为 BOT（另支持 `known_bot_ids` 补充）；非白名单 BOT 仅静默入库永不唤醒（`non_whitelisted_bot`）；白名单友好 BOT（`napcat.bot_whitelist`，对应原版 `target.whitelist`）不触发真人强制点名，纯 BOT 提及 Yuki 时按原版防套娃机制 `desire *= 0.75` 并受 `max_bot_chain` 冷却约束；
   - **原版群活跃度 + 24h 高斯生物钟 + Sigmoid 说话欲**：每波人类/白名单消息非线性提升 `group_activity`（每 10 分钟 `*= 0.70` 衰减），融合早/午/晚三峰平滑生物钟与 Sigmoid 映射计算跟风/破冰欲；`rag_interest` 取 Top-K 召回日记平均语义分防激素虚高锁死 100；
   - **本地零费用拦截**：休眠群（同时跳过新表情包异步打标）、纯表情包、非白名单 BOT、`@` 别人、未点名 BOT 闲聊、Bot 互聊超限冷却、闭麦词静音、低精力且无主人在场、或综合积分 `energy*0.4 + desire*0.2 + hormone*0.2 + bonus < 50` → `[GUARD] skip`（仅入库，**0 LLM token**）；
   - **真人直呼必回**：非 BOT 真人直接 `@`/喊名字/回复/戳 Yuki 立即 1.8s 快回，并在 Layer 2 明确标示点名提醒与 `Engine` 防误 `[SILENT]` 单次重催保底。
3. **回合内续接（`internal/core/midturn.go`）**：多步工具回合进行中收到同频道新消息，拦截入 `activeTurnInbox` 在步间注入续接（主人回合严格只允许主人消息插队）。

---

## 6. 表情包、视觉多模态、原生画图、浏览器与小女仆底座

- **完整 QQ 对话与视觉链路（`internal/channel/napcat/` & `internal/llm/image.go`）**：
  - **入站全解析**：普通图片自动下载缓存至 `seed/media_cache/`（7 天 / 500 MB 自动清理），视觉 Provider 发送前自动等比缩放（≤1280px）+ JPEG 转 `data:` URI 内联；表情包优先命中 3,231 条 `sticker_cache`，未命中时后台单协程异步识图打标入库；完整解析 `json`/`xml` 分享卡片、`file`（含大小与 `file_id`）、`face` 小黄脸映射、`video`/`record`、`poke`/被 `@` 群名片解析与洁净 `reply` 引用摘要。
  - **出站全能力与防刷屏手账卡片**：`send_message` 支持 `bubbles`/`text`/`meme`/`images`（本地原图 `base64://` 直发）/`files`（`upload_group_file`/`upload_private_file`）/`reply_to`/`at`（支持昵称解析）；当单条气泡含代码块/表格/标题/多条列表或超长（>240 字 / ≥6 行）时，按 `napcat.long_text_mode` 自动渲染 **Yuki 专属「初雪手账」2× 高清 PNG 卡片**（`internal/channel/napcat/card_render.go`，浅冰蓝×樱粉明亮手账风、20px 舒适阅读字号、`chroma/v2` 代码高亮、独立无头 Chromium 渲染绝不触碰机主 Chrome）并紧跟可复制 OneBot 合并转发，渲染失败无缝降级纯合并转发；内置 `send_master_private`、增强 `qq_poke` 与 `qq_action`。
- **常驻联网与文档感知（`internal/tools/web.go` & `internal/tools/document.go`）**：
  - `web_search`（并发安全 Eager 工具）：支持单条或并发最多 4 条关键词搜索，三级降级链 `Tavily API`（含快速摘要与 `news` 主题）→ 可选 `SearXNG` → `DuckDuckGo HTML` 兜底；
  - `web_fetch`（并发安全 Eager 工具）：GitHub 仓库链接走元数据 + `README.md` 并发快速通道，普通网页自动剥离脚本/样式与标签并支持 `offset` 分页续读，遇 SPA 页面自动提示改用 `browser`；
  - `read_document`（并发安全 Eager 工具）：直读本地与 `workspace/group_files/` 下载的群文件，PDF 走宿主机 `pdfinfo`/`pdftotext`（支持按页切片），Word `.docx` / Excel `.xlsx` / PPT `.pptx` 全纯 Go 标准库解析，Markdown/HTML/JSON/CSV/代码支持 `offset` 分页并屏蔽敏感密钥路径。
- **表情包发送（`internal/memory/stickers.go`）**：66 张已标注原图 + 768d 向量，结合语义点积、情绪标签与最近 4 张去重惩罚自然选图；双兼容 `send_message(meme="...")` 与 `[MEME:xxx]`，走 `base64://` + `sub_type: 1`。
- **纯 Go 原生画图、异步生图池与 KV-Cache 友好软聚焦（`internal/art/`、`internal/core/focus.go` & `internal/tools/art.go`）**：
  - 延迟挂载 `art_draw` / `art_gacha` / `art_asset` / `art_finish`，守护进程另有 `art_job` 查询/停止。Layer 0 只放摘要；软聚焦首次进入注入 Yuki 艺术总监指南，空闲 4 轮或 `art_finish` 收起画板，**不取消**已提交任务。长指南与预览不进入冻结历史，只记录简短结果。
  - **参考图与编辑**：优先用单一、有序的 `references` 列表（支持 `{"ref":"[img:001]","role":"原图"}`，可混用立绘、会话图和成品）；兼容字段按 `assets → references → image_paths` 合并。重复路径报错而不暗中重编号；绑定说明和二进制附件共用同一顺序。等待期间文件如果被替换，任务报错而不上传错图。`mask_path` 绑定第一张底图；OpenAI multipart 流式读取文件，不拼接整份内存上传体。
  - **端点协议**：OpenAI Images 与 Yuki 的 DashScope `wan` 多模态协议；`art.protocol` 可覆盖自动选择。当前 Magpie 部署的[公开 Studio](https://magpieimage.sualoom.com/)（网关 3.2.11）界面仅允许 8 张；同端点 `/v1/images/edits` 重复提交 `image` 字段，实测 16 张成功且成图还原末张独有校验码，32 张返回 HTTP 400 并明确提示 `at most 16 image inputs are supported`。因此客户端对 Magpie 默认设 16 张。其他端点默认 4 张，多图字段默认 `image[]`；可配置 `art.max_references` 和 `art.edit_image_field`。OpenAI 路径单张 15 MiB、合计 64 MiB；DashScope 合计 15 MiB。
  - **参数与回调**：默认单图，显式 `n` 最多 4；常用画幅（含 16:9/9:16）、显式像素尺寸、质量、保真度、背景、格式与种子按端点支持传递。只在上游明确拒绝默认参数时兼容回退，显式要求不剥离；以成图头实际读出的尺寸/编码核对交付。种子、画质和保真度仅能确认已提交，不能验证后端是否真的使用。生成、兼容重试及取图共享 `art.timeout_seconds`，不因超时/网络失败自动再次生图。
  - **异步任务**：默认 2 个并行、16 个等待，同群不阻塞聊天；状态可查，排队或生成中可取消本地任务（不保证撤销上游或费用）。完成后分别记录每张发送结果、回调预览，并支持 `auto_send=false` 留作海报。任务记录仅保留在进程内，成品独立落盘。
- **浏览器自动化（`sidecars/browser_mcp/server.py`）**：轻量 stdio MCP Sidecar 零拷贝封装 Yuki v2 成熟 CDP 引擎（复用宿主机 Chrome 9222 登录态 + `127.0.0.1:8779` `/chrome/start`/`/chrome/stop` 按需自动启停 + 180s 闲置自动回收，绝不误杀机主 Chrome），暴露 `open`/`action`/`close`（支持声明式 `steps` 操作链、Top 24 + 原生无障碍树双 HUD、720p/高清 SoM 标注截图），默认懒加载为延迟组 `browser`。
- **深度融合小女仆 Mio（`internal/maid/`）**：纯 Go 零 CGO 分立任务执行器，彻底取代外挂 CLI 范式：
  - **独立人格与协同**：独立档案 `seed/maid/PERSONA.md`（无口萝莉小女仆 Mio，比 Yuki 更冷静稳重、不盲从，文案清爽中性）；严守唯一体性，当前不持有 `send_message` / `memory_write`。
  - **自动语境装填（`context_brief.go`）**：派单瞬间自动汇总当前频道近 18 条真实对话、本轮或显式引用的 `[img:XXX]` 原图、群/主人档案、`ongoing.md`、Top-3 双池日记及命中的项目记忆，让 Mio 准确理解 Yuki 一句话吩咐。
  - **全权电脑操作工具箱（`pty_linux.go` / `shell.go` / `fs_tools.go`）**：纯 Go Linux PTY 持久 `bash`（保留 `cwd`/`export`/`conda`，`source` 临时脚本免疫转义，自动清理失效 CA 证书环境变量）+ 多会话交互 `terminal`（`open`/`send`/`read`/`signal`/`list`/`close`）+ `read_file`/`write_file`/`edit_file`/`glob_files`/`grep_search`，并复用主引擎 `browser` / `biandan` / `web_*` / `read_document` / `art_*` / `qq_action` 工具。
  - **双层记忆（`memory.go`）**：只读引用机主全局 `USER.md`，Mio 全局经验增量写入 `seed/maid/GLOBAL.md`（写前自动落 `.snapshots/` 备份）；项目记忆自动识别 `<repo>/.dsh/MEMORY.md` 或 `seed/maid/projects/<slug>.md`。
  - **四层防烧钱输入保护与 KV Cache 友好循环（`guard.go`）**：① Base64/data-URI/超长编码块强制折叠；② `read_file` 图片嗅探走安全缩放通道、二进制直接拦截；③ 单次工具输出超 10K runes 自动 Spill 落盘至 `workspace/maid/<uid>/spills/`；④ 全静态 System Prompt + 固定前排工具序 + 严格 Append-Only 历史，仅触及 `soft_context_runes`（64K）才一次性 Epoch 剪枝、触及 `hard_context_runes`（100K）绝对熔断；默认走 `provider_name: "deepseek"`（可独立配置 `maid.providers`）。
  - **活体工单与结果汇报（`store.go` / `manager.go`）**：持久化于 `state.db::maid_jobs`，支持 `ask_yuki` 暂停确认、`maid_reply` 唤醒续跑与运行中半路补充、`maid_control(peek/detail/stop)`（进程组 `SIGKILL` 静默停止）与结构化汇报（自动登记产出图 `[img:XXX]` + `report.md` 完整报告）。
- **标准 MCP 客户端（`internal/mcp/client.go`）**：支持 stdio 与 Streamable HTTP JSON-RPC 2.0，默认以 `DeferredToolGroup` 懒加载注册，支持文本与 base64 图片多模态回传。

---

## 7. 代码目录地图

| 路径 | 职责 |
| :--- | :--- |
| [cmd/snowball/main.go](file:///home/asumi/snowball/cmd/snowball/main.go) | CLI 入口：`run` / `chat` / `stats` / `search`，支持双写持久化日志文件 |
| [internal/config/config.go](file:///home/asumi/snowball/internal/config/config.go) | YAML 加载、`${ENV_VAR}` 展开与全量配置结构体 |
| [internal/llm/](file:///home/asumi/snowball/internal/llm/client.go) | OpenAI-Compat 流式 SSE、有序多 Provider 120s 熔断顺延、`/切换`、非视觉降级与 `CachedPromptTokens` |
| [internal/memory/](file:///home/asumi/snowball/internal/memory/store.go) | `Seed` Markdown 读写与快照守卫、`state.db`、内存向量双池检索、表情包选图、Wake/KV/Epoch 存储 |
| [internal/jargon/](file:///home/asumi/snowball/internal/jargon/store.go) | 群黑话零 LLM 机械匹配（`store.go`）与 Epoch 异步挖掘（`miner.go`） |
| [internal/core/](file:///home/asumi/snowball/internal/core/engine.go) | `Event`、`ToolRegistry`、Prefix-Safe 上下文、微切片日记与凌晨整理、`RhythmGuard`、`MidTurn`、`Runtime`、`MaidService` 契约 |
| [internal/maid/](file:///home/asumi/snowball/internal/maid/manager.go) | 深度融合小女仆 Mio：纯 Go 持久 PTY 终端、精准文件代码工具、双层记忆、自动语境装填、Base64/预算输入保护、暂停确认/中途补充与结构化汇报 |
| [internal/tools/builtin.go](file:///home/asumi/snowball/internal/tools/builtin.go) | 核心内置工具：`send_message`、`send_master_private`、`search_diary`、`memory_*`、`schedule_wake`/`cancel_wake`、`qq_poke`、`qq_action`、`web_search`/`web_fetch`/`read_document`、`maid_dispatch`/`maid_reply`/`maid_control`、`load_tools`、`vision::capture_frame` |
| [internal/tools/web.go](file:///home/asumi/snowball/internal/tools/web.go) | 实时联网搜索（Tavily / SearXNG / DDG 降级与并发批量查）与网页/GitHub 快速抓取 |
| [internal/tools/document.go](file:///home/asumi/snowball/internal/tools/document.go) | 本地/群文件直读（Poppler PDF + 纯 Go DOCX/XLSX/PPTX/HTML/文本分页） |
| [internal/channel/napcat/adapter.go](file:///home/asumi/snowball/internal/channel/napcat/adapter.go) | OneBot v11 WS 断线重连、4 层合并转发展开、多气泡与 `sub_type=1` 表情包发送、0-LLM 快捷指令 |
| [internal/channel/napcat/card_render.go](file:///home/asumi/snowball/internal/channel/napcat/card_render.go) | Yuki 专属「初雪手账」Markdown 卡片渲染（`chroma/v2` 高亮 + 20px 舒适字号）与合并转发切分 |
| [internal/mcp/client.go](file:///home/asumi/snowball/internal/mcp/client.go) | stdio / HTTP MCP 客户端与延迟工具组桥接 |
| [sidecars/embed_onnx/server.py](file:///home/asumi/snowball/sidecars/embed_onnx/server.py) | 零 PyTorch 本地无损 FP32 ONNX Embedding 服务（`127.0.0.1:18781`） |
| [scripts/migrate_from_yuki.py](file:///home/asumi/snowball/scripts/migrate_from_yuki.py) | 只读无损迁移旧 Yuki 日记/向量/表情包/黑话/小本本/群开关 |
| [scripts/export_embed_onnx.py](file:///home/asumi/snowball/scripts/export_embed_onnx.py) | 离线导出 `text2vec-base-chinese` FP32 ONNX 并校验 1.000000 余弦一致性 |
