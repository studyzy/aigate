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


if __name__ == "__main__":
    unittest.main()