# Workspace Memory (Snowball)

## 项目定位
- **Snowball**（`/home/asumi/snowball`）：Yuki v2 的非等价 Clean-Room Go 重构，吸收 Albedo 的极简事件物理原语与透明 Markdown 记忆柜，完整保留 Yuki 的 7,116+ 条第一人称日记、精力值/话题激素有机节律、多 Provider 故障转移与群黑话。
- 唯一架构权威源：`docs/architecture.md`。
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
- **M2 已完成（2026-12-09）**：
  - `seed/SOUL.md` & `scripts/migrate_from_yuki.py`：一字不差迁入原版 Yuki `core/prompts.py::get_base_setting()` 核心人格与表达边界。
  - `internal/core/rhythm_guard.go`：`RhythmGuard` 融合 Yuki 精力值 + 生物钟 + 话题激素（`rag_interest`）+ 主人偏爱与 Albedo 双态防刷屏（群开关默认休眠、搭档隔离与追问上限、纯表情包/`@别人`/Bot 防套娃/闭麦、`/查询` 一行状态简报）。
  - `internal/core/{midturn,runtime}.go`：单写者统一事件循环、防抖聚合、`SplitBatchByMaster` 权限切片、`activeTurnInbox` 回合内续接、`CoalesceSameChannelMessages`、30s Ticker 驱动自唤醒与每日凌晨定时静默整理。
  - `internal/jargon/miner.go`：随 Epoch 写日记异步触发的并发受限后台群黑话挖掘器（绝不学 `style_habits`）。
  - `internal/channel/napcat/adapter.go`：OneBot v11 WS 适配器（断线重连、群/私聊消息与戳一戳、4 层合并转发展开、多气泡节奏发送、表情包抽样、0-LLM 快捷指令 `/开启 /关闭 /切换 /查询 /刷新 /日记 /整理`）。
  - `internal/tools/builtin.go` & `cmd/snowball/main.go`：新增 `schedule_wake`/`cancel_wake`/`qq_poke` 与延迟加载工具组 `vision::capture_frame`（直连宿主机 8779 桥接，硬守群禁发原图），并支持 `snowball run` 常驻启动。
- **下一步（M3）**：后台隔离分身 `spawn_task` + 标准 MCP 客户端（stdio/HTTP）将现有 Python 外设（`browser` / `phone` / `art_gacha`）作为极薄 MCP Sidecar 按需懒加载挂载。
