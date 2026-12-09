# Snowball

> Yuki v2 — 基于 Go 的极简、事件驱动 Clean-Room 拟人化数字伙伴内核（`CGO_ENABLED=0` 单文件 ~11 MB）。
>
> **核心宣言**：连续独一的第一人称记忆即个体。只要便携目录 `seed/` 不丢失，Yuki 就能随时重建完整连续的生命史。

## 文档索引

- 架构设计与模块地图：[docs/architecture.md](docs/architecture.md)
- 运维、配置调优与日志排障：[docs/operations.md](docs/operations.md)

## 核心特性

- **双轨透明记忆**：`seed/` 下明文 Markdown 档案（只读 `SOUL.md`、`NOTEBOOK.md`、按群物理隔离的 `memory/groups/<gid>.md`、`memory/people/*.md`、`ongoing.md`）+ 单文件 SQLite `state.db`（7,116+ 条日记、FTS5、66 张标注表情包、群黑话）。
- **零远程延迟语义检索**：本地无损 FP32 ONNX Sidecar（零 PyTorch 运行时，余弦一致性 `1.000000`）+ Go 内存全量点积，端到端 7k+ 日记双池检索 ~40 ms；Sidecar 离线自动降级纯 FTS5。
- **Prefix-Safe 三层上下文**：按频道静态前缀 + 中性 `user` 时间轴 Epoch 冻结历史 + 用完即焚的 Layer 2 动态尾注，实测 DeepSeek KV Cache 命中率 **64%–83%**。
- **水位线微切片日记 + 凌晨静默沉淀**：按自然时段自动切分 1~3 则 80~150 字第一人称主题短记（附 `title`/`people`/`mood`），每天凌晨静默更新各群档案与小本本（写前 `.snapshots/` 自动备份）。
- **`RhythmGuard` 有机节律**：融合 Yuki 精力值、生物钟、`rag_interest` 话题激素、主人偏爱与防刷屏硬护栏（两档防抖 30s / 1.8s、休眠群默认关、搭档隔离、Bot 防套娃、闭麦）。
- **可扩展外设底座**：双模后台小女仆（内置 Go 分身 + 宿主机直连 `dsh`，`#1/#2` 并行与 `stop_maid` 硬叫停）+ 标准 stdio/HTTP MCP 懒加载客户端。

## 快速开始

```bash
# 1. 编译静态单文件
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/snowball ./cmd/snowball

# 2. 本地终端试聊
cp config.example.yaml config.yaml
./bin/snowball chat -config ./config.yaml -thought

# 3. 常驻运行（接入 NapCat，日志落盘 logs/snowball.log）
./bin/snowball run -config ./config.yaml -log ./logs/snowball.log
```
