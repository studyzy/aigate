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

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// yamlLeaf 描述 YAML 总配置里的一个配置项：嵌套路径（点号连接）、对应的配置键（flag 名）与原始值类型。
// kind 取值：int / bool / duration / string / object（object 表示 YAML 嵌套映射，
// flattenYAMLNode 校验为映射后序列化为压缩 JSON 字符串写入 out，对应 Config 字段仍为 string）。
type yamlLeaf struct {
	path string
	key  string
	kind string
}

// yamlLeaves 是 YAML 路径到配置键的唯一事实源：顺序即文档主题顺序
// （server、database、logging、limits、retention、security、integrations、cluster、mcp、oidc、email）。
// 说明：cluster 节在文档中对应 Redis、指标与告警，位于 integrations 与 mcp 之间；
// server 子键含 public-base-url。
// 严格校验与扁平化都只遍历这张表；新增配置项必须在此登记，由 yaml_schema_internal_test.go 守护覆盖率。
var yamlLeaves = []yamlLeaf{
	// server
	{"server.addr", "addr", "string"},
	{"server.proxy-addr", "proxy-addr", "string"},
	{"server.debug-addr", "debug-addr", "string"},
	{"server.timezone", "timezone", "string"},
	{"server.dev", "dev", "bool"},
	{"server.public-base-url", "public-base-url", "string"},
	// database
	{"database.type", "db-type", "string"},
	{"database.dsn", "db-dsn", "string"},
	// logging
	{"logging.level", "log-level", "string"},
	{"logging.format", "log-format", "string"},
	{"logging.file", "log-file", "string"},
	{"logging.console", "log-console", "bool"},
	{"logging.add-source", "log-add-source", "bool"},
	{"logging.max-size-mb", "log-max-size-mb", "int"},
	{"logging.max-backups", "log-max-backups", "int"},
	{"logging.max-age-days", "log-max-age-days", "int"},
	{"logging.slow-sql-threshold-ms", "log-slow-sql-threshold-ms", "int"},
	// limits
	{"limits.max-request-body-mb", "max-request-body-mb", "int"},
	{"limits.usage-buffer", "usage-buffer", "int"},
	{"limits.webhook-buffer", "webhook-buffer", "int"},
	{"limits.quota-exceeded-status", "quota-exceeded-status", "int"},
	{"limits.quota-fail-open", "quota-fail-open", "bool"},
	{"limits.allow-response-storage", "allow-response-storage", "bool"},
	{"limits.response-background-timeout", "response-background-timeout", "duration"},
	{"limits.upstream-max-idle-conns-per-host", "upstream-max-idle-conns-per-host", "int"},
	{"limits.upstream-http2", "upstream-http2", "bool"},
	// retention
	{"retention.webhook-delivery-days", "webhook-delivery-retention-days", "int"},
	{"retention.response-days", "response-retention-days", "int"},
	{"retention.mcp-call-days", "mcp-call-retention-days", "int"},
	{"retention.agent-call-days", "agent-call-retention-days", "int"},
	{"retention.guardrail-run-days", "guardrail-run-retention-days", "int"},
	{"retention.notification-days", "notification-retention-days", "int"},
	// security
	{"security.init-admin-token", "init-admin-token", "string"},
	{"security.allow-private-upstreams", "allow-private-upstreams", "bool"},
	{"security.crypto.provider", "crypto-provider", "string"},
	{"security.crypto.master-key", "master-key", "string"},
	{"security.crypto.previous-master-key", "previous-master-key", "string"},
	{"security.crypto.migrate", "migrate-encrypt", "bool"},
	// integrations
	{"integrations.request-log.type", "request-log", "string"},
	{"integrations.request-log.config", "request-log-config", "object"},
	{"integrations.callback.type", "callback", "string"},
	{"integrations.callback.config", "callback-config", "object"},
	{"integrations.memory.type", "memory", "string"},
	{"integrations.memory.config", "memory-config", "object"},
	// cluster
	{"cluster.redis-url", "redis-url", "string"},
	{"cluster.metrics-public", "metrics-public", "bool"},
	{"cluster.alerts.config", "alert-config", "object"},
	// mcp
	{"mcp.openapi-manifest", "mcp-openapi-manifest", "string"},
	{"mcp.openapi-spec-root", "mcp-openapi-spec-root", "string"},
	// oidc
	{"oidc.enabled", "oidc-enabled", "bool"},
	{"oidc.issuer-url", "oidc-issuer-url", "string"},
	{"oidc.client-id", "oidc-client-id", "string"},
	{"oidc.client-secret", "oidc-client-secret", "string"},
	{"oidc.display-name", "oidc-display-name", "string"},
	// email
	{"email.host", "smtp-host", "string"},
	{"email.port", "smtp-port", "int"},
	{"email.username", "smtp-username", "string"},
	{"email.password", "smtp-password", "string"},
	{"email.from", "smtp-from", "string"},
	{"email.security", "smtp-security", "string"},
}

// yamlSchema 由叶子表派生出的查找结构：
// leafByPath 定位叶子；sections 是叶子的所有真前缀路径（叶子与节互斥）；
// pathByKey 把配置键映射回新路径，用于旧扁平键的迁移提示。
type yamlSchema struct {
	leaves     []yamlLeaf
	leafByPath map[string]yamlLeaf
	sections   map[string]bool
	pathByKey  map[string]string
}

// newYAMLSchema 遍历叶子表构建查找结构；节由叶子路径的真前缀派生（如 security.crypto、integrations.request-log、cluster.alerts）。
func newYAMLSchema(leaves []yamlLeaf) yamlSchema {
	schema := yamlSchema{
		leaves:     leaves,
		leafByPath: make(map[string]yamlLeaf, len(leaves)),
		sections:   make(map[string]bool),
		pathByKey:  make(map[string]string, len(leaves)),
	}
	for _, leaf := range leaves {
		schema.leafByPath[leaf.path] = leaf
		schema.pathByKey[leaf.key] = leaf.path
		parts := strings.Split(leaf.path, ".")
		for i := 1; i < len(parts); i++ {
			schema.sections[strings.Join(parts[:i], ".")] = true
		}
	}
	return schema
}

// defaultYAMLSchema 是默认配置映射表（启动时一次构建）。
var defaultYAMLSchema = newYAMLSchema(yamlLeaves)

// flattenYAMLConfig 读取并严格校验 YAML 总配置，把嵌套结构扁平化为 map[flagKey]any：
// 只允许映射表中的叶子与节；未知键、旧扁平键、null、类型不符、节写成非映射与语法错误一律拒绝，
// 错误统一以 load config <path>: 前缀呈现，多个键出错时按键字典序稳定输出第一个。
func flattenYAMLConfig(filePath string) (map[string]any, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("load config %s: %w", filePath, err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("load config %s: %w", filePath, err)
	}
	out := map[string]any{}
	if err := flattenYAMLNode(defaultYAMLSchema, "", root, out); err != nil {
		return nil, fmt.Errorf("load config %s: %w", filePath, err)
	}
	return out, nil
}

// flattenYAMLNode 递归遍历一层 YAML 映射（prefix 为当前点号路径前缀，根层为空）：
// 键先排序再遍历，保证多个错误时输出稳定；叶子严格按声明类型校验后写入 out（键为 flag 名），
// 节要求是映射（空映射合法）并继续递归，未知路径按是否命中旧配置键给出迁移提示。
func flattenYAMLNode(schema yamlSchema, prefix string, node map[string]any, out map[string]any) error {
	keys := make([]string, 0, len(node))
	for key := range node {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		full := key
		if prefix != "" {
			full = prefix + "." + key
		}
		value := node[key]
		if leaf, ok := schema.leafByPath[full]; ok {
			if value == nil {
				return fmt.Errorf("config key %q must not be null", full)
			}
			if leaf.kind == "object" {
				encoded, err := encodeObjectLeaf(value)
				if err != nil {
					return fmt.Errorf("config key %q %s", full, err.Error())
				}
				out[leaf.key] = encoded
				continue
			}
			if err := validateYAMLValue(leaf.kind, value); err != nil {
				return fmt.Errorf("config key %q %s", full, err)
			}
			out[leaf.key] = value
			continue
		}
		if schema.sections[full] {
			if value == nil {
				return fmt.Errorf("config key %q must not be null", full)
			}
			child, ok := value.(map[string]any)
			if !ok {
				return fmt.Errorf("config key %q must be a mapping", full)
			}
			if err := flattenYAMLNode(schema, full, child, out); err != nil {
				return err
			}
			continue
		}
		if newPath, ok := schema.pathByKey[key]; ok {
			return fmt.Errorf("unknown config key %q: old flat key is no longer supported; use %q", full, newPath)
		}
		return fmt.Errorf("unknown config key %q", full)
	}
	return nil
}

// encodeObjectLeaf 把 object 叶子的 YAML 值（必须是映射）序列化为压缩 JSON 对象字符串：
// 非字符串键嵌套映射（yaml.v3 解码为 map[any]any）拒绝为 mapping keys must be strings；
// 其它非映射类型拒绝为 must be a mapping；不可 JSON 化值（如 NaN/Inf）拒绝为 cannot be encoded as JSON。
// 错误只描述位置与原因，不回显任何具体值。
func encodeObjectLeaf(value any) (string, error) {
	switch v := value.(type) {
	case map[any]any:
		return "", errors.New("mapping keys must be strings")
	case map[string]any:
		if err := validateObjectKeys(v); err != nil {
			return "", err
		}
		encoded, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("cannot be encoded as JSON: %w", err)
		}
		return string(encoded), nil
	default:
		return "", errors.New("must be a mapping")
	}
}

// validateObjectKeys 递归校验映射与列表内的嵌套映射键必须全部为字符串：
// map[any]any（含非字符串键的嵌套映射）→ mapping keys must be strings；map[string]any / []any 递归；其它 → nil。
func validateObjectKeys(v any) error {
	switch x := v.(type) {
	case map[any]any:
		return errors.New("mapping keys must be strings")
	case map[string]any:
		for _, value := range x {
			if err := validateObjectKeys(value); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range x {
			if err := validateObjectKeys(item); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateYAMLValue 按 flag 的原始类型校验 YAML 顶层值：
// duration 必须是 YAML string 且 time.ParseDuration 成功；int 必须是 YAML 整数；
// bool 必须是 YAML bool；string 必须是 YAML string（拒绝 map/list/bool/int/float）。
func validateYAMLValue(kind string, value any) error {
	switch kind {
	case "int":
		if !isYAMLInt(value) {
			return errors.New("must be an integer")
		}
	case "bool":
		if _, ok := value.(bool); !ok {
			return errors.New("must be a boolean")
		}
	case "duration":
		s, ok := value.(string)
		if !ok {
			return errors.New("must be a duration string")
		}
		if _, err := time.ParseDuration(s); err != nil {
			return fmt.Errorf("must be a valid duration: %w", err)
		}
	default:
		if _, ok := value.(string); !ok {
			return errors.New("must be a string")
		}
	}
	return nil
}

// isYAMLInt 判断 YAML 原始值是否为可放入 int 的整数（yaml/v3 按范围给出 int/int64/uint64）。
func isYAMLInt(value any) bool {
	maxInt := int64(^uint(0) >> 1)
	minInt := -maxInt - 1
	switch v := value.(type) {
	case int:
		return true
	case int64:
		return v >= minInt && v <= maxInt
	case uint64:
		return v <= uint64(maxInt)
	default:
		return false
	}
}
