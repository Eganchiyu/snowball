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
- **当前状态**：Snowball Go（`diaries=7119`, `stickers=66`）+ 本地无损 ONNX Sidecar 正在在线运行，日志位于 `~/snowball/logs/snowball.log`。
