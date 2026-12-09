#!/usr/bin/env python3
"""Snowball Browser MCP Sidecar (JSON-RPC 2.0 over stdio).

Thin, zero-duplication wrapper around Yuki v2's battle-tested Chrome CDP engine:
  - Reuses host Chrome 9222 login cookies with on-demand auto-start/stop via 127.0.0.1:8779
    (strict ownership: stops Chrome only if Yuki started it; never kills user's Chrome).
  - Exposes declarative batch `steps` chains, Top 24 Main/Bar HUD + native CDP Accessibility
    Tree `[eN]`, `[标签页]`/`[失败网络请求]` diagnostics, and on-demand 720p/HD Set-of-Mark screenshots.
  - Returns screenshots both as native MCP `image` base64 blocks AND saved local paths under
    `workspace/browser_shots/` so Yuki can inspect them and optionally send them to QQ.
  - Auto-closes idle Chrome sessions after BROWSER_IDLE_CLOSE_SECONDS (default 180s).
"""
from __future__ import annotations

import asyncio
import base64
import json
import os
import sys
import time
from datetime import datetime
from typing import Any

# Isolate stdout strictly for JSON-RPC 2.0 frames before importing any third-party/Yuki modules.
_RPC_FD = os.dup(1)
os.dup2(2, 1)
_RPC_OUT = os.fdopen(_RPC_FD, "w", encoding="utf-8", buffering=1)
sys.stdout = sys.stderr

YUKI_DIR = os.environ.get("YUKI_REPO_DIR", "/home/asumi/Yuki")
if YUKI_DIR not in sys.path:
    sys.path.insert(0, YUKI_DIR)

SHOT_DIR = os.environ.get("BROWSER_SHOT_DIR", "/home/asumi/snowball/workspace/browser_shots")
IDLE_CLOSE_SECONDS = max(30, int(os.environ.get("BROWSER_IDLE_CLOSE_SECONDS", "180")))

# Import Yuki v2 browser engine (driver + dual-mode HUD + declarative step chain executor).
from core.browser_driver import BROWSER_LOCK, BrowserUnavailableError, driver  # noqa: E402
from core.browser_tree import format_browser_tree  # noqa: E402
from core.tools.tools_browser import (  # noqa: E402
    _LAST_BROWSER_TREES,
    browser_action_tool,
    collect_browser_state,
)


class _MCPShotStore:
    """Minimal image_store shim that saves screenshots to disk and caches raw bytes for MCP image blocks."""

    def __init__(self, shot_dir: str) -> None:
        self.shot_dir = shot_dir
        self._seq = 0
        self.last_bytes: bytes | None = None
        self.last_path: str = ""

    def reset_last(self) -> None:
        self.last_bytes = None
        self.last_path = ""

    def register(self, jpeg_bytes: bytes, url: str = "", ext: str = ".jpg") -> str:
        os.makedirs(self.shot_dir, exist_ok=True)
        self._seq += 1
        stamp = datetime.now().strftime("%Y%m%d_%H%M%S")
        fname = f"browser_{stamp}_{self._seq:03d}{ext}"
        path = os.path.abspath(os.path.join(self.shot_dir, fname))
        with open(path, "wb") as f:
            f.write(jpeg_bytes)
        self.last_bytes = jpeg_bytes
        self.last_path = path
        self._prune_old_shots(keep=30)
        return fname

    def attachment(self, index: str) -> dict[str, Any]:
        return {"index": index, "path": self.last_path}

    def _prune_old_shots(self, keep: int = 30) -> None:
        try:
            files = [
                os.path.join(self.shot_dir, f)
                for f in os.listdir(self.shot_dir)
                if f.startswith("browser_")
            ]
            if len(files) <= keep:
                return
            files.sort(key=lambda p: os.path.getmtime(p))
            for old in files[:-keep]:
                try:
                    os.remove(old)
                except OSError:
                    pass
        except OSError:
            pass


class _MCPContext:
    def __init__(self, store: _MCPShotStore) -> None:
        self.chat_id = "snowball_mcp"
        self.image_store = store
        self.metadata: dict[str, Any] = {}


_SHOT_STORE = _MCPShotStore(SHOT_DIR)
_CTX = _MCPContext(_SHOT_STORE)
_LAST_ACTIVITY = 0.0
_SESSION_OPEN = False

_GUIDE = (
    "【浏览器已就绪（复用宿主机 Chrome 登录态，支持按需自动关停）】\n"
    "- 推荐把连贯步骤合并进 `action(steps=[...])` 一次跑完，中间步不截屏不空等，只在链尾或失败处回报最新快照。\n"
    "- 定位方式：`#编号`（Top 24 主视觉控件）、`e编号`（原生无障碍树句柄）、`css:选择器` 或 `\"x,y\"` 坐标；抓列表直接用 `extract`。\n"
    "- 逛完/查完请调用 `close` 释放浏览器（未主动关闭时闲置 3 分钟也会自动回收）；想把网页截图发给 QQ 可直接把下方保存路径传给 `send_message(images=[path])`。"
)

TOOLS_SCHEMA: list[dict[str, Any]] = [
    {
        "name": "open",
        "description": "打开或接管宿主机 Chrome（未启动时自动按需拉起，保留已有登录态），可选直接导航到指定 URL，返回页面双模结构树（Top 24 主视觉控件 + 原生无障碍树 + 标签页诊断）及首屏 720p 标注截图。",
        "inputSchema": {
            "type": "object",
            "properties": {
                "url": {"type": "string", "description": "可选：要打开的网页 URL（如 https://www.bilibili.com）。"},
                "goal": {"type": "string", "description": "可选：本次浏览目的简述。"},
            },
        },
    },
    {
        "name": "action",
        "description": "执行单步浏览器操作或声明式多步操作链（steps，最多 15 步，支持 open/wait_for/click/hover/input/press/scroll/back/extract/tabs/switch_tab/new_tab/close_tab/screenshot/inspect）。返回最新页面双模 HUD 与按需标注截图。",
        "inputSchema": {
            "type": "object",
            "properties": {
                "action": {
                    "type": "string",
                    "description": "单步动作类型（未传 steps 时生效），如 open/click/hover/input/press/scroll/back/wait/wait_for/extract/tabs/switch_tab/new_tab/close_tab/screenshot/inspect。",
                },
                "steps": {
                    "type": "array",
                    "description": "声明式批量操作链（最多 15 步），每步对象含 action 及对应 target/url/text/key/direction/selector 等字段。",
                    "items": {"type": "object"},
                },
                "target": {"type": "string", "description": "目标定位：#编号、e编号、css:选择器 或 \"x,y\" 坐标。"},
                "url": {"type": "string", "description": "open / new_tab 的网页地址。"},
                "text": {"type": "string", "description": "input 要输入的文本，或 wait_for 等待出现的文字。"},
                "key": {"type": "string", "description": "press 按键名（如 enter / escape / tab / pagedown）。"},
                "direction": {"type": "string", "description": "scroll 方向：down / up / top / bottom。"},
                "selector": {"type": "string", "description": "wait_for / extract 的 CSS 选择器。"},
                "clear": {"type": "boolean", "description": "input 前是否先清空输入框。"},
                "seconds": {"type": "number", "description": "wait 等待秒数。"},
                "screenshot": {
                    "type": "string",
                    "enum": ["auto", "low", "high", "none"],
                    "description": "截图策略：auto（明确时自动跳过省流量）、low（720p）、high（高清）、none。",
                },
            },
        },
    },
    {
        "name": "close",
        "description": "结束本轮浏览，断开 CDP 会话并自动关停按需拉起的 Chrome（绝不误杀机主自己开的 Chrome）。",
        "inputSchema": {"type": "object", "properties": {}},
    },
]


def _make_content(text: str, is_error: bool = False) -> dict[str, Any]:
    blocks: list[dict[str, Any]] = []
    if _SHOT_STORE.last_path:
        text = f"{text}\n（最新截图本地路径：{_SHOT_STORE.last_path}）"
    blocks.append({"type": "text", "text": text})
    if _SHOT_STORE.last_bytes:
        blocks.append(
            {
                "type": "image",
                "data": base64.b64encode(_SHOT_STORE.last_bytes).decode("ascii"),
                "mimeType": "image/jpeg",
            }
        )
    return {"content": blocks, "isError": is_error}


async def _handle_open(args: dict[str, Any]) -> dict[str, Any]:
    global _LAST_ACTIVITY, _SESSION_OPEN
    _SHOT_STORE.reset_last()
    url = str(args.get("url") or "").strip()
    try:
        async with BROWSER_LOCK:
            await driver.ensure_connected()
            _SESSION_OPEN = True
            _LAST_ACTIVITY = time.monotonic()
            if url:
                await driver.navigate(url)
            else:
                await driver.wait_until_stable(timeout=3.0)
            tree, _, shot_hint, _ = await collect_browser_state(
                _CTX,
                screenshot_mode="blur",
                is_entry=True,
            )
            _LAST_BROWSER_TREES[_CTX.chat_id] = tree
            _LAST_ACTIVITY = time.monotonic()
    except BrowserUnavailableError as exc:
        await _close_quietly()
        return _make_content(str(exc), is_error=True)
    except Exception as exc:
        return _make_content(f"浏览器打开失败: {exc}", is_error=True)

    tree_text = format_browser_tree(tree)
    shot_line = (
        f"\n已附首屏 720p 标注截图 {shot_hint}（红/橙编号与 [#编号] 一一对应）"
        if shot_hint
        else ""
    )
    return _make_content(f"{_GUIDE}\n\n{tree_text}{shot_line}", is_error=False)


async def _handle_action(args: dict[str, Any]) -> dict[str, Any]:
    global _LAST_ACTIVITY, _SESSION_OPEN
    _SHOT_STORE.reset_last()
    _SESSION_OPEN = True
    _LAST_ACTIVITY = time.monotonic()

    allowed = {
        "action",
        "target",
        "text",
        "url",
        "key",
        "direction",
        "clear",
        "seconds",
        "screenshot",
        "steps",
        "selector",
        "attr",
        "limit",
        "step_delay",
        "note",
        "observation",
        "intention",
        "remember",
    }
    kwargs = {k: v for k, v in args.items() if k in allowed}
    if not kwargs.get("action") and not kwargs.get("steps"):
        kwargs["action"] = "inspect"

    res = await browser_action_tool(_CTX, **kwargs)
    _LAST_ACTIVITY = time.monotonic()
    return _make_content(res.content, is_error=not res.success)


async def _close_quietly() -> None:
    global _SESSION_OPEN
    async with BROWSER_LOCK:
        _SESSION_OPEN = False
        try:
            await driver.close_session(stop_chrome_if_owned=True)
        except Exception as exc:
            print(f"[browser_mcp] close_session error: {exc}", file=sys.stderr)


async def _handle_close(_args: dict[str, Any]) -> dict[str, Any]:
    _SHOT_STORE.reset_last()
    await _close_quietly()
    return _make_content("已收起浏览器并回收按需拉起的 Chrome 会话。", is_error=False)


async def _idle_watchdog() -> None:
    while True:
        await asyncio.sleep(30)
        if _SESSION_OPEN and _LAST_ACTIVITY > 0 and (time.monotonic() - _LAST_ACTIVITY) >= IDLE_CLOSE_SECONDS:
            print(f"[browser_mcp] idle > {IDLE_CLOSE_SECONDS}s, auto-closing session", file=sys.stderr)
            await _close_quietly()


def _send_rpc(obj: dict[str, Any]) -> None:
    _RPC_OUT.write(json.dumps(obj, ensure_ascii=False) + "\n")
    _RPC_OUT.flush()


async def _dispatch_rpc(msg: dict[str, Any]) -> None:
    req_id = msg.get("id")
    method = str(msg.get("method") or "")
    params = msg.get("params") if isinstance(msg.get("params"), dict) else {}

    if method == "notifications/initialized":
        return

    if method == "initialize":
        _send_rpc(
            {
                "jsonrpc": "2.0",
                "id": req_id,
                "result": {
                    "protocolVersion": "2024-11-05",
                    "capabilities": {"tools": {}},
                    "serverInfo": {"name": "snowball-browser-mcp", "version": "1.0.0"},
                },
            }
        )
        return

    if method == "tools/list":
        _send_rpc({"jsonrpc": "2.0", "id": req_id, "result": {"tools": TOOLS_SCHEMA}})
        return

    if method == "tools/call":
        name = str(params.get("name") or "")
        arguments = params.get("arguments") if isinstance(params.get("arguments"), dict) else {}
        try:
            if name == "open":
                result = await _handle_open(arguments)
            elif name == "action":
                result = await _handle_action(arguments)
            elif name == "close":
                result = await _handle_close(arguments)
            else:
                result = {"content": [{"type": "text", "text": f"未知工具: {name}"}], "isError": True}
            _send_rpc({"jsonrpc": "2.0", "id": req_id, "result": result})
        except Exception as exc:
            _send_rpc(
                {
                    "jsonrpc": "2.0",
                    "id": req_id,
                    "result": {"content": [{"type": "text", "text": f"浏览器工具内部异常: {exc}"}], "isError": True},
                }
            )
        return

    if req_id is not None:
        _send_rpc(
            {
                "jsonrpc": "2.0",
                "id": req_id,
                "error": {"code": -32601, "message": f"Method not found: {method}"},
            }
        )


async def main() -> None:
    watchdog = asyncio.create_task(_idle_watchdog())
    loop = asyncio.get_running_loop()
    reader = asyncio.StreamReader()
    protocol = asyncio.StreamReaderProtocol(reader)
    await loop.connect_read_pipe(lambda: protocol, sys.stdin)

    try:
        while True:
            raw = await reader.readline()
            if not raw:
                break
            line = raw.decode("utf-8", errors="ignore").strip()
            if not line:
                continue
            try:
                msg = json.loads(line)
            except json.JSONDecodeError:
                continue
            if isinstance(msg, dict):
                await _dispatch_rpc(msg)
    finally:
        watchdog.cancel()
        await _close_quietly()


if __name__ == "__main__":
    try:
        asyncio.run(main())
    except KeyboardInterrupt:
        pass
