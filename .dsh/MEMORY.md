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
- **M1 已完成（2026-12-09）**：
  - `internal/config`：YAML 配置 + `${ENV_VAR}` 展开 + 有序多 Provider 队列配置（附 `config.example.yaml`）。
  - `internal/llm`：OpenAI-Compat 流式 SSE + 多渠道熔断顺延（120s 恢复）+ `/切换` + 非视觉节点自动降级 + `CachedPromptTokens` 跨厂商解析。
  - `internal/jargon`：群黑话内存缓存 + 零 LLM 机械匹配（本群优先，不含 `style_habits`）。
  - `internal/core` + `internal/tools`：Prefix-Safe 三层上下文构建器（`BuildStaticSystemPrompt` + `BuildEpochMessages` + `PruneOldVisionMessages`）、水位线防复读微切片写日记（`ArchiveChannelDiaries`）、凌晨静默整理（`RunDailyConsolidation`，硬排除 `send_message`）、核心内置工具（`send_message`/`search_diary`/`memory_*`/`load_tools`）与 `snowball chat` 终端交互试聊（支持 `/状态` `/切换` `/日记` `/整理` `/退出`）。
- **下一步（M2）**：`RhythmGuard`（精力值 × 生物钟 × 话题激素 × Albedo 双态防刷屏）、`activeTurnInbox` 回合内续接、NapCat OneBot v11 WS 适配器、群开关持久化（默认休眠）、群聊指令（`/开启 /关闭 /切换 /查询`）、表情包与后台黑话学习。
