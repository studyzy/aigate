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

package dto

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// HTTP 护栏配置的键可以是任意头名：连字符、驼峰、复数等写法都必须识别成密钥键。
func TestIsSecretKeyNormalizesHeaderNames(t *testing.T) {
	for _, key := range []string{
		"secret", "api_key", "apiKey", "X-API-Key", "Proxy-Authorization",
		"proxy_authorization", "secret_key", "secrets", "credential",
		"X.Access.Token", "header_secret", "user password",
	} {
		if !isSecretKey(key) {
			t.Errorf("isSecretKey(%q) = false, want true", key)
		}
	}
	for _, key := range []string{"url", "timeout_ms", "retries", "model", "headers"} {
		if isSecretKey(key) {
			t.Errorf("isSecretKey(%q) = true, want false", key)
		}
	}
}

func TestMaskGuardrailConfigMasksHyphenatedHeaders(t *testing.T) {
	const secret = "sk-real-credential-value"
	in := `{"headers":{"X-API-Key":"` + secret + `","Proxy-Authorization":"` + secret +
		`","X-Trace-Id":"trace-123"},"header_secrets":{"apiKey":"` + secret + `"}}`
	var cfg map[string]any
	if err := json.Unmarshal(maskGuardrailConfig(in), &cfg); err != nil {
		t.Fatalf("unmarshal masked config: %v", err)
	}
	headers, _ := cfg["headers"].(map[string]any)
	if headers["X-API-Key"] != model.MaskSecret(secret) ||
		headers["Proxy-Authorization"] != model.MaskSecret(secret) {
		t.Fatalf("secret headers not masked: %+v", headers)
	}
	if headers["X-Trace-Id"] != "trace-123" {
		t.Fatalf("non-secret header changed: %+v", headers)
	}
	headerSecrets, _ := cfg["header_secrets"].(map[string]any)
	if headerSecrets["apiKey"] != model.MaskSecret(secret) {
		t.Fatalf("apiKey not masked: %+v", headerSecrets)
	}
	masked, _ := json.Marshal(cfg)
	if strings.Contains(string(masked), secret) {
		t.Fatalf("masked config leaks plaintext: %s", masked)
	}
}

func TestHasMaskedSecretValueDetectsNormalizedKeys(t *testing.T) {
	if !HasMaskedSecretValue(json.RawMessage(`{"headers":{"X-API-Key":"sk******ue"}}`)) {
		t.Fatal("masked value under hyphenated header key must be detected")
	}
	if HasMaskedSecretValue(json.RawMessage(`{"headers":{"X-Trace-Id":"trace-123"}}`)) {
		t.Fatal("non-secret header must not be treated as masked secret")
	}
}

func TestNewGuardrailResponseMasksHeaderSecrets(t *testing.T) {
	const secret = "Bearer upstream-token"
	resp := NewGuardrailResponse(&model.Guardrail{
		Config: `{"headers":{"Proxy-Authorization":"` + secret + `"}}`,
	}, nil, GuardrailRuntimeResponse{})
	if strings.Contains(string(resp.Config), secret) {
		t.Fatalf("detail response leaks plaintext secret: %s", resp.Config)
	}
}
