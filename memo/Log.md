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
- **当前状态**：M0–M1 已验收提交，准备进入 **M2（RhythmGuard 精力×激素×防刷屏 + NapCat OneBot v11 + 群开关与指令 + 表情包）**。
