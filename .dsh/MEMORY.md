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
- **M2 已完成（`6c0cb75`，2026-12-09）**：原版 Yuki 人格无损迁入 `seed/SOUL.md`、`RhythmGuard`（精力×生物钟×话题激素×双态防刷屏）、单写者 `Runtime` + `activeTurnInbox`、后台黑话挖掘器 `jargon.Miner`、NapCat OneBot v11 WS 适配器、`schedule_wake`/`qq_poke`/`vision::capture_frame` 与 `snowball run`。
- **M3 已完成（2026-12-09）**：
  - `internal/core/maid.go`：双模后台小女仆池 `MaidPool`——保留会话内 `#1/#2` 编号并行执行、Layer 2 在跑进度注入、`stop_maid` 硬取消（`cancel()` + 进程组 `SIGKILL`，取消后绝不回报），并支持 `subagent`（内置 Go 隔离 ReAct 分身，剥离发消息/递归派单）与 `dsh`（宿主机直连 `dsh` CLI，彻底告别旧版容器文件 IPC `maid_runner.py`）。
  - `internal/mcp/client.go`：标准 MCP JSON-RPC 2.0 客户端（stdio 子进程 + Streamable HTTP），默认注册为 `DeferredToolGroup`（平时 0 Schema 污染，`load_tools` 或 `delegate_to_maid(tool_groups=[...])` 按需挂载），支持文本与 base64 图片多模态回传。
  - `internal/tools/builtin.go` & `cmd/snowball/main.go`：注册 `delegate_to_maid`/`stop_maid` 并在 `run`/`chat` 自动挂载配置的 MCP 服务。
- **里程碑全线收官并上线试跑（M0–M3 + 实战调优，2026-12-09）**：
  - `go vet ./...` 0 警告、`go test ./...` 10/10 全绿、`CGO_ENABLED=0` 静态单文件 `bin/snowball`（11 MB）；
  - 已切换接管 NapCat（旧 Docker Python `yuki` 已停，仅开启测试群 `1057020972`，DeepSeek `deepseek-chat`，暂未挂载外部 MCP/Maid/Camera）；
  - 关键实战经验：Layer 1 冻结历史必须以中性 `role="user"` 时间轴呈现（避免纯文本 `assistant` 诱发模型忘记调 `send_message`），同时保留 `<thought>`/`[SILENT]` 兜底；两档群防抖（30s 普通 / 1.8s 召唤）；启动守护进程时必须 `env -u http_proxy -u https_proxy ...` 清除沙箱临时代理变量；已迁入 66 张带 768d 向量与情绪标签的表情包并通过 `base64://` 发送。
