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

// 本文件负责 Agent HTTPS 透明代理的根 CA 与叶证书（设计 §4.6）：
//   - 根 CA 为 ECDSA P-256 自签 X.509 v3，首次启动生成并持久化到 Setting；
//     公钥证书存 ProxyCACert，PKCS#8 私钥经 crypto.Seal 加密后存 ProxyCAKey；
//   - 并发首次启动由 Store.SaveProxyCAIfEmpty 条件写入保证只生成一张 CA，写入失败则回读；
//   - 已有 CA 解密或解析失败时返回错误且绝不覆盖旧值；
//   - 叶证书按 host 动态签发（CN/SAN=host、ServerAuth、24 小时有效），进程内缓存，
//     剩余有效期不足 6 小时时重签。

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	cryptoutil "github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
)

const (
	// forwardCARootValidityYears 是根 CA 有效期（年）。
	forwardCARootValidityYears = 10
	// forwardCAClockSkew 是证书 NotBefore 相对当前时刻的回拨量，容忍客户端时钟偏差。
	forwardCAClockSkew = time.Hour
	// forwardCALeafValidity 是叶证书有效期。
	forwardCALeafValidity = 24 * time.Hour
	// forwardCALeafRenewBefore 是叶证书缓存复用的最小剩余有效期，不足时重签。
	forwardCALeafRenewBefore = 6 * time.Hour
	// forwardCARootCommonName 是根 CA 证书的固定可读名。
	forwardCARootCommonName = "AIGate Agent Proxy Root CA"
	// forwardCARootOrganization 是根 CA 证书的固定组织名。
	forwardCARootOrganization = "Tencent Cloud AIGate"
)

// forwardCA 持有进程内加载的根 CA 与按 host 缓存的叶证书。
type forwardCA struct {
	cert    *x509.Certificate
	certPEM string
	key     *ecdsa.PrivateKey
	now     func() time.Time
	mu      sync.Mutex
	leaves  map[string]*tls.Certificate
}

// loadOrCreateForwardCA 读取已持久化的根 CA；尚不存在时生成并原子写入。
// "尚不存在" 指 ProxyCACert 或 ProxyCAKey 任一为空串（首次启动）；
// 已存在但私钥无法解密或 PEM 无法解析时返回错误，绝不覆盖原有证书。
func loadOrCreateForwardCA(ctx context.Context, store *model.Store, now func() time.Time) (*forwardCA, error) {
	if now == nil {
		now = time.Now
	}
	st, err := store.GetSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("get proxy ca settings: %w", err)
	}
	if st.ProxyCACert == "" || st.ProxyCAKey == "" {
		return createForwardCA(ctx, store, now)
	}
	return loadForwardCA(st, now)
}

// createForwardCA 生成新的根 CA 并尝试写入；并发竞争下写入未成功则回读已落库的 CA。
func createForwardCA(ctx context.Context, store *model.Store, now func() time.Time) (*forwardCA, error) {
	current := now()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate proxy ca key: %w", err)
	}
	serial, err := forwardRandomSerialNumber()
	if err != nil {
		return nil, fmt.Errorf("generate proxy ca serial: %w", err)
	}
	subjectKeyID, err := forwardSubjectKeyID(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("derive proxy ca subject key id: %w", err)
	}
	notBefore := current.Add(-forwardCAClockSkew)
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: forwardCARootCommonName, Organization: []string{forwardCARootOrganization}},
		NotBefore:             notBefore,
		NotAfter:              notBefore.AddDate(forwardCARootValidityYears, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		SubjectKeyId:          subjectKeyID,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create proxy ca certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse proxy ca certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal proxy ca key: %w", err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	sealedKey, err := cryptoutil.Seal(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("seal proxy ca key: %w", err)
	}
	wrote, err := store.SaveProxyCAIfEmpty(ctx, certPEM, sealedKey)
	if err != nil {
		return nil, fmt.Errorf("save proxy ca: %w", err)
	}
	if wrote {
		return newForwardCA(cert, certPEM, key, now), nil
	}
	// 并发竞争：其他实例已先写入，回读并加载已落库的 CA。
	st, err := store.GetSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("reload proxy ca settings: %w", err)
	}
	if st.ProxyCACert == "" || st.ProxyCAKey == "" {
		return nil, errors.New("proxy ca settings were not persisted")
	}
	return loadForwardCA(st, now)
}

// loadForwardCA 解密并解析已持久化的根 CA；失败时返回错误，不修改任何持久化内容。
func loadForwardCA(st *model.Setting, now func() time.Time) (*forwardCA, error) {
	if st.ProxyCACert == "" || st.ProxyCAKey == "" {
		return nil, errors.New("proxy ca settings are incomplete")
	}
	certBlock, _ := pem.Decode([]byte(st.ProxyCACert))
	if certBlock == nil || certBlock.Type != "CERTIFICATE" {
		return nil, errors.New("parse proxy ca certificate: invalid PEM block")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse proxy ca certificate: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("proxy ca certificate is not a CA")
	}
	keyPEM, err := cryptoutil.Open(st.ProxyCAKey)
	if err != nil {
		return nil, fmt.Errorf("open proxy ca key: %w", err)
	}
	keyBlock, _ := pem.Decode([]byte(keyPEM))
	if keyBlock == nil || keyBlock.Type != "PRIVATE KEY" {
		return nil, errors.New("parse proxy ca key: invalid PEM block")
	}
	parsedKey, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse proxy ca key: %w", err)
	}
	key, ok := parsedKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("proxy ca key is not an ECDSA private key")
	}
	if key.Curve != elliptic.P256() {
		return nil, errors.New("proxy ca key must be ECDSA P-256")
	}
	return newForwardCA(cert, st.ProxyCACert, key, now), nil
}

// newForwardCA 组装内存中的根 CA 状态。
func newForwardCA(cert *x509.Certificate, certPEM string, key *ecdsa.PrivateKey, now func() time.Time) *forwardCA {
	return &forwardCA{
		cert:    cert,
		certPEM: certPEM,
		key:     key,
		now:     now,
		leaves:  make(map[string]*tls.Certificate),
	}
}

// leafForHost 返回 host 的叶证书：缓存命中且剩余有效期大于 6 小时则复用，否则重新签发。
func (c *forwardCA) leafForHost(host string) (*tls.Certificate, error) {
	if host == "" {
		return nil, errors.New("leaf host is empty")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.now()
	if cached, ok := c.leaves[host]; ok && cached.Leaf != nil && cached.Leaf.NotAfter.Sub(current) > forwardCALeafRenewBefore {
		return cached, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate leaf key for %s: %w", host, err)
	}
	serial, err := forwardRandomSerialNumber()
	if err != nil {
		return nil, fmt.Errorf("generate leaf serial for %s: %w", host, err)
	}
	notBefore := current.Add(-forwardCAClockSkew)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    notBefore,
		NotAfter:     notBefore.Add(forwardCALeafValidity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, &key.PublicKey, c.key)
	if err != nil {
		return nil, fmt.Errorf("create leaf certificate for %s: %w", host, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse leaf certificate for %s: %w", host, err)
	}
	cert := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	c.leaves[host] = cert
	return cert, nil
}

// forwardRandomSerialNumber 生成正的 127 位随机序列号，避免固定序列号与重复签发冲突。
func forwardRandomSerialNumber() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 127)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, err
	}
	return n.Add(n, big.NewInt(1)), nil
}

// forwardSubjectKeyID 按 RFC 5280 方法一（公钥 DER 的 SHA-1）计算 SubjectKeyIdentifier。
func forwardSubjectKeyID(pub *ecdsa.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum(der)
	return sum[:], nil
}
