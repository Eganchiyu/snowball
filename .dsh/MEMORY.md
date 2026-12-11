# Workspace Memory (Snowball)

## 项目定位
- **Snowball**（`/home/asumi/snowball`）：Yuki v2 的非等价 Clean-Room Go 重构，吸收 Albedo 的极简事件物理原语与透明 Markdown 记忆柜，完整保留 Yuki 的 7,116+ 条第一人称日记、精力值/话题激素有机节律、多 Provider 故障转移与群黑话。
- 唯一架构权威源：`docs/architecture.md`。跨会话交接：`docs/HANDOFF.md`（Yuki / Albedo 双参考仓库说明、机主设计语言、进度与候选清单）。
- 核心宣言：「连续独一的第一人称记忆即个体」——便携目录 `seed/` 不丢失，Yuki 即可随时重建。

## 技术栈与环境
- **Go**：`/home/asumi/.local/go/bin/go`（1.24.13 linux/amd64，`GOPROXY=https://goproxy.cn,direct`）；核心依赖 `modernc.org/sqlite`（零 CGO）+ `gopkg.in/yaml.v3`。
- **ONNX Embedding**：`sidecars/embed_onnx/server.py`（onnxruntime + tokenizers + numpy，无 PyTorch），`models/text2vec-base-chinese-onnx/model.fp32.onnx`，默认 `127.0.0.1:18781`。FP32 388 MB 与旧版 PyTorch 余弦一致性 1.000000，7,116 则端到端检索 37–47ms；动态 INT8 掉至约 0.90，不用。
- `scripts/migrate_from_yuki.py` 只读 `/home/asumi/Yuki`；已迁入 7,116 条日记和 768d 向量、1,081 条黑话、3,231 条表情缓存及 `SOUL.md` / `NOTEBOOK.md` / `memory/groups/*.md` / `memory/people/master.md` / `memory/ongoing.md`；按约定跳过 `style_habits`。

## 核心设计约束
- **三层 Prefix-Safe 上下文**：Layer 0（按频道静态前缀 `SOUL.md` + `NOTEBOOK.md` + `memory/groups/<gid>.md`）+ Layer 1（Epoch 冻结历史，禁止逐条滑窗踢头）+ Layer 2（动态召回 Top 5 和群黑话等临时尾注，用完不入历史）。Layer 1 冻结历史用中性 `role="user"` 时间轴，避免 `assistant` 纯文本诱发忘调 `send_message`。
- **聊天出站必须显式调用 `send_message`**：模型普通文本（含 `<thought>`、`[SILENT]`）不自动发出，也不作为已发回复写入聊天历史；点名时可催模型显式调用一次，仍未调用就静默。不要恢复 `fallback_text`。
- **日记微切片**：按水位线 `last_diary_event_seq` 增量总结，每段拆 1~3 则 80~150 字第一人称短记（`title` / `people` / `mood`），凌晨静默归档。
- **暂不做 WebUI**；`SOUL.md` 严禁工具改写；`NOTEBOOK.md` / `memory/**/*.md` 强制字数上限并备份到 `.snapshots/`。
- 静态单文件构建：`CGO_ENABLED=0 go build -o bin/snowball ./cmd/snowball`。启动守护进程时 `env -u http_proxy -u https_proxy ...` 清除沙箱临时代理变量。

## 功能落地
- **M0 `b5375f0`**：Go 骨架、`internal/memory` 双池检索、日记与小本本迁徙、FP32 ONNX；**M1 `b5d17c5`**：多 Provider 故障转移、Prefix-Safe、微切片日记、静默整理与零 LLM 黑话匹配、`snowball chat`；**M2 `6c0cb75`**：原版人格、`RhythmGuard`、单写者 `Runtime` + `activeTurnInbox`、黑话挖掘器 `jargon.Miner`、NapCat OneBot v11、`schedule_wake`/`qq_poke`/`vision::capture_frame` 与 `snowball run`。
- **深度融合小女仆 Mio（`internal/maid/`）**：纯 Go 零 CGO 分立任务执行器，替换旧 `MaidPool`/外挂 `dsh`。独立人设 `seed/maid/PERSONA.md`（无口萝莉小女仆，冷静稳重不盲从 Yuki、文案中性清爽无中二戏腔，当前无 `send_message`/`memory_write`，机主备忘远期可能会开放偶尔借 Yuki 频道说一句话的开关但暂不实装），双层记忆（只读引用 `/home/asumi/.dsh/memory/USER.md` + 增量写 `seed/maid/GLOBAL.md` + 自动同步 `<repo>/.dsh/MEMORY.md` 或 `seed/maid/projects/<slug>.md`，写前自动落 `.snapshots/` 备份）。全权电脑操作：纯 Go Linux PTY 持久 `bash`（跨调用保 `cwd`/`export`/`conda`、`source` 临时脚本零转义、自动清洗失效 CA 环境变量）+ 多会话交互 `terminal` + `read_file`/`write_file`/`edit_file`/`glob_files`/`grep_search` + 复用 `browser`/`biandan`/`web`/`document`/`art`/`qq_action`。自动语境切片装填器（近 18 条频道对话 + 本轮或显式 `[img:XXX]` 原图 + 档案 + Top-3 日记）。四层输入保护（Base64/data-URI/长编码块强折叠、`read_file` 图片嗅探与二进制拦截、单次超 10K 自动 Spill 落盘、全静态前缀 Append-Only 保 DeepSeek KV Cache + 64K 软剪枝 / 100K 硬熔断）。Yuki 侧 3 工具：`maid_dispatch`、`maid_reply`（回复 `ask_yuki` 暂停确认 / 运行中半路补充）、`maid_control`（`peek`/`detail`/`stop` 静默杀进程组），汇报自动登记产出图 `[img:XXX]` 与 `report.md` 完整报告。线上暂配 `provider_name: deepseek`（`deepseek-chat`、`max_tokens: 4096`、`temperature: 0.3`）。`internal/mcp/client.go` 支持 stdio + Streamable HTTP、文本/base64 图像、延迟组 `load_tools`。
- **QQ 对话 `08bb676`**：NapCat 接管旧 Docker yuki（测试群 `1057020972`，DeepSeek `deepseek-chat` 支持 `native_vision: true`）。`seed/media_cache/` 7d/500 MB 自动清理、纯 Go 缩放 JPEG data URI、新表情后台打标；JSON/XML 卡片、file/video/record/face、群名片、洁净引用；出站 images/files/reply_to/at、`send_master_private`、`qq_action`、昵称版 `qq_poke`。66 张 768d 带情绪标签的表情可用 `base64://` + `sub_type=1` 发送。
- **QQ 入站约定**：同会话按 NapCat 帧顺序提交；解析中的帧挡住防抖出队，戳一戳与前面的待处理消息同轮进入模型。通过 QQ 群/私聊准入的消息先写 SQLite 历史，再执行指令或应答门控，休眠、非白名单 BOT、静默及模型报错都不撤销历史。引擎按入库序号过滤当轮及未来消息，避免在 Layer 1 和 Layer 2 重复呈现。
- **画图**：`internal/art/` 纯 Go，延迟组 `art` 和 `internal/core/focus.go` 软聚焦（空闲 4 轮或 `art_finish` 收起；长指南和预览不入 Layer 1，只留 `Event.HistorySummary`）。由 `internal/core/image_index.go` 给入站和工具图片分配 `[img:XXX]`，供 `art_draw` / `art_asset` / `send_message` 解析；无 `master_only` 群聊限制。15 套立绘在 `seed/assets/character/`，抽卡只读 `/home/asumi/Yuki/data/zako`（G/S/Q）。OpenAI Images / DashScope `wan`；有序 `references` 项可带 `role`，编号与上传共用列表；兼容旧字段且拒绝重复导致的暗中重编号。**Magpie Studio 界面 8 张，当前 API 上限 16 张**：用 Go `net/http` 重复 `image` 字段实测 16 张有效、超限明确 400；Python `urllib` 在同域可能被 Cloudflare 1010 拦截，不适合验证端点能力。其他端点的数量及字段可配置。显式要求不静默降级。后台默认并发 2、等待 16、默认单张，按明确要求最多 4 张、支持蒙版和 `art_job`；自动发图与视觉回调保持，内部配图 `auto_send=false` 不单发。具体配置、边界与协议见 `docs/architecture.md` 第 6 节。
- **浏览器 MCP**：`sidecars/browser_mcp/server.py` stdio，延迟组 `browser`（`open`/`action`/`close`）；只复用 Yuki v2 宿主机 Chrome 9222 登录态 + 8779 按需启停，闲置 180s 自动回收。
- **便单 MCP v0.5.1**：`sidecars/biandan_mcp/biandan_mcp.py`，用户级 `biandan-mcp.service`，共享 `http://127.0.0.1:42682/mcp`，延迟组 `biandan`、14 核心工具白名单、华为 OAuth 自动续期。
- **联网、文档、长文卡片**：`internal/tools/web.go` + `document.go` Eager 并发安全。`web_search` Tavily + 并发 4 词 + SearXNG/DDG 降级；`web_fetch` GitHub 快速通道 + HTML 清洗分页；`read_document` 用 pdfinfo/pdftotext + 纯 Go DOCX/XLSX/PPTX/文本解析。`internal/channel/napcat/card_render.go` 把长文/代码渲染成「初雪手账」2× PNG（20px、浅冰蓝×樱粉、chroma/v2），Playwright 回退独立无头 Chrome，绝不碰机主 Chrome，OneBot 合并转发双发 `card_and_forward`。点名回填 `AddressedToSelf` + Layer 2 提示与防误沉默单次催促解决非主人喊名被漏回。
- **有机节律**：`IsBotSender` 昵称/群名片含 BOT 或 机器人；`napcat.bot_whitelist` 对应 Yuki `target.whitelist`，非白名单 BOT 静默入库不唤醒，白名单不触发真人强回且 `desire *= 0.75`；有 `group_activity` 非线性升温 + 10 分钟衰减、24h 三峰高斯生物钟、Sigmoid 跟风/破冰、Top-K 均值 `rag_interest`。群防抖 30s 普通 / 1.8s 召唤，休眠群也异步打标。
- **统一 Inbound + 初雪日记海报**：`internal/inbound/scheduler.go` 订阅定时与 `state.db::kv` 当日去重，`target: active_groups` + `require_active` 未开启群直接跳过；HTTP Webhook `127.0.0.1:18782/event` 与 `/health`、`snowball emit`。`internal/poster/` + `internal/tools/poster.go` 延迟工具 `poster::render_diary_poster`，24h SVG 面积图、Top 5 SVG 条形图、KPI 胶囊、960px×2×，支持 `art_draw(auto_send=false)` 配图，或回退星空初雪 SVG；每日 23:30 先增量补齐活跃群当日日记，再发按群定制海报。
