//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

package providercatalog_test

import (
	"regexp"
	"strings"
	"testing"

	"aigate/internal/model"
	"aigate/internal/providercatalog"
)

func TestEmbeddedCatalogIsStructurallyValid(t *testing.T) {
	c := providercatalog.Get()
	if c.Version == "" || len(c.Providers) == 0 {
		t.Fatalf("catalog has no version or providers: %+v", c)
	}
	keys := map[string]bool{}
	priceRe := regexp.MustCompile(`^\d+(\.\d{1,9})?$`)
	for _, p := range c.Providers {
		if p.Key == "" || p.Name == "" || !strings.HasPrefix(p.DefaultURL, "https://") {
			t.Errorf("provider %+v has empty key/name or non-https url", p)
		}
		if keys[p.Key] {
			t.Errorf("duplicate provider key %q", p.Key)
		}
		keys[p.Key] = true
		if len(p.Protocols) == 0 || len(p.Models) == 0 {
			t.Errorf("provider %q has no protocols or models", p.Key)
		}
		seen := map[string]bool{}
		for _, m := range p.Models {
			if m.ID == "" || seen[m.ID] {
				t.Errorf("provider %q has empty or duplicate model id %q", p.Key, m.ID)
			}
			seen[m.ID] = true
			if len(m.Protocols) == 0 {
				t.Errorf("model %s/%s has no protocols", p.Key, m.ID)
			}
			if _, err := model.NormalizeProtocols(m.Protocols); err != nil {
				t.Errorf("model %s/%s has invalid protocols: %v", p.Key, m.ID, err)
			}
			if m.ContextWindow < 0 || m.MaxOutputTokens < 0 {
				t.Errorf("model %s/%s has negative token limits", p.Key, m.ID)
			}
			if m.Pricing == nil {
				continue
			}
			if m.Pricing.Currency != "USD" {
				t.Errorf("model %s/%s currency = %q, want USD", p.Key, m.ID, m.Pricing.Currency)
			}
			for name, v := range map[string]string{
				"input": m.Pricing.InputPerMillion, "output": m.Pricing.OutputPerMillion,
				"cache_read": m.Pricing.CacheReadPerMillion, "cache_write": m.Pricing.CacheWritePerMillion,
			} {
				if v != "" && !priceRe.MatchString(v) {
					t.Errorf("model %s/%s price %s = %q not a plain decimal", p.Key, m.ID, name, v)
				}
			}
		}
	}
	want := []string{"openai", "anthropic", "gemini", "deepseek", "moonshot", "dashscope", "zai",
		"volcengine", "tencent", "minimax", "xai", "mistral", "cohere", "groq", "together_ai",
		"fireworks_ai", "openrouter"}
	for _, key := range want {
		if !keys[key] {
			t.Errorf("catalog missing provider %q", key)
		}
	}
}

func TestEmbeddedCatalogNormalizesModelIDs(t *testing.T) {
	namespaced := map[string]bool{"groq": true, "together_ai": true, "fireworks_ai": true, "openrouter": true}
	for _, p := range providercatalog.Get().Providers {
		for _, m := range p.Models {
			if strings.HasPrefix(m.ID, p.Key+"/") {
				t.Errorf("model id %q still has provider prefix %q", m.ID, p.Key)
			}
			if strings.Contains(m.ID, "/") && !namespaced[p.Key] {
				t.Errorf("provider %q model id %q contains a path segment", p.Key, m.ID)
			}
		}
	}
}
