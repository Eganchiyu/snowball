# Yuki 开发参考

旧仓库 Eganchiyu/Yuki-Chan-Bot 的 cb839a7 可用于对照浏览器和回复逻辑。当前部署仍需保留 ~/Yuki 下的代码和素材。

| 需求 | 旧版参考 | Snowball 入口 |
|---|---|---|
| 浏览器操作、页面树 | core/browser_driver.py、core/browser_tree.py、core/tools/tools_browser.py | sidecars/browser_mcp/server.py 使用 YUKI_REPO_DIR 直接导入 |
| 按需启动浏览器、摄像头 | deploy/camera_bridge.py、deploy/yuki-chrome.service | 宿主机 yuki-camera-bridge 和 yuki-chrome 用户服务 |
| 消息节奏与分段 | core/outbound_sender.py、tests/test_reply_format.py | internal/core/rhythm_guard.go、engine.go |
| 记忆与风格 | modules/memory/style_selector.py、style_vector.py | internal/memory、scripts/migrate_from_yuki.py |
| 素材 | data/zako | 配置项 zako_dir |

浏览器和向量服务共用 Conda 环境 yuki。替换前需要分别验证两个服务的启动与请求。迁移历史数据时先在独立目录检查日记 ID、向量和素材，避免对正在使用的 seed 重跑初始化。旧版 style_habits 与贴纸向量需单独评估。
