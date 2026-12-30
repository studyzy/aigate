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
	"fmt"
	"net"
	"regexp"
	"strings"
)

// 代理主机规则的动作取值。
const (
	// ProxyActionInspect 表示终结 TLS 并做内容级审计与护栏。
	ProxyActionInspect = "inspect"
	// ProxyActionTunnel 表示仅做 TCP 盲转发。
	ProxyActionTunnel = "tunnel"
)

const (
	// maxProxyHostRules 是主机规则数组的上限。
	maxProxyHostRules = 256
	// maxProxyHostLen 是合法 DNS 域名的最大长度。
	maxProxyHostLen = 253
)

// proxyHostLabelRE 校验单个 DNS label：首尾为字母或数字，中间可含连字符，总长 1-63。
var proxyHostLabelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ProxyHostRule 是一条代理主机规则：host 决定命中，action 决定处理方式。
type ProxyHostRule struct {
	Host   string `json:"host"`
	Action string `json:"action"`
}

// ProxyConfig 是管理面读写代理配置的对外结构。
type ProxyConfig struct {
	ProxyEnabled bool            `json:"proxy_enabled"`
	Hosts        []ProxyHostRule `json:"hosts"`
}

// NormalizeProxyHosts 归一化并校验主机规则：host 去首尾空白并转小写，
// 拒绝非 DNS 域名、非法 action、重复 host 与超过 256 条的输入；输入为空时返回非 nil 空切片。
func NormalizeProxyHosts(in []ProxyHostRule) ([]ProxyHostRule, error) {
	if len(in) > maxProxyHostRules {
		return nil, fmt.Errorf("proxy hosts: at most %d rules are allowed, got %d", maxProxyHostRules, len(in))
	}
	out := make([]ProxyHostRule, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, rule := range in {
		host, err := normalizeProxyHost(rule.Host)
		if err != nil {
			return nil, err
		}
		if rule.Action != ProxyActionInspect && rule.Action != ProxyActionTunnel {
			return nil, fmt.Errorf("invalid proxy action %q for host %q: must be %q or %q", rule.Action, host, ProxyActionInspect, ProxyActionTunnel)
		}
		if _, dup := seen[host]; dup {
			return nil, fmt.Errorf("duplicate proxy host %q", host)
		}
		seen[host] = struct{}{}
		out = append(out, ProxyHostRule{Host: host, Action: rule.Action})
	}
	return out, nil
}

// normalizeProxyHost 校验并归一化单条 host：必须是合法 DNS 域名，不接受协议、端口、
// 通配符、userinfo 与 IP 字面量。
func normalizeProxyHost(raw string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(raw))
	if host == "" {
		return "", fmt.Errorf("invalid proxy host: must not be empty")
	}
	if strings.ContainsAny(host, "/:@*") {
		return "", fmt.Errorf("invalid proxy host %q: must be a DNS domain name without scheme, port, wildcard or userinfo", host)
	}
	if len(host) > maxProxyHostLen {
		return "", fmt.Errorf("invalid proxy host %q: length %d exceeds %d", host, len(host), maxProxyHostLen)
	}
	if net.ParseIP(host) != nil {
		return "", fmt.Errorf("invalid proxy host %q: IP literals are not allowed", host)
	}
	for _, label := range strings.Split(host, ".") {
		if !proxyHostLabelRE.MatchString(label) {
			return "", fmt.Errorf("invalid proxy host %q: label %q is not a valid DNS label", host, label)
		}
	}
	return host, nil
}

// DecodeProxyHosts 解码并归一化 Setting.ProxyHosts 中的 JSON 文本；
// 空或纯空白返回非 nil 空切片。
func DecodeProxyHosts(raw string) ([]ProxyHostRule, error) {
	if strings.TrimSpace(raw) == "" {
		return []ProxyHostRule{}, nil
	}
	var rules []ProxyHostRule
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return nil, fmt.Errorf("decode proxy hosts: %w", err)
	}
	return NormalizeProxyHosts(rules)
}
