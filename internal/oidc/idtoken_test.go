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

package oidc_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/oidc"
)

// 测试固定时钟，避免依赖真实时间。
var idTokenTestNow = time.Unix(1700000000, 0)

func generateRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	return key
}

func generateECKey(t *testing.T) *ecdsa.PrivateKey {
	return generateECKeyForCurve(t, elliptic.P256())
}

func generateECKeyForCurve(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatalf("generate ec key: %v", err)
	}
	return key
}

func rsaJWK(kid, alg string, pub *rsa.PublicKey) map[string]any {
	return map[string]any{
		"kty": "RSA",
		"kid": kid,
		"alg": alg,
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
}

func ecJWK(kid, alg, crv string, pub *ecdsa.PublicKey) map[string]any {
	size := (pub.Curve.Params().BitSize + 7) / 8
	x := make([]byte, size)
	y := make([]byte, size)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	return map[string]any{
		"kty": "EC",
		"crv": crv,
		"kid": kid,
		"alg": alg,
		"x":   base64.RawURLEncoding.EncodeToString(x),
		"y":   base64.RawURLEncoding.EncodeToString(y),
	}
}

func newJWKSServer(t *testing.T, keys ...map[string]any) *httptest.Server {
	t.Helper()
	if keys == nil {
		keys = []map[string]any{}
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jwks" {
			t.Errorf("unexpected jwks path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		writeJSON(t, w, map[string]any{"keys": keys})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func idTokenTestConfig(t *testing.T, srv *httptest.Server, now time.Time) (oidc.Config, *oidc.ProviderMetadata) {
	t.Helper()
	cfg := testConfig(srv)
	cfg.Now = func() time.Time { return now }
	meta := &oidc.ProviderMetadata{
		Issuer:  srv.URL,
		JWKSURI: srv.URL + "/jwks",
	}
	return cfg, meta
}

func idTokenBaseClaims(issuer, clientID, nonce string, now time.Time) map[string]any {
	return map[string]any{
		"iss":                issuer,
		"aud":                clientID,
		"exp":                now.Add(5 * time.Minute).Unix(),
		"iat":                now.Unix(),
		"nonce":              nonce,
		"sub":                "s1",
		"email":              "Alice@Example.com",
		"email_verified":     true,
		"name":               "Alice",
		"preferred_username": "alice",
	}
}

func testDigest(t *testing.T, alg, signingInput string) (crypto.Hash, []byte) {
	t.Helper()
	switch alg {
	case "RS256", "ES256":
		sum := sha256.Sum256([]byte(signingInput))
		return crypto.SHA256, sum[:]
	case "RS384", "ES384":
		sum := sha512.Sum384([]byte(signingInput))
		return crypto.SHA384, sum[:]
	case "RS512", "ES512":
		sum := sha512.Sum512([]byte(signingInput))
		return crypto.SHA512, sum[:]
	default:
		t.Fatalf("unsupported test signing alg %q", alg)
		return 0, nil
	}
}

func jwtSigningInput(t *testing.T, header, claims map[string]any) string {
	t.Helper()
	headerJSON, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal jwt header: %v", err)
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal jwt claims: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(headerJSON) + "." +
		base64.RawURLEncoding.EncodeToString(payloadJSON)
}

// signP1363 按 JWS 约定生成固定长度 R‖S（P1363）ECDSA 签名，而非 ASN.1 DER。
func signP1363(t *testing.T, key *ecdsa.PrivateKey, alg, signingInput string) []byte {
	t.Helper()
	_, digest := testDigest(t, alg, signingInput)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest)
	if err != nil {
		t.Fatalf("sign ecdsa jwt: %v", err)
	}
	size := (key.Curve.Params().BitSize + 7) / 8
	signature := make([]byte, 2*size)
	r.FillBytes(signature[:size])
	s.FillBytes(signature[size:])
	return signature
}

func signJWT(t *testing.T, header, claims map[string]any, key any) string {
	t.Helper()
	signingInput := jwtSigningInput(t, header, claims)
	alg, _ := header["alg"].(string)
	var signature []byte
	switch signingKey := key.(type) {
	case nil:
		if alg != "none" {
			t.Fatalf("nil signing key requires alg none, got %q", alg)
		}
	case []byte:
		mac := hmac.New(sha256.New, signingKey)
		_, _ = mac.Write([]byte(signingInput))
		signature = mac.Sum(nil)
	case *rsa.PrivateKey:
		hash, digest := testDigest(t, alg, signingInput)
		var err error
		signature, err = rsa.SignPKCS1v15(rand.Reader, signingKey, hash, digest)
		if err != nil {
			t.Fatalf("sign rsa jwt: %v", err)
		}
	case *ecdsa.PrivateKey:
		signature = signP1363(t, signingKey, alg, signingInput)
	default:
		t.Fatalf("unsupported signing key type %T", key)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func TestVerifyIDTokenRS256(t *testing.T) {
	key := generateRSAKey(t)
	srv := newJWKSServer(t, rsaJWK("rsa-1", "RS256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	token := signJWT(t,
		map[string]any{"alg": "RS256", "kid": "rsa-1", "typ": "JWT"},
		idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
		key)

	claims, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1")
	if err != nil {
		t.Fatalf("VerifyIDToken() error = %v", err)
	}
	if claims.Subject != "s1" {
		t.Errorf("Subject = %q, want %q", claims.Subject, "s1")
	}
	if claims.Email != "Alice@Example.com" {
		t.Errorf("Email = %q, want %q", claims.Email, "Alice@Example.com")
	}
	if claims.EmailVerified == nil || !*claims.EmailVerified {
		t.Errorf("EmailVerified = %v, want true", claims.EmailVerified)
	}
	if claims.Name != "Alice" {
		t.Errorf("Name = %q, want %q", claims.Name, "Alice")
	}
	if claims.PreferredUsername != "alice" {
		t.Errorf("PreferredUsername = %q, want %q", claims.PreferredUsername, "alice")
	}
}

func TestVerifyIDTokenES256(t *testing.T) {
	key := generateECKey(t)
	srv := newJWKSServer(t, ecJWK("ec-1", "ES256", "P-256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	token := signJWT(t,
		map[string]any{"alg": "ES256", "kid": "ec-1", "typ": "JWT"},
		idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
		key)

	claims, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1")
	if err != nil {
		t.Fatalf("VerifyIDToken() error = %v", err)
	}
	if claims.Subject != "s1" {
		t.Errorf("Subject = %q, want %q", claims.Subject, "s1")
	}
}

func TestVerifyIDTokenRejectsAlgNoneAndHS256(t *testing.T) {
	srv := newJWKSServer(t)
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	claims := idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow)

	cases := []struct {
		name   string
		header map[string]any
		key    any
	}{
		{name: "none", header: map[string]any{"alg": "none", "typ": "JWT"}, key: nil},
		{name: "HS256", header: map[string]any{"alg": "HS256", "typ": "JWT"}, key: []byte("shared-secret")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token := signJWT(t, tc.header, claims, tc.key)
			got, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1")
			if err == nil {
				t.Fatalf("VerifyIDToken() expected error for alg %s, got claims %+v", tc.name, got)
			}
			if got != nil {
				t.Errorf("VerifyIDToken() returned claims on error: %+v", got)
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("error must not contain the raw token: %v", err)
			}
		})
	}
}

func TestVerifyIDTokenRejectsBadSignature(t *testing.T) {
	key := generateRSAKey(t)
	otherKey := generateRSAKey(t)
	srv := newJWKSServer(t, rsaJWK("rsa-1", "RS256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	token := signJWT(t,
		map[string]any{"alg": "RS256", "kid": "rsa-1"},
		idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
		otherKey)

	got, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1")
	if err == nil {
		t.Fatalf("VerifyIDToken() expected error for bad signature, got claims %+v", got)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("error must not contain the raw token: %v", err)
	}
}

func TestVerifyIDTokenRejectsUnknownKid(t *testing.T) {
	key := generateRSAKey(t)
	srv := newJWKSServer(t, rsaJWK("rsa-1", "RS256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	token := signJWT(t,
		map[string]any{"alg": "RS256", "kid": "unknown-kid"},
		idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
		key)

	if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err == nil {
		t.Fatal("VerifyIDToken() expected error for unknown kid, got nil")
	}
}

func TestVerifyIDTokenAcceptsKidlessHeaderWithSingleKey(t *testing.T) {
	key := generateRSAKey(t)
	srv := newJWKSServer(t, rsaJWK("rsa-1", "RS256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	token := signJWT(t,
		map[string]any{"alg": "RS256", "typ": "JWT"},
		idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
		key)

	claims, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1")
	if err != nil {
		t.Fatalf("VerifyIDToken() error = %v", err)
	}
	if claims.Subject != "s1" {
		t.Errorf("Subject = %q, want %q", claims.Subject, "s1")
	}
}

func TestVerifyIDTokenRejectsKidlessHeaderWithMultipleKeys(t *testing.T) {
	key1 := generateRSAKey(t)
	key2 := generateRSAKey(t)
	srv := newJWKSServer(t,
		rsaJWK("rsa-1", "RS256", &key1.PublicKey),
		rsaJWK("rsa-2", "RS256", &key2.PublicKey),
	)
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	token := signJWT(t,
		map[string]any{"alg": "RS256", "typ": "JWT"},
		idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
		key1)

	if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err == nil {
		t.Fatal("VerifyIDToken() expected error for ambiguous kidless key match, got nil")
	}
}

func TestVerifyIDTokenClaims(t *testing.T) {
	key := generateRSAKey(t)
	srv := newJWKSServer(t, rsaJWK("rsa-1", "RS256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)

	cases := []struct {
		name       string
		mutate     func(claims map[string]any)
		emptyNonce bool
		wantErr    bool
	}{
		{name: "wrong issuer", mutate: func(claims map[string]any) {
			claims["iss"] = "https://other.example.com"
		}, wantErr: true},
		{name: "audience missing client_id", mutate: func(claims map[string]any) {
			claims["aud"] = "other-client"
		}, wantErr: true},
		{name: "multiple aud without matching azp", mutate: func(claims map[string]any) {
			claims["aud"] = []string{"other", cfg.ClientID}
			claims["azp"] = "other"
		}, wantErr: true},
		{name: "expired", mutate: func(claims map[string]any) {
			claims["exp"] = idTokenTestNow.Add(-120 * time.Second).Unix()
		}, wantErr: true},
		{name: "leeway accepted", mutate: func(claims map[string]any) {
			claims["exp"] = idTokenTestNow.Add(-30 * time.Second).Unix()
		}, wantErr: false},
		{name: "future iat", mutate: func(claims map[string]any) {
			claims["iat"] = idTokenTestNow.Add(120 * time.Second).Unix()
		}, wantErr: true},
		{name: "nonce mismatch", mutate: func(claims map[string]any) {
			claims["nonce"] = "n2"
		}, wantErr: true},
		{name: "empty expected nonce", emptyNonce: true, wantErr: true},
		{name: "empty sub", mutate: func(claims map[string]any) {
			claims["sub"] = ""
		}, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow)
			if tc.mutate != nil {
				tc.mutate(claims)
			}
			token := signJWT(t,
				map[string]any{"alg": "RS256", "kid": "rsa-1"},
				claims,
				key)
			nonceArg := "n1"
			if tc.emptyNonce {
				nonceArg = ""
			}
			got, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, nonceArg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("VerifyIDToken() expected error, got claims %+v", got)
				}
				if strings.Contains(err.Error(), token) {
					t.Errorf("error must not contain the raw token: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("VerifyIDToken() unexpected error = %v", err)
			}
			if got == nil || got.Subject != "s1" {
				t.Errorf("VerifyIDToken() claims = %+v, want Subject s1", got)
			}
		})
	}
}

func TestVerifyIDTokenEmailVerifiedOptional(t *testing.T) {
	key := generateRSAKey(t)
	srv := newJWKSServer(t, rsaJWK("rsa-1", "RS256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)

	cases := []struct {
		name      string
		omit      bool
		value     bool
		wantNil   bool
		wantValue bool
	}{
		{name: "missing claim", omit: true, wantNil: true},
		{name: "false claim", value: false, wantValue: false},
		{name: "true claim", value: true, wantValue: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow)
			if tc.omit {
				delete(claims, "email_verified")
			} else {
				claims["email_verified"] = tc.value
			}
			token := signJWT(t,
				map[string]any{"alg": "RS256", "kid": "rsa-1"},
				claims,
				key)
			got, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1")
			if err != nil {
				t.Fatalf("VerifyIDToken() error = %v", err)
			}
			if tc.wantNil {
				if got.EmailVerified != nil {
					t.Errorf("EmailVerified = %v, want nil", *got.EmailVerified)
				}
				return
			}
			if got.EmailVerified == nil {
				t.Fatalf("EmailVerified = nil, want %v", tc.wantValue)
			}
			if *got.EmailVerified != tc.wantValue {
				t.Errorf("EmailVerified = %v, want %v", *got.EmailVerified, tc.wantValue)
			}
		})
	}
}

func TestVerifyIDTokenRejectsOversizedJWKS(t *testing.T) {
	key := generateRSAKey(t)
	// JWKS 正文包含合法的签名公钥与合法 token，去掉 1 MiB 上限后验签本应通过，
	// 从而确保测试失败的唯一原因是体积上限。
	jwksJSON, err := json.Marshal(map[string]any{
		"keys": []map[string]any{rsaJWK("rsa-1", "RS256", &key.PublicKey)},
	})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 合法 JSON + 超过 1 MiB 的空白，确保因体积而不是 JSON 语法被拒。
		_, _ = w.Write(jwksJSON)
		_, _ = w.Write([]byte(strings.Repeat(" ", (1<<20)+16)))
	}))
	t.Cleanup(srv.Close)
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	token := signJWT(t,
		map[string]any{"alg": "RS256", "kid": "rsa-1"},
		idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
		key)

	_, err = oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1")
	if err == nil {
		t.Fatal("VerifyIDToken() expected error for oversized JWKS, got nil")
	}
	if !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("VerifyIDToken() error = %v, want size limit failure", err)
	}
}

func TestVerifyIDTokenRejectsDEREncodedES256Signature(t *testing.T) {
	key := generateECKey(t)
	srv := newJWKSServer(t, ecJWK("ec-1", "ES256", "P-256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	header := map[string]any{"alg": "ES256", "kid": "ec-1"}
	claims := idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow)
	signingInput := jwtSigningInput(t, header, claims)
	_, digest := testDigest(t, "ES256", signingInput)
	derSignature, err := ecdsa.SignASN1(rand.Reader, key, digest)
	if err != nil {
		t.Fatalf("sign ecdsa der jwt: %v", err)
	}
	token := signingInput + "." + base64.RawURLEncoding.EncodeToString(derSignature)

	if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err == nil {
		t.Fatal("VerifyIDToken() expected error for DER-encoded ES256 signature, got nil")
	}
}

func TestVerifyIDTokenRejectsWrongLengthES256Signature(t *testing.T) {
	key := generateECKey(t)
	srv := newJWKSServer(t, ecJWK("ec-1", "ES256", "P-256", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	header := map[string]any{"alg": "ES256", "kid": "ec-1"}
	claims := idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow)
	signingInput := jwtSigningInput(t, header, claims)
	signature := signP1363(t, key, "ES256", signingInput)

	cases := []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{name: "truncated", mutate: func(sig []byte) []byte {
			return sig[:len(sig)-1]
		}},
		{name: "padded", mutate: func(sig []byte) []byte {
			return append(append([]byte{}, sig...), 0)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			badSignature := tc.mutate(signature)
			token := signingInput + "." + base64.RawURLEncoding.EncodeToString(badSignature)
			if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err == nil {
				t.Fatalf("VerifyIDToken() expected error for %s ES256 signature, got nil", tc.name)
			}
		})
	}
}

func TestVerifyIDTokenAcceptsJWKWithoutAlg(t *testing.T) {
	t.Run("rsa", func(t *testing.T) {
		key := generateRSAKey(t)
		jwk := rsaJWK("rsa-1", "RS256", &key.PublicKey)
		delete(jwk, "alg")
		srv := newJWKSServer(t, jwk)
		cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
		token := signJWT(t,
			map[string]any{"alg": "RS256", "kid": "rsa-1"},
			idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
			key)
		if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err != nil {
			t.Fatalf("VerifyIDToken() error = %v", err)
		}
	})
	t.Run("ec", func(t *testing.T) {
		key := generateECKey(t)
		jwk := ecJWK("ec-1", "ES256", "P-256", &key.PublicKey)
		delete(jwk, "alg")
		srv := newJWKSServer(t, jwk)
		cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
		token := signJWT(t,
			map[string]any{"alg": "ES256", "kid": "ec-1"},
			idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
			key)
		if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err != nil {
			t.Fatalf("VerifyIDToken() error = %v", err)
		}
	})
}

func TestVerifyIDTokenRejectsAlgMismatchedJWK(t *testing.T) {
	key := generateRSAKey(t)
	// JWK 声明 alg 为 RS384，而 token 头部声明 RS256，二者不匹配应被拒绝。
	srv := newJWKSServer(t, rsaJWK("rsa-1", "RS384", &key.PublicKey))
	cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
	token := signJWT(t,
		map[string]any{"alg": "RS256", "kid": "rsa-1"},
		idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
		key)

	if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err == nil {
		t.Fatal("VerifyIDToken() expected error for alg-mismatched JWK, got nil")
	}
}

func TestVerifyIDTokenAcceptsAdditionalAllowlistedAlgs(t *testing.T) {
	rsaKey := generateRSAKey(t)
	for _, alg := range []string{"RS384", "RS512"} {
		t.Run(alg, func(t *testing.T) {
			srv := newJWKSServer(t, rsaJWK("rsa-1", alg, &rsaKey.PublicKey))
			cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
			token := signJWT(t,
				map[string]any{"alg": alg, "kid": "rsa-1"},
				idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
				rsaKey)
			if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err != nil {
				t.Fatalf("VerifyIDToken() error = %v", err)
			}
		})
	}
	ecCases := []struct {
		alg   string
		curve elliptic.Curve
		crv   string
	}{
		{alg: "ES384", curve: elliptic.P384(), crv: "P-384"},
		{alg: "ES512", curve: elliptic.P521(), crv: "P-521"},
	}
	for _, tc := range ecCases {
		t.Run(tc.alg, func(t *testing.T) {
			key := generateECKeyForCurve(t, tc.curve)
			srv := newJWKSServer(t, ecJWK("ec-1", tc.alg, tc.crv, &key.PublicKey))
			cfg, meta := idTokenTestConfig(t, srv, idTokenTestNow)
			token := signJWT(t,
				map[string]any{"alg": tc.alg, "kid": "ec-1"},
				idTokenBaseClaims(cfg.Issuer, cfg.ClientID, "n1", idTokenTestNow),
				key)
			if _, err := oidc.VerifyIDToken(context.Background(), cfg, meta, token, "n1"); err != nil {
				t.Fatalf("VerifyIDToken() error = %v", err)
			}
		})
	}
}
