#!/usr/bin/env python3
"""极轻本地 INT8 ONNX Embedding Sidecar（仅依赖 onnxruntime + tokenizers + numpy，无 PyTorch）。

提供 OpenAI 兼容的 `/v1/embeddings` 与 `/health`，默认监听 `127.0.0.1:18781`。
"""

from __future__ import annotations

import argparse
import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer


class ONNXEmbedder:
    def __init__(self, model_dir: Path, threads: int = 4, max_length: int = 256):
        self.model_dir = model_dir
        self.max_length = max_length
        self.tokenizer = Tokenizer.from_file(str(model_dir / "tokenizer.json"))
        self.tokenizer.enable_truncation(max_length=max_length)
        self.tokenizer.enable_padding(pad_id=0, pad_token="[PAD]")

        opts = ort.SessionOptions()
        opts.intra_op_num_threads = max(1, threads)
        opts.graph_optimization_level = ort.GraphOptimizationLevel.ORT_ENABLE_ALL

        model_path = model_dir / "model.fp32.onnx"
        if not model_path.exists():
            model_path = model_dir / "model.int8.onnx"
        self.session = ort.InferenceSession(
            str(model_path), sess_options=opts, providers=["CPUExecutionProvider"]
        )
        self.dim = int(self.session.get_outputs()[0].shape[-1] or 768)

    def encode(self, texts: list[str]) -> list[list[float]]:
        if not texts:
            return []
        encoded = self.tokenizer.encode_batch(texts)
        input_ids = np.array([e.ids for e in encoded], dtype=np.int64)
        attention_mask = np.array([e.attention_mask for e in encoded], dtype=np.int64)
        out = self.session.run(
            ["embedding"], {"input_ids": input_ids, "attention_mask": attention_mask}
        )[0]
        return out.astype(np.float32).tolist()


def make_handler(embedder: ONNXEmbedder):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, fmt, *args):
            return

        def _send_json(self, code: int, payload: dict) -> None:
            body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            if self.path == "/health":
                self._send_json(200, {"status": "ok", "dim": embedder.dim})
            else:
                self._send_json(404, {"error": "not found"})

        def do_POST(self):
            if self.path not in ("/v1/embeddings", "/embeddings"):
                self._send_json(404, {"error": "not found"})
                return
            length = int(self.headers.get("Content-Length", "0"))
            try:
                req = json.loads(self.rfile.read(length).decode("utf-8"))
                raw_input = req.get("input", [])
                texts = [raw_input] if isinstance(raw_input, str) else [str(x) for x in raw_input]
                vectors = embedder.encode(texts)
                data = [
                    {"object": "embedding", "index": i, "embedding": vec}
                    for i, vec in enumerate(vectors)
                ]
                self._send_json(200, {"object": "list", "data": data, "dim": embedder.dim})
            except Exception as exc:
                self._send_json(500, {"error": str(exc)})

    return Handler


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--model-dir", default="/home/asumi/snowball/models/text2vec-base-chinese-onnx")
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=18781)
    parser.add_argument("--threads", type=int, default=min(4, os.cpu_count() or 2))
    args = parser.parse_args()

    embedder = ONNXEmbedder(Path(args.model_dir), threads=args.threads)
    server = ThreadingHTTPServer((args.host, args.port), make_handler(embedder))
    print(f"[embed_onnx] ready on http://{args.host}:{args.port} (dim={embedder.dim})", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
