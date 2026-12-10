# Snowball

> **Yuki v2** — [yuki-chan-bot](https://github.com/Eganchiyu/Yuki-Chan-Bot) 的 Clean-Room Go 重构版：基于 Go 的极简、事件驱动拟人化数字伙伴内核（`CGO_ENABLED=0` 静态单文件 ~11 MB）。
>
> **核心宣言**：连续独一的第一人称记忆即个体。只要便携目录 `seed/` 不丢失，Yuki 就能随时重建完整连续的生命史。

---

## 与 yuki-chan-bot 的关系

**Snowball** 继承了初代 [yuki-chan-bot](https://github.com/Eganchiyu/Yuki-Chan-Bot)（Python + Docker 架构）的完整灵魂与记忆体系——包括 7,100+ 条第一人称日记、精力值/生物钟/话题激素有机节律、群黑话挖掘以及多 Provider 故障转移——同时将原本依赖容器、多进程 IPC 与 PyTorch 运行时的重型架构，收敛为纯 Go 单二进制 + 轻量 Sidecar 的极简内核。

---

## 核心特性

- **双轨透明记忆**：`seed/` 下明文 Markdown 档案（只读 `SOUL.md`、`NOTEBOOK.md`、按群物理隔离的 `memory/groups/<gid>.md`、`memory/people/*.md`、`ongoing.md`）+ 单文件 SQLite `state.db`（7,100+ 条日记、FTS5 全文检索、66+ 张标注表情包、群黑话）。
- **零 PyTorch 本地语义检索**：无损 FP32 ONNX Embedding Sidecar（余弦一致性 `1.000000`）+ Go 内存全量点积，端到端 7k+ 日记双池检索 ~40 ms；Sidecar 离线时自动优雅降级为纯 FTS5。
- **Prefix-Safe 三层上下文**：按频道静态前缀（Layer 0）+ 中性 `user` 时间轴 Epoch 冻结历史（Layer 1）+ 用完即焚的动态尾注（Layer 2），实测 DeepSeek KV Cache 命中率稳定 **64%–83%**。
- **水位线微切片日记 + 凌晨静默沉淀**：按自然时段增量切分 1~3 则第一人称主题短记（附 `title` / `people` / `mood`），每天凌晨静默沉淀各群档案与小本本（写前 `.snapshots/` 自动备份）。
- **`RhythmGuard` 有机节律**：融合精力值、24 小时三峰生物钟、`rag_interest` 话题激素、主人偏爱与防刷屏硬护栏（两档群防抖 30s / 1.8s、休眠群零消耗、白名单 Bot 防套娃）。
- **QQ 全富媒体 & 初雪手账卡片**：支持 NapCat OneBot v11 WS、合并转发、表情包智能选图、长文/代码块自动渲染 2× 高清「初雪手账」PNG 卡片 + 每日 `23:30` 定制群日记海报。
- **原生画图与 `[img:XXX]` 图片索引**：内置二次元画图流水线与角色资产库，支持多参考图防串脸绑定，群聊/工具图片自动分配 `[img:001]` 短索引供 `art_draw` / `art_asset` / `send_message` 直接引用。
- **联网感知与可扩展外设**：内置并发 `web_search` / `web_fetch` / `read_document`（PDF/Office/纯文本），双模后台小女仆（Go 分身 + 宿主机 `dsh`，`#1/#2` 并行与 `stop_maid` 硬叫停），以及 stdio / Streamable HTTP MCP 懒加载客户端（如浏览器自动化、华为便单待办等）。

---

## 文档索引

- 架构设计与模块地图：[docs/architecture.md](docs/architecture.md)
- 运维、配置调优与日志排障：[docs/operations.md](docs/operations.md)

---

## 快速开始

```bash
# 1. 编译静态单文件
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/snowball ./cmd/snowball

# 2. 准备配置
cp config.example.yaml config.yaml
# 按需填写 providers API Key、napcat ws_url 与可选 mcp 服务

# 3. 本地终端试聊
./bin/snowball chat -config ./config.yaml -thought

# 4. 常驻运行（接入 NapCat，日志落盘 logs/snowball.log）
./bin/snowball run -config ./config.yaml -log ./logs/snowball.log
```

---

## 鸣谢（Acknowledgements）

- **[yuki-chan-bot](https://github.com/Eganchiyu/Yuki-Chan-Bot)**：本项目的前代原型与人格/日记/有机节律体系来源。
- **[Albedo](https://github.com/Sparrived/albedo)**：特别鸣谢 **Albedo** 项目提供的极简事件物理原语、Prefix-Safe 三层上下文架构与透明 Markdown 记忆柜设计灵感。

---

## 开源协议（License）

本项目采用 **[PolyForm Noncommercial License 1.0.0](LICENSE)** 开源协议：

- 允许个人学习、研究、修改与非商业用途的分发。
- **严禁任何商业用途**（包括但不限于直接售卖、提供付费托管/SaaS 服务或用于任何商业产品/运营）。
