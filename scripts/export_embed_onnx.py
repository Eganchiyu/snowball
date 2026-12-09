#!/usr/bin/env python3
"""将本地 text2vec-base-chinese (safetensors) 离线导出为 ONNX 与 INT8 量化版，并做余弦精度校验。

用法:
    ~/miniconda3/envs/yuki/bin/python scripts/export_embed_onnx.py \
        --src /home/asumi/Yuki/models/text2vec-base-chinese \
        --dst /home/asumi/snowball/models/text2vec-base-chinese-onnx
"""

from __future__ import annotations

import argparse
import os
import shutil
import time
from pathlib import Path

import numpy as np
import onnxruntime as ort
import torch
from onnxruntime.quantization import QuantType, quantize_dynamic
from transformers import AutoModel, AutoTokenizer


class MeanPoolingWrapper(torch.nn.Module):
    """把 BERT 输出与 sentence-transformers 的 mean pooling + L2 normalize 打包进单张 ONNX 图。"""

    def __init__(self, base_model: torch.nn.Module):
        super().__init__()
        self.base = base_model

    def forward(self, input_ids: torch.Tensor, attention_mask: torch.Tensor) -> torch.Tensor:
        out = self.base(input_ids=input_ids, attention_mask=attention_mask)
        token_emb = out[0]  # [B, L, H]
        mask = attention_mask.unsqueeze(-1).to(token_emb.dtype)
        summed = (token_emb * mask).sum(dim=1)
        denom = mask.sum(dim=1).clamp(min=1e-9)
        pooled = summed / denom
        return torch.nn.functional.normalize(pooled, p=2, dim=1)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--src", default="/home/asumi/Yuki/models/text2vec-base-chinese")
    parser.add_argument("--dst", default="/home/asumi/snowball/models/text2vec-base-chinese-onnx")
    parser.add_argument("--quantize-int8", action="store_true", help="可选额外导出 INT8 量化版（注意 text2vec 有 ~0.08 余弦漂移）")
    args = parser.parse_args()

    src = Path(args.src)
    dst = Path(args.dst)
    dst.mkdir(parents=True, exist_ok=True)

    print(f"[Export] 加载源模型: {src}")
    tokenizer = AutoTokenizer.from_pretrained(str(src))
    base_model = AutoModel.from_pretrained(str(src), attn_implementation="eager")
    base_model.eval()
    wrapper = MeanPoolingWrapper(base_model).eval()

    # 复制 tokenizer.json 等最小推理文件（运行时不依赖 transformers）
    for fname in ("tokenizer.json", "tokenizer_config.json", "vocab.txt", "config.json"):
        p = src / fname
        if p.exists():
            shutil.copy2(p, dst / fname)

    samples = [
        "今天哥哥走了半小时结果店关门了，饿着肚子好心疼",
        "主人一换 DeepSeek 就高血压，秒回全失忆",
        "熬夜写论文好累，想要抱抱",
    ]
    enc = tokenizer(samples, padding=True, truncation=True, max_length=256, return_tensors="pt")

    with torch.no_grad():
        ref_emb = wrapper(enc["input_ids"], enc["attention_mask"]).numpy()

    fp32_path = dst / "model.fp32.onnx"
    int8_path = dst / "model.int8.onnx"

    print(f"[Export] 导出 FP32 ONNX -> {fp32_path}")
    torch.onnx.export(
        wrapper,
        (enc["input_ids"], enc["attention_mask"]),
        str(fp32_path),
        input_names=["input_ids", "attention_mask"],
        output_names=["embedding"],
        dynamic_axes={
            "input_ids": {0: "batch", 1: "seq"},
            "attention_mask": {0: "batch", 1: "seq"},
            "embedding": {0: "batch"},
        },
        opset_version=14,
        do_constant_folding=True,
        dynamo=False,
    )

    # 先校验 FP32 ONNX 数值与 PyTorch 完全一致（必须 >= 0.9999）
    sess_opts = ort.SessionOptions()
    sess_opts.intra_op_num_threads = max(1, min(4, os.cpu_count() or 2))
    inputs = {
        "input_ids": enc["input_ids"].numpy().astype(np.int64),
        "attention_mask": enc["attention_mask"].numpy().astype(np.int64),
    }
    fp32_sess = ort.InferenceSession(str(fp32_path), sess_options=sess_opts, providers=["CPUExecutionProvider"])
    fp32_emb = fp32_sess.run(["embedding"], inputs)[0]
    fp32_cos = np.sum(ref_emb * fp32_emb, axis=1)
    print(f"[Verify] FP32 ONNX vs PyTorch 余弦一致性: {[round(float(x), 6) for x in fp32_cos]}")
    if float(np.min(fp32_cos)) < 0.999:
        raise RuntimeError(f"FP32 ONNX export mismatch! min cos = {float(np.min(fp32_cos))}")

    single = {
        "input_ids": inputs["input_ids"][:1],
        "attention_mask": inputs["attention_mask"][:1],
    }
    for _ in range(2):
        fp32_sess.run(["embedding"], single)
    t0 = time.perf_counter()
    for _ in range(5):
        fp32_sess.run(["embedding"], single)
    fp32_ms = (time.perf_counter() - t0) * 1000.0 / 5.0
    fp32_mb = fp32_path.stat().st_size / (1024 * 1024)
    print(f"[Verify] FP32 ONNX 体积={fp32_mb:.1f} MB | 单句 CPU 平均耗时={fp32_ms:.2f} ms")

    if args.quantize_int8:
        print(f"[Export] 动态量化 QUInt8 (MatMul only) -> {int8_path}")
        quantize_dynamic(
            model_input=str(fp32_path),
            model_output=str(int8_path),
            op_types_to_quantize=["MatMul"],
            weight_type=QuantType.QUInt8,
        )
        sess = ort.InferenceSession(str(int8_path), sess_options=sess_opts, providers=["CPUExecutionProvider"])
        ort_emb = sess.run(["embedding"], inputs)[0]
        cos_sims = np.sum(ref_emb * ort_emb, axis=1)
        int8_mb = int8_path.stat().st_size / (1024 * 1024)
        print(f"[Verify] INT8 体积={int8_mb:.1f} MB | 余弦一致性={[round(float(x), 5) for x in cos_sims]}")


if __name__ == "__main__":
    main()
