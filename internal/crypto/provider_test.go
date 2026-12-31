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

package crypto_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/tjfoc/gmsm/sm3"

	"github.com/tencentcloud/aigate/internal/crypto"
)

// gmTestKey 是国密用例统一的 32 字节主密钥（64 位 hex）。
var gmTestKey = strings.Repeat("ab", 32)

// configureGM 以国密 provider 配置密钥环，并在测试结束时恢复默认禁用态。
func configureGM(t *testing.T, current, previous string) {
	t.Helper()
	if err := crypto.Configure(current, previous, crypto.ProviderGM); err != nil {
		t.Fatalf("Configure(%q, %q, %s): %v", current, previous, crypto.ProviderGM, err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })
}

func TestSealOpen_GM(t *testing.T) {
	configureGM(t, gmTestKey, "")
	sealed, err := crypto.Seal("plain-text")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, "enc:v3:sm4gcm:") {
		t.Fatalf("sealed = %q", sealed)
	}
	parts := strings.SplitN(sealed, ":", 5)
	if len(parts) != 5 || len(parts[3]) != 16 || parts[2] != "sm4gcm" {
		t.Fatalf("format = %q", sealed)
	}
	plain, err := crypto.Open(sealed)
	if err != nil || plain != "plain-text" {
		t.Fatalf("Open = (%q, %v)", plain, err)
	}
	sealed2, _ := crypto.Seal("plain-text")
	if sealed2 == sealed {
		t.Fatal("same plaintext must use a fresh nonce")
	}
}

func TestConfigure_ProviderVariants(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	if err := crypto.Configure("", ""); err != nil {
		t.Fatalf("Configure(\"\", \"\"): %v", err)
	}
	if got := crypto.Provider(); got != crypto.ProviderInternational {
		t.Fatalf("default Provider = %q, want %q", got, crypto.ProviderInternational)
	}
	// 显式空串 provider 等价于 international。
	if err := crypto.Configure(gmTestKey, "", ""); err != nil {
		t.Fatalf("Configure(gmTestKey, \"\", \"\"): %v", err)
	}
	if got := crypto.Provider(); got != crypto.ProviderInternational {
		t.Fatalf("Provider with empty provider arg = %q, want %q", got, crypto.ProviderInternational)
	}
	// 三参显式 gm。
	if err := crypto.Configure(gmTestKey, "", crypto.ProviderGM); err != nil {
		t.Fatalf("Configure(gmTestKey, \"\", gm): %v", err)
	}
	if got := crypto.Provider(); got != crypto.ProviderGM {
		t.Fatalf("Provider = %q, want %q", got, crypto.ProviderGM)
	}
	// 禁用加密但签名 provider 为 gm 允许。
	if err := crypto.Configure("", "", crypto.ProviderGM); err != nil {
		t.Fatalf("Configure(\"\", \"\", gm): %v", err)
	}
	if crypto.Enabled() {
		t.Fatal("Enabled = true with empty master key, want false")
	}
	if got := crypto.Provider(); got != crypto.ProviderGM {
		t.Fatalf("Provider = %q, want %q", got, crypto.ProviderGM)
	}
	if got := crypto.DigestName(); got != "sm3" {
		t.Fatalf("DigestName = %q, want sm3", got)
	}
	// 非法 provider 与多于一个 provider 参数必须报错且不改变已有状态。
	if err := crypto.Configure(gmTestKey, "", crypto.ProviderGM); err != nil {
		t.Fatalf("Configure(gmTestKey, \"\", gm): %v", err)
	}
	beforeProvider, beforeID := crypto.Provider(), crypto.KeyID()
	for _, tc := range []struct {
		name     string
		provider []string
	}{
		{name: "unknown", provider: []string{"bad"}},
		{name: "too-many", provider: []string{crypto.ProviderGM, crypto.ProviderGM}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := crypto.Configure(gmTestKey, "", tc.provider...); err == nil {
				t.Fatalf("Configure with provider %v should fail", tc.provider)
			}
			if got := crypto.Provider(); got != beforeProvider {
				t.Fatalf("failed Configure changed provider to %q, want %q", got, beforeProvider)
			}
			if got := crypto.KeyID(); got != beforeID {
				t.Fatalf("failed Configure changed key id to %q, want %q", got, beforeID)
			}
			if !crypto.Enabled() {
				t.Fatal("failed Configure disabled encryption")
			}
		})
	}
}

func TestOpen_CrossProviderCiphertexts(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	if err := crypto.Configure(gmTestKey, ""); err != nil {
		t.Fatalf("Configure international: %v", err)
	}
	v2, err := crypto.Seal("cross-provider")
	if err != nil {
		t.Fatalf("Seal international: %v", err)
	}
	if !strings.HasPrefix(v2, crypto.CiphertextPrefixV2) {
		t.Fatalf("international Seal = %q, want v2 prefix", v2)
	}
	configureGM(t, gmTestKey, "")
	if got, err := crypto.Open(v2); err != nil || got != "cross-provider" {
		t.Fatalf("Open(v2) under gm = (%q, %v), want cross-provider", got, err)
	}
	v3, err := crypto.Seal("cross-provider")
	if err != nil {
		t.Fatalf("Seal gm: %v", err)
	}
	if !strings.HasPrefix(v3, "enc:v3:sm4gcm:") {
		t.Fatalf("gm Seal = %q, want v3 sm4gcm", v3)
	}
	if err := crypto.Configure(gmTestKey, ""); err != nil {
		t.Fatalf("Configure international: %v", err)
	}
	if got, err := crypto.Open(v3); err != nil || got != "cross-provider" {
		t.Fatalf("Open(v3) under international = (%q, %v), want cross-provider", got, err)
	}
	legacy := legacySealV1(t, gmTestKey, "legacy-cross")
	configureGM(t, gmTestKey, "")
	if got, err := crypto.Open(legacy); err != nil || got != "legacy-cross" {
		t.Fatalf("Open(v1) under gm = (%q, %v), want legacy-cross", got, err)
	}
}

func TestReencrypt_AlgorithmConversion(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	if err := crypto.Configure(gmTestKey, ""); err != nil {
		t.Fatalf("Configure international: %v", err)
	}
	v2, err := crypto.Seal("algo-secret")
	if err != nil {
		t.Fatalf("Seal international: %v", err)
	}
	configureGM(t, gmTestKey, "")
	v3, changed, err := crypto.Reencrypt(v2)
	if err != nil || !changed {
		t.Fatalf("Reencrypt(v2) under gm = (%q, %v, %v), want changed=true", v3, changed, err)
	}
	if !strings.HasPrefix(v3, crypto.CiphertextPrefixV3+"sm4gcm:") {
		t.Fatalf("reencrypted = %q, want v3 sm4gcm prefix", v3)
	}
	if got, err := crypto.Open(v3); err != nil || got != "algo-secret" {
		t.Fatalf("Open(v3) = (%q, %v), want algo-secret", got, err)
	}
	if sealed, changed, err := crypto.Reencrypt(v3); err != nil || changed || sealed != "" {
		t.Fatalf("Reencrypt(v3) again = (%q, %v, %v), want (\"\", false, nil)", sealed, changed, err)
	}
	if err := crypto.Configure(gmTestKey, ""); err != nil {
		t.Fatalf("Configure international: %v", err)
	}
	back, changed, err := crypto.Reencrypt(v3)
	if err != nil || !changed {
		t.Fatalf("Reencrypt(v3) under international = (%q, %v, %v), want changed=true", back, changed, err)
	}
	if !strings.HasPrefix(back, crypto.CiphertextPrefixV2) {
		t.Fatalf("reencrypted back = %q, want v2 prefix", back)
	}
	if got, err := crypto.Open(back); err != nil || got != "algo-secret" {
		t.Fatalf("Open(back) = (%q, %v), want algo-secret", got, err)
	}
	if sealed, changed, err := crypto.Reencrypt(back); err != nil || changed || sealed != "" {
		t.Fatalf("Reencrypt(back) again = (%q, %v, %v), want (\"\", false, nil)", sealed, changed, err)
	}
}

func TestOpen_V3MalformedOrUnknownAlgorithmFails(t *testing.T) {
	configureGM(t, gmTestKey, "")
	sealed, err := crypto.Seal("v3-secret")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	parts := strings.SplitN(sealed, ":", 5)
	if len(parts) != 5 {
		t.Fatalf("sealed = %q, want 5 segments", sealed)
	}
	id, payload := parts[3], parts[4]
	unknownID := strings.Repeat("0", 16)
	if unknownID == id {
		unknownID = strings.Repeat("f", 16)
	}
	tests := []struct {
		name string
		in   string
	}{
		{name: "unknown-alg", in: "enc:v3:unknown:" + id + ":" + payload},
		{name: "empty-alg", in: "enc:v3::" + id + ":" + payload},
		{name: "missing-id-and-payload", in: "enc:v3:sm4gcm:" + id},
		{name: "missing-payload", in: "enc:v3:sm4gcm:" + id + ":"},
		{name: "unknown-key-id", in: "enc:v3:sm4gcm:" + unknownID + ":" + payload},
		{name: "not-base64", in: "enc:v3:sm4gcm:" + id + ":!!!not-base64!!!"},
		{name: "truncated-nonce", in: "enc:v3:sm4gcm:" + id + ":" + payload[:8]},
		{name: "tampered", in: "enc:v3:sm4gcm:" + id + ":" + flipFirst(payload)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := crypto.Open(tt.in); err == nil {
				t.Fatalf("Open(%q) = %q, want error", tt.in, got)
			}
		})
	}
}

func TestHashPrimitives_Provider(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	if err := crypto.Configure("", ""); err != nil {
		t.Fatalf("Configure(\"\", \"\"): %v", err)
	}
	if got := crypto.DigestName(); got != "sha256" {
		t.Fatalf("international DigestName = %q, want sha256", got)
	}
	intlHash := crypto.NewHash()
	intlHash.Write([]byte("abc"))
	wantSHA := sha256.Sum256([]byte("abc"))
	if got, want := hex.EncodeToString(intlHash.Sum(nil)), hex.EncodeToString(wantSHA[:]); got != want {
		t.Fatalf("international NewHash = %q, want %q", got, want)
	}
	intlMAC := crypto.NewHMAC([]byte("key"))
	intlMAC.Write([]byte("body"))
	wantIntlMAC := hmac.New(sha256.New, []byte("key"))
	wantIntlMAC.Write([]byte("body"))
	if got, want := hex.EncodeToString(intlMAC.Sum(nil)), hex.EncodeToString(wantIntlMAC.Sum(nil)); got != want {
		t.Fatalf("international NewHMAC = %q, want %q", got, want)
	}

	configureGM(t, gmTestKey, "")
	if got := crypto.DigestName(); got != "sm3" {
		t.Fatalf("gm DigestName = %q, want sm3", got)
	}
	gmHash := crypto.NewHash()
	gmHash.Write([]byte("abc"))
	wantSM3 := sm3.New()
	wantSM3.Write([]byte("abc"))
	if got, want := hex.EncodeToString(gmHash.Sum(nil)), hex.EncodeToString(wantSM3.Sum(nil)); got != want {
		t.Fatalf("gm NewHash = %q, want %q", got, want)
	}
	gmMAC := crypto.NewHMAC([]byte("key"))
	gmMAC.Write([]byte("body"))
	wantGMMAC := hmac.New(sm3.New, []byte("key"))
	wantGMMAC.Write([]byte("body"))
	if got, want := hex.EncodeToString(gmMAC.Sum(nil)), hex.EncodeToString(wantGMMAC.Sum(nil)); got != want {
		t.Fatalf("gm NewHMAC = %q, want %q", got, want)
	}
}

func TestDeriveKey_GM(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	if err := crypto.Configure(gmTestKey, ""); err != nil {
		t.Fatalf("Configure international: %v", err)
	}
	intlKey, err := crypto.DeriveKey("purpose")
	if err != nil {
		t.Fatalf("DeriveKey international: %v", err)
	}
	configureGM(t, gmTestKey, "")
	gmKey, err := crypto.DeriveKey("purpose")
	if err != nil {
		t.Fatalf("DeriveKey gm: %v", err)
	}
	if len(gmKey) != 32 {
		t.Fatalf("len(gmKey) = %d, want 32", len(gmKey))
	}
	gmKey2, err := crypto.DeriveKey("purpose")
	if err != nil {
		t.Fatalf("DeriveKey gm repeat: %v", err)
	}
	if hex.EncodeToString(gmKey) != hex.EncodeToString(gmKey2) {
		t.Fatal("same purpose must derive same key under gm")
	}
	if hex.EncodeToString(gmKey) == hex.EncodeToString(intlKey) {
		t.Fatal("gm DeriveKey must differ from international DeriveKey")
	}
}

func TestKeyID_GMUsesSM3Fingerprint(t *testing.T) {
	previousKey := strings.Repeat("cd", 32)
	configureGM(t, gmTestKey, previousKey)
	wantSM3ID := func(key string) string {
		h := sm3.New()
		h.Write(mustRawKey(t, key))
		return hex.EncodeToString(h.Sum(nil)[:8])
	}
	wantID := wantSM3ID(gmTestKey)
	if len(wantID) != 16 {
		t.Fatalf("wantID = %q, want 16 hex chars", wantID)
	}
	if got := crypto.KeyID(); got != wantID {
		t.Fatalf("gm KeyID = %q, want %q", got, wantID)
	}
	if got, want := crypto.PreviousKeyID(), wantSM3ID(previousKey); got != want {
		t.Fatalf("gm PreviousKeyID = %q, want %q", got, want)
	}
	sealed, err := crypto.Seal("v3-key-id")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if !strings.HasPrefix(sealed, crypto.CiphertextPrefixV3) {
		t.Fatalf("sealed = %q, want %q prefix", sealed, crypto.CiphertextPrefixV3)
	}
	if !crypto.IsSealed(sealed) {
		t.Fatalf("IsSealed(%q) = false, want true", sealed)
	}
	if got := crypto.CiphertextKeyID(sealed); got != wantID {
		t.Fatalf("CiphertextKeyID(v3) = %q, want %q", got, wantID)
	}
}

// TestOpenAndReencrypt_GMWithPreviousKey 覆盖国密双密钥窗口：旧密钥 A 封存的 v3 密文在
// current=B/previous=A 下可读，Reencrypt 改封为 B 的 v3 目标密文，去掉 previous 后仍可读。
func TestOpenAndReencrypt_GMWithPreviousKey(t *testing.T) {
	keyA := gmTestKey
	keyB := strings.Repeat("cd", 32)
	configureGM(t, keyA, "")
	oldSealed, err := crypto.Seal("rotation-secret")
	if err != nil {
		t.Fatalf("Seal with keyA: %v", err)
	}
	if !strings.HasPrefix(oldSealed, crypto.CiphertextPrefixV3+"sm4gcm:") {
		t.Fatalf("keyA sealed = %q, want v3 sm4gcm", oldSealed)
	}
	configureGM(t, keyB, keyA)
	if got, err := crypto.Open(oldSealed); err != nil || got != "rotation-secret" {
		t.Fatalf("Open(keyA ciphertext with current=B previous=A) = (%q, %v), want rotation-secret", got, err)
	}
	newSealed, changed, err := crypto.Reencrypt(oldSealed)
	if err != nil || !changed {
		t.Fatalf("Reencrypt(keyA ciphertext) = (%q, %v, %v), want changed=true", newSealed, changed, err)
	}
	wantPrefix := crypto.CiphertextPrefixV3 + "sm4gcm:" + crypto.KeyID() + ":"
	if !strings.HasPrefix(newSealed, wantPrefix) {
		t.Fatalf("reencrypted = %q, want prefix %q", newSealed, wantPrefix)
	}
	if got, err := crypto.Open(newSealed); err != nil || got != "rotation-secret" {
		t.Fatalf("Open(reencrypted) = (%q, %v), want rotation-secret", got, err)
	}
	configureGM(t, keyB, "")
	if got, err := crypto.Open(newSealed); err != nil || got != "rotation-secret" {
		t.Fatalf("Open after dropping previous = (%q, %v), want rotation-secret", got, err)
	}
}

// TestIsTargetCiphertext_GMRejectsMalformedAndUnknownAlgorithm：带当前 SM4 key-id 但算法未知
// 或结构畸形的 v3 密文不是当前目标密文；禁用主密钥时任何值都不是目标密文。
func TestIsTargetCiphertext_GMRejectsMalformedAndUnknownAlgorithm(t *testing.T) {
	configureGM(t, gmTestKey, "")
	sealed, err := crypto.Seal("target-secret")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	parts := strings.SplitN(sealed, ":", 5)
	if len(parts) != 5 {
		t.Fatalf("sealed = %q, want 5 segments", sealed)
	}
	id, payload := parts[3], parts[4]
	if !crypto.IsTargetCiphertext(sealed) {
		t.Fatalf("IsTargetCiphertext(sealed) = false, want true")
	}
	unknownID := strings.Repeat("0", 16)
	if unknownID == id {
		unknownID = strings.Repeat("f", 16)
	}
	for _, tc := range []struct{ name, in string }{
		{name: "unknown-algorithm", in: "enc:v3:unknown:" + id + ":" + payload},
		{name: "empty-algorithm", in: "enc:v3::" + id + ":" + payload},
		{name: "missing-payload", in: "enc:v3:sm4gcm:" + id},
		{name: "missing-id", in: "enc:v3:sm4gcm::" + payload},
		{name: "unknown-key-id", in: "enc:v3:sm4gcm:" + unknownID + ":" + payload},
		{name: "v2-under-gm", in: crypto.CiphertextPrefixV2 + id + ":" + payload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if crypto.IsTargetCiphertext(tc.in) {
				t.Fatalf("IsTargetCiphertext(%q) = true, want false", tc.in)
			}
		})
	}
	if err := crypto.Configure("", ""); err != nil {
		t.Fatalf("Configure(\"\", \"\"): %v", err)
	}
	if crypto.IsTargetCiphertext(sealed) {
		t.Fatal("IsTargetCiphertext(sealed) with master key disabled = true, want false")
	}
}
