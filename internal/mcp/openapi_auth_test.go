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

// （组, operation）授权裁剪与调用期复核的白盒测试。
package mcp

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func authTestServer() *Server {
	return &Server{ID: 7, Name: "aigate_console", Prefix: "aigate_console", Transport: "openapi"}
}

func authTestOperations() []string {
	return []string{"a_op", "b_op", "c_op"}
}

// TestAllowedOperationsTrimsEnum 断言 <group>:<operation> 只留指定项、组名条目留整组、
// 密钥级授权继续收窄、denylist 优先于 allowlist，且其它组的条目不误命中本组。
func TestAllowedOperationsTrimsEnum(t *testing.T) {
	ids := authTestOperations()
	cases := []struct {
		name       string
		allow      []string
		deny       []string
		keyAllowed []string
		want       []string
	}{
		{
			name:  "仅 operation 级条目只留指定项",
			allow: []string{"grp:a_op", "grp:c_op"},
			want:  []string{"a_op", "c_op"},
		},
		{
			name:  "组名条目留整组",
			allow: []string{"grp"},
			want:  []string{"a_op", "b_op", "c_op"},
		},
		{
			name:       "密钥级 operation 条目继续收窄组名条目",
			allow:      []string{"grp"},
			keyAllowed: []string{"grp:b_op"},
			want:       []string{"b_op"},
		},
		{
			name:       "denylist 的 operation 条目优先于 allowlist",
			allow:      []string{"grp"},
			deny:       []string{"grp:b_op"},
			keyAllowed: []string{"grp"},
			want:       []string{"a_op", "c_op"},
		},
		{
			name:       "denylist 组名条目优先于 operation 级授权",
			allow:      []string{"grp"},
			deny:       []string{"grp"},
			keyAllowed: []string{"grp:a_op"},
			want:       nil,
		},
		{
			name:       "denylist 与同一 operation 的密钥授权冲突时拒绝",
			allow:      []string{"grp"},
			deny:       []string{"grp:b_op"},
			keyAllowed: []string{"grp:b_op"},
			want:       nil,
		},
		{
			name:       "其它组的条目不命中本组",
			allow:      []string{"other:x_op"},
			keyAllowed: []string{"other:y_op"},
			want:       nil,
		},
		{
			name:  "空串条目不构成授权",
			allow: []string{""},
			want:  []string{"a_op", "b_op", "c_op"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := authTestServer()
			srv.ToolAllowlist = tc.allow
			srv.ToolDenylist = tc.deny
			got := AllowedOperations("grp", ids, srv, tc.keyAllowed)
			if !slices.Equal(got, tc.want) {
				t.Errorf("AllowedOperations = %v, want %v", got, tc.want)
			}
		})
	}
	if got := AllowedOperations("", ids, authTestServer(), nil); len(got) != 0 {
		t.Errorf("空组名应默认拒绝: %v", got)
	}
	if got := AllowedOperations("grp", nil, authTestServer(), nil); len(got) != 0 {
		t.Errorf("空枚举应默认拒绝: %v", got)
	}
	if got := AllowedOperations("grp", ids, nil, nil); len(got) != 0 {
		t.Errorf("空服务器视图应默认拒绝: %v", got)
	}
}

// TestSpecHashChangeDefaultsDeny 断言授权裁剪与 spec 快照 hash 绑定：快照缺失、
// hash 为空或授权绑定的 hash 与当前快照不符时一律返回空（fail-closed）。
// 用整组授权条目做断言，避免「空集合本来就返回空」的自证。
func TestSpecHashChangeDefaultsDeny(t *testing.T) {
	const oldHash = "1111111111111111"
	const newHash = "2222222222222222"
	ids := authTestOperations()
	srv := authTestServer()
	srv.ToolAllowlist = []string{"grp"}
	keyAllowed := []string{"grp"}
	if got := AllowedOperations("grp", ids, srv, keyAllowed); !reflect.DeepEqual(got, ids) {
		t.Fatalf("未绑定时整组授权 = %v, want %v", got, ids)
	}
	spec := &OpenAPISpec{Hash: oldHash, Operations: []OpenAPIOperation{
		{ID: "a_op", Method: "get", Path: "/a", Tags: []string{"grp"}},
		{ID: "b_op", Method: "post", Path: "/b", Tags: []string{"grp"}},
		{ID: "c_op", Method: "delete", Path: "/c", Tags: []string{"grp"}},
	}}
	// 绑定相符时委托 AllowedOperations，确实返回非空的整组结果。
	if got := SpecBoundAllowedOperations(spec, oldHash, "grp", ids, srv, keyAllowed); !reflect.DeepEqual(got, ids) {
		t.Errorf("hash 相符的裁剪 = %v, want %v", got, ids)
	}
	if !SpecBoundOperationAllowed(spec, oldHash, "grp", "a_op", srv, nil, nil, srv.ID) {
		t.Error("hash 相符时 operation 级复核应放行")
	}

	// spec 变化：hash 与 operation 集合都变，旧绑定条目不得沿用。
	changed := &OpenAPISpec{Hash: newHash, Operations: append([]OpenAPIOperation{}, spec.Operations...)}
	changed.Operations = append(changed.Operations, OpenAPIOperation{ID: "d_op", Method: "put", Path: "/d", Tags: []string{"grp"}})
	if got := SpecBoundAllowedOperations(changed, oldHash, "grp", append(ids, "d_op"), srv, keyAllowed); len(got) != 0 {
		t.Errorf("绑定 hash 与当前 hash 不符仍返回 %v, want 空", got)
	}
	if SpecBoundOperationAllowed(changed, oldHash, "grp", "a_op", srv, nil, nil, srv.ID) {
		t.Error("绑定 hash 与当前 hash 不符时 operation 级复核必须拒绝")
	}
	// 快照缺失 / 当前 hash 为空 / 绑定 hash 为空，一律 fail-closed。
	for _, tc := range []struct {
		name     string
		snapshot *OpenAPISpec
		bound    string
	}{
		{name: "快照缺失", snapshot: nil, bound: oldHash},
		{name: "当前 hash 为空", snapshot: &OpenAPISpec{}, bound: oldHash},
		{name: "绑定 hash 为空", snapshot: spec, bound: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SpecBoundAllowedOperations(tc.snapshot, tc.bound, "grp", ids, srv, keyAllowed); len(got) != 0 {
				t.Errorf("返回 %v, want 空", got)
			}
			if SpecBoundOperationAllowed(tc.snapshot, tc.bound, "grp", "a_op", srv, nil, nil, srv.ID) {
				t.Error("operation 级复核必须拒绝")
			}
		})
	}
	// 即使绑定相符，operation 集合变化也不得让旧的 operation 级条目静默扩大。
	srv.ToolAllowlist = []string{"grp:a_op"}
	keyAllowed = []string{"grp"}
	got := SpecBoundAllowedOperations(changed, newHash, "grp", append(ids, "d_op"), srv, keyAllowed)
	if !reflect.DeepEqual(got, []string{"a_op"}) {
		t.Errorf("operation 集合变化后的裁剪 = %v, want [a_op]", got)
	}
}

// TestEnumAndDescriptionUseSameSet 断言 operation 枚举与描述清单按同一授权集合裁剪，
// 未授权操作既不出现在 enum 里，也不出现在描述里。
func TestEnumAndDescriptionUseSameSet(t *testing.T) {
	spec := &OpenAPISpec{Hash: "auth-same-set", Operations: []OpenAPIOperation{
		{ID: "a_op", Method: "get", Path: "/a", Summary: "读取 A", Tags: []string{"grp"}},
		{ID: "b_op", Method: "post", Path: "/b", Summary: "创建 B", Tags: []string{"grp"}},
		{ID: "c_op", Method: "delete", Path: "/c", Summary: "删除 C", Tags: []string{"grp"}},
	}}
	srv := authTestServer()
	srv.ToolAllowlist = []string{"grp:a_op", "grp:c_op"}
	srv.ToolDenylist = []string{"grp:c_op"}

	groups, err := BuildGroupTools(srv, spec)
	if err != nil {
		t.Fatalf("生成组工具失败: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "grp" {
		t.Fatalf("组 = %+v, 期望一个 grp 组", groups)
	}
	want := []string{"a_op"}
	checkEnumAndDescription(t, groups[0].Tool, want, []string{"b_op", "c_op"})

	// 目录路径用 AllowedOperations 现算的裁剪值，结果必须与 BuildGroupTools 一致。
	allowed := AllowedOperations("grp", authTestOperations(), srv, nil)
	if !reflect.DeepEqual(allowed, want) {
		t.Fatalf("裁剪值 = %v, want %v", allowed, want)
	}
	entry := specCatalog(srv, spec, allowed)
	if len(entry.tools) != 1 {
		t.Fatalf("目录工具数 = %d, 期望 1", len(entry.tools))
	}
	checkEnumAndDescription(t, entry.tools[0], want, []string{"b_op", "c_op"})
	if entry.tools[0].Description != groups[0].Tool.Description {
		t.Errorf("目录与 BuildGroupTools 的描述不一致:\n%s\n---\n%s", entry.tools[0].Description, groups[0].Tool.Description)
	}
	// 空裁剪值表示不裁剪（管理面预览），不受授权集合影响。
	preview := specCatalog(srv, spec, nil)
	if len(preview.tools) != 1 {
		t.Fatalf("预览目录工具数 = %d, 期望 1", len(preview.tools))
	}
	checkEnumAndDescription(t, preview.tools[0], authTestOperations(), nil)
}

func checkEnumAndDescription(t *testing.T, tool *mcp.Tool, wantEnum, absent []string) {
	t.Helper()
	if tool == nil {
		t.Fatal("组工具为空")
	}
	schema, ok := tool.InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("InputSchema 类型 = %T", tool.InputSchema)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties 类型 = %T", schema["properties"])
	}
	operation, ok := props["operation"].(map[string]any)
	if !ok {
		t.Fatalf("operation schema = %+v", props["operation"])
	}
	enum, ok := operation["enum"].([]string)
	if !ok || !reflect.DeepEqual(enum, wantEnum) {
		t.Errorf("operation enum = %v, want %v", operation["enum"], wantEnum)
	}
	for _, id := range wantEnum {
		if !strings.Contains(tool.Description, id+": ") {
			t.Errorf("描述缺少 %q 的操作行: %s", id, tool.Description)
		}
	}
	for _, id := range absent {
		if strings.Contains(tool.Description, id+": ") {
			t.Errorf("描述泄漏未授权操作 %q: %s", id, tool.Description)
		}
	}
}

// TestGroupOperationGrantsKeepGroupTool 是 <group>:<op> 与 filterTools 精确匹配的回归测试：
// 组工具不得被整组过滤掉，且 http/sse 上游服务器的行为保持不变。
func TestGroupOperationGrantsKeepGroupTool(t *testing.T) {
	tools := []*mcp.Tool{{Name: "grp"}}
	cases := []struct {
		name       string
		transport  string
		allow      []string
		deny       []string
		keyAllowed []string
		want       []string
	}{
		{name: "服务器白名单 operation 条目命中组", transport: "openapi", allow: []string{"grp:a_op"}, want: []string{"grp"}},
		{name: "密钥级 operation 条目命中组", transport: "openapi", keyAllowed: []string{"grp:a_op"}, want: []string{"grp"}},
		{name: "op 级 denylist 不隐藏组工具", transport: "openapi", deny: []string{"grp:a_op"}, want: []string{"grp"}},
		{name: "其它组的 operation 条目不误命中组工具", transport: "openapi", allow: []string{"other:a_op"}, keyAllowed: []string{"other:b_op"}, want: nil},
		{name: "同层 op 级 allow/deny 叠加不隐藏组工具", transport: "openapi", allow: []string{"grp:a_op", "grp:b_op"}, deny: []string{"grp:a_op"}, keyAllowed: []string{"grp:b_op"}, want: []string{"grp"}},
		{name: "组名 denylist 仍隐藏组工具", transport: "openapi", deny: []string{"grp"}, want: nil},
		{name: "组名条目维持原语义", transport: "openapi", allow: []string{"grp"}, keyAllowed: []string{"grp"}, want: []string{"grp"}},
		{name: "上游 http 服务器行为不变", transport: "http", allow: []string{"grp:a_op"}, want: nil},
		{name: "上游 sse 服务器行为不变", transport: "sse", keyAllowed: []string{"grp:a_op"}, want: nil},
		{name: "上游 http 的精确组名条目仍生效", transport: "http", allow: []string{"grp"}, keyAllowed: []string{"grp"}, want: []string{"grp"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := authTestServer()
			srv.Transport = tc.transport
			srv.ToolAllowlist = tc.allow
			srv.ToolDenylist = tc.deny
			got := filterTools(tools, srv, tc.keyAllowed)
			if names := catalogToolNames(got); !slices.Equal(names, tc.want) {
				t.Errorf("filterTools = %v, want %v", names, tc.want)
			}
		})
	}
}

// TestAllowedOperationsRejectsColonOperationID 断言含冒号的 operationId 不构成合法条目：
// allow 侧不授权、denylist 不单独命中，且整组只有非法条目时默认拒绝。
func TestAllowedOperationsRejectsColonOperationID(t *testing.T) {
	ids := []string{"a_op", "b_op", "a:b"}
	cases := []struct {
		name  string
		allow []string
		deny  []string
		want  []string
	}{
		{name: "组名授权也不放行含冒号的 operationId", allow: []string{"grp"}, want: []string{"a_op", "b_op"}},
		{name: "非法 op 条目不补齐组名授权", allow: []string{"grp", "grp:a:b"}, want: []string{"a_op", "b_op"}},
		{name: "只有非法 op 条目时整组默认拒绝", allow: []string{"grp:a:b"}, want: nil},
		{name: "非法 denylist 条目不改合法 operation 的授权", allow: []string{"grp"}, deny: []string{"grp:a:b"}, want: []string{"a_op", "b_op"}},
		{name: "合法 denylist 条目仍优先", allow: []string{"grp"}, deny: []string{"grp:a_op"}, want: []string{"b_op"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := authTestServer()
			srv.ToolAllowlist = tc.allow
			srv.ToolDenylist = tc.deny
			if got := AllowedOperations("grp", ids, srv, nil); !slices.Equal(got, tc.want) {
				t.Errorf("AllowedOperations = %v, want %v", got, tc.want)
			}
		})
	}
	// 调用期复核与列举期裁剪共用同一解析口径，含冒号的 operationId 必须拒绝。
	srv := authTestServer()
	srv.ToolAllowlist = []string{"grp"}
	if OperationAllowed("grp", "a:b", srv, []string{"grp"}, nil, srv.ID) {
		t.Error("含冒号的 operationId 应默认拒绝")
	}
}

// TestOperationAllowedRecheck 断言调用期复核与列举期裁剪共用同一优先级，
// grants 按 serverID 取密钥级授权，复核失败一律 false。
func TestOperationAllowedRecheck(t *testing.T) {
	grants := map[uint][]string{7: {"grp:a_op"}, 8: {"grp:b_op"}}
	cases := []struct {
		name       string
		group      string
		operation  string
		allow      []string
		deny       []string
		keyAllowed []string
		serverID   uint
		want       bool
	}{
		{name: "grants 命中本服务器", group: "grp", operation: "a_op", serverID: 7, want: true},
		{name: "grants 不得跨服务器命中", group: "grp", operation: "b_op", serverID: 7, want: false},
		{name: "显式 keyAllowed 优先", group: "grp", operation: "b_op", keyAllowed: []string{"grp:b_op"}, serverID: 7, want: true},
		{name: "组名条目放行整组", group: "grp", operation: "b_op", keyAllowed: []string{"grp"}, serverID: 7, want: true},
		{name: "服务器白名单收紧", group: "grp", operation: "a_op", allow: []string{"grp:b_op"}, serverID: 7, want: false},
		{name: "denylist 优先", group: "grp", operation: "a_op", deny: []string{"grp:a_op"}, serverID: 7, want: false},
		{name: "组名 denylist 优先", group: "grp", operation: "a_op", deny: []string{"grp"}, keyAllowed: []string{"grp"}, serverID: 7, want: false},
		{name: "未配置密钥授权按既有口径不收窄", group: "grp", operation: "a_op", serverID: 9, want: true},
		{name: "空 operation 默认拒绝", group: "grp", operation: "", keyAllowed: []string{"grp"}, serverID: 7, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := authTestServer()
			srv.ToolAllowlist = tc.allow
			srv.ToolDenylist = tc.deny
			got := OperationAllowed(tc.group, tc.operation, srv, tc.keyAllowed, grants, tc.serverID)
			if got != tc.want {
				t.Errorf("OperationAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}
