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

package proxy

// 本文件是代理 CA 与叶证书（设计 §4.6）的白盒用例：
//   - 根 CA 首次生成并落库、二次加载复用同一证书、配置主密钥后私钥密文落库；
//   - 私钥密文不可解密时加载返回错误且不覆盖已有证书；
//   - 叶证书的 SAN / 有效期 / 签名链与缓存时序。
//
// 本用例会切换 crypto 全局主密钥，因此不调用 t.Parallel。

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/crypto"
)

// forwardCATestKey 是测试用 32 字节主密钥（64 位 hex）。
var forwardCATestKey = strings.Repeat("ab", 32)

func TestForwardCA_CreatePersistReload(t *testing.T) {
	store := newGuardrailTestStore(t)
	now := func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }

	ca, err := loadOrCreateForwardCA(context.Background(), store, now)
	if err != nil {
		t.Fatalf("loadOrCreateForwardCA: %v", err)
	}
	if ca.cert == nil || !ca.cert.IsCA {
		t.Fatalf("生成的根证书不是 CA: %+v", ca.cert)
	}
	if !ca.cert.BasicConstraintsValid {
		t.Fatal("根证书缺少 BasicConstraintsValid")
	}
	if ca.cert.KeyUsage != x509.KeyUsageCertSign|x509.KeyUsageCRLSign {
		t.Fatalf("KeyUsage = %v, want CertSign|CRLSign", ca.cert.KeyUsage)
	}
	if len(ca.cert.SubjectKeyId) == 0 {
		t.Fatal("根证书缺少 SubjectKeyIdentifier")
	}
	pub, ok := ca.cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		t.Fatalf("根证书公钥类型 = %T，want ECDSA P-256", ca.cert.PublicKey)
	}
	wantNotBefore := now().Add(-time.Hour)
	if !ca.cert.NotBefore.Equal(wantNotBefore) {
		t.Fatalf("NotBefore = %v, want %v", ca.cert.NotBefore, wantNotBefore)
	}
	if !ca.cert.NotAfter.Equal(wantNotBefore.AddDate(10, 0, 0)) {
		t.Fatalf("NotAfter = %v, want 10 年有效期", ca.cert.NotAfter)
	}
	if err := ca.cert.CheckSignatureFrom(ca.cert); err != nil {
		t.Fatalf("根证书自签校验失败: %v", err)
	}

	st, err := store.GetSettings(context.Background())
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.ProxyCACert == "" {
		t.Fatal("ProxyCACert 未落库")
	}
	block, _ := pem.Decode([]byte(st.ProxyCACert))
	if block == nil {
		t.Fatalf("ProxyCACert 不是合法 PEM: %q", st.ProxyCACert)
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		t.Fatalf("ProxyCACert 无法解析: %v", err)
	}
	if st.ProxyCAKey == "" {
		t.Fatal("ProxyCAKey 未落库")
	}

	again, err := loadOrCreateForwardCA(context.Background(), store, now)
	if err != nil {
		t.Fatalf("二次 loadOrCreateForwardCA: %v", err)
	}
	if again.certPEM != ca.certPEM {
		t.Fatal("二次加载未复用已落库的 CA 证书")
	}
	if again.cert.SerialNumber.Cmp(ca.cert.SerialNumber) != 0 {
		t.Fatal("二次加载的 CA 序列号变化")
	}

	if err := crypto.Configure(forwardCATestKey, ""); err != nil {
		t.Fatalf("crypto.Configure: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })

	sealedStore := newGuardrailTestStore(t)
	sealedCA, err := loadOrCreateForwardCA(context.Background(), sealedStore, now)
	if err != nil {
		t.Fatalf("主密钥下 loadOrCreateForwardCA: %v", err)
	}
	sealedSettings, err := sealedStore.GetSettings(context.Background())
	if err != nil {
		t.Fatalf("主密钥下 GetSettings: %v", err)
	}
	if !crypto.IsSealed(sealedSettings.ProxyCAKey) {
		t.Fatalf("主密钥下 ProxyCAKey 未加密: %q", sealedSettings.ProxyCAKey)
	}
	keyPEM, err := crypto.Open(sealedSettings.ProxyCAKey)
	if err != nil {
		t.Fatalf("crypto.Open(ProxyCAKey): %v", err)
	}
	keyBlock, _ := pem.Decode([]byte(keyPEM))
	if keyBlock == nil {
		t.Fatal("解密后的 CA 私钥不是合法 PEM")
	}
	if _, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes); err != nil {
		t.Fatalf("CA 私钥不是合法 PKCS#8: %v", err)
	}
	reloaded, err := loadOrCreateForwardCA(context.Background(), sealedStore, now)
	if err != nil {
		t.Fatalf("主密钥下二次加载: %v", err)
	}
	if reloaded.certPEM != sealedCA.certPEM {
		t.Fatal("主密钥下二次加载未复用同一证书")
	}
	if reloaded.key == nil || reloaded.key.Curve != elliptic.P256() {
		t.Fatal("加载的 CA 私钥不是 ECDSA P-256")
	}
}

func TestForwardCA_CorruptKeyFails(t *testing.T) {
	if err := crypto.Configure(forwardCATestKey, ""); err != nil {
		t.Fatalf("crypto.Configure: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })

	store := newGuardrailTestStore(t)
	now := func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }

	if _, err := loadOrCreateForwardCA(context.Background(), store, now); err != nil {
		t.Fatalf("初始 loadOrCreateForwardCA: %v", err)
	}
	before, err := store.GetSettings(context.Background())
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if !crypto.IsSealed(before.ProxyCAKey) {
		t.Fatalf("初始 ProxyCAKey 应为密文: %q", before.ProxyCAKey)
	}
	if _, err := store.UpdateSettings(context.Background(), map[string]any{"proxy_ca_key": "enc:v2:bad:bad"}); err != nil {
		t.Fatalf("UpdateSettings(损坏私钥): %v", err)
	}

	if _, err := loadOrCreateForwardCA(context.Background(), store, now); err == nil {
		t.Fatal("私钥密文不可解密时加载应返回错误")
	}
	after, err := store.GetSettings(context.Background())
	if err != nil {
		t.Fatalf("加载失败后 GetSettings: %v", err)
	}
	if after.ProxyCACert != before.ProxyCACert {
		t.Fatal("加载失败时覆盖了已有 CA 证书")
	}
	if after.ProxyCAKey != "enc:v2:bad:bad" {
		t.Fatalf("加载失败时改写了 CA 私钥列: %q", after.ProxyCAKey)
	}
}

func TestForwardCA_LeafForHost(t *testing.T) {
	store := newGuardrailTestStore(t)
	current := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return current }

	ca, err := loadOrCreateForwardCA(context.Background(), store, now)
	if err != nil {
		t.Fatalf("loadOrCreateForwardCA: %v", err)
	}

	host := "api.anthropic.com"
	leaf, err := ca.leafForHost(host)
	if err != nil {
		t.Fatalf("leafForHost(%q): %v", host, err)
	}
	if len(leaf.Certificate) == 0 {
		t.Fatal("叶证书链为空")
	}
	cert, err := x509.ParseCertificate(leaf.Certificate[0])
	if err != nil {
		t.Fatalf("解析叶证书: %v", err)
	}
	if len(cert.DNSNames) != 1 || cert.DNSNames[0] != host {
		t.Fatalf("DNSNames = %v, want [%s]", cert.DNSNames, host)
	}
	if cert.Subject.CommonName != host {
		t.Fatalf("CN = %q, want %q", cert.Subject.CommonName, host)
	}
	if err := cert.VerifyHostname(host); err != nil {
		t.Fatalf("VerifyHostname(%q): %v", host, err)
	}
	if err := cert.CheckSignatureFrom(ca.cert); err != nil {
		t.Fatalf("叶证书签名链校验失败: %v", err)
	}
	if got := cert.NotAfter.Sub(cert.NotBefore); got != 24*time.Hour {
		t.Fatalf("叶证书有效期 = %v, want 24h", got)
	}
	if cert.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Fatalf("叶证书 KeyUsage = %v, want DigitalSignature", cert.KeyUsage)
	}
	if len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatalf("叶证书 ExtKeyUsage = %v, want [ServerAuth]", cert.ExtKeyUsage)
	}

	leafAgain, err := ca.leafForHost(host)
	if err != nil {
		t.Fatalf("相同 now 再取叶证书: %v", err)
	}
	if leafAgain != leaf {
		t.Fatal("相同 now 下再次取叶证书应命中缓存并返回同一指针")
	}

	current = current.Add(19 * time.Hour)
	renewed, err := ca.leafForHost(host)
	if err != nil {
		t.Fatalf("推进 19 小时后取叶证书: %v", err)
	}
	if renewed == leaf {
		t.Fatal("推进 19 小时后应重新签发叶证书")
	}
	renewedCert, err := x509.ParseCertificate(renewed.Certificate[0])
	if err != nil {
		t.Fatalf("解析重签叶证书: %v", err)
	}
	if renewedCert.SerialNumber.Cmp(cert.SerialNumber) == 0 {
		t.Fatal("重签叶证书序列号未变化")
	}
	if renewedCert.NotAfter.Sub(current) <= 6*time.Hour {
		t.Fatal("重签叶证书剩余有效期应大于 6 小时")
	}
}
