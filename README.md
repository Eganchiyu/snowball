# Snowball

> Yuki v2 — 基于 Go 的极简、事件驱动 Clean-Room 拟人化数字伙伴内核。
>
> **核心宣言**：连续独一的第一人称记忆即个体。只要便携目录 `seed/` 不丢失，Yuki 就能随时重建完整连续的生命史。

## 架构概览

完整架构设计与取舍见 [docs/architecture.md](docs/architecture.md)。

- **双轨记忆**：
  - 静态明文 Markdown：`seed/SOUL.md`（只读）、`seed/NOTEBOOK.md`（小本本）、`seed/memory/groups/<gid>.md`（群专属永久档案）、`seed/memory/people/*.md`、`seed/memory/ongoing.md`。
  - 情景日记与状态库：`seed/state.db`（纯 Go SQLite WAL + FTS5 + 内存 768d float32 向量缓存，~1.5ms 全量检索 7,116+ 条日记）。
- **零远程延迟语义检索**：本地 INT8 ONNX Sidecar（`sidecars/embed_onnx/server.py`，基于 `text2vec-base-chinese`，~10ms、无 PyTorch 运行时依赖）；不可用时自动优雅降级为纯 FTS5。
- **Prefix-Safe 三层上下文**：静态频道前缀 + Epoch 冻结历史 + 当轮临时尾注（动态召回 + 群黑话，用完即焚不入历史），兼顾 KV Cache 高命中与可控 Token 成本。

## M0 快速命令

```bash
# 1. 从旧 Yuki 无损迁移 7,116+ 条日记、小本本、黑话与表情包缓存
~/miniconda3/envs/yuki/bin/python scripts/migrate_from_yuki.py \
  --src /home/asumi/Yuki --dst ./seed

# 2. 离线导出 text2vec-base-chinese INT8 ONNX
~/miniconda3/envs/yuki/bin/python scripts/export_embed_onnx.py \
  --src /home/asumi/Yuki/models/text2vec-base-chinese \
  --dst ./models/text2vec-base-chinese-onnx

# 3. 启动极轻本地 ONNX Embedding Sidecar（约 10ms/句）
~/miniconda3/envs/yuki/bin/python sidecars/embed_onnx/server.py

# 4. 编译并测试 Go 内核与 7,116 条日记实测检索
CGO_ENABLED=0 go build -o bin/snowball ./cmd/snowball
./bin/snowball stats -seed ./seed
./bin/snowball search -seed ./seed "熬夜写论文好累"
```
