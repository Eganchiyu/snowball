# Snowball 运维与调优指南

## 1. 编译与离线验证

```bash
export PATH="/home/asumi/.local/go/bin:$PATH"
cd ~/snowball
go vet ./...
go test -v ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/snowball ./cmd/snowball
```

---

## 2. 启停与与旧版 Python Yuki 互切

> **重要**：拉起 `snowball` 时务必清除可能残留的临时代理环境变量（`env -u http_proxy ...`），防止直连 DeepSeek API 时误连失效代理端口。

```bash
# 1) 启动本地无损 ONNX Embedding 服务（零 PyTorch，~15ms/句；不启则自动降级纯 FTS5）
setsid ~/miniconda3/envs/yuki/bin/python ~/snowball/sidecars/embed_onnx/server.py --port 18781 \
  </dev/null >>~/snowball/logs/embed_onnx.log 2>&1 &
echo $! > ~/snowball/logs/embed_onnx.pid

# 2) 启动 Snowball Go 常驻服务（日志同时落盘 ~/snowball/logs/snowball.log）
env -u http_proxy -u https_proxy -u HTTP_PROXY -u HTTPS_PROXY -u all_proxy -u ALL_PROXY \
  setsid ~/snowball/bin/snowball run \
  -config ~/snowball/config.yaml \
  -log ~/snowball/logs/snowball.log \
  </dev/null >/dev/null 2>&1 &
echo $! > ~/snowball/logs/snowball.pid

# 3) 停止 Snowball
kill "$(cat ~/snowball/logs/snowball.pid)"

# 4) 停用旧版 Docker Python Yuki / 切回旧版
docker stop yuki    # 停旧版（supervisor.py 仅启动时拉起容器，轮询期不会复活）
docker start yuki   # 切回旧版前请先停 Snowball，避免双 BOT 同时连 NapCat
```

---

## 3. 群内 / 私聊 0-LLM 快捷指令

| 指令 | 作用域 | 说明 |
| :--- | :--- | :--- |
| `/开启` | 群聊（主人） | 开启本群应答并持久化写入 `state.db::kv::group_state` |
| `/关闭` | 群聊（主人） | 本群进入休眠并清空当前防抖缓冲 |
| `/查询` / `/状态` | 群聊 / 私聊 | 一行状态简报（群友看模式/精力/静默；主人额外看激素/欲/线路/在线时长） |
| `/切换 [目标]` | 群聊 / 私聊（主人） | 无参轮转下一线路，或按序号/名称切换并清熔断（仅内存生效） |
| `/刷新` | 群聊 / 私聊（主人） | 清空全部 LLM 渠道熔断冷却 |
| `/日记` | 群聊 / 私聊（主人） | 立即对当前频道未归档增量消息执行一次微切片写日记 |
| `/整理` | 群聊 / 私聊（主人） | 立即触发一次静默记忆整理（审阅过去 24h 新日记并更新 Markdown 档案） |
| `/抽图 [附言]` | 活跃群聊 / 私聊 | 零 LLM 抽一张二次元灵感卡（90% Zako + 10% 内置池），预挂载 `art` 工具组交由 Yuki 结合角色立绘出图 |

---

## 4. 日志速读（`~/snowball/logs/snowball.log`）

实时观察：`tail -f ~/snowball/logs/snowball.log`

- **`[GUARD] skip`**：本地 0 token 拦截，关键字段：
  - `reason`：`group_dormant`（群休眠）、`sticker_only`（纯表情包）、`addressed_to_other`（@别人）、`unaddressed_bot_chatter`（其他 BOT 闲聊）、`low_energy`（低精力歇息）、`below_threshold(分/阈值)`、`hushed`（闭麦中）。
  - `e`（精力）、`h`（话题激素）、`rag`（本地语义最高分）。
- **`[GUARD] wake`**：唤醒主模型，原因含 `addressed`（直接点名）、`active_partner`（搭档续聊）、`active_window`（群活跃窗）、`organic_score`（精力+激素达标）。
- **`[TURN] ok`**：单回合完结：
  - `recall=5(0.73)`：召回 5 条日记及最高语义分；
  - `tok=3658(hit:2688/73%)`：总 Prompt Token、缓存命中 Token 及命中率；
  - `sent=...` / `silent_thought=[SILENT]`：实发气泡摘要或主动静默标记；
  - `archived_diaries=3`：触达 Epoch 水位线自动写好的微切片日记数量。
- **`[MEME] sent`**：已通过 `sub_type=1` 发送的表情包（含匹配词、情绪与文件名）。

---

## 5. 常用手感调优旋钮（`config.yaml`）

- **觉得群里“太爱插嘴 / 话多 / 无效 `[SILENT]` 多”**：
  - 提高 `rhythm.reply_threshold`（如 `50 -> 58`）；
  - 缩短 `rhythm.active_window_seconds`（如 `45 -> 15`）或减少 `rhythm.max_partner_follow_ups`（如 `3 -> 1`）；
  - 调大 `rhythm.group_debounce_ms`（当前 `30000` = 30s）。
- **启用小女仆 / 摄像头 / MCP / 联网与手账卡片**：
  - 联网搜索：在 `web.tavily_api_key` 填入 Tavily API Key（未配或超额时自动降级 `web.search_endpoint` SearXNG 或 DuckDuckGo）；
  - 长文/代码块防刷屏：`napcat.long_text_mode` 支持 `card_and_forward`（默认：Yuki「初雪手账」2× 卡片图 + 可复制合并转发）、`forward_only`（纯合并转发）、`off`（纯气泡）；
  - 小女仆：把 `maid.default_backend` 从 `"off"` 改为 `"subagent"` 或 `"dsh"`，并设 `maid.max_concurrent: 3`；
  - 宿舍摄像头：设 `camera_bridge_url: "http://127.0.0.1:8779"`（自动注册为延迟组 `vision`）；
  - 外部 MCP：在 `mcp:` 列表中添加 `browser` / `phone` / `art_gacha` Sidecar 配置（默认 `eager: false` 懒加载）。

---

## 6. 记忆安全与快照回滚

- `seed/SOUL.md` 由代码强制只读，任何工具调用都无法修改；
- `NOTEBOOK.md`（≤1,200 字）与 `memory/**/*.md`（≤1,000 字）每次被 `memory_write` 更新前，均会自动在 `seed/.snapshots/<文件名>.<时间戳>.bak` 留存旧版备份，可直接复制覆盖回滚。
- 仅增量重迁旧 Yuki 表情包（不动已有日记与群开关）：
  ```bash
  ~/miniconda3/envs/yuki/bin/python scripts/migrate_from_yuki.py \
    --src /home/asumi/Yuki --dst ./seed --stickers-only
  ```
