# 开发日志

## 2026-12-09
- **M0 底座、数据迁移与双池检索引擎完成**：
  - 安装用户级 Go `1.24.13`（`~/.local/go/bin/go`），初始化 `/home/asumi/snowball` 仓库并落盘架构文档 `docs/architecture.md`。
  - 实现 `scripts/migrate_from_yuki.py`，只读无损从 `/home/asumi/Yuki` 迁出 `7,116` 条日记（全部含原始 768 维向量）、`1,081` 条群黑话、`3,231` 条表情包缓存及 `SOUL.md` / `NOTEBOOK.md` / `memory/groups/*.md` / `memory/people/master.md` / `memory/ongoing.md`（跳过 `style_habits`）。
  - 实现 `scripts/export_embed_onnx.py` 与零 PyTorch 依赖的 `sidecars/embed_onnx/server.py`；实测发现 `text2vec-base-chinese` 动态 INT8 量化存在 ~0.09 余弦漂移，果断锁定无损 FP32 ONNX（与原始 PyTorch 余弦一致性 `1.000000`）。
  - 实现 `internal/memory/`（`Seed` 读写与字数/快照守卫、`Store` 纯 Go SQLite WAL+FTS5 + 内存 float32 双池检索与 180 天半衰期重排、`Embedder` 接口与优雅降级）及 `cmd/snowball`（`stats` / `search`）。
  - 验证：`go test -v ./...` 全部通过；端到端 7,116 条真实日记双池检索耗时 `37–47 ms`，语义模糊联想准确命中。
- **M1 最小可用对话内核完成**：
  - 落地 `internal/config`、`internal/llm`（流式 SSE + 多 Provider 熔断顺延 + `/切换` + 非视觉节点自动降级 + `CachedPromptTokens`）、`internal/jargon`（零 LLM 群黑话机械匹配）、`internal/memory/events.go`（干净事件历史与 Epoch 水位线）、`internal/core`（Prefix-Safe 三层上下文、水位线防复读微切片日记、凌晨静默整理、多步 ReAct 与视觉折叠）、`internal/tools`（`send_message`/`search_diary`/`memory_*`/`load_tools`）以及 `cmd/snowball chat` 终端试聊与 `config.example.yaml`。
  - 验证：`go vet ./...` 0 警告，`go test -v ./...` 6/6 全绿（覆盖跨轮 Layer-0 字节恒等不变式、Layer-2 尾注零污染、Epoch 微切片零复读、凌晨整理严禁外发、多渠道熔断降级），`CGO_ENABLED=0` 静态编译通过，热启动加载 7,116 条日记向量仅 `44 ms`。
- **M2 完整群聊运行闭环完成**：
  - 将原版 Yuki `core/prompts.py::get_base_setting()` 完整人格原文无损迁入 `seed/SOUL.md` 及迁移脚本。
  - 实现 `RhythmGuard`（精力值 × 生物钟 × `rag_interest` 话题激素 × 主人偏爱 × 双态防刷屏）、`activeTurnInbox` 回合内续接、`Runtime` 单写者事件循环与防抖/合批/自唤醒/凌晨整理 Ticker、后台群黑话挖掘器 `jargon.Miner`、NapCat OneBot v11 WS 适配器（含 4 层合并转发展开、多气泡与表情包发送、0-LLM 快捷指令）、`schedule_wake`/`cancel_wake`/`qq_poke` 与 `vision::capture_frame`（直连 8779），新增 `snowball run` 常驻入口。
  - 验证：`go vet ./...` 0 警告，`go test -v ./...` 8/8 全部通过，`CGO_ENABLED=0` 静态单文件构建成功。
- **M3 双模小女仆与标准 MCP 外设底座完成**：
  - 实现 `internal/core/maid.go`（`MaidPool`：`#1/#2` 并行编号、Layer 2 进行中进度条、`stop_maid` 协程+进程组 `SIGKILL` 硬叫停且绝不回报，内置 `subagent` 轻量 ReAct 分身 + `dsh` 宿主机直连双后端，彻底省去旧版跨容器文件 IPC `maid_runner.py`）。
  - 实现 `internal/mcp/client.go`（stdio + HTTP JSON-RPC 2.0 MCP 客户端，默认懒加载为 `DeferredToolGroup` 且支持多模态图片回传），完成 `delegate_to_maid` / `stop_maid` 工具与 `cmd/snowball` 启动/优雅退出集成。
  - 验证：`go vet ./...` 0 警告，`go test ./...` 10/10 全绿，`CGO_ENABLED=0` 静态单文件 `bin/snowball`（11 MB）构建通过。
- **首次上线实战切换（DeepSeek + NapCat）**：
  - 增强精简结构化日志落盘（`cmd/snowball/main.go` 支持 `-log ./logs/snowball.log` 双写，`[IN]` / `[GUARD]` / `[TURN]` / `[CMD]` / `[SEND]` 单行关键指标含精力、激素、召回分、KV Cache 命中率与气泡摘要）。
  - 依据旧版 Yuki 配置生成本地隔离 `config.yaml`（DeepSeek `deepseek-chat`，暂不挂载外部 MCP/Maid/Camera 工具），停用 Docker Python `yuki` 容器，拉起零 PyTorch 本地无损 ONNX Sidecar (`127.0.0.1:18781`) 与原生 Go `bin/snowball run` 连接 NapCat (`ws://127.0.0.1:3001`) 供群聊实战检验。
- **首次上线实战调优（2026-12-09）**：
  - 修复 DeepSeek 连续 2 轮后忘记调 `send_message` 的 Few-Shot 模仿问题（`ce0d66b`）：Layer 1 冻结历史改用中性 `user` 时间轴观察记录 + `<thought>`/`[SILENT]` 协议与非静默正文兜底，实测 KV Cache 命中率稳定 `66%–83%`，已自动跑通首次 Epoch 微切片写日记（`7116 -> 7119`）。
  - 升级两档智能群防抖（`b586959`）：普通群聊 30s 攒批，被 `@`/叫名字 1.8s 快回；`state.db` 群开关收敛为仅保留 `1057020972` 开启。
  - 无损迁入旧版全部 66 张标注表情包（图片 + 情绪 + 768 维语义向量）与 `PickSticker` 语义+情绪去重选图器 + `base64://` NapCat 发送（`6320dce`）。
- **现态文档与日志复盘（2026-12-09）**：
  - 复盘线上 `logs/snowball.log` 与自动生成的 6 则全新微切片日记（`diaries=7122`，零复读、零套话、带 `title`/`people`/`mood` 与精确时段，KV Cache 稳定 `64%–83%`）。
  - 完善现态权威文档：[docs/architecture.md](file:///home/asumi/snowball/docs/architecture.md)、[docs/operations.md](file:///home/asumi/snowball/docs/operations.md) 及 [README.md](file:///home/asumi/snowball/README.md)。
- **阶段一：完整 QQ 对话部分功能补全（`08bb676`，2026-12-09）**：
  - 视觉与媒体底座：新增 [internal/llm/image.go](file:///home/asumi/snowball/internal/llm/image.go) 纯 Go 本地图片等比缩放（≤1280px）+ JPEG `data:` URI 内联，开启 `deepseek-chat` 原生视觉（`native_vision: true`）；新增 [internal/channel/napcat/media.go](file:///home/asumi/snowball/internal/channel/napcat/media.go) 入站图片本地缓存（`seed/media_cache/`，7 天/500MB 自动清理）与新表情包后台异步识图入库。
  - 入站富消息与细节：新增 [internal/channel/napcat/card.go](file:///home/asumi/snowball/internal/channel/napcat/card.go) 解析 QQ JSON/XML 分享卡片与小黄脸 `face` 映射；补齐 `file`/`video`/`record` 解析、`poke`/被 `@` 群名片缓存解析、洁净 `reply` 引用摘要与 Layer 2 `[#msg_id]`；收紧 `RhythmGuard` `active_window` 避免低精力/纯 Bot 闲聊空转 `[SILENT]`。
  - 出站与原生 QQ 互动：升级 `send_message` 支持 `images`/`files`（`upload_group_file`/`upload_private_file`）/`reply_to`/`at`；新增 `send_master_private`、`qq_action`（群成员/用户信息/群文件浏览与下载/群历史/好友点赞）与支持昵称解析的 `qq_poke`。
- **阶段二：纯 Go 原生画图与 `/抽图`（`2ea68fa`，2026-12-09）**：
  - 迁移旧 Yuki 18 张角色立绘原图、15 条 `art_assets.json` 与 `art_gacha_pools.json` 至 `seed/`，只读挂载 `Yuki/data/zako`（`G+S+Q`，严禁 `E`）。
  - 实现 [internal/art/](file:///home/asumi/snowball/internal/art/generator.go)（OpenAI Images `/images/generations` + multipart `/images/edits` 最多 4 张参考图与 400 降级链、角色别名参考解析、90/10 抽卡器）与延迟工具组 `art`（`generate_image`/`art_gacha`/`art_asset`），并在 NapCat 接入零 LLM `/抽图 [附言]` 直达创作。
- **阶段三：浏览器自动化 MCP Sidecar（2026-12-09）**：
  - 新增 [sidecars/browser_mcp/server.py](file:///home/asumi/snowball/sidecars/browser_mcp/server.py)（stdio JSON-RPC 2.0，stdout 隔离防污染），零拷贝复用 Yuki v2 `browser_driver.py` + `browser_tree.py` + `tools_browser.py`（宿主机 Chrome 9222 登录态 + `8779` 按需自动启停 + 180s 闲置回收、声明式 `steps` 操作链、双模 HUD + 720p/高清 SoM 截图双通道返回），以延迟工具组 `browser` 挂载至 Snowball。
- **画图系统完整迁移 + KV-Cache 友好软聚焦升级（2026-12-09）**：
  - 完整迁入 Yuki 原版艺术总监长指南（四段式导演指令、精确计数、默认 `background="opaque"` 铁律、`input_fidelity`、`BuildReferenceLegend` 多参考图防串脸绑定）与异步非阻塞生图池 [internal/art/jobs.go](file:///home/asumi/snowball/internal/art/jobs.go)（`art_draw` 立刻返回、同群并行、画完自动发图 + 回调 `art_done` 携成品预览自检、Layer 2 `[后台画图中]` 进度条）。
  - 新增轻量跨轮软聚焦 [internal/core/focus.go](file:///home/asumi/snowball/internal/core/focus.go)（`SoftFocusManager`）与 `Event.HistorySummary`：Layer 0 静态前缀与 Eager 工具序列 100% 恒定保 KV Cache；长指南仅在首次进入 `art`/`browser` 时一次性投喂，连续 `/抽图` 或多轮改图免重复灌入 900 tokens 指南（仅附 ~45 tokens 一行提示），且绝不写入 Layer 1 `state.db::events`；调 `art_finish` 或连续 4 轮闲置自动退场；`llm.max_tool_steps` 放宽至 `15`。
- **跨会话交接文档落盘（2026-12-09）**：
  - 新增 [docs/HANDOFF.md](file:///home/asumi/snowball/docs/HANDOFF.md)，完整整理 Yuki 与 Albedo 双参考仓库定位、机主偏好的设计语言与防烧钱铁律、已完成里程碑与运行态、以及下一阶段待优化点与候选路线图。
- **阶段四：联网感知、文档直读、Yuki「初雪手账」防刷屏卡片与群友点名必回修复（2026-12-09）**：
  - **常驻联网与文档感知（Eager 并发安全工具）**：新增 [internal/tools/web.go](file:///home/asumi/snowball/internal/tools/web.go)（`web_search` 支持 Tavily 主引擎含快速摘要与 `news` 主题、最多 4 词并发批查、自动降级 SearXNG / DuckDuckGo；`web_fetch` 支持 GitHub 仓库元数据+README 并发快读、HTML 净化、`offset` 分页与 SPA 浏览器提示）与 [internal/tools/document.go](file:///home/asumi/snowball/internal/tools/document.go)（`read_document` 支持宿主机 `pdfinfo`/`pdftotext` 分页读 PDF、纯 Go 标准库解析 `.docx`/`.xlsx`/`.pptx`、HTML/Markdown/代码分页与密钥路径屏蔽）。
  - **Yuki 专属「初雪手账」防刷屏卡片 + 可复制合并转发**：新增 [internal/channel/napcat/card_render.go](file:///home/asumi/snowball/internal/channel/napcat/card_render.go) 与 `adapter.go` 联动，采用浅冰蓝×樱粉明亮冬晨手账视觉（明显区隔月白深蓝夜空风格）、20px 舒适字号、`chroma/v2`（`yuki-frost` 配色）代码高亮、Playwright 自动回退系统 `/usr/bin/google-chrome` 独立无头渲染 2× PNG（绝不触碰机主 Chrome），紧跟 OneBot 合并转发供群友复制原文/代码；支持 `napcat.long_text_mode` 开关切换。
  - **修复非主人群友叫 Yuki 误输出 `[SILENT]`**：定位线上日志（`18:35:52` `前前前世` 叫 `Yuki，扮演一只小猫咪` 已通过 `RhythmGuard` 唤醒但模型因沉默惯性输出 `[SILENT]`，且文字喊名字未回填 `AddressedToSelf` 影响搭档窗）；在 `runtime.go` / `context.go` / `engine.go` 中补齐别名点名回填 `AddressedToSelf`、Layer 2 真人点名明确提醒及单次防误沉默重催护栏。
  - **验证与上线**：`go vet ./...` 0 警告，5 个核心包单测含 Playwright 真实 PNG 冒烟渲染（1.24s）全部通过，`CGO_ENABLED=0` 静态单文件重新编译并平滑重启上线（`diaries=7127`、Tavily 已写入 gitignored `config.yaml`）。
- **对齐原版 Yuki BOT 判定、白名单与有机回复判定模型（2026-12-09）**：
  - 核查原版 [listen_main.py](file:///home/asumi/Yuki/modules/QQNapcatListen/listen_main.py)、[engine_decision.py](file:///home/asumi/Yuki/core/engine/engine_decision.py) 与 [brain.py](file:///home/asumi/Yuki/core/brain.py) 后发现旧迁移误把原版 `target.whitelist`（允许适度互动的友好 BOT 白名单：月白/柚子等）写进了 `known_bot_ids`，且缺少按昵称 `"BOT"`/`"机器人"` 自动识 BOT，导致 `BOT 幽夜`/`BOT xxdebb1` 等被当成真人反复触发误唤醒。
  - 在 `config.go`、`event.go`、`adapter.go`、`rhythm_guard.go`、`runtime.go` 完整对齐原版逻辑：昵称含 `"BOT"`/`"机器人"` 自动识别为 BOT + 新增 `napcat.bot_whitelist`；非白名单 BOT 静默入库绝不唤醒（`non_whitelisted_bot`）；白名单 BOT 永不触发真人强回且纯 BOT 召唤按 `desire *= 0.75` + `max_bot_chain` 防套娃；完整还原 `group_activity` 非线性升温与 10 分钟衰减、24h 三峰高斯生物钟、Sigmoid 跟风/破冰欲以及 Top-K 均值 `rag_interest`；顺手修复休眠群跳过新表情包异步打标。
  - 验证：`go vet ./...` 0 警告，`internal/core` + `internal/channel/napcat` 全部单测通过，静态编译并热重启上线。
- **主线路切换为 rua.chat `gemini-3.8-flash`（2026-12-09）**：`config.yaml` 的 `providers` 首位换为 `https://api.rua.chat/v1` + `gemini-3.8-flash`（实测 OpenAI 兼容 `/chat/completions` 与 function calling 均正常，`native_vision: true`），原 DeepSeek `deepseek-chat` 顺延为备选故障转移线路（保留原 key）；重启守护进程后日志确认 `provider=rua(gemini-3.8-flash)`。
- **统一 Inbound 事件订阅底座 + 23:30 按群定制「初雪日记海报」（2026-12-09）**：
  - **Inbound 底座（`internal/inbound/` + `cmd/snowball emit`）**：新增周期订阅调度器（`scheduler.go`，支持 `HH:MM`、星期过滤、`state.db::kv` 当日去重、`target: active_groups` 与 `require_active` 硬门控，未开启群 0 LLM 消耗直接跳过）与本机回环 HTTP Webhook（`127.0.0.1:18782/event` 与 `/health`，支持构造任意 `core.Event` 或手动触发指定订阅）及 `snowball emit` CLI 注入子命令；`Event` 新增 `RequireActive` 门控字段，`memory.Store` 新增 `ChannelEventsBetween` / `ChannelDiariesBetween` 精确按日按群查询。
  - **纯 Go 数据分析 + 初雪晚安海报引擎（`internal/poster/` + 延迟工具组 `poster`）**：新增 `AnalyzeGroupDay` 纯 Go 当日当群数据分析（总消息、活跃人数、24h 活跃曲线、最热时段、Top 5 话痨榜、图文互动、今日当群日记）与 `RenderPosterHTML`/`RenderPosterPNG`（960px×2× 初雪手账海报模板，内嵌纯 Go 矢量 SVG 24h 脉搏面积图 + 活跃榜渐变条形图 + 可选 Yuki 手绘插画主视觉/星空初雪回退头图，复用独立无头 Chrome 渲染）；扩展 `art_draw` 支持 `auto_send=false` 与 `PreloadGroups=["poster"]`，使 Yuki 可先画配图再于 `art_done` 回调中无损合成整张海报。
  - **23:30 招牌订阅上线**：`daily_diary_poster` 内置处理器仅遍历开启群，若当日有未归档消息先增量转写为当群日记，再把纯 Go 数据概览 + 当日当群日记注入 Yuki 制作并发送海报；已配置到 `config.yaml` 与 `config.example.yaml`，定向单测全绿、静态编译并热重启上线（`127.0.0.1:18782/health` 已就绪）。
- **当前状态**：M0–M3 + QQ 完整对话 + 异步画图软聚焦 + 浏览器 MCP + 联网/文档感知 + Yuki 初雪手账防刷屏卡片 + 原版 Yuki BOT/有机节律对齐 + 统一 Inbound 订阅/Webhook 底座与 23:30 按群定制初雪日记海报均已落地并稳定在线；主线路 rua(gemini-3.8-flash)，备选 deepseek(deepseek-chat)。

## 2026-12-10
- **接入便单 MCP（v0.5.1）**：
  - 从官方仓库 `biandangroup/biandan_MCP` 获取 `biandan-mcp-preview-0.5.1-python.zip` 解压至 `sidecars/biandan_mcp/`。
  - 创建并启用用户级 systemd 服务 `~/.config/systemd/user/biandan-mcp.service`（共享 Streamable HTTP `http://127.0.0.1:42682/mcp`，支持华为 OAuth 刷新令牌自动续期）。
  - 在 `config.yaml` 配置 `biandan` MCP（`eager: false` 懒加载）并重启 `snowball`（`snowball.service`），日志确认成功挂载 39 个工具；已完成华为账号浏览器授权并验证 `biandan_list_occurrences` 查询当日待办正常返回。
- **补齐 `[img:XXX]` 图片短索引机制**：
  - 新增 `internal/core/image_index.go`（`ImageIndex` 999 槽环形映射 `001`–`999` -> 本地图片路径，同路径自动复用索引）。
  - 在 `context.go`（Layer 2 入站图片渲染 `[图片 [img:001]]` + `# 运行约定` 提示）与 `engine.go`（Layer 1 落盘保留 `[img:XXX]`、工具回传图自动标号）贯通索引透传。
  - 在 `art_draw`、`art_asset`、`send_message`、`send_master_private` 适配 `[img:XXX]` 解析（无 `master_only` 群聊拦截），`go vet`/`go test`/编译通过并重启 `snowball.service` 生效。

- 2026-12-11 00:13：重启用户级 `snowball.service`，健康检查通过；NapCat `127.0.0.1:3001` 拒绝连接，Snowball 正在重连。

- 2026-12-11 00:15：启动 NapCat（QQ 3580583831），OneBot WS 端口 3001 已监听，Snowball 已恢复连接。

- 2026-12-11：对照 Yuki 迁入 DashScope 生图；Snowball 画图实现参考图顺序绑定和 Magpie 8 图、蒙版、显式参数保护及有界后台任务。定向测试通过，已编译 `bin/snowball-art`；未调用付费生图接口，也未重启服务。

- 2026-12-11：比对 Snowball 与 `../Yuki` 的发言节律及现有日志。精力与基础评分参数一致，主要差异是会话续聊窗口、主动插话限频、点名防抖与跨会话排队，以及模型可二次选择静默。原版还自带冷场破冰和等待回音。仅诊断，未改业务代码或运行配置。

- QQ 入站：同会话按 NapCat 帧顺序提交，戳一戳与待处理消息合批；已接纳的消息先写聊天历史，再分流到指令、静默或模型。保留群/私聊准入，休眠群和非白名单 BOT 只入库。定向回归通过，未部署。

- 2026-12-11：定位两次带 `[SILENT]` 的误发：日志为 `fallback_text`，未调用 `send_message`。纯文本兜底只识别整段静默标记，正文拼接标记仍会直接发送。仅诊断，未改发送逻辑。

- 2026-12-11：用合成参考卡各向 Magpie `images/edits` 提交一次 8 图与 9 图请求，均被 Cloudflare HTTP 403（1010）拦截，未返回成图，无法据此判断 API 参考图上限。

- 2026-12-11：移除聊天引擎的纯文本自动发送。点名时未显式发送可催促一次，仍未调用 `send_message` 则保持静默；回归验证纯文本、尾随 `[SILENT]` 与显式发送均通过。基于线上相邻版本 `2d905cd` 隔离编译本次补丁，重启 `snowball.service`，健康检查通过，NapCat 已重连；未一并部署绘图和 QQ 入站改动。

- 2026-12-11：同一 Magpie 公开 `/openapi.json` 无凭证对照：Python urllib 返回 403/1010，Go net/http 与 curl 均返回 HTTP 200（HTTP/2）；Snowball 日志确认 00:37:06 双资产任务出图成功。此前拒绝发生在测试客户端访问层，不能用于判断参考图上限。

- 2026-12-11：Go net/http 以真实 Magpie `/v1/images/edits` 重复 `image` 字段实测，8 图（54.606s）和 9 图（33.801s）均 HTTP 200，成图中按序还原所有卡片（9 图含棕色 9/CRESCENT），证明 API 至少支持 9 张；请求 1024x1024 实返 1254x1254。未测试更高张数，未改配置。

- 2026-12-11：Magpie 参考图上限实测：16 张 HTTP 200（39.0s），成图还原首/中/尾校验码，含第 16 张 NTWP；32 张 HTTP 400，明确提示 `at most 16 image inputs are supported`。Snowball 对该端点默认从 8 对齐到 16；定向测试和编译通过，未重启服务。

- 2026-12-11：已将 Magpie 16 参考图版本部署到 `bin/snowball` 并重启用户级 `snowball.service`，服务运行和 `/health` 检查正常。

- 2026-12-11 01:54：排查 Yuki 不回复：NapCat 与 Snowball 连接正常；rua/gemini-3.8-flash 连续两次约 89s/117s 返回空 SSE（tok=0、无文本、无工具），现有 addressed 催促后仍为空，因此没有调用 send_message。

- 2026-12-11：排查 12-10 晚安海报漏发：NapCat 23:02 断线且 3001 拒绝连接，23:30 定时任务已生成两群海报但发送失败，次日 00:15 恢复连接。已用 Yuki 的 QQ 账号向原两群补发原图，OneBot 均返回成功（消息 ID：1772050876、662789533）；未改定时配置。

## 2026-12-11
- **深度融合女仆长 Mio 分立任务执行器落地并上线**：
  - 彻底打破外挂 CLI/一次性 Subagent 范式，在 `internal/maid/` 实现纯 Go 零 CGO 原生分立任务执行器（`core.MaidService` 解耦契约），包含独立无口萝莉女仆长人设 `seed/maid/PERSONA.md`、双层记忆（只读引用 `/home/asumi/.dsh/memory/USER.md` + 增量写入 `seed/maid/GLOBAL.md` + `<repo>/.dsh/MEMORY.md` / `seed/maid/projects/<slug>.md` 快照守卫）、SQLite `maid_jobs` 活体工单持久化与自动语境切片装填器（频道近 18 条对话 + 关联原图 `[img:XXX]` + 档案 + Top-3 日记）。
  - 借鉴 DSH 反推实现全权电脑操作工具箱：纯 Go Linux PTY 持久 `bash`（跨调用保留 `cwd`/环境变量/conda、`source` 临时脚本免转义）、多会话交互 `terminal`（`open`/`send`/`read`/`signal`/`list`/`close`）、`read_file`/`write_file`/`edit_file`/`glob_files`/`grep_search`，并无缝复用主引擎 `browser`/`biandan`/`web`/`document`/`art`/`qq_action` 工具。
  - 实现四层防烧钱输入保护与 DeepSeek KV Cache 友好循环：Base64/data-URI/超长编码块自动折叠、`read_file` 图片安全视觉缩放与二进制硬拦截（同步加固 `internal/llm/image.go` 拒绝超大不可解码原始图）、单次输出超 10K runes 自动 Spill 落盘、全静态 System Prompt + 固定前排工具序 + Append-Only 历史 + 64K 软剪枝 / 100K 硬熔断。
  - 主脑 Yuki 升级为 3 工具（`maid_dispatch`/`maid_reply`/`maid_control`），支持 `ask_yuki` 挂起请示/淡淡劝阻、运行中半路加塞 Steer、结构化托盘交付（自动登记 `[img:XXX]` + `report.md` 抽屉）与进程组 `SIGKILL` 静默叫停。
  - 验证与上线：`go vet ./...` 0 警告，`internal/maid` / `internal/core` / `internal/memory` / `internal/llm` 定向单测全部通过（0.8s），`CGO_ENABLED=0` 静态单文件 `bin/snowball`（15 MB）编译并在 `config.yaml` 启用 Mio（`provider_name: deepseek`、`deepseek-chat`），平滑重启上线，日志确认 `[MAID] initialized name=Mio provider=deepseek(deepseek-chat)` 与 `/health` 正常。
  - 线上实测复盘与快速热修：Mio 15 步全套自检（`45.7s`，`tok=317496`，**DeepSeek 缓存命中 `305536 / 96%`**）成功验证全工具链并揪出沙箱启动残留坏证书环境变量（`CURL_CA_BUNDLE`/`SSL_CERT_FILE` 等指向失效 `/tmp/proxy_cert_*.pem`）；随即在 `internal/maid/shell.go` 新增 `sanitizeHostEnv` 自动清理失效 CA 变量、在 `internal/maid/context_brief.go` 改为仅在显式引用或当轮触发时才首轮挂载视觉图片，重新静态编译并以彻底清理环境变量的方式平滑重启上线。
  - 提示词去中二化：清理 Yuki 与 Mio 两侧所有「女仆长 / 托盘 / 宅邸 / 敲门 / 老爷 / 抽屉 / 吐槽引导」等过重舞台剧措辞，统一为清爽中性的后台任务文案与自然简洁的无口 Mio 人设（`seed/maid/PERSONA.md`），定向测试通过并重新编译重启生效。
- 2026-12-11 23:55：排查 `1057020972` 群 12-11 晚安海报漏发：23:31 定时触发后 Yuki 已完成配图 `yuki_art_20261211_153201_4093034999.png`，但 23:32:01 收到 `art_done` 回调轮未调用 `render_diary_poster` 且空返；已通过本地 webhook（`127.0.0.1:18782/event`，预加载 `poster` 并附带已画配图路径）移交 Yuki 自行补发，23:54:55 成功生成并发送 `poster_1057020972_2026-12-11.png`。

## 2026-12-12
- **空响应静默重试 + 空回复彩蛋落地并上线**：在 `internal/core/engine.go` 区分模型主动 `[SILENT]` 与端口真·空响应（`Content=="" && len(ToolCalls)==0`）；真·空响应先原样静默重试 1 次（保 KV Cache、不耗业务步数），若仍为空且本轮允许出站未发言，则发送空回复彩蛋（优先实时读取 `seed/assets/empty_reply.{png,jpg,jpeg,gif,webp}` 经 `OutboundMessage.StickerFiles` 以 QQ `sub_type=1` 表情包发出，缺失时回退短文案），不污染聊天历史与日记，并在 `[TURN] ok` 日志记录 `empty_retries` / `empty_egg`。`internal/core` 与 `internal/channel/napcat` 定向单测全过，已重新静态编译 `bin/snowball` 并重启上线。

## 2026-12-12 首选模型切到 OpenAI gpt-6.3-astra（/v1/responses 协议）
- 新 key 探测：`gpt-6.3-astra` 存在；该代模型（6.3/6.2-astra、6-luna、6.1-terra、5.6-sol）在 `/v1/chat/completions` 上**禁用函数工具**，且不收 `max_tokens`；`gpt-5.5` 不收 `temperature≠1`。只有 `/v1/responses` 能带工具。
- 新增 `internal/llm/responses.go`（payload 映射 + SSE 解析 + usage 映射）与 `internal/llm/responses_test.go`；`client.go` 按 `provider.api: responses` 分流；`config.ProviderConfig` 新增 `api` 字段与 `UsesResponsesAPI()`。responses 线路**不转发 temperature**（模型拒绝）。
- `config.yaml` 首位 provider 改为 `openai / gpt-6.3-astra / api: responses`，`rua`、`deepseek` 保留为降级备选；`config.example.yaml` 补注释示例。
- 单次真实调用验证（`openai(gpt-6.3-astra)`，1 次 2.4s，工具解析正常），重启后日志 `provider=openai(gpt-6.3-astra)`，health ok。提交 `cb91ad8`。
- 待观察：`llm.max_tokens=1024` 是输出上限，推理模型的 reasoning tokens 也计入其中，长前缀下回复可能被截断；必要时上调或给 provider 指定 `thinking_effort`。
- 按机主确认：`llm.max_tokens` 1024→2048（给 reasoning tokens 留余量），`thinking_effort` 保持默认 medium（未下发 reasoning 参数），已再次重启（pid 145076），health ok。
- 机主再调：`llm.max_tokens` 2048→4096（未做测试），重启完成 pid 145195。

## 2026-12-12 日记召回对齐原版 Yuki：来源标注 + 6:2 软比例
- 机主反馈「Yuki 在别的群知道我其他群的消息」：查日志确认 818038143 群 13:11:52 复盘「额头画乌龟」来自 1057 群日记的 Layer 2 召回。对照 `/home/asumi/Yuki`：`modules/memory/rag.py` 的 `search_diaries` docstring 明写「取消按群聊硬过滤，对当前群聊和当前发言者做重排加权」，Snowball `scoreEntry` 的 0.15/0.05/0.15/0.50/0.30/180d/0.55 常数与之一致，故跨群召回本身是原版设定。
- 真正差异：原版**主动** `search_diary`（`core/maid/maid_tools.py`）有 6:2 软比例抽样 + `[本群]`/`[群:xxx]` 来源标注，Snowball 两者都缺，模型因此把外群往事讲成本群现场。
- 已改：`memory.Seed.GroupName` 解析 `memory/groups/<gid>.md` 标题；`core.Engine.RecallOriginTag` 输出 `[本群]/[本对话]/[群:<名>]/[未标注]`，Layer 2 尾注与 `search_diary` 结果都带标签，尾注头部提示「[群:…] 是别的群的事，别当当前对话情节」；`search_diary` 改为 48+ 候选、本群:别的群 ≈ 3:1 软比例 + 空位互补，输出含各组条数抬头。
- 定向单测 `./internal/memory ./internal/core` 通过，`bin/snowball` 重新静态编译，提交 `ab368f0`；13:18 平滑重启上线（pid 151326），`/health` ok、`napcat ws connected`、diaries=7251、provider=`openai(gpt-6.3-astra)`。
