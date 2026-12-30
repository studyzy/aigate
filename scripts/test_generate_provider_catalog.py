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
import importlib.util
import json
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location(
    "generate_provider_catalog", Path(__file__).with_name("generate_provider_catalog.py")
)
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)


class TestNormalize(unittest.TestCase):
    def test_strips_provider_prefix_once(self):
        self.assertEqual(mod.normalize_model_id("gemini/gemini-3-pro", "gemini"), "gemini-3-pro")
        self.assertEqual(mod.normalize_model_id("groq/openai/gpt-oss-120b", "groq"), "openai/gpt-oss-120b")
        self.assertEqual(mod.normalize_model_id("gpt-5", "openai"), "gpt-5")

    def test_per_million_plain_decimal(self):
        self.assertEqual(mod.per_million_string(2.8e-08), "0.028")
        self.assertEqual(mod.per_million_string(2.5e-06), "2.5")
        self.assertEqual(mod.per_million_string(0.0), "0")

    def test_per_million_quantizes_long_decimals(self):
        # 每 token 成本 8.33333333333333e-08 折算成每百万 0.0833333333333333，按 9 位小数舍入
        self.assertEqual(mod.per_million_string(8.33333333333333e-08), "0.083333333")
        self.assertEqual(mod.per_million_string(1.2345678909e-06), "1.234567891")
        self.assertEqual(mod.per_million_string(1.0000000005e-06), "1.000000001")


def _entry(provider: str, mode: str = "chat", **fields) -> dict:
    return {"litellm_provider": provider, "mode": mode, **fields}


def _model(catalog: dict, provider: str, model_id: str) -> dict:
    for p in catalog["providers"]:
        if p["key"] == provider:
            for m in p["models"]:
                if m["id"] == model_id:
                    return m
    raise AssertionError(f"missing model {provider}/{model_id}")


class TestBuildCatalog(unittest.TestCase):
    def test_future_deprecation_is_kept_and_version_date_is_dropped(self):
        source = {
            "openai/future-model": _entry(
                "openai",
                input_cost_per_token=1e-06,
                deprecation_date="2026-12-26T00:00:00Z",
            ),
            "openai/recently-deprecated": _entry(
                "openai",
                input_cost_per_token=1e-06,
                deprecation_date="2026-12-25T23:59:59Z",
            ),
        }
        catalog = mod.build_catalog(source, "2026-12-25", "litellm_provider")
        openai = next(p for p in catalog["providers"] if p["key"] == "openai")
        self.assertEqual([m["id"] for m in openai["models"]], ["future-model"])

    def test_duplicate_model_prefers_priced_candidate_regardless_of_order(self):
        zero_priced = _entry(
            "gemini",
            input_cost_per_token=0,
            output_cost_per_token=0,
            max_input_tokens=2_097_152,
        )
        priced = _entry(
            "gemini",
            input_cost_per_token=3e-07,
            output_cost_per_token=2.5e-06,
            cache_read_input_token_cost=3e-08,
            max_input_tokens=1_048_576,
        )
        for source in (
            {"gemini/gemini-exp-1206": zero_priced, "gemini-exp-1206": priced},
            {"gemini-exp-1206": priced, "gemini/gemini-exp-1206": zero_priced},
        ):
            catalog = mod.build_catalog(source, "2026-12-25", "litellm_provider")
            model = _model(catalog, "gemini", "gemini-exp-1206")
            self.assertEqual(model["context_window"], 1_048_576)
            self.assertEqual(model["pricing"]["input_per_million"], "0.3")
            self.assertEqual(model["pricing"]["cache_read_per_million"], "0.03")

    def test_context_tier_extraction_only_uses_exact_context_fields(self):
        source = {
            "openai/gpt-tiered": _entry(
                "openai",
                input_cost_per_token=1e-06,
                output_cost_per_token=2e-06,
                cache_read_input_token_cost=1e-07,
                cache_creation_input_token_cost=1.25e-06,
                input_cost_per_token_above_272k_tokens=2e-06,
                output_cost_per_token_above_272k_tokens=3e-06,
                cache_read_input_token_cost_above_272k_tokens=2e-07,
                cache_creation_input_token_cost_above_272k_tokens=2.5e-06,
                input_cost_per_token_above_272k_tokens_priority=99e-06,
                input_cost_per_token_above_272k_tokens_flex=99e-06,
                input_cost_per_token_above_272k_tokens_batches=99e-06,
                cache_creation_input_token_cost_above_1hr=99e-06,
                cache_creation_input_token_cost_above_272k_tokens_above_1hr=99e-06,
            )
        }
        catalog = mod.build_catalog(source, "2026-12-25", "litellm_provider")
        pricing = _model(catalog, "openai", "gpt-tiered")["pricing"]
        self.assertEqual(
            pricing["rates"],
            [
                {
                    "component": "input",
                    "period": "",
                    "context_min_tokens": 272000,
                    "amount_per_million": "2",
                },
                {
                    "component": "output",
                    "period": "",
                    "context_min_tokens": 272000,
                    "amount_per_million": "3",
                },
                {
                    "component": "cache_read",
                    "period": "",
                    "context_min_tokens": 272000,
                    "amount_per_million": "0.2",
                },
                {
                    "component": "cache_write",
                    "period": "",
                    "context_min_tokens": 272000,
                    "amount_per_million": "2.5",
                },
            ],
        )

    def test_cny_overlay_replaces_listed_models_and_drops_unlisted_pricing(self):
        source = {
            "zai/glm-5.1": _entry(
                "zai",
                input_cost_per_token=6e-07,
                output_cost_per_token=2.4e-06,
            ),
            "zai/glm-4.6": _entry(
                "zai",
                input_cost_per_token=6e-07,
                output_cost_per_token=2.4e-06,
            ),
        }
        overlay = {
            "currency": "CNY",
            "providers": {
                "zai": {
                    "models": {
                        "glm-5.1": {
                            "input_per_million": "6",
                            "output_per_million": "24",
                            "cache_read_per_million": "1.2",
                            "cache_write_per_million": "",
                            "peak_hours": {
                                "timezone": "Asia/Shanghai",
                                "windows": [
                                    {"workdays": True, "start": "08:00", "end": "10:00"}
                                ],
                            },
                            "rates": [
                                {
                                    "component": "input",
                                    "period": "peak",
                                    "context_min_tokens": 0,
                                    "amount_per_million": "8",
                                }
                            ],
                        }
                    }
                }
            },
        }
        catalog = mod.build_catalog(source, "2026-12-25", "litellm_provider", overlay)
        pricing = _model(catalog, "zai", "glm-5.1")["pricing"]
        self.assertEqual(pricing["currency"], "CNY")
        self.assertEqual(pricing["input_per_million"], "6")
        self.assertEqual(pricing["rates"][0]["period"], "peak")
        self.assertEqual(pricing["peak_hours"]["timezone"], "Asia/Shanghai")
        self.assertNotIn("pricing", _model(catalog, "zai", "glm-4.6"))

    def test_cny_overlay_rejects_unknown_models_and_bad_peak_configuration(self):
        source = {
            "zai/glm-5.1": _entry(
                "zai",
                input_cost_per_token=6e-07,
                output_cost_per_token=2.4e-06,
            ),
        }
        base_pricing = {
            "input_per_million": "6",
            "output_per_million": "24",
            "cache_read_per_million": "",
            "cache_write_per_million": "",
        }
        bad_overlays = [
            {
                "currency": "CNY",
                "providers": {"zai": {"models": {"unknown-model": base_pricing}}},
            },
            {
                "currency": "CNY",
                "providers": {
                    "zai": {
                        "models": {
                            "glm-5.1": {
                                **base_pricing,
                                "rates": [
                                    {
                                        "component": "input",
                                        "period": "peak",
                                        "context_min_tokens": 0,
                                        "amount_per_million": "8",
                                    }
                                ],
                            }
                        }
                    }
                },
            },
            {
                "currency": "CNY",
                "providers": {
                    "zai": {
                        "models": {
                            "glm-5.1": {
                                **base_pricing,
                                "peak_hours": {
                                    "timezone": "Asia/Shanghai",
                                    "windows": [
                                        {"workdays": True, "start": "08:00", "end": "10:00"}
                                    ],
                                },
                            }
                        }
                    }
                },
            },
            {
                "currency": "CNY",
                "providers": {
                    "zai": {
                        "models": {
                            "glm-5.1": {
                                **base_pricing,
                                "currency": "CNY",
                            }
                        }
                    }
                },
            },
        ]
        for overlay in bad_overlays:
            with self.subTest(overlay=overlay):
                with self.assertRaises(ValueError):
                    mod.build_catalog(source, "2026-12-25", "litellm_provider", overlay)

    def test_extra_models_merge_overrides_source_and_sorts(self):
        source = {
            "openai/gpt-5": _entry("openai", input_cost_per_token=1e-06),
            "openai/extra-model": _entry("openai", input_cost_per_token=2e-06),
        }
        extra = {
            "providers": {
                "openai": {
                    "models": [
                        {
                            "id": "gpt-5",
                            "name": "gpt-5",
                            "protocols": ["openai-completions"],
                            "context_window": 111,
                            "max_output_tokens": 22,
                            "supports_image": False,
                            "effort_levels": [],
                        },
                        {
                            "id": "custom",
                            "name": "custom",
                            "protocols": ["openai-completions"],
                            "context_window": 333,
                            "max_output_tokens": 44,
                            "supports_image": True,
                            "effort_levels": [],
                            "pricing": {
                                "currency": "USD",
                                "input_per_million": "1",
                                "output_per_million": "2",
                                "cache_read_per_million": "",
                                "cache_write_per_million": "",
                            },
                        },
                    ]
                }
            }
        }
        catalog = mod.build_catalog(
            source, "2026-12-25", "litellm_provider", extra_models=extra
        )
        openai = next(p for p in catalog["providers"] if p["key"] == "openai")
        self.assertEqual(
            [m["id"] for m in openai["models"]],
            ["custom", "extra-model", "gpt-5"],
        )
        self.assertEqual(_model(catalog, "openai", "gpt-5")["context_window"], 111)
        self.assertNotIn("pricing", _model(catalog, "openai", "gpt-5"))
        self.assertEqual(
            _model(catalog, "openai", "custom")["pricing"]["currency"], "USD"
        )

    def test_extra_models_reject_unknown_provider_or_fields(self):
        valid_model = {
            "id": "custom",
            "name": "custom",
            "protocols": ["openai-completions"],
            "context_window": 1,
            "max_output_tokens": 1,
            "supports_image": False,
            "effort_levels": [],
        }
        bad_extras = [
            {"providers": {"unknown": {"models": [valid_model]}}},
            {"providers": {"openai": {"models": [{**valid_model, "unknown": 1}]}}},
            {"providers": {"openai": {"models": [valid_model, valid_model]}}},
            {"providers": {"openai": {"models": [{**valid_model, "context_window": -1}]}}},
            {"providers": {"openai": {"models": []}}},
        ]
        for extra in bad_extras:
            with self.subTest(extra=extra):
                with self.assertRaises(ValueError):
                    mod.build_catalog(
                        {}, "2026-12-25", "litellm_provider", extra_models=extra
                    )

    def test_provider_chinese_name_is_optional_and_follows_name(self):
        source = {
            "deepseek/deepseek-zh-test": _entry("deepseek"),
            "openai/gpt-zh-test": _entry("openai"),
        }
        catalog = mod.build_catalog(source, "2026-12-25", "litellm_provider")
        deepseek = next(p for p in catalog["providers"] if p["key"] == "deepseek")
        openai = next(p for p in catalog["providers"] if p["key"] == "openai")
        self.assertEqual(deepseek["name_zh"], "深度求索")
        self.assertEqual(list(deepseek.keys())[:3], ["key", "name", "name_zh"])
        self.assertNotIn("name_zh", openai)


class TestEmbeddedSnapshot(unittest.TestCase):
    def test_pricing_fields_are_well_formed(self):
        overlay = json.loads(
            Path(__file__).with_name("provider_catalog_cny_prices.json").read_text(
                encoding="utf-8"
            )
        )
        extra = json.loads(
            Path(__file__).with_name("provider_catalog_extra_models.json").read_text(
                encoding="utf-8"
            )
        )
        snapshot = json.loads(
            (
                Path(__file__).parent.parent
                / "internal/providercatalog/data/providers.json"
            ).read_text(encoding="utf-8")
        )
        snapshot_providers = {p["key"]: p for p in snapshot["providers"]}
        for provider_key, spec in extra["providers"].items():
            self.assertIn(provider_key, snapshot_providers)
            models = {m["id"]: m for m in snapshot_providers[provider_key]["models"]}
            overlay_models = overlay["providers"].get(provider_key, {}).get("models")
            for raw in spec["models"]:
                self.assertIn(raw["id"], models)
                expected = mod._clean_extra_model(raw, f"{provider_key}/{raw['id']}")
                if overlay_models is not None:
                    raw_pricing = overlay_models.get(raw["id"])
                    if raw_pricing is None:
                        expected.pop("pricing", None)
                    else:
                        expected["pricing"] = mod._clean_pricing(
                            {**raw_pricing, "currency": overlay["currency"]},
                            f"{provider_key}/{raw['id']}",
                        )
                self.assertEqual(models[raw["id"]], expected)
        component_order = {name: i for i, name in enumerate(mod.COMPONENT_ORDER)}
        period_order = mod.PERIOD_ORDER
        for provider in snapshot["providers"]:
            overlay_models = overlay["providers"].get(provider["key"], {}).get("models")
            for model in provider["models"]:
                pricing = model.get("pricing")
                if overlay_models is not None:
                    raw = overlay_models.get(model["id"])
                    if raw is None:
                        self.assertIsNone(
                            pricing, f"{provider['key']}/{model['id']} should have no pricing"
                        )
                    else:
                        self.assertEqual(
                            pricing,
                            mod._clean_pricing(
                                {**raw, "currency": overlay["currency"]},
                                f"{provider['key']}/{model['id']}",
                            ),
                        )
                if pricing is None:
                    continue
                self.assertIn(pricing["currency"], {"CNY", "USD"})
                if overlay_models is not None:
                    self.assertEqual(pricing["currency"], "CNY")
                else:
                    self.assertNotEqual(pricing["currency"], "CNY")
                rates = pricing.get("rates", [])
                keys = [
                    (r["component"], r["period"], r["context_min_tokens"])
                    for r in rates
                ]
                self.assertEqual(len(keys), len(set(keys)))
                self.assertEqual(
                    keys,
                    sorted(
                        keys,
                        key=lambda k: (component_order[k[0]], period_order[k[1]], k[2]),
                    ),
                )
                has_peak = any(r["period"] == "peak" for r in rates)
                self.assertEqual(has_peak, "peak_hours" in pricing)
                if has_peak:
                    self.assertTrue(pricing["peak_hours"]["windows"])


if __name__ == "__main__":
    unittest.main()
