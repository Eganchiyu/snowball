# Workspace Memory (Snowball)

## 项目定位
- **Snowball**（`/home/asumi/snowball`）：Yuki v2 的非等价 Clean-Room Go 重构，吸收 Albedo 的极简事件物理原语与透明 Markdown 记忆柜，完整保留 Yuki 的 7,116+ 条第一人称日记、精力值/话题激素有机节律、多 Provider 故障转移与群黑话。
- 唯一架构权威源：`docs/architecture.md`。
- 跨会话交接文档：`docs/HANDOFF.md`（含 Yuki / Albedo 双参考仓库说明、机主设计语言、已完成进度、运行态与下一阶段候选清单）。
- 核心宣言：「连续独一的第一人称记忆即个体」——便携目录 `seed/` 不丢失，Yuki 即可随时重建。

## 技术栈与环境
- **Go**：用户级安装 `/home/asumi/.local/go/bin/go`（`go1.24.13 linux/amd64`，`GOPROXY=https://goproxy.cn,direct`），核心依赖 `modernc.org/sqlite`（零 CGO）+ `gopkg.in/yaml.v3`。
- **本地 ONNX Embedding Sidecar**：`sidecars/embed_onnx/server.py`（仅依赖 `onnxruntime` + `tokenizers` + `numpy`，无 PyTorch 运行时），加载离线导出的 `models/text2vec-base-chinese-onnx/model.fp32.onnx`（与旧版 PyTorch 余弦一致性 `1.000000`，默认监听 `127.0.0.1:18781`）。
  - 注意：`text2vec-base-chinese` 对动态 INT8 量化敏感（余弦会掉至 ~0.90），故默认使用无损 FP32 ONNX（388 MB），端到端检索 7,116 条日记耗时约 `37–47 ms`。
- **迁移工具**：`scripts/migrate_from_yuki.py`（只读旧 `/home/asumi/Yuki`，已无损迁入 7,116 条日记与 768d 向量、1,081 条黑话、3,231 条表情包缓存及 `SOUL.md` / `NOTEBOOK.md` / `memory/groups/*.md` / `memory/people/master.md` / `memory/ongoing.md`；按约定跳过 `style_habits`）。

## 核心设计约束
- **三层 Prefix-Safe 上下文**：Layer 0（按频道静态前缀 `SOUL.md` + `NOTEBOOK.md` + `memory/groups/<gid>.md` + `ongoing.md`）+ Layer 1（Epoch 冻结历史，禁止逐条滑窗踢头）+ Layer 2（当轮临时尾注：动态召回 Top 5 + 群黑话，用完即焚不入历史）。
- **日记微切片**：按水位线 `last_diary_event_seq` 增量总结杜绝复读，每段对话拆 1~3 则 80~150 字主题第一人称短记（附 `title`/`people`/`mood`），每天凌晨定时静默沉淀到 Markdown 档案。
- **暂不做 WebUI**；`SOUL.md` 严禁工具改写；写 `NOTEBOOK.md` / `memory/**/*.md` 强制字数上限并在 `.snapshots/` 留备份。

## 验证命令与当前进度
- `export PATH="/home/asumi/.local/go/bin:$PATH" && go vet ./... && go test -v ./... && CGO_ENABLED=0 go build -o bin/snowball ./cmd/snowball`
- **M0 已完成（`b5375f0`，2026-12-09）**：Go 1.24.13 安装、仓库骨架、`internal/memory` 双池检索、7,116 条日记与黑话/小本本无损迁移、无损 FP32 ONNX 导出与 37–47ms 真实检索验证。
- **M1 已完成（`b5375f0` -> `b5d17c5`，2026-12-09）**：多 Provider 故障转移客户端、Prefix-Safe 三层上下文、水位线微切片写日记、凌晨静默整理、零 LLM 群黑话匹配与 `snowball chat`。
- **M2 已完成（`6c0cb75`，2026-12-09）**：原版 Yuki 人格无损迁入 `seed/SOUL.md`、`RhythmGuard`（精力×生物钟×话题激素×双态防刷屏）、单写者 `Runtime` + `activeTurnInbox`、后台黑话挖掘器 `jargon.Miner`、NapCat OneBot v11 WS 适配器、`schedule_wake`/`qq_poke`/`vision::capture_frame` 与 `snowball run`。
- **M3 已完成（2026-12-09）**：
  - `internal/core/maid.go`：双模后台小女仆池 `MaidPool`——保留会话内 `#1/#2` 编号并行执行、Layer 2 在跑进度注入、`stop_maid` 硬取消（`cancel()` + 进程组 `SIGKILL`，取消后绝不回报），并支持 `subagent`（内置 Go 隔离 ReAct 分身，剥离发消息/递归派单）与 `dsh`（宿主机直连 `dsh` CLI，彻底告别旧版容器文件 IPC `maid_runner.py`）。
  - `internal/mcp/client.go`：标准 MCP JSON-RPC 2.0 客户端（stdio 子进程 + Streamable HTTP），默认注册为 `DeferredToolGroup`（平时 0 Schema 污染，`load_tools` 或 `delegate_to_maid(tool_groups=[...])` 按需挂载），支持文本与 base64 图片多模态回传。
  - `internal/tools/builtin.go` & `cmd/snowball/main.go`：注册 `delegate_to_maid`/`stop_maid` 并在 `run`/`chat` 自动挂载配置的 MCP 服务。
- **里程碑全线收官并进入体验血肉填充（M0–M3 + QQ/画图/浏览器三阶段，2026-12-09）**：
  - `go vet ./...` 0 警告、`CGO_ENABLED=0` 静态单文件 `bin/snowball`；
  - 已切换接管 NapCat（旧 Docker Python `yuki` 已停，仅开启测试群 `1057020972`，DeepSeek `deepseek-chat` 已启用 `native_vision: true`）；
  - **QQ 对话全能力（`08bb676`）**：本地图片缓存 `seed/media_cache/`（7d/500MB 自动清理）+ 纯 Go 缩放 JPEG `data:` URI 内联 + 后台异步新表情包打标；补齐 JSON/XML 卡片、`file`/`video`/`record`/`face`、群名片解析与洁净引用；出站补齐 `images`/`files`/`reply_to`/`at`、`send_master_private`、`qq_action` 与昵称版 `qq_poke`；
  - **纯 Go 原生画图 + KV-Cache 友好软聚焦 + `[img:XXX]` 图片索引**：`internal/art/`（完整迁入二次元艺术总监长指南、多参考图防串脸 `BuildReferenceLegend`、异步非阻塞 `JobPool` 自动发图+预览自检）+ `internal/core/image_index.go`（入站/工具图片分配 `[img:001]` 短索引，`art_draw`/`art_asset`/`send_message` 统一解析，无 `master_only` 群聊限制）+ `internal/core/focus.go`（`SoftFocusManager` 4 轮闲置自动退场 + `art_finish`、`Event.HistorySummary` 零 Layer-1 残余）；已迁入 15 套角色立绘到 `seed/assets/character/`，只读复用 `/home/asumi/Yuki/data/zako`（`G+S+Q`）。
  - **浏览器自动化 MCP**：`sidecars/browser_mcp/server.py`（stdio JSON-RPC 2.0，延迟组 `browser`：`open`/`action`/`close`）复用 Yuki v2 宿主机 Chrome 9222 登录态 + `8779` 按需自动启停 + 180s 闲置回收。
  - **便单 MCP（v0.5.1）**：`sidecars/biandan_mcp/biandan_mcp.py`（用户级 systemd `biandan-mcp.service`，共享 Streamable HTTP `http://127.0.0.1:42682/mcp`，延迟组 `biandan`，`allow` 白名单精简为 14 个核心工具，支持华为 OAuth 自动续期）。
  - **常驻联网与文档感知 + Yuki「初雪手账」防刷屏卡片（2026-12-09）**：
    - `internal/tools/web.go` + `document.go`：Eager 并发安全工具 `web_search`（Tavily 主引擎 + 并发 4 词 + SearXNG/DDG 自动降级）、`web_fetch`（GitHub 仓库快速通道 + HTML 清洗分页）、`read_document`（宿主机 `pdfinfo`/`pdftotext` PDF 分页 + 纯 Go `.docx`/`.xlsx`/`.pptx`/文本解析）；
    - `internal/channel/napcat/card_render.go`：长文/代码块自动渲染 Yuki 专属浅冰蓝×樱粉「初雪手账」2× 高清 PNG（20px 舒适字号、`chroma/v2` 高亮，Playwright 自动回退 `/usr/bin/google-chrome` 独立无头渲染绝不碰机主 Chrome）+ OneBot 合并转发双发（`napcat.long_text_mode: card_and_forward`）；
    - 修复非主人群友文字喊 Yuki 名字时未回填 `AddressedToSelf` 且模型偶尔误输出 `[SILENT]` 的问题（Layer 2 点名提示 + `engine.go` 单次防误沉默催促）。
  - **原版 Yuki BOT 判定与有机回复节律对齐（2026-12-09）**：
    - `IsBotSender` 对齐原版：昵称/群名片含 `"BOT"` 或 `"机器人"` 自动判 BOT，新增 `napcat.bot_whitelist` 对应原版 `target.whitelist`（月白/柚子等友好 BOT）；非白名单 BOT 静默入库绝不唤醒（`non_whitelisted_bot`），白名单 BOT 永不触发真人强回且走 `desire *= 0.75` 防套娃；
    - 完整还原原版 `group_activity`（非线性升温 + 10 分钟衰减）、24h 三峰高斯生物钟、`Sigmoid` 跟风/破冰欲与 Top-K 均值 `rag_interest`；并修掉休眠群跳过新表情包异步打标。
  - **统一 Inbound 订阅底座 + 23:30 按群定制「初雪日记海报」（2026-12-09）**：
    - `internal/inbound/`：周期定时订阅器（`scheduler.go`，`state.db::kv` 当日去重、`target: active_groups` + `require_active` 硬门控，未开群 0 LLM 消耗直接跳过）+ 本地 HTTP Webhook（`127.0.0.1:18782/event` 与 `/health`，支持构造任意 `core.Event` 或手动触发订阅）+ CLI `snowball emit`；
    - `internal/poster/` + `internal/tools/poster.go`（延迟组 `poster::render_diary_poster`）：纯 Go 当日当群数据分析（24h 活跃脉搏 SVG 面积图 + Top 5 活跃榜 SVG 条形图 + KPI 胶囊）+ 960px×2× 初雪手账海报模板（支持嵌入 `art_draw(auto_send=false)` 画出的专属插画，或自动回退星空初雪 SVG 头图）；每日 `23:30` 自动为开启且有聊天的群先增量补齐当日日记再制作发送专属海报。
  - 关键实战经验：Layer 1 冻结历史必须以中性 `role="user"` 时间轴呈现（避免纯文本 `assistant` 诱发模型忘记调 `send_message`），同时保留 `<thought>`/`[SILENT]` 兜底；两档群防抖（30s 普通 / 1.8s 召唤）；启动守护进程时必须 `env -u http_proxy -u https_proxy ...` 清除沙箱临时代理变量；已迁入 66 张带 768d 向量与情绪标签的表情包并通过 `base64://` 发送。
