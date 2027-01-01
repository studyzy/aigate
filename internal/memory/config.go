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

// Package memory 提供 TencentDB Agent Memory Core 的配置解析、HTTP 客户端与身份映射类型。
// 边界：memory 通过 internal/provider 的出站 SSRF 保护访问 Core，不 import internal/proxy
// 与 internal/admin；凭据经 TokenFunc 每次请求实时解析，绑定关系由调用方通过 Store 接口传入。
package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
)

// 配置缺省值与上下界（与设计文档「配置与装配」一致）。
const (
	defaultServiceID       = "aigate"
	defaultTimeoutMS       = 800
	defaultCharBudget      = 6000
	defaultCacheTTLSeconds = 300
	minTimeoutMS           = 1
	maxTimeoutMS           = 30000
	minCharBudget          = 1
	maxCharBudget          = 64000
	minCacheTTLSeconds     = 0
	maxCacheTTLSeconds     = 86400
	defaultMetaTimeoutMS   = 5000
	minMetaTimeoutMS       = 500
	maxMetaTimeoutMS       = 30000
	serviceIDMaxLen        = 32
)

// Config 是 TencentDB Agent Memory Core 的接入配置。
// 只能通过 ParseConfig 从 JSON 严格解析得到（缺省值已归一化）；字段含义见设计文档。
type Config struct {
	Endpoint        string
	CredentialID    uint
	ServiceID       string
	TimeoutMS       int
	CharBudget      int
	CacheTTLSeconds int
	Inject          bool
	Extract         bool
	// AdminUserKeyCredentialID 是开通用户 user_key 所用管理员 user_key 的凭据 ID。
	AdminUserKeyCredentialID uint
	// AutoProvision 控制是否为下游用户自动开通 user_key；显式开启时必须配置管理员凭据。
	AutoProvision bool
	// InternalAPIKeyIDs 是网关内部管理调用关联的 API Key ID 列表（元素必须 > 0）。
	InternalAPIKeyIDs []uint
	// MetaTimeoutMS 是元数据（用户/团队/agent/user_key 管理）请求的单次超时毫秒数。
	MetaTimeoutMS int
}

// rawConfig 是 ParseConfig 的 JSON 解码中间结构：指针字段用于区分「未写」与显式零值/ false。
type rawConfig struct {
	Endpoint                 string `json:"endpoint"`
	CredentialID             uint   `json:"credential_id"`
	ServiceID                string `json:"service_id"`
	TimeoutMS                *int   `json:"timeout_ms"`
	CharBudget               *int   `json:"char_budget"`
	CacheTTLSeconds          *int   `json:"cache_ttl_seconds"`
	Inject                   *bool  `json:"inject"`
	Extract                  *bool  `json:"extract"`
	AdminUserKeyCredentialID uint   `json:"admin_user_key_credential_id"`
	AutoProvision            *bool  `json:"auto_provision"`
	InternalAPIKeyIDs        []uint `json:"internal_api_key_ids"`
	MetaTimeoutMS            *int   `json:"meta_timeout_ms"`
}

// ParseConfig 严格解析 Core 配置 JSON：拒绝未知字段、尾随内容与非法取值，
// 未写的字段归一化为缺省值；配置非法时返回英文错误，由启动期直接拒绝加载。
func ParseConfig(raw json.RawMessage) (Config, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return Config{}, errors.New("memory config must not be empty")
	}
	if trimmed[0] != '{' {
		return Config{}, errors.New("memory config must be a JSON object")
	}
	var rc rawConfig
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rc); err != nil {
		return Config{}, fmt.Errorf("invalid memory config: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("invalid memory config: trailing data")
	}
	cfg := Config{
		Endpoint:        rc.Endpoint,
		CredentialID:    rc.CredentialID,
		ServiceID:       rc.ServiceID,
		TimeoutMS:       defaultTimeoutMS,
		CharBudget:      defaultCharBudget,
		CacheTTLSeconds: defaultCacheTTLSeconds,
		Inject:          true,
		Extract:         true,
		AutoProvision:   rc.AdminUserKeyCredentialID != 0,
		MetaTimeoutMS:   defaultMetaTimeoutMS,
	}
	if rc.AutoProvision != nil {
		cfg.AutoProvision = *rc.AutoProvision
	}
	if cfg.AutoProvision && rc.AdminUserKeyCredentialID == 0 {
		return Config{}, errors.New("memory admin_user_key_credential_id is required when auto_provision is enabled")
	}
	cfg.AdminUserKeyCredentialID = rc.AdminUserKeyCredentialID
	for _, id := range rc.InternalAPIKeyIDs {
		if id == 0 {
			return Config{}, errors.New("memory internal_api_key_ids elements must be greater than 0")
		}
	}
	if len(rc.InternalAPIKeyIDs) > 0 {
		cfg.InternalAPIKeyIDs = append([]uint(nil), rc.InternalAPIKeyIDs...)
	}
	if rc.MetaTimeoutMS != nil {
		if *rc.MetaTimeoutMS < minMetaTimeoutMS || *rc.MetaTimeoutMS > maxMetaTimeoutMS {
			return Config{}, fmt.Errorf("memory meta_timeout_ms %d must be between %d and %d", *rc.MetaTimeoutMS, minMetaTimeoutMS, maxMetaTimeoutMS)
		}
		cfg.MetaTimeoutMS = *rc.MetaTimeoutMS
	}
	if cfg.ServiceID == "" {
		cfg.ServiceID = defaultServiceID
	}
	if err := validateServiceID(cfg.ServiceID); err != nil {
		return Config{}, err
	}
	if rc.TimeoutMS != nil {
		if *rc.TimeoutMS < minTimeoutMS || *rc.TimeoutMS > maxTimeoutMS {
			return Config{}, fmt.Errorf("memory timeout_ms %d must be between %d and %d", *rc.TimeoutMS, minTimeoutMS, maxTimeoutMS)
		}
		cfg.TimeoutMS = *rc.TimeoutMS
	}
	if rc.CharBudget != nil {
		if *rc.CharBudget < minCharBudget || *rc.CharBudget > maxCharBudget {
			return Config{}, fmt.Errorf("memory char_budget %d must be between %d and %d", *rc.CharBudget, minCharBudget, maxCharBudget)
		}
		cfg.CharBudget = *rc.CharBudget
	}
	if rc.CacheTTLSeconds != nil {
		if *rc.CacheTTLSeconds < minCacheTTLSeconds || *rc.CacheTTLSeconds > maxCacheTTLSeconds {
			return Config{}, fmt.Errorf("memory cache_ttl_seconds %d must be between %d and %d", *rc.CacheTTLSeconds, minCacheTTLSeconds, maxCacheTTLSeconds)
		}
		cfg.CacheTTLSeconds = *rc.CacheTTLSeconds
	}
	if rc.Inject != nil {
		cfg.Inject = *rc.Inject
	}
	if rc.Extract != nil {
		cfg.Extract = *rc.Extract
	}
	if err := validateEndpoint(cfg.Endpoint); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// validateServiceID 校验 service_id：^[A-Za-z0-9_-]{1,32}$（同时作为 x-tdai-service-id 与 space_id）。
func validateServiceID(serviceID string) error {
	if serviceID == "" || len(serviceID) > serviceIDMaxLen {
		return fmt.Errorf("memory service_id %q must be 1-%d chars of [A-Za-z0-9_-]", serviceID, serviceIDMaxLen)
	}
	for _, r := range serviceID {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
		default:
			return fmt.Errorf("memory service_id %q must be 1-%d chars of [A-Za-z0-9_-]", serviceID, serviceIDMaxLen)
		}
	}
	return nil
}

// validateEndpoint 校验 endpoint：空串表示未配置（由 -memory=core 时的启动校验拒绝）；
// 非空时只接受绝对 http(s) 根地址 scheme://host[:port][/]，拒绝 userinfo/path/query/fragment。
func validateEndpoint(endpoint string) error {
	if endpoint == "" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("memory endpoint %q is invalid: %v", endpoint, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return fmt.Errorf("memory endpoint %q must be an absolute http(s) URL", endpoint)
	}
	if u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("memory endpoint %q must include a host", endpoint)
	}
	if u.User != nil {
		return fmt.Errorf("memory endpoint %q must not include userinfo", endpoint)
	}
	if (u.Path != "" && u.Path != "/") || (u.RawPath != "" && u.RawPath != "/") {
		return fmt.Errorf("memory endpoint %q must not include a path", endpoint)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return fmt.Errorf("memory endpoint %q must not include a query", endpoint)
	}
	if u.Fragment != "" || strings.Contains(endpoint, "#") {
		return fmt.Errorf("memory endpoint %q must not include a fragment", endpoint)
	}
	return nil
}
