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

// Package crypto 提供密钥类字段的对称加密，并作为算法提供者（国际/AES 与国密/SM4）的唯一入口。
//
// 提供者由 Configure 的 provider 参数选择：international（默认）使用 AES-256-GCM、
// HKDF-SHA256 与摘要 sha256；gm 使用 SM4-GCM、HKDF-SM3 与摘要 sm3。
// 密文格式：`enc:v2:<key-id>:<base64(nonce||ciphertext)>`（international 写入，key-id 为
// sha256(原始主密钥) 前 8 字节的小写 hex）、`enc:v3:sm4gcm:<key-id>:<base64(nonce||ciphertext)>`
// （gm 写入，key-id 为 sm3(原始主密钥) 前 8 字节的小写 hex）；旧格式
// `enc:v1:<base64(nonce||ciphertext)>` 保持可读。读取按密文自描述的算法选择 AES/SM4，
// 不依赖当前 provider。主密钥经 Configure 注入（进程级唯一）：空串表示禁用加密，此时 Seal
// 原样返回明文、Open 只接受明文；非空主密钥必须为 64 位 hex 或 base64 且解码后 32 字节，
// 否则返回错误。Configure 可同时注入 current 与 previous 两把主密钥：写入只用 current，
// 读取按密文算法的 key-id 命中 current/previous，v1 依次尝试 current/previous。
package crypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strings"
	"sync"

	"github.com/tjfoc/gmsm/sm3"
	"github.com/tjfoc/gmsm/sm4"
)

// CiphertextPrefix 是旧版（v1）密文标识前缀，继续可用于读取存量密文。
const CiphertextPrefix = "enc:v1:"

// CiphertextPrefixV2 是国际模式密文前缀：`enc:v2:<key-id>:<base64(nonce||ciphertext)>`。
const CiphertextPrefixV2 = "enc:v2:"

// CiphertextPrefixV3 是国密模式密文前缀：`enc:v3:<alg>:<key-id>:<base64(nonce||ciphertext)>`。
const CiphertextPrefixV3 = "enc:v3:"

// 加密算法提供者常量。
const (
	// ProviderInternational 表示国际算法：AES-256-GCM / SHA-256 / HMAC-SHA256。
	ProviderInternational = "international"
	// ProviderGM 表示国密算法：SM4-GCM / SM3 / HMAC-SM3。
	ProviderGM = "gm"
)

const (
	keySize    = 32 // 主密钥长度
	sm4KeySize = 16 // SM4 密钥长度
	nonceSize  = 12 // GCM 标准 nonce 长度
	algSM4GCM  = "sm4gcm"
	sm4KeyInfo = "aigate:crypto:sm4-key"
)

// keyEntry 是密钥环中的一把主密钥，包含两种算法的加解密器、原始密钥与分算法指纹。
type keyEntry struct {
	aesAEAD cipher.AEAD
	sm4AEAD cipher.AEAD
	// raw 保留解码后的主密钥，仅供 DeriveKey 派生子密钥；Seal/Open 不读它。
	raw   []byte
	idAES string
	idSM4 string
}

// keyring 是某一时刻生效的密钥环快照。
type keyring struct {
	current  *keyEntry
	previous *keyEntry
	provider string
}

var (
	mu             sync.RWMutex
	currentKey     *keyEntry
	previousKey    *keyEntry
	activeProvider = ProviderInternational
)

// ErrNoMasterKey 表示未配置主密钥，无法派生子密钥。
var ErrNoMasterKey = errors.New("cannot derive key: master key is not configured")

// Configure 设置当前（current）与轮换期旧主密钥（previous）以及加密算法提供者（provider）。
//
// provider 为变参且最多一个：缺省或空串按 international 处理；仅接受
// ProviderInternational 与 ProviderGM，非法值或多于一个参数返回错误。
// current 为空串表示禁用加密（后续 Seal 原样返回），此时 previous 必须也为空；
// previous 可为空。非空密钥必须是 64 位 hex 或 base64 且解码后 32 字节，
// 且 previous 与 current 解码后的字节不得相同。任一校验失败都返回错误，
// 并保持原有密钥环与 provider 不变。
func Configure(current, previous string, provider ...string) error {
	if len(provider) > 1 {
		return errors.New("configure: at most one provider argument is allowed")
	}
	p := ProviderInternational
	if len(provider) == 1 && provider[0] != "" {
		p = provider[0]
	}
	if p != ProviderInternational && p != ProviderGM {
		return fmt.Errorf("invalid crypto provider %q: must be %q or %q", p, ProviderInternational, ProviderGM)
	}
	cur, err := buildKey(current)
	if err != nil {
		return err
	}
	prev, err := buildKey(previous)
	if err != nil {
		return fmt.Errorf("previous master key: %w", err)
	}
	if cur == nil && prev != nil {
		return errors.New("previous master key requires a current master key")
	}
	if cur != nil && prev != nil && bytes.Equal(cur.raw, prev.raw) {
		return errors.New("previous master key must differ from current master key")
	}
	mu.Lock()
	currentKey = cur
	previousKey = prev
	activeProvider = p
	mu.Unlock()
	return nil
}

// Provider 返回当前生效的加密算法提供者；未配置时为 ProviderInternational。
func Provider() string {
	return snapshot().provider
}

// buildKey 解析并构造单把主密钥的两种算法加解密器；空串或空白串返回 (nil, nil)。
func buildKey(masterKey string) (*keyEntry, error) {
	key := strings.TrimSpace(masterKey)
	if key == "" {
		return nil, nil
	}
	raw, err := decodeMasterKey(key)
	if err != nil {
		return nil, err
	}
	aesBlock, err := aes.NewCipher(raw)
	if err != nil {
		return nil, fmt.Errorf("init aes cipher: %w", err)
	}
	aesGCM, err := cipher.NewGCM(aesBlock)
	if err != nil {
		return nil, fmt.Errorf("init aes-gcm: %w", err)
	}
	sm4Key, err := hkdf.Key(sm3.New, raw, nil, sm4KeyInfo, sm4KeySize)
	if err != nil {
		return nil, fmt.Errorf("derive sm4 key: %w", err)
	}
	sm4Block, err := sm4.NewCipher(sm4Key)
	if err != nil {
		return nil, fmt.Errorf("init sm4 cipher: %w", err)
	}
	sm4GCM, err := cipher.NewGCM(sm4Block)
	if err != nil {
		return nil, fmt.Errorf("init sm4-gcm: %w", err)
	}
	return &keyEntry{
		aesAEAD: aesGCM,
		sm4AEAD: sm4GCM,
		raw:     raw,
		idAES:   aesKeyID(raw),
		idSM4:   sm4KeyID(raw),
	}, nil
}

// aesKeyID 计算 AES 密钥指纹：sha256(raw) 前 8 字节的小写 hex（16 字符）。
func aesKeyID(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// sm4KeyID 计算 SM4 密钥指纹：sm3(raw) 前 8 字节的小写 hex（16 字符）。
func sm4KeyID(raw []byte) string {
	h := sm3.New()
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// idForAlg 返回密钥在指定密文算法（"" 表示 AES，sm4gcm 表示 SM4）下的指纹。
func (k *keyEntry) idForAlg(alg string) string {
	if alg == algSM4GCM {
		return k.idSM4
	}
	return k.idAES
}

// idForProvider 返回密钥在当前 provider 对应算法下的指纹。
func (k *keyEntry) idForProvider(provider string) string {
	if provider == ProviderGM {
		return k.idSM4
	}
	return k.idAES
}

// snapshot 返回当前生效的密钥环快照。
func snapshot() keyring {
	mu.RLock()
	defer mu.RUnlock()
	return keyring{current: currentKey, previous: previousKey, provider: activeProvider}
}

// NewHash 返回当前 provider 对应的摘要哈希：international 为 SHA-256，gm 为 SM3。
func NewHash() hash.Hash {
	if snapshot().provider == ProviderGM {
		return sm3.New()
	}
	return sha256.New()
}

// NewHMAC 返回使用当前 provider 摘要的 HMAC：international 为 HMAC-SHA256，gm 为 HMAC-SM3。
func NewHMAC(key []byte) hash.Hash {
	return hmac.New(NewHash, key)
}

// DigestName 返回当前 provider 的摘要名称（sha256 或 sm3），用作签名前缀。
func DigestName() string {
	if snapshot().provider == ProviderGM {
		return "sm3"
	}
	return "sha256"
}

// DeriveKey 按当前 provider 的 HKDF 摘要（international=SHA-256，gm=SM3）从主密钥派生 32 字节子密钥。
//
// purpose 是用途标签（不同用途必须用不同标签，派生结果互不相关）。
// 未配置主密钥时返回 ErrNoMasterKey——调用方据此禁用依赖子密钥的能力，
// 而不是退化成裸哈希。
func DeriveKey(purpose string) ([]byte, error) {
	kr := snapshot()
	current := kr.current
	if current == nil {
		return nil, ErrNoMasterKey
	}
	if strings.TrimSpace(purpose) == "" {
		return nil, errors.New("cannot derive key: purpose is empty")
	}
	var newHash func() hash.Hash = sha256.New
	if kr.provider == ProviderGM {
		newHash = sm3.New
	}
	out, err := hkdf.Key(newHash, current.raw, nil, purpose, keySize)
	if err != nil {
		return nil, fmt.Errorf("derive key for %q: %w", purpose, err)
	}
	return out, nil
}

// Enabled 报告是否已配置主密钥：true 表示 Seal 产出密文且 Open 可解密密文。
func Enabled() bool {
	return snapshot().current != nil
}

// KeyID 返回当前主密钥在当前 provider 对应算法下的指纹；未配置时为 ""。
func KeyID() string {
	kr := snapshot()
	if kr.current == nil {
		return ""
	}
	return kr.current.idForProvider(kr.provider)
}

// PreviousKeyID 返回轮换期旧主密钥在当前 provider 对应算法下的指纹；未配置时为 ""。
func PreviousKeyID() string {
	kr := snapshot()
	if kr.previous == nil {
		return ""
	}
	return kr.previous.idForProvider(kr.provider)
}

// IsSealed 判断字符串是否为密文（以 enc:v1:、enc:v2: 或 enc:v3: 开头），其余按明文处理。
func IsSealed(s string) bool {
	return strings.HasPrefix(s, CiphertextPrefix) || strings.HasPrefix(s, CiphertextPrefixV2) || strings.HasPrefix(s, CiphertextPrefixV3)
}

// IsLegacyCiphertext 判断字符串是否为旧版 v1 密文（以 enc:v1: 开头）。
func IsLegacyCiphertext(s string) bool {
	return strings.HasPrefix(s, CiphertextPrefix)
}

// CiphertextKeyID 返回 v2/v3 密文的 key-id；非 v2/v3 或结构不完整时返回 ""。
func CiphertextKeyID(s string) string {
	if id, _, ok := parseV2(s); ok {
		return id
	}
	if _, id, _, ok := parseV3(s); ok {
		return id
	}
	return ""
}

// Seal 加密明文：未配置主密钥时原样返回；否则按当前 provider 只用 current 密钥输出
// international `enc:v2:<key-id>:<base64(nonce||ciphertext)>` 或
// gm `enc:v3:sm4gcm:<key-id>:<base64(nonce||ciphertext)>`。
// 每次加密使用随机 nonce，同一明文两次加密的密文不同。
func Seal(plain string) (string, error) {
	kr := snapshot()
	if kr.current == nil {
		return plain, nil
	}
	return sealWith(kr.current, kr.provider, plain)
}

// sealWith 用指定密钥与 provider 封装明文。
func sealWith(k *keyEntry, provider, plain string) (string, error) {
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	if provider == ProviderGM {
		payload := base64.StdEncoding.EncodeToString(k.sm4AEAD.Seal(nonce, nonce, []byte(plain), nil))
		return CiphertextPrefixV3 + algSM4GCM + ":" + k.idSM4 + ":" + payload, nil
	}
	payload := base64.StdEncoding.EncodeToString(k.aesAEAD.Seal(nonce, nonce, []byte(plain), nil))
	return CiphertextPrefixV2 + k.idAES + ":" + payload, nil
}

// Open 解密：非密文视为明文直接返回；读取按密文自描述算法（v1/v2=AES，v3:sm4gcm=SM4）
// 匹配 current/previous 的对应算法指纹，不依赖当前 provider；未配置主密钥时遇到密文、
// 未知算法、未知 key-id、密文损坏或密钥不匹配时返回错误（绝不把密文当明文返回）。
func Open(stored string) (string, error) {
	if !IsSealed(stored) {
		return stored, nil
	}
	kr := snapshot()
	if kr.current == nil && kr.previous == nil {
		return "", errors.New("cannot decrypt sealed value: master key is not configured")
	}
	return openWith(kr, stored)
}

// openWith 用给定密钥环快照解密已封存的值；调用方需保证 IsSealed(stored)。
func openWith(kr keyring, stored string) (string, error) {
	if IsLegacyCiphertext(stored) {
		payload := strings.TrimPrefix(stored, CiphertextPrefix)
		var lastErr error
		for _, candidate := range []*keyEntry{kr.current, kr.previous} {
			if candidate == nil {
				continue
			}
			plain, err := decryptWith(candidate.aesAEAD, payload)
			if err == nil {
				return plain, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			return "", errors.New("cannot decrypt sealed value: master key is not configured")
		}
		return "", lastErr
	}
	if strings.HasPrefix(stored, CiphertextPrefixV3) {
		alg, id, payload, ok := parseV3(stored)
		if !ok {
			return "", errors.New("sealed value is malformed: missing algorithm, key id or payload separator")
		}
		if alg != algSM4GCM {
			return "", fmt.Errorf("cannot decrypt sealed value: unsupported algorithm %q", alg)
		}
		key := lookupKey(kr, alg, id)
		if key == nil {
			return "", fmt.Errorf("cannot decrypt sealed value: unknown key id %q", id)
		}
		return decryptWith(key.sm4AEAD, payload)
	}
	id, payload, ok := parseV2(stored)
	if !ok {
		return "", errors.New("sealed value is malformed: missing key id or payload separator")
	}
	key := lookupKey(kr, "", id)
	if key == nil {
		return "", fmt.Errorf("cannot decrypt sealed value: unknown key id %q", id)
	}
	return decryptWith(key.aesAEAD, payload)
}

// lookupKey 按密文算法与 key-id 在 current/previous 中查找匹配密钥。
func lookupKey(kr keyring, alg, id string) *keyEntry {
	if kr.current != nil && kr.current.idForAlg(alg) == id {
		return kr.current
	}
	if kr.previous != nil && kr.previous.idForAlg(alg) == id {
		return kr.previous
	}
	return nil
}

// decryptWith 用指定 AEAD 解开 payload（base64(nonce||ciphertext)）。
func decryptWith(aead cipher.AEAD, payload string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("decode sealed value: %w", err)
	}
	if len(raw) < nonceSize {
		return "", errors.New("sealed value is corrupted: payload shorter than nonce")
	}
	plain, err := aead.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt sealed value: %w", err)
	}
	return string(plain), nil
}

// parseV2 把 v2 密文拆成 key-id 与 payload；非 v2 或缺少分隔符时返回 ok=false。
func parseV2(stored string) (id, payload string, ok bool) {
	rest, ok := strings.CutPrefix(stored, CiphertextPrefixV2)
	if !ok {
		return "", "", false
	}
	id, payload, ok = strings.Cut(rest, ":")
	if !ok || id == "" {
		return "", "", false
	}
	return id, payload, true
}

// parseV3 把 v3 密文拆成算法、key-id 与 payload；非 v3 或缺少段时返回 ok=false。
func parseV3(stored string) (alg, id, payload string, ok bool) {
	rest, ok := strings.CutPrefix(stored, CiphertextPrefixV3)
	if !ok {
		return "", "", "", false
	}
	alg, rest, ok = strings.Cut(rest, ":")
	if !ok || alg == "" {
		return "", "", "", false
	}
	id, payload, ok = strings.Cut(rest, ":")
	if !ok || id == "" {
		return "", "", "", false
	}
	return alg, id, payload, true
}

// Reencrypt 把旧密文（v1/v2 或 previous 密钥的密文，以及算法与当前 provider 不一致的密文）
// 重加密为当前 provider 与 current 密钥的目标密文（international=v2，gm=v3:sm4gcm）。
//
// 未启用加密时返回 ErrNoMasterKey；明文、空串与已是当前 provider 目标格式且
// key-id 等于当前密钥对应算法指纹的密文返回 ("", false, nil)；其余已封存值
// 解密后重新封装，返回 (新密文, true, nil)；无法解密、未知算法或未知 key-id 时返回错误。
func Reencrypt(stored string) (sealed string, changed bool, err error) {
	kr := snapshot()
	if kr.current == nil {
		return "", false, ErrNoMasterKey
	}
	if !IsSealed(stored) {
		return "", false, nil
	}
	if isTargetCiphertext(kr, stored) {
		return "", false, nil
	}
	plain, err := openWith(kr, stored)
	if err != nil {
		return "", false, err
	}
	sealed, err = sealWith(kr.current, kr.provider, plain)
	if err != nil {
		return "", false, err
	}
	return sealed, true, nil
}

// IsTargetCiphertext 判断 stored 是否已是当前 provider 与 current 密钥的目标密文：
// international 要求结构合法的 v2 且 key-id 等于当前 AES 指纹；gm 要求结构合法且算法为
// sm4gcm 的 v3 且 key-id 等于当前 SM4 指纹。未知算法、畸形密文、旧 v1 与未配置主密钥均返回 false。
func IsTargetCiphertext(stored string) bool {
	kr := snapshot()
	if kr.current == nil {
		return false
	}
	return isTargetCiphertext(kr, stored)
}

// isTargetCiphertext 判断密文是否已是当前 provider 与 current 密钥的目标密文。
func isTargetCiphertext(kr keyring, stored string) bool {
	if kr.provider == ProviderGM {
		alg, id, _, ok := parseV3(stored)
		return ok && alg == algSM4GCM && id == kr.current.idSM4
	}
	if IsLegacyCiphertext(stored) {
		return false
	}
	id, _, ok := parseV2(stored)
	return ok && id == kr.current.idAES
}

// decodeMasterKey 解析主密钥：优先按 64 位 hex，其次按 base64（标准/URL，含无填充）变体。
func decodeMasterKey(key string) ([]byte, error) {
	if len(key) == hex.EncodedLen(keySize) {
		if raw, err := hex.DecodeString(key); err == nil {
			return raw, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		raw, err := enc.DecodeString(key)
		if err != nil {
			continue
		}
		if len(raw) != keySize {
			return nil, fmt.Errorf("invalid master key: decoded length %d, want %d bytes", len(raw), keySize)
		}
		return raw, nil
	}
	return nil, errors.New("invalid master key: must be 64 hex characters or base64-encoded 32 bytes")
}
