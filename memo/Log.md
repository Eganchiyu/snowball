# 开发日志

## 2026-12-09
- **M0 底座、数据迁移与双池检索引擎完成**：
  - 安装用户级 Go `1.24.13`（`~/.local/go/bin/go`），初始化 `/home/asumi/snowball` 仓库并落盘架构文档 `docs/architecture.md`。
  - 实现 `scripts/migrate_from_yuki.py`，只读无损从 `/home/asumi/Yuki` 迁出 `7,116` 条日记（全部含原始 768 维向量）、`1,081` 条群黑话、`3,231` 条表情包缓存及 `SOUL.md` / `NOTEBOOK.md` / `memory/groups/*.md` / `memory/people/master.md` / `memory/ongoing.md`（跳过 `style_habits`）。
  - 实现 `scripts/export_embed_onnx.py` 与零 PyTorch 依赖的 `sidecars/embed_onnx/server.py`；实测发现 `text2vec-base-chinese` 动态 INT8 量化存在 ~0.09 余弦漂移，果断锁定无损 FP32 ONNX（与原始 PyTorch 余弦一致性 `1.000000`）。
  - 实现 `internal/memory/`（`Seed` 读写与字数/快照守卫、`Store` 纯 Go SQLite WAL+FTS5 + 内存 float32 双池检索与 180 天半衰期重排、`Embedder` 接口与优雅降级）及 `cmd/snowball`（`stats` / `search`）。
  - 验证：`go test -v ./...` 全部通过；端到端 7,116 条真实日记双池检索耗时 `37–47 ms`，语义模糊联想准确命中。
- **当前状态**：M0 已验收提交，准备进入 **M1（最小可用对话内核 + Prefix-Safe 三层上下文 + 微切片日记 + 凌晨整理 + `snowball chat`）**。
