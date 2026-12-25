#!/usr/bin/env python3
#
#
# Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
#
# Copyright (C) 2026 Tencent.
# All rights reserved.
#
# If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
# please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
# A copy of the Apache 2.0 License is included in this file.
#
#
"""生成内置供应商与模型目录快照（internal/providercatalog/data/providers.json）。

维护者从外部模型清单生成快照：

    python3 scripts/generate_provider_catalog.py \
        --source <本地文件路径或 URL> --provider-field <提供者字段名> \
        --output internal/providercatalog/data/providers.json --version 2026-12-25

来源清单的字段名通过命令行传入，供应商元数据（key、展示名、Base URL、默认协议、
允许的 mode）固定在下方 PROVIDERS 表中；脚本不写入任何外部来源标识。
"""

from __future__ import annotations

import argparse
import json
import urllib.request
from datetime import date
from decimal import ROUND_HALF_UP, Decimal
from pathlib import Path
from typing import Any

# 供应商元数据：顺序即输出顺序。字段含义见设计文档「供应商范围（首批）」。
PROVIDERS = [
    {
        "key": "openai",
        "name": "OpenAI",
        "default_url": "https://api.openai.com/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat", "responses", "embedding", "image_generation"],
    },
    {
        "key": "anthropic",
        "name": "Anthropic",
        "default_url": "https://api.anthropic.com/v1",
        "protocols": ["anthropic-messages"],
        "modes": ["chat"],
    },
    {
        "key": "gemini",
        "name": "Google Gemini",
        "default_url": "https://generativelanguage.googleapis.com/v1beta",
        "protocols": ["gemini-generate-content"],
        "modes": ["chat"],
    },
    {
        "key": "deepseek",
        "name": "DeepSeek",
        "default_url": "https://api.deepseek.com/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat"],
    },
    {
        "key": "moonshot",
        "name": "Moonshot (Kimi)",
        "default_url": "https://api.moonshot.cn/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat"],
    },
    {
        "key": "dashscope",
        "name": "Alibaba DashScope",
        "default_url": "https://dashscope.aliyuncs.com/compatible-mode/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat"],
    },
    {
        "key": "zai",
        "name": "Z.AI",
        "default_url": "https://open.bigmodel.cn/api/paas/v4",
        "protocols": ["openai-completions"],
        "modes": ["chat"],
    },
    {
        "key": "volcengine",
        "name": "Volcengine",
        "default_url": "https://ark.cn-beijing.volces.com/api/v3",
        "protocols": ["openai-completions"],
        "modes": ["chat", "embedding"],
    },
    {
        "key": "tencent",
        "name": "Tencent Hunyuan",
        "default_url": "https://api.hunyuan.cloud.tencent.com/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat"],
    },
    {
        "key": "minimax",
        "name": "MiniMax",
        "default_url": "https://api.minimaxi.com/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat"],
    },
    {
        "key": "xai",
        "name": "xAI",
        "default_url": "https://api.x.ai/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat", "responses"],
    },
    {
        "key": "mistral",
        "name": "Mistral",
        "default_url": "https://api.mistral.ai/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat", "embedding"],
    },
    {
        "key": "cohere",
        "name": "Cohere",
        "default_url": "https://api.cohere.com/v1",
        "protocols": ["cohere-rerank"],
        "modes": ["rerank"],
    },
    {
        "key": "groq",
        "name": "Groq",
        "default_url": "https://api.groq.com/openai/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat"],
    },
    {
        "key": "together_ai",
        "name": "Together AI",
        "default_url": "https://api.together.xyz/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat", "embedding"],
    },
    {
        "key": "fireworks_ai",
        "name": "Fireworks AI",
        "default_url": "https://api.fireworks.ai/inference/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat", "embedding"],
    },
    {
        "key": "openrouter",
        "name": "OpenRouter",
        "default_url": "https://openrouter.ai/api/v1",
        "protocols": ["openai-completions"],
        "modes": ["chat", "rerank"],
    },
]

PROVIDER_BY_KEY = {p["key"]: p for p in PROVIDERS}

# 名字空间白名单：这些供应商的模型 ID 允许保留「组织/模型」的路径（如 org/model），
# 其余供应商归一后仍含 `/` 的 ID 视为地域/变体路径，直接丢弃。
NAMESPACED_PROVIDERS = {"groq", "together_ai", "fireworks_ai", "openrouter"}

# 非 chat 模式的协议映射；chat 模式使用供应商默认 protocols。
MODE_PROTOCOLS = {
    "responses": ["openai-responses"],
    "embedding": ["openai-embeddings"],
    "rerank": ["cohere-rerank"],
    "image_generation": ["openai-images"],
}

# 定价字段：输出字段名 -> 来源字段名，依次为 input / output / cache_read / cache_write。
PRICE_FIELDS = (
    ("input_per_million", "input_cost_per_token"),
    ("output_per_million", "output_cost_per_token"),
    ("cache_read_per_million", "cache_read_input_token_cost"),
    ("cache_write_per_million", "cache_creation_input_token_cost"),
)

# 参考价输出精度：纳元（每百万 token 的 USD 价格保留 9 位小数）。
PRICE_QUANTUM = Decimal("0.000000001")


def normalize_model_id(raw: str, provider_key: str) -> str:
    """去掉清单中来自供应商限定的 `<provider>/` 前缀（只去一层），其余保留。"""
    prefix = provider_key + "/"
    if raw.startswith(prefix):
        return raw[len(prefix):]
    return raw


def per_million_string(value: float) -> str:
    """把「每 token」成本折算为「每百万 token」的普通十进制字符串（非科学计数法）。

    价格量化到 9 位小数（纳元精度，四舍五入），避免快照中出现超出前端纳元精度的长小数。
    """
    d = (Decimal(str(value)) * Decimal("1000000")).quantize(
        PRICE_QUANTUM, rounding=ROUND_HALF_UP
    )
    return format(d.normalize(), "f")


def _model_protocols(provider: dict[str, Any], mode: str) -> list[str]:
    if mode == "chat":
        return list(provider["protocols"])
    return list(MODE_PROTOCOLS[mode])


def _model_pricing(entry: dict[str, Any]) -> dict[str, str] | None:
    """四字段全无数据时返回 None（不写 pricing）；有任一字段时缺失/None 写空串。"""
    raw_values = {out_key: entry.get(src_key) for out_key, src_key in PRICE_FIELDS}
    if all(value is None for value in raw_values.values()):
        return None
    pricing = {"currency": "USD"}
    for out_key, _ in PRICE_FIELDS:
        value = raw_values[out_key]
        pricing[out_key] = "" if value is None else per_million_string(value)
    return pricing


def build_catalog(source: dict, version: str, provider_field: str) -> dict:
    """按供应商元数据与过滤规则把来源清单转换成目录结构。"""
    models_by_provider: dict[str, dict[str, dict[str, Any]]] = {
        p["key"]: {} for p in PROVIDERS
    }
    for raw_id, entry in source.items():
        if raw_id.startswith("sample_"):
            continue
        if not isinstance(entry, dict):
            continue
        provider_key = entry.get(provider_field)
        provider = PROVIDER_BY_KEY.get(provider_key)
        if provider is None:
            continue
        if entry.get("deprecation_date"):
            continue
        mode = entry.get("mode")
        if mode not in provider["modes"]:
            continue
        model_id = normalize_model_id(raw_id, provider_key)
        if "/" in model_id and provider_key not in NAMESPACED_PROVIDERS:
            continue
        provider_models = models_by_provider[provider_key]
        if model_id in provider_models:
            continue
        model: dict[str, Any] = {
            "id": model_id,
            "name": model_id,
            "protocols": _model_protocols(provider, mode),
            "context_window": int(entry.get("max_input_tokens") or 0),
            "max_output_tokens": int(entry.get("max_output_tokens") or 0),
            "supports_image": bool(entry.get("supports_vision")),
            "effort_levels": [],
        }
        pricing = _model_pricing(entry)
        if pricing is not None:
            model["pricing"] = pricing
        provider_models[model_id] = model

    providers = []
    for provider in PROVIDERS:
        models = sorted(
            models_by_provider[provider["key"]].values(), key=lambda m: m["id"]
        )
        providers.append(
            {
                "key": provider["key"],
                "name": provider["name"],
                "default_url": provider["default_url"],
                "protocols": list(provider["protocols"]),
                "models": models,
            }
        )
    return {"version": version, "providers": providers}


def load_source(source: str) -> dict:
    """读取来源 JSON：http(s) URL 用标准库 urllib，其余按本地文件路径处理。"""
    if source.startswith(("http://", "https://")):
        with urllib.request.urlopen(source) as resp:
            return json.load(resp)
    with open(source, encoding="utf-8") as fh:
        return json.load(fh)


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="生成内置供应商与模型目录快照。")
    parser.add_argument("--source", required=True, help="来源 JSON 的本地文件路径或 URL")
    parser.add_argument("--provider-field", required=True, help="来源条目中的提供者字段名")
    parser.add_argument("--output", required=True, help="输出目录 JSON 路径")
    parser.add_argument(
        "--version",
        default=date.today().isoformat(),
        help="目录版本号（YYYY-MM-DD），默认当天日期",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    source = load_source(args.source)
    catalog = build_catalog(source, args.version, args.provider_field)
    output = Path(args.output)
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(
        json.dumps(catalog, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
    )
    model_count = sum(len(p["models"]) for p in catalog["providers"])
    print(f"已写入 {output}：{len(catalog['providers'])} 个供应商，{model_count} 个模型")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
