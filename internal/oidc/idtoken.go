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

package oidc

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"
)

// Claims 是校验通过的 ID Token 中本服务关心的声明。
type Claims struct {
	Subject           string
	Email             string
	EmailVerified     *bool
	Name              string
	PreferredUsername string
}

// idTokenAlgSpec 描述一种允许的 ID Token 签名算法及其哈希与 ECDSA 曲线。
type idTokenAlgSpec struct {
	hash   crypto.Hash
	newSum func() hash.Hash
	curve  elliptic.Curve
	// sigLen 是 JWS ECDSA 签名（P1363 R‖S）的字节长度；RSA 算法为 0。
	sigLen int
}

// allowedIDTokenAlgs 是允许的签名算法白名单：仅非对称 RS* / ES*，
// 拒绝 none 与 HS*（防止算法降级与对称密钥混淆攻击）。
var allowedIDTokenAlgs = map[string]idTokenAlgSpec{
	"RS256": {hash: crypto.SHA256, newSum: sha256.New},
	"RS384": {hash: crypto.SHA384, newSum: sha512.New384},
	"RS512": {hash: crypto.SHA512, newSum: sha512.New},
	"ES256": {hash: crypto.SHA256, newSum: sha256.New, curve: elliptic.P256(), sigLen: 64},
	"ES384": {hash: crypto.SHA384, newSum: sha512.New384, curve: elliptic.P384(), sigLen: 96},
	"ES512": {hash: crypto.SHA512, newSum: sha512.New, curve: elliptic.P521(), sigLen: 132},
}

// jwtHeader 是 JWT 头部中与验签相关的字段。
type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

// jwk 是 JWKS 文档中的单把公钥。
type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// VerifyIDToken 校验 IdP 返回的 ID Token 签名与声明。
//
// 流程：按 alg 白名单挑选算法 → 经同一出站路径与 1 MiB 上限拉取 JWKS →
// 按 kid/alg 选出唯一公钥并验签 → 校验 iss、aud/azp、exp/iat、nonce、sub。
// 返回的错误文案为英文，且不包含 token、nonce 等敏感原文。
func VerifyIDToken(ctx context.Context, cfg Config, meta *ProviderMetadata, rawIDToken, nonce string) (*Claims, error) {
	if meta == nil {
		return nil, errors.New("oidc: missing provider metadata")
	}
	if nonce == "" {
		return nil, errors.New("oidc: expected nonce must not be empty")
	}
	headerSeg, payloadSeg, sigSeg, err := splitIDToken(rawIDToken)
	if err != nil {
		return nil, err
	}
	header, err := decodeIDTokenHeader(headerSeg)
	if err != nil {
		return nil, err
	}
	spec, ok := allowedIDTokenAlgs[header.Alg]
	if !ok {
		return nil, errors.New("oidc: unsupported id_token alg")
	}
	signature, err := base64.RawURLEncoding.DecodeString(sigSeg)
	if err != nil {
		return nil, errors.New("oidc: id_token signature is malformed")
	}
	keys, err := fetchJWKS(ctx, cfg, meta.JWKSURI)
	if err != nil {
		return nil, err
	}
	key, err := selectIDTokenKey(keys, header.Kid, header.Alg, spec)
	if err != nil {
		return nil, err
	}
	if err := verifyIDTokenSignature(spec, key, headerSeg+"."+payloadSeg, signature); err != nil {
		return nil, err
	}
	payload, err := decodeIDTokenPayload(payloadSeg)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if cfg.Now != nil {
		now = cfg.Now()
	}
	return validateIDTokenClaims(payload, cfg, nonce, now)
}

// splitIDToken 把 JWT 拆成 header、payload、signature 三段 base64url 原文。
func splitIDToken(raw string) (string, string, string, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" {
		return "", "", "", errors.New("oidc: id_token is not a well-formed JWT")
	}
	return parts[0], parts[1], parts[2], nil
}

// decodeIDTokenHeader 解码 JWT 头部。
func decodeIDTokenHeader(segment string) (jwtHeader, error) {
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return jwtHeader{}, errors.New("oidc: id_token header is malformed")
	}
	var header jwtHeader
	if err := json.Unmarshal(raw, &header); err != nil {
		return jwtHeader{}, errors.New("oidc: id_token header is malformed")
	}
	return header, nil
}

// decodeIDTokenPayload 解码 JWT 载荷；使用 UseNumber 保留数字精度，
// exp/iat 在后续校验中按整数解析。
func decodeIDTokenPayload(segment string) (map[string]any, error) {
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return nil, errors.New("oidc: id_token payload is malformed")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		return nil, errors.New("oidc: id_token payload is malformed")
	}
	if payload == nil {
		return nil, errors.New("oidc: id_token payload is malformed")
	}
	// 载荷必须是单个 JSON 对象，尾部不得有多余内容。
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("oidc: id_token payload is malformed")
	}
	return payload, nil
}

// fetchJWKS 经与 discovery/token 相同的出站路径与 1 MiB 上限拉取 JWKS。
func fetchJWKS(ctx context.Context, cfg Config, jwksURI string) ([]jwk, error) {
	if jwksURI == "" {
		return nil, errors.New("oidc: missing jwks_uri")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURI, nil)
	if err != nil {
		return nil, fmt.Errorf("oidc: build jwks request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := cfg.do(req)
	if err != nil {
		return nil, fmt.Errorf("oidc: jwks request failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("oidc: jwks endpoint returned status %d", resp.StatusCode)
	}
	body, err := readBody(resp)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errors.New("oidc: jwks response is not valid JSON")
	}
	return doc.Keys, nil
}

// selectIDTokenKey 按 kid 与 alg 从 JWKS 中选出唯一可用的验签公钥。
// 头部带 kid 时要求 kid 精确匹配；无 kid 时仅当恰有一把与 alg 匹配的密钥才采用。
func selectIDTokenKey(keys []jwk, kid, alg string, spec idTokenAlgSpec) (any, error) {
	var candidates []any
	for _, key := range keys {
		if kid != "" && key.Kid != kid {
			continue
		}
		if key.Alg != "" && key.Alg != alg {
			continue
		}
		pub, err := parseJWKPublicKey(key)
		if err != nil {
			continue
		}
		if !jwkMatchesAlg(pub, spec) {
			continue
		}
		candidates = append(candidates, pub)
	}
	if len(candidates) == 0 {
		return nil, errors.New("oidc: no matching jwks key for id_token")
	}
	if len(candidates) > 1 {
		return nil, errors.New("oidc: ambiguous jwks key for id_token")
	}
	return candidates[0], nil
}

// parseJWKPublicKey 把 JWK 解析为 RSA 或 EC 公钥；不支持或畸形的密钥返回错误。
func parseJWKPublicKey(key jwk) (any, error) {
	switch key.Kty {
	case "RSA":
		nBytes, err := base64.RawURLEncoding.DecodeString(key.N)
		if err != nil || len(nBytes) == 0 {
			return nil, errors.New("malformed rsa modulus")
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(key.E)
		if err != nil || len(eBytes) == 0 {
			return nil, errors.New("malformed rsa exponent")
		}
		e := new(big.Int).SetBytes(eBytes)
		if !e.IsInt64() || e.Int64() < 3 || e.Int64() > (1<<31)-1 {
			return nil, errors.New("unsupported rsa exponent")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: int(e.Int64())}, nil
	case "EC":
		curve := ecCurveForKey(key.Crv)
		if curve == nil {
			return nil, errors.New("unsupported ec curve")
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(key.X)
		if err != nil || len(xBytes) == 0 {
			return nil, errors.New("malformed ec x")
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(key.Y)
		if err != nil || len(yBytes) == 0 {
			return nil, errors.New("malformed ec y")
		}
		x := new(big.Int).SetBytes(xBytes)
		y := new(big.Int).SetBytes(yBytes)
		if !curve.IsOnCurve(x, y) {
			return nil, errors.New("ec point is not on curve")
		}
		return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
	default:
		return nil, errors.New("unsupported jwk key type")
	}
}

// ecCurveForKey 把 JWK 的 crv 字段映射为椭圆曲线。
func ecCurveForKey(crv string) elliptic.Curve {
	switch crv {
	case "P-256":
		return elliptic.P256()
	case "P-384":
		return elliptic.P384()
	case "P-521":
		return elliptic.P521()
	default:
		return nil
	}
}

// jwkMatchesAlg 判断公钥是否与目标算法匹配：RSA 仅用于 RS*，
// EC 曲线须与 ES* 对应（P-256/ES256、P-384/ES384、P-521/ES512）。
func jwkMatchesAlg(pub any, spec idTokenAlgSpec) bool {
	switch key := pub.(type) {
	case *rsa.PublicKey:
		return spec.curve == nil
	case *ecdsa.PublicKey:
		return spec.curve != nil && key.Curve.Params().Name == spec.curve.Params().Name
	default:
		return false
	}
}

// verifyIDTokenSignature 用选出的公钥校验 JWT 签名：
// RSA 走 PKCS#1 v1.5；ECDSA 的 JWS 签名是固定长度 P1363 R‖S 拼接
// （ES256=32+32、ES384=48+48、ES512=66+66 字节），不是 ASN.1 DER，
// 按算法长度拆分 R/S 后调用 ecdsa.Verify。
func verifyIDTokenSignature(spec idTokenAlgSpec, key any, signingInput string, signature []byte) error {
	sum := spec.newSum()
	_, _ = sum.Write([]byte(signingInput))
	digest := sum.Sum(nil)
	switch pub := key.(type) {
	case *rsa.PublicKey:
		if spec.curve != nil {
			return errors.New("oidc: jwks key does not match id_token alg")
		}
		if err := rsa.VerifyPKCS1v15(pub, spec.hash, digest, signature); err != nil {
			return errors.New("oidc: invalid id_token signature")
		}
	case *ecdsa.PublicKey:
		if spec.curve == nil {
			return errors.New("oidc: jwks key does not match id_token alg")
		}
		// 严格校验签名长度，拒绝 DER 或截断/填充的畸形签名。
		if len(signature) != spec.sigLen {
			return errors.New("oidc: invalid id_token signature")
		}
		half := spec.sigLen / 2
		r := new(big.Int).SetBytes(signature[:half])
		s := new(big.Int).SetBytes(signature[half:])
		if !ecdsa.Verify(pub, digest, r, s) {
			return errors.New("oidc: invalid id_token signature")
		}
	default:
		return errors.New("oidc: unsupported jwks key type")
	}
	return nil
}

// validateIDTokenClaims 校验 ID Token 的声明并提取 Claims。
func validateIDTokenClaims(payload map[string]any, cfg Config, nonce string, now time.Time) (*Claims, error) {
	issuer, _ := payload["iss"].(string)
	if issuer != cfg.Issuer {
		return nil, errors.New("oidc: id_token issuer mismatch")
	}
	audiences, err := idTokenAudiences(payload["aud"])
	if err != nil {
		return nil, err
	}
	if !containsString(audiences, cfg.ClientID) {
		return nil, errors.New("oidc: id_token audience does not include client_id")
	}
	// azp 存在时必须等于本客户端；多 aud 时用于确认授权方。
	if raw, present := payload["azp"]; present {
		azp, _ := raw.(string)
		if azp != cfg.ClientID {
			return nil, errors.New("oidc: id_token authorized party mismatch")
		}
	}
	exp, err := idTokenNumericDate(payload, "exp")
	if err != nil {
		return nil, err
	}
	if !time.Unix(exp, 0).After(now.Add(-60 * time.Second)) {
		return nil, errors.New("oidc: id_token expired")
	}
	iat, err := idTokenNumericDate(payload, "iat")
	if err != nil {
		return nil, err
	}
	if time.Unix(iat, 0).After(now.Add(60 * time.Second)) {
		return nil, errors.New("oidc: id_token issued in the future")
	}
	tokenNonce, _ := payload["nonce"].(string)
	if tokenNonce != nonce {
		return nil, errors.New("oidc: id_token nonce mismatch")
	}
	subject, _ := payload["sub"].(string)
	if subject == "" {
		return nil, errors.New("oidc: id_token subject is empty")
	}
	var emailVerified *bool
	if raw, present := payload["email_verified"]; present {
		verified, ok := raw.(bool)
		if !ok {
			return nil, errors.New("oidc: id_token email_verified claim is not a boolean")
		}
		emailVerified = &verified
	}
	email, _ := payload["email"].(string)
	name, _ := payload["name"].(string)
	preferredUsername, _ := payload["preferred_username"].(string)
	return &Claims{
		Subject:           subject,
		Email:             email,
		EmailVerified:     emailVerified,
		Name:              name,
		PreferredUsername: preferredUsername,
	}, nil
}

// idTokenAudiences 解析 aud 声明：支持单个字符串或字符串数组。
func idTokenAudiences(raw any) ([]string, error) {
	switch value := raw.(type) {
	case string:
		if value == "" {
			return nil, errors.New("oidc: id_token aud claim is empty")
		}
		return []string{value}, nil
	case []any:
		audiences := make([]string, 0, len(value))
		for _, item := range value {
			audience, ok := item.(string)
			if !ok {
				return nil, errors.New("oidc: id_token aud claim is malformed")
			}
			audiences = append(audiences, audience)
		}
		if len(audiences) == 0 {
			return nil, errors.New("oidc: id_token aud claim is empty")
		}
		return audiences, nil
	default:
		return nil, errors.New("oidc: id_token aud claim is missing or malformed")
	}
}

// idTokenNumericDate 读取 exp/iat 等 NumericDate 声明并转为 int64。
func idTokenNumericDate(payload map[string]any, name string) (int64, error) {
	raw, present := payload[name]
	if !present {
		return 0, fmt.Errorf("oidc: id_token missing %s claim", name)
	}
	number, ok := raw.(json.Number)
	if !ok {
		return 0, fmt.Errorf("oidc: id_token %s claim is not a number", name)
	}
	value, err := number.Int64()
	if err != nil {
		return 0, fmt.Errorf("oidc: id_token %s claim is not an integer", name)
	}
	return value, nil
}
