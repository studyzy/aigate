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
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// writeSchemaYAML 把临时 YAML 内容写入独立临时目录，返回文件路径。
func writeSchemaYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aigate.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	return path
}

// TestYAMLSchemaBuild：叶子表 60 项、路径与配置键唯一、节由真前缀派生且与叶子互斥。
func TestYAMLSchemaBuild(t *testing.T) {
	if got := len(yamlLeaves); got != 60 {
		t.Fatalf("len(yamlLeaves) = %d, want 60", got)
	}
	schema := defaultYAMLSchema
	if got := len(schema.leaves); got != 60 {
		t.Fatalf("len(schema.leaves) = %d, want 60", got)
	}
	if got := len(schema.leafByPath); got != 60 {
		t.Fatalf("len(schema.leafByPath) = %d, want 60", got)
	}
	if got := len(schema.pathByKey); got != 60 {
		t.Fatalf("len(schema.pathByKey) = %d, want 60", got)
	}
	for _, leaf := range yamlLeaves {
		if schema.sections[leaf.path] {
			t.Errorf("leaf path %q must not also be a section", leaf.path)
		}
		if got, ok := schema.leafByPath[leaf.path]; !ok || got != leaf {
			t.Errorf("leafByPath[%q] = %+v (ok=%v), want %+v", leaf.path, got, ok, leaf)
		}
		if got := schema.pathByKey[leaf.key]; got != leaf.path {
			t.Errorf("pathByKey[%q] = %q, want %q", leaf.key, got, leaf.path)
		}
	}
	for _, section := range []string{"server", "security.crypto", "integrations.request-log", "cluster.alerts", "oidc", "email"} {
		if !schema.sections[section] {
			t.Errorf("sections[%q] = false, want true", section)
		}
	}
	if schema.sections["security.crypto.provider"] {
		t.Error("sections[\"security.crypto.provider\"] = true, want false")
	}
	if got := schema.pathByKey["db-type"]; got != "database.type" {
		t.Errorf("pathByKey[\"db-type\"] = %q, want %q", got, "database.type")
	}
	if got := schema.pathByKey["db-dsn"]; got != "database.dsn" {
		t.Errorf("pathByKey[\"db-dsn\"] = %q, want %q", got, "database.dsn")
	}
	if got := schema.pathByKey["oidc-enabled"]; got != "oidc.enabled" {
		t.Errorf("pathByKey[\"oidc-enabled\"] = %q, want %q", got, "oidc.enabled")
	}
	if got := schema.pathByKey["smtp-host"]; got != "email.host" {
		t.Errorf("pathByKey[\"smtp-host\"] = %q, want %q", got, "email.host")
	}
	if got := schema.pathByKey["public-base-url"]; got != "server.public-base-url" {
		t.Errorf("pathByKey[\"public-base-url\"] = %q, want %q", got, "server.public-base-url")
	}
	if _, ok := schema.pathByKey["config"]; ok {
		t.Error("pathByKey[\"config\"] should not exist")
	}
}

// TestYAMLSchemaMatchesConfig：映射表与 Config 字段的 mapstructure tag 一一对应，且 kind 与字段 Go 类型一致。
func TestYAMLSchemaMatchesConfig(t *testing.T) {
	fieldKinds := map[string]string{}
	typ := reflect.TypeOf(Config{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		tag := field.Tag.Get("mapstructure")
		switch tag {
		case "-":
			continue
		case "":
			t.Errorf("Config field %s has no mapstructure tag", field.Name)
			continue
		}
		if _, dup := fieldKinds[tag]; dup {
			t.Errorf("Config has duplicate mapstructure tag %q", tag)
		}
		fieldKinds[tag] = configFieldKind(t, field)
	}
	if got := len(fieldKinds); got != 60 {
		t.Errorf("Config mapstructure tag count = %d, want 60", got)
	}
	leafKinds := map[string]string{}
	for _, leaf := range yamlLeaves {
		if _, dup := leafKinds[leaf.key]; dup {
			t.Errorf("yamlLeaves has duplicate key %q", leaf.key)
		}
		leafKinds[leaf.key] = leaf.kind
	}
	for key, kind := range fieldKinds {
		leafKind, ok := leafKinds[key]
		if !ok {
			t.Errorf("Config tag %q missing from yamlLeaves", key)
			continue
		}
		// object 叶子（YAML 嵌套映射）在加载层序列化为 JSON 字符串，对应 Config 字段仍为 string。
		if leafKind == "object" {
			if kind != "string" {
				t.Errorf("leaf %q kind = %q, Config field type kind = %q (want string)", key, leafKind, kind)
			}
			continue
		}
		if leafKind != kind {
			t.Errorf("leaf %q kind = %q, Config field type kind = %q", key, leafKind, kind)
		}
	}
	for key := range leafKinds {
		if _, ok := fieldKinds[key]; !ok {
			t.Errorf("yamlLeaves key %q missing from Config mapstructure tags", key)
		}
	}
}

// configFieldKind 把 Config 字段的 Go 类型映射为 yamlLeaf.kind 口径。
func configFieldKind(t *testing.T, field reflect.StructField) string {
	t.Helper()
	switch field.Type {
	case reflect.TypeOf(0):
		return "int"
	case reflect.TypeOf(false):
		return "bool"
	case reflect.TypeOf(time.Duration(0)):
		return "duration"
	case reflect.TypeOf(""):
		return "string"
	default:
		t.Fatalf("Config field %s has unsupported Go type %v", field.Name, field.Type)
		return ""
	}
}

// TestFlattenYAMLConfig：嵌套 YAML 扁平化为 flag 键 map，结构/类型/旧扁平键错误文本稳定且带 load config 前缀。
func TestFlattenYAMLConfig(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
			want    map[string]any
		}{
			{
				name:    "nested document flattens to flag keys",
				content: "server:\n  addr: \":9090\"\nlogging:\n  level: debug\n  max-size-mb: 10\nsecurity:\n  allow-private-upstreams: true\n  crypto:\n    provider: gm\n",
				want: map[string]any{
					"addr":                    ":9090",
					"log-level":               "debug",
					"log-max-size-mb":         int(10),
					"allow-private-upstreams": true,
					"crypto-provider":         "gm",
				},
			},
			{
				name:    "valid duration passes through",
				content: "limits:\n  response-background-timeout: 30m\n",
				want: map[string]any{
					"response-background-timeout": "30m",
				},
			},
			{
				name:    "empty section",
				content: "logging: {}\n",
				want:    map[string]any{},
			},
			{
				name:    "comments only",
				content: "\n# only comments\n",
				want:    map[string]any{},
			},
			{
				name:    "object leaf nested mapping flattens to compact JSON",
				content: "integrations:\n  request-log:\n    config:\n      path: /rl.db\n      retention_days: 7\n",
				want: map[string]any{
					"request-log-config": `{"path":"/rl.db","retention_days":7}`,
				},
			},
			{
				name:    "object leaf list mapping flattens to compact JSON",
				content: "cluster:\n  alerts:\n    config:\n      rules: []\n",
				want: map[string]any{
					"alert-config": `{"rules":[]}`,
				},
			},
			{
				name:    "object leaf empty mapping flattens to empty JSON object",
				content: "integrations:\n  memory:\n    config: {}\n",
				want: map[string]any{
					"memory-config": `{}`,
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				path := writeSchemaYAML(t, tc.content)
				got, err := flattenYAMLConfig(path)
				if err != nil {
					t.Fatalf("flattenYAMLConfig(%s) err = %v", path, err)
				}
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("flattenYAMLConfig(%s) = %#v, want %#v", path, got, tc.want)
				}
			})
		}
		t.Run("object leaf callback config is valid JSON with original keys", func(t *testing.T) {
			path := writeSchemaYAML(t, "integrations:\n  callback:\n    config:\n      host: http://lf\n      log_only: yes\n")
			got, err := flattenYAMLConfig(path)
			if err != nil {
				t.Fatalf("flattenYAMLConfig(%s) err = %v", path, err)
			}
			raw, ok := got["callback-config"].(string)
			if !ok {
				t.Fatalf("callback-config = %#v, want string", got["callback-config"])
			}
			var decoded map[any]any
			if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
				t.Fatalf("callback-config = %q is not valid JSON: %v", raw, err)
			}
			want := map[any]any{"host": "http://lf", "log_only": "yes"}
			if !reflect.DeepEqual(decoded, want) {
				t.Fatalf("callback-config decoded = %#v, want %#v", decoded, want)
			}
		})
	})

	t.Run("errors", func(t *testing.T) {
		cases := []struct {
			name    string
			content string
			wantSub string
		}{
			{"unknown top-level key", "bogus: {}\n", "unknown config key \"bogus\""},
			{"unknown nested key", "logging:\n  bogus: 1\n", "unknown config key \"logging.bogus\""},
			{"section given string", "logging: \"x\"\n", "config key \"logging\" must be a mapping"},
			{"section given list", "logging: []\n", "config key \"logging\" must be a mapping"},
			{"section given null", "logging:\n", "config key \"logging\" must not be null"},
			{"leaf given null", "logging:\n  level:\n", "config key \"logging.level\" must not be null"},
			{"int given string", "logging:\n  max-size-mb: \"10\"\n", "config key \"logging.max-size-mb\" must be an integer"},
			{"bool given string", "server:\n  dev: \"true\"\n", "config key \"server.dev\" must be a boolean"},
			{"duration without unit", "limits:\n  response-background-timeout: \"30\"\n", "config key \"limits.response-background-timeout\" must be a valid duration"},
			{"string given int", "database:\n  dsn: 123\n", "config key \"database.dsn\" must be a string"},
			{"old flat key", "addr: \":9090\"\n", "unknown config key \"addr\": old flat key is no longer supported; use \"server.addr\""},
			{"old flat key nested", "logging:\n  log-level: debug\n", "use \"logging.level\""},
			{"config key rejected", "config: /tmp/x.yaml\n", "unknown config key \"config\""},
			{"multiple unknown keys sorted", "bogus-b: 1\nbogus-a: 1\n", "\"bogus-a\""},
			{"root is list", "- a\n", "load config "},
			{"duplicate nested key", "logging:\n  level: info\n  level: debug\n", "load config "},
			{"root is scalar string", "hello\n", "load config "},
			{"root is scalar int", "42\n", "load config "},
			{"nested section given string", "security:\n  crypto: \"x\"\n", "config key \"security.crypto\" must be a mapping"},
			{"object config given string", "integrations:\n  request-log:\n    config: \"x\"\n", "config key \"integrations.request-log.config\" must be a mapping"},
			{"object config given list", "integrations:\n  request-log:\n    config: []\n", "config key \"integrations.request-log.config\" must be a mapping"},
			{"object config given null", "integrations:\n  request-log:\n    config:\n", "config key \"integrations.request-log.config\" must not be null"},
			{"object config non-string key", "integrations:\n  callback:\n    config:\n      1: x\n", "config key \"integrations.callback.config\" mapping keys must be strings"},
			{"object config nested non-string key", "integrations:\n  callback:\n    config:\n      nested:\n        true: x\n", "config key \"integrations.callback.config\" mapping keys must be strings"},
			{"object config list element non-string key", "cluster:\n  alerts:\n    config:\n      rules:\n        - 1: x\n", "config key \"cluster.alerts.config\" mapping keys must be strings"},
			{"object config NaN cannot be encoded", "integrations:\n  memory:\n    config:\n      n: .nan\n", "config key \"integrations.memory.config\" cannot be encoded as JSON"},
			{"removed request-log config-file key", "integrations:\n  request-log:\n    config-file: /tmp/rl.json\n", "unknown config key \"integrations.request-log.config-file\""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				path := writeSchemaYAML(t, tc.content)
				_, err := flattenYAMLConfig(path)
				if err == nil {
					t.Fatalf("flattenYAMLConfig(%s) with %q succeeded, want error", path, tc.content)
				}
				wantPrefix := fmt.Sprintf("load config %s: ", path)
				if !strings.HasPrefix(err.Error(), wantPrefix) {
					t.Fatalf("error = %q, want prefix %q", err.Error(), wantPrefix)
				}
				if !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
				}
			})
		}
	})

	t.Run("missing file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.yaml")
		_, err := flattenYAMLConfig(path)
		if err == nil {
			t.Fatalf("flattenYAMLConfig(%s) succeeded, want error", path)
		}
		wantPrefix := fmt.Sprintf("load config %s: ", path)
		if !strings.HasPrefix(err.Error(), wantPrefix) {
			t.Fatalf("error = %q, want prefix %q", err.Error(), wantPrefix)
		}
	})
}

// TestExampleConfigCoversAllLeaves：etc 全量示例必须覆盖映射表全部叶子键，新增配置项漏写示例时失败。
func TestExampleConfigCoversAllLeaves(t *testing.T) {
	flat, err := flattenYAMLConfig("../../etc/aigate.example.yaml")
	if err != nil {
		t.Fatalf("flattenYAMLConfig(etc example) err = %v", err)
	}
	if len(flat) != len(yamlLeaves) {
		t.Fatalf("etc example has %d keys, want %d", len(flat), len(yamlLeaves))
	}
	for _, leaf := range yamlLeaves {
		if _, ok := flat[leaf.key]; !ok {
			t.Errorf("etc example missing key %q (%s)", leaf.key, leaf.path)
		}
	}
}
