# Snowball 跨会话开发交接文档（Handoff）

> 更新时间：2026-12-09 18:26 (UTC+8) | 当前基线：`main @ 656b693`
> 本文档面向新开启的 Agent Session，用于 30 秒内完成上下文召回、设计语言对齐与无缝续写开发。

---

## 1. 新 Session 冷启动必读顺序

开展任何代码改动前，请按顺序读取以下文件（无需通读旧日志）：
1. 全局偏好：`/home/asumi/.dsh/memory/USER.md`
2. 项目记忆：`/home/asumi/snowball/.dsh/MEMORY.md`
3. 现态架构：`/home/asumi/snowball/docs/architecture.md`
4. 运维手册：`/home/asumi/snowball/docs/operations.md`
5. 本文档：`/home/asumi/snowball/docs/HANDOFF.md`

---

## 2. 继续开发必须参考的两个仓库（取其精华、明确边界）

**Snowball（`/home/asumi/snowball`）** 是 Yuki v2 的**非等价 Clean-Room Go 重构**，核心宣言是「**连续独一的第一人称记忆即个体**——只要便携目录 `seed/` 不丢失，Yuki 即可在任何环境延续完整的生命史」。后续填血肉时，需同时参照以下两个仓库：

### 2.1 旧版 Yuki 仓库（本地：`/home/asumi/Yuki`）
- **定位**：Yuki 真正的人格灵魂、历史资产库与经过实战验证的交互体验来源。
- **重点参考的文档与模块**：
  - 架构与记忆总览：`/home/asumi/Yuki/docs/architecture.md`、`/home/asumi/Yuki/.dsh/MEMORY.md`
  - 浏览器 v2 成熟引擎（Snowball 已通过 MCP Sidecar 直接复用）：`/home/asumi/Yuki/docs/browser-focus-architecture.md`、`/home/asumi/Yuki/core/browser_driver.py`、`/home/asumi/Yuki/core/browser_tree.py`、`/home/asumi/Yuki/core/tools/tools_browser.py`
  - 聚焦模式理念：`/home/asumi/Yuki/docs/focus-mode-paradigm.md`
  - 自主轮沙盒与公网展柜闭环（P0–P8）：`/home/asumi/Yuki/docs/autonomous-architecture.md`、`modules/autonomous/`（多源灵感、`Yuki's Corner` 展柜 `http://111.229.105.41/`、回群高涨期）
  - 手机 ADB 操控与组合技自愈：`core/phone_driver.py`、`core/phone_macro.py`、`core/tools/tools_phone*.py`（目标机：华为 MAO-AL00 `2JPYD23819000295`）
  - 宿主机外置摄像头 + 桌面截屏 + Chrome 按需启停桥接（已常驻 `127.0.0.1:8779`）：`/home/asumi/Yuki/deploy/camera_bridge.py`
  - 资产与语料（Snowball 只读引用或已迁移）：`data/zako/`（`prompts.db` + `tag_map.sqlite`）、`output/assets/character/`（已迁入 `snowball/seed/assets/character/`）
  - 群聊截屏留念：`modules/shot_memory/`、`core/tools/tools_snapshot.py`
  - 小女仆 DSH 运行时与自进化准则：`/home/asumi/Yuki/docs/evolution-charter.md`、`/home/asumi/Yuki/deploy/dsh-runtime/`
- **明确不回迁的历史包袱**：
  - ChromaDB + PyTorch 运行时巨石（已由无损 FP32 ONNX + Go 内存点积替代）
  - 旧 L2–L5 五层冗余记忆与跨容器文件 IPC `maid_runner.py`
  - 表达习惯 `style_habits`（易梗小鬼化，按机主要求舍弃）
  - 全局互斥冻结全群的 `ModeAwarePipeline`
  - 重型历史原地覆写版 `FocusManager`（Snowball 层天然不持久化 tool 垃圾，改用轻量软聚焦即可）

### 2.2 Albedo 仓库（GitHub：`https://github.com/Sparrived/albedo.git`）
- **定位**：临雀（Sparrived）为月白打造的纯 Go 极简事件驱动内核，代表 Snowball 的底层工程审美与外设 MCP 解耦标杆。
- **获取方式**：本机无常驻目录，按需浅克隆至临时/scratch 目录查阅（需走本机 Clash 代理 `http_proxy=http://127.0.0.1:7890 https_proxy=http://127.0.0.1:7890 git clone --depth 1 https://github.com/Sparrived/albedo.git ...`）。
- **重点参考的模块与文档**：
  - 总体与部署解耦：`README.md`、`docs/DEPLOYMENT.md`（Streamable HTTP/stdio MCP Sidecar 分层、Webhook `:8930/event` 异步回推、零 LLM `/slash` 快捷路由）
  - 极简事件内核：`internal/core/{loop.go,guard.go,midturn.go,parallel_tools.go,vision_prune.go,slash.go}`（`idle_wander` 空闲漫游、并行只读工具、回合内插话续接）
  - 群梗/黑话精细运营：`docs/meme/albedo_meme_design.md`、`internal/meme/`、`internal/tools/meme.go`（`meaning + vibe` 语境标注、边界安全匹配、`manage_meme` 主人教梗/置顶/禁用与 CLI `meme inspect`）
  - 世界感知与实用工具：`internal/sensor/`（RSS/Atom、HTTP Diff、Webhook）、`internal/tools/{world.go,document.go,video.go,web_image.go}`（`web_search`/`web_fetch`/`read_document`/`watch_video`）、`internal/channel/napcat/card.go`（长文/代码块 Markdown 渲染为卡片或合并转发防刷屏）
  - 手机 MCP 方案：`docs/phone_mcp_plan.md`、`mcp/phone_mcp.py`（`uiautomator2` + `ADBKeyboard` + 闲置自动息屏 + 批量 `batch`）

---

## 3. 机主偏好的设计语言与工程铁律（必须严格遵守）

1. **极简、解耦、纯 Go 零 CGO 心脏**：
   - 主内核保持 `CGO_ENABLED=0` 静态单文件（`modernc.org/sqlite` + 标准库为主），不引入重型 Python/PyTorch 运行时进主进程；重外设（如浏览器、未来手机 MCP）通过标准 JSON-RPC 2.0 MCP Sidecar 解耦挂接。
2. **Prefix-Safe 三层上下文 & KV Cache 经济模型（核心防烧钱铁律）**：
   - **Layer 0（按频道绝对静态前缀）**：`SOUL.md` + `NOTEBOOK.md` + `memory/groups/<gid>.md`（私聊为 `people/master.md`）+ `ongoing.md` + 静态运行约定 + 延迟工具组 1 行摘要。**严禁**把时间戳、每轮变化的召回内容、或 900 tokens 的领域长指南（如艺术总监指南、15 角色清单）塞进 Layer 0；**严禁**在聚焦期篡改 System Prompt 或重排前排 Eager Tools 顺序（否则瞬间击穿上游 KV Cache！）。
   - **Layer 1（Epoch 冻结历史）**：严禁逐条滑窗踢头；以中性 `role="user"` 时间轴呈现历史（防 Few-Shot 模仿导致模型忘调 `send_message`）；**严禁持久化** `role="tool"` 原始大段输出、预览图、长领域指南或冗长系统提示（通过 `Event.HistorySummary` 仅落盘 1 行紧凑摘要，达到 60 条且间隔 ≥30 分钟时微切片写日记推进 Epoch）。
   - **Layer 2（当轮临时尾注，用完即焚）**：仅放当轮时间戳、Top-5 召回日记、零 LLM 匹配群黑话、在跑小女仆/画图进度行、~45 tokens 轻量聚焦提醒、当轮新消息与多模态图片。
3. **渐进式披露 + 轻量跨轮软聚焦（Soft Focus Lease）**：
   - 重型能力默认注册为 `DeferredToolGroup`（平时 0 Schema 污染），需要时经 `load_tools` 或零 LLM 快捷指令（如 `/抽图`）按需挂载（追加在 Eager Tools 尾部）。
   - 领域长指南仅在**首次进入软聚焦**那一轮一次性投喂，连续多轮同域操作跳过重复灌入（省 ~900 tokens/轮），显式收起（如 `art_finish`）或连续 4 轮闲置自动退场。
4. **异步非阻塞体验**：
   - 耗时 15s+ 的操作（画图 `art_draw`、小女仆重活 `delegate_to_maid`）一律后台异步跑，工具立刻返回不卡死群聊；完成后自动交付或通过统一 `Event` 回调唤醒 Yuki 自然点评。
5. **高权限亲手操作 & 最小安全红线**：
   - 机主希望 Yuki 权限偏大、能亲手操作电脑/浏览器/手机（手机隔离环境无需支付密码框拦截）；
   - 两条硬红线绝不越界：
     1. `seed/SOUL.md` 代码级只读（任何工具不可改写），`NOTEBOOK.md` / `memory/**/*.md` 写前自动 `.snapshots/` 备份并限字数；
     2. **绝不误杀机主自己开的 Chrome**（严格遵守「谁拉起谁关闭」）；宿舍摄像头原图严禁发群。
6. **协作与开发习惯**：
   - 回复**始终使用简体中文**；
   - 设计类需求**先给方案 + 取舍**再动手；实施**按阶段小步推进**，每阶段跑**定向短耗时单测**（禁止跑超长耗时基准或全量慢套件）、提交 `git commit`、更新 `memo/Log.md` 和 `.dsh/MEMORY.md`；
   - 文档坚持「**现态唯一事实源**」，改完同步更新 `docs/architecture.md` / `docs/operations.md`，不留过期设计稿；
   - 画图抽卡尺度接受 `G + S + Q`（**严禁 `E`**）；发 QQ 文件统一走 NapCat `upload_group_file` / `upload_private_file`。

---

## 4. 目前已完成的工作清单（截至 `656b693`）

| 阶段 | Commit | 已落地内容 |
| :--- | :---: | :--- |
| **M0 底座与迁移** | `b5375f0` | Go 1.24.13 环境、纯 Go SQLite WAL+FTS5 + 内存 768d 向量双池检索（37–47ms）、无损 FP32 ONNX Sidecar（`127.0.0.1:18781`，零 PyTorch，余弦 `1.000000`）、无损迁入 Yuki `7,116+` 条日记、1,081 条黑话、3,231 条表情包缓存与全部 Markdown 档案 |
| **M1 对话内核** | `b5d17c5` | 多 Provider 120s 熔断故障转移、Prefix-Safe 三层上下文、水位线微切片日记（后经 `96f8296` 升级为 60 条+30 分钟双门控、150–260 字）、凌晨 3 点静默记忆整理、零 LLM 群黑话匹配 |
| **M2 群聊闭环** | `6c0cb75` | 原版 Yuki `SOUL.md` 无损迁入、`RhythmGuard`（精力×生物钟×话题激素×防刷屏护栏）、两档防抖（30s 普通 / 1.8s 点名）、单写者 `Runtime` + 回合内续接 `activeTurnInbox`、后台黑话挖掘器、NapCat OneBot v11 WS 适配器、66 张带向量表情包语义选图（`sub_type=1`） |
| **M3 小女仆与 MCP** | `750302a` | 双模后台小女仆 `MaidPool`（`#1/#2` 并行、Layer 2 进度行、`stop_maid` 进程组 `SIGKILL` 硬杀、支持内置 Go `subagent` + 宿主机直连 `dsh`）；标准 stdio / Streamable HTTP MCP 客户端（支持多模态 base64 图片回传） |
| **血肉阶段一：QQ 完整对话** | `08bb676` | 纯 Go 本地图片等比缩放 JPEG `data:` URI 内联（`internal/llm/image.go`，已开 `deepseek-chat` 原生视觉）；入站图片缓存 `seed/media_cache/`（7d/500MB 自动清理）+ 新表情包后台异步识图入库；补齐 JSON/XML 卡片、`file`/`video`/`record`/`face`、`poke`/被 `@` 群名片解析、洁净 `reply` 引用与 `[#msg_id]`；出站补齐 `images`/`files`/`reply_to`/`at`、`send_master_private`、昵称版 `qq_poke` 与 `qq_action`（群成员/用户信息/群文件浏览与下载/群历史/点赞）；收紧 `active_window` 减少低精力空转 `[SILENT]` |
| **血肉阶段二：纯 Go 画图 + 完整软聚焦迁移** | `2ea68fa` + `656b693` | 迁入 18 张角色原图、15 条 `seed/art_assets.json`、`art_gacha_pools.json` 并只读挂载 `Yuki/data/zako`；完整迁入二次元艺术总监长指南、`BuildReferenceLegend` 多图防串脸绑定、异步非阻塞 `art.JobPool`（立刻返回、同群并行、画完自动发图 + 回调 `art_done` 携成品预览自检）；新增轻量跨轮软聚焦 `SoftFocusManager`（`internal/core/focus.go`，4 轮闲置退场 + `art_finish`）与 `Event.HistorySummary`（确保 900 tokens 长指南绝不残留在 Layer 1、连续 `/抽图` 跳过重复灌入）；`llm.max_tool_steps` 放宽至 `15` |
| **血肉阶段三：浏览器 MCP Sidecar** | `a8990bf` | `sidecars/browser_mcp/server.py`（stdio JSON-RPC 2.0，stdout 隔离防污染），零拷贝复用 Yuki v2 浏览器引擎（宿主机 Chrome 9222 登录态 + `8779` 按需自动启停 + 180s 闲置自动回收 + 声明式 `steps` 操作链 + Top 24 & 原生无障碍树双 HUD + 720p/高清 SoM 截图落盘与 MCP 图片双返回），以延迟组 `browser` 挂载 |

---

## 5. 当前运行态与常用命令

- **在线服务**（截至 18:26 均正常运行）：
  - `bin/snowball`：接入 NapCat `ws://127.0.0.1:3001`，日志 `/home/asumi/snowball/logs/snowball.log`（PID 见 `logs/snowball.pid`）
  - `embed_onnx/server.py`：`127.0.0.1:18781`（PID 见 `logs/embed_onnx.pid`）
  - 宿主机 `camera_bridge.py`：`127.0.0.1:8779`（提供 `/chrome/start` `/chrome/stop` 与 `/capture`）
  - 旧 Docker Python `yuki` 容器已停用，避免双连 NapCat。
- **线上 `config.yaml` 当前开关状态**（`config.yaml` 不入 git）：
  - `providers`：单节点 `deepseek`（`deepseek-chat`，`native_vision: true`）；如需多节点容灾可随时把 `Yuki/configs/config.yaml` 里的 `CPA-gemini`/`rua-gemini` 填进来；
  - `art.enabled: true`（`magpieimage.sualoom.com/v1`，`gptfree-pool/gpt-image-2.6-sunburst`）；
  - `mcp`：已挂载 `browser`（`eager: false`，3 工具：`open`/`action`/`close`）；
  - `camera_bridge_url: ""`、`maid.default_backend: "off"`（底座已通电就绪，按需在 `config.yaml` 开启）；
  - 群应答开关：仅开启测试群 `1057020972`，其余目标群默认休眠（可群内发 `/开启` 随时打开）。
- **编译、测试与平滑重启**：
  ```bash
  export PATH="/home/asumi/.local/go/bin:$PATH"
  cd /home/asumi/snowball
  go vet ./... && go test ./internal/core/... ./internal/art/... ./internal/channel/napcat/... ./internal/llm/...
  CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/snowball ./cmd/snowball

  # 重启前务必清除临时代理环境变量！
  kill "$(cat logs/snowball.pid)" && sleep 1
  env -u http_proxy -u https_proxy -u HTTP_PROXY -u HTTPS_PROXY -u all_proxy -u ALL_PROXY \
    setsid /home/asumi/snowball/bin/snowball run \
    -config /home/asumi/snowball/config.yaml \
    -log /home/asumi/snowball/logs/snowball.log \
    </dev/null >/dev/null 2>&1 &
  echo $! > logs/snowball.pid
  ```

---

## 6. 下一阶段待做事项与线上观察（建议顺手优先处理）

### 6.1 刚从实时日志发现的两个小毛刺（高性价比优先修）
1. **休眠群跳过新表情包异步打标**：当前 `napcat/adapter.go::parseSegments` 在 `RhythmGuard` 判定 `group_dormant` 之前就对未缓存表情包触发了 `enqueueStickerCaption`，导致休眠群（如 `920735739`、`818038143`）的新表情包也会调一次视觉 LLM 打标。建议在 `parseSegments` 传入 `isActiveGroup` 标志，休眠群只读已有缓存、不触发新 LLM 打标，进一步省 Token。
2. **线上 `organic_score` 唤醒阈值与混合批次 `@别人` 过滤**：日志中 30s 攒批若混入「A `@`了其他 BOT + 其他人闲聊」，综合分刚好踩线（51~52/50）容易唤醒后输出 `[SILENT]`；可按实际群聊体感微调 `rhythm.reply_threshold`（如 `50 -> 56`）或在全批主体为 BOT 互动时收紧唤醒。

### 6.2 下一批「填充血肉与体验感」候选模块（按需与机主排优先级）
1. **开启既有已备齐能力**：
   - 通电 `camera_bridge_url: "http://127.0.0.1:8779"`（延迟组 `vision::capture_frame` 瞄一眼哥哥桌面与屏幕）；
   - 通电 `maid` 双模后台小女仆（`subagent` + 宿主机直连 `dsh`，并验证 `#1/#2` 并行与 `stop_maid`）；
   - 配置多 Provider 故障转移队列（如 `CPA-gemini` + `rua-gemini` + `deepseek`，支持 `/切换` 热切）。
2. **联网信息、文档与视频感知（参考 Albedo）**：
   - `web_search`（Tavily / DuckDuckGo）、`web_fetch`、`read_document`（PDF/Word/Excel/PPT/Markdown 直读）、长文/代码块防刷屏卡片或合并转发发送。
3. **手机自动化 MCP Sidecar（参考 Yuki 华为 ADB + Albedo `phone_mcp.py`）**：
   - 封装为延迟组 `phone`，复用软聚焦租约与 `PruneOldVisionMessages`。
4. **自主生活感与世界感知（参考 Yuki 自主轮 P8 + Albedo `idle_wander`/Sensor）**：
   - 轻量化「空闲漫游 + 造物工坊 + `Yuki's Corner` 公网展柜一键上架」闭环，以及 RSS / Webhook 世界感知。
5. **群黑话运营与群聊截屏留念**：
   - 借鉴 Albedo `internal/meme` 给黑话增加 `vibe` 语境标注、边界安全匹配与 `manage_meme`（主人教梗/置顶/禁用）；按需迁移 Yuki `shot_memory` 群聊截屏留念。
6. **生产化常驻托管**：
   - 为 `snowball` 和 `embed_onnx` 补齐用户级 `systemd` 服务与优雅日志轮转（替代当前手动 `setsid`）。
