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

// Package mcp_test 以黑盒方式断言统一来源校验器与清单同步核心的公开 API。
package mcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tencentcloud/aigate/internal/mcp"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/openapispec"
	"github.com/tencentcloud/aigate/internal/provider"
)

// fixtureSpec 读取解析夹具；同步测试只用它作为真实可读的 OpenAPI 文档。
func fixtureSpec(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/aigate-3.0.yaml")
	if err != nil {
		t.Fatalf("读取夹具失败: %v", err)
	}
	return string(data)
}

func writeSpec(t *testing.T, root, name, content string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("写规格文件失败: %v", err)
	}
	return p
}

// newSyncGateway 构造带本地 spec root 的网关与独立 SQLite Store。
func newSyncGateway(t *testing.T, root string) (*mcp.Gateway, *model.Store) {
	t.Helper()
	store, _ := newTestStore(t)
	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	return gw, store
}

func specHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:8])
}

func serverByName(t *testing.T, store *model.Store, name string) *model.MCPServer {
	t.Helper()
	rows, err := store.ListMCPServers(context.Background(), false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	for i := range rows {
		if rows[i].Name == name {
			return &rows[i]
		}
	}
	return nil
}

// builtinFilesToolOps 是 Files 代理中应派生为内置 MCP 工具的 8 个非 multipart 操作。
var builtinFilesToolOps = []struct{ method, path string }{
	{"get", "/v1/files"},
	{"get", "/v1/files/{id}"},
	{"delete", "/v1/files/{id}"},
	{"get", "/v1/files/{id}/content"},
	{"get", "/{provider}/v1/files"},
	{"get", "/{provider}/v1/files/{id}"},
	{"delete", "/{provider}/v1/files/{id}"},
	{"get", "/{provider}/v1/files/{id}/content"},
}

// builtinToolsToolOps 是 Tools 代理中应派生为内置 MCP 工具的 4 个操作。
var builtinToolsToolOps = []struct{ method, path string }{
	{"post", "/v1/tools/search"},
	{"post", "/v1/tools/fetch"},
	{"post", "/{provider}/v1/tools/search"},
	{"post", "/{provider}/v1/tools/fetch"},
}

// TestBuiltinOpenAPIFilesTools 钉住内置 OpenAPI MCP 服务器的 Files 能力面：8 个非 multipart
// 操作进入 data-plane 组工具、2 个 multipart 上传按既有判定跳过、未授权密钥在调用期复核中
// 不能调用任何 Files 操作（含 DELETE），且既有工具数无回归。
func TestBuiltinOpenAPIFilesTools(t *testing.T) {
	spec, err := mcp.ParseOpenAPISpec(openapispec.BuiltinOpenAPISnapshot(), true)
	if err != nil {
		t.Fatalf("解析内置 OpenAPI 快照失败: %v", err)
	}
	srv := &mcp.Server{ID: 7, Name: "aigate", Prefix: "aigate", Transport: "openapi",
		Source: "builtin", SpecPath: model.BuiltinOpenAPISpecPath}
	groups, err := mcp.BuildGroupTools(srv, spec)
	if err != nil {
		t.Fatalf("生成内置组工具失败: %v", err)
	}
	groupByOp := map[string]string{}
	total := 0
	for _, g := range groups {
		total += len(g.OperationIDs)
		for _, id := range g.OperationIDs {
			groupByOp[id] = g.Name
		}
	}
	// 既有 217 个操作 + 8 个 Files 操作 + 4 个批处理操作 + 2 个语音合成操作 + 4 个 Tools 操作
	// 全部进入目录；admin 组规模含 3 个代理管理操作。转写入口为 multipart，按既有判定跳过不进入目录。
	const builtinBatchToolOps = 4
	const builtinAudioSpeechOps = 2
	if len(spec.Operations) != 217+len(builtinFilesToolOps)+builtinBatchToolOps+builtinAudioSpeechOps+len(builtinToolsToolOps) {
		t.Errorf("内置规格操作数 = %d, 期望 %d", len(spec.Operations), 217+len(builtinFilesToolOps)+builtinBatchToolOps+builtinAudioSpeechOps+len(builtinToolsToolOps))
	}
	if total != len(spec.Operations) {
		t.Errorf("组工具枚举覆盖 %d 个操作, 期望 %d（不得静默丢弃既有工具）", total, len(spec.Operations))
	}
	adminOps := 0
	byKey := map[string]mcp.OpenAPIOperation{}
	for _, op := range spec.Operations {
		byKey[strings.ToLower(op.Method)+" "+op.Path] = op
		if len(op.Tags) > 0 && op.Tags[0] == "admin" {
			adminOps++
		}
	}
	if adminOps != 154 {
		t.Errorf("admin tag 操作数 = %d, 期望 154", adminOps)
	}
	// Files 的两个 multipart 上传按既有判定跳过；其他 multipart 操作（如 /v1/images/edits）同样跳过。
	// 不钉死跳过总数：新增 multipart 端点不应让本用例失效，具体 ID 由下方循环逐个断言。
	for _, row := range spec.Skipped {
		if row.Reason != "multipart/form-data" {
			t.Errorf("跳过操作 %s 的原因 = %q, 期望 multipart/form-data", row.ID, row.Reason)
		}
	}
	skipped := map[string]string{}
	for _, row := range spec.Skipped {
		skipped[row.ID] = row.Reason
	}
	for _, id := range []string{"post_v1_files", "post_provider_v1_files"} {
		if skipped[id] != "multipart/form-data" {
			t.Errorf("上传操作 %s 应因 multipart/form-data 跳过, 实际 %q", id, skipped[id])
		}
	}
	for _, want := range builtinFilesToolOps {
		key := want.method + " " + want.path
		op, ok := byKey[key]
		if !ok {
			t.Errorf("内置规格缺少 Files 工具操作 %s", key)
			continue
		}
		if len(op.Tags) == 0 || op.Tags[0] != "data-plane" {
			t.Errorf("操作 %s 的 tag = %v, 期望 data-plane", key, op.Tags)
		}
		group := groupByOp[op.ID]
		if group == "" {
			t.Errorf("操作 %s（%s）未进入任何组工具", key, op.ID)
			continue
		}
		// 密钥级授权只给了其它组：调用期复核必须拒绝（DELETE 同样拒绝）。
		grants := map[uint][]string{srv.ID: {"admin-credentials"}}
		if mcp.SpecBoundOperationAllowed(spec, spec.Hash, group, op.ID, srv, nil, grants, srv.ID) {
			t.Errorf("未授权密钥可调用 %s", key)
		}
		// 显式授予该组后放行，避免上一条只是空集合自证。
		if !mcp.SpecBoundOperationAllowed(spec, spec.Hash, group, op.ID, srv, []string{group}, nil, srv.ID) {
			t.Errorf("已授权密钥无法调用 %s", key)
		}
	}
}

// TestBuiltinOpenAPIToolsProxyTools 钉住内置 OpenAPI MCP 服务器的 Tools 代理能力面：4 个工具操作
// 进入 data-plane 组工具、未授权密钥在调用期复核中不能调用、显式授予该组后放行，且未因 multipart
// 或其它原因被跳过。
func TestBuiltinOpenAPIToolsProxyTools(t *testing.T) {
	spec, err := mcp.ParseOpenAPISpec(openapispec.BuiltinOpenAPISnapshot(), true)
	if err != nil {
		t.Fatalf("解析内置 OpenAPI 快照失败: %v", err)
	}
	srv := &mcp.Server{ID: 7, Name: "aigate", Prefix: "aigate", Transport: "openapi",
		Source: "builtin", SpecPath: model.BuiltinOpenAPISpecPath}
	groups, err := mcp.BuildGroupTools(srv, spec)
	if err != nil {
		t.Fatalf("生成内置组工具失败: %v", err)
	}
	groupByOp := map[string]string{}
	for _, g := range groups {
		for _, id := range g.OperationIDs {
			groupByOp[id] = g.Name
		}
	}
	byKey := map[string]mcp.OpenAPIOperation{}
	for _, op := range spec.Operations {
		byKey[strings.ToLower(op.Method)+" "+op.Path] = op
	}
	skipped := map[string]string{}
	for _, row := range spec.Skipped {
		skipped[row.ID] = row.Reason
	}
	for _, want := range builtinToolsToolOps {
		key := want.method + " " + want.path
		op, ok := byKey[key]
		if !ok {
			t.Errorf("内置规格缺少 Tools 工具操作 %s", key)
			continue
		}
		if reason := skipped[op.ID]; reason != "" {
			t.Errorf("Tools 操作 %s（%s）不应被跳过，实际原因 %q", key, op.ID, reason)
		}
		if len(op.Tags) == 0 || op.Tags[0] != "data-plane" {
			t.Errorf("操作 %s 的 tag = %v, 期望 data-plane", key, op.Tags)
		}
		group := groupByOp[op.ID]
		if group == "" {
			t.Errorf("操作 %s（%s）未进入任何组工具", key, op.ID)
			continue
		}
		// 密钥级授权只给了其它组：调用期复核必须拒绝。
		grants := map[uint][]string{srv.ID: {"admin-credentials"}}
		if mcp.SpecBoundOperationAllowed(spec, spec.Hash, group, op.ID, srv, nil, grants, srv.ID) {
			t.Errorf("未授权密钥可调用 %s", key)
		}
		// 显式授予该组后放行，避免上一条只是空集合自证。
		if !mcp.SpecBoundOperationAllowed(spec, spec.Hash, group, op.ID, srv, []string{group}, nil, srv.ID) {
			t.Errorf("已授权密钥无法调用 %s", key)
		}
	}
}

func TestReadSpecRejectsSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	outside := t.TempDir()
	content := fixtureSpec(t)
	good := writeSpec(t, root, "spec.yaml", content)
	writeSpec(t, outside, "outside.yaml", content)
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatalf("建目录符号链接失败: %v", err)
	}
	if err := os.Symlink(good, filepath.Join(root, "inside.yaml")); err != nil {
		t.Fatalf("建文件符号链接失败: %v", err)
	}

	src := &mcp.SpecSource{SpecRoot: root}
	if src.SpecRoot != root {
		t.Fatal("SpecRoot 未按注入值保存")
	}
	if err := src.ValidateRoot(); err != nil {
		t.Fatalf("合法 root 校验失败: %v", err)
	}
	data, isYAML, err := src.ReadSpec(ctx, good)
	if err != nil || !isYAML || string(data) != content {
		t.Fatalf("读取 root 内文件失败: isYAML=%v err=%v", isYAML, err)
	}
	// root 内符号链接经逐段 EvalSymlinks 解析后仍可读。
	if _, _, err := src.ReadSpec(ctx, filepath.Join(root, "inside.yaml")); err != nil {
		t.Errorf("root 内符号链接被误拒: %v", err)
	}

	for _, path := range []string{
		filepath.Join(root, "escape", "outside.yaml"), // 逐段符号链接逃逸
		filepath.Join(outside, "outside.yaml"),        // root 之外
		"relative/spec.yaml",                          // 非绝对路径
		"file://" + good,                              // 非 http(s) scheme
	} {
		if _, _, err := src.ReadSpec(ctx, path); err == nil {
			t.Errorf("ReadSpec(%q) 应拒绝", path)
		}
	}

	// 10 MiB 上限：多一字节即拒绝，且不返回文件内容。
	big := writeSpec(t, root, "big.yaml", strings.Repeat("x", 10<<20+1))
	if _, _, err := src.ReadSpec(ctx, big); err == nil {
		t.Error("超过 10 MiB 的本地规格未被拒绝")
	}

	// root 启动校验：相对、根、符号链接、world-writable 都要拒绝。
	badRoots := []string{"relative/root", string(filepath.Separator), filepath.Join(root, "escape")}
	world := t.TempDir()
	if err := os.Chmod(world, 0o777); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	badRoots = append(badRoots, world)
	for _, r := range badRoots {
		if err := (&mcp.SpecSource{SpecRoot: r}).ValidateRoot(); err == nil {
			t.Errorf("ValidateRoot(%q) 应拒绝", r)
		}
		if _, _, err := (&mcp.SpecSource{SpecRoot: r}).ReadSpec(ctx, good); err == nil {
			t.Errorf("非法 root %q 仍读到了本地规格", r)
		}
	}
}

func TestReadSpecRootEmptyRejectsLocal(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := writeSpec(t, root, "spec.yaml", fixtureSpec(t))
	for _, src := range []*mcp.SpecSource{nil, {}, {AllowPrivateUpstreams: true}} {
		if err := src.ValidateRoot(); err != nil {
			t.Errorf("空 root 本身应合法（URL-only 模式）: %v", err)
		}
		if _, _, err := src.ReadSpec(ctx, p); err == nil {
			t.Error("root 为空时本地 spec_path 必须全部拒绝")
		}
	}
}

func TestReadSpecAnonymousAndSSRFChecked(t *testing.T) {
	ctx := context.Background()
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" ||
			r.Header.Get("Cookie") != "" || r.Header.Get("X-Custom") != "" {
			t.Errorf("spec 抓取被注入了凭据或自定义头: %+v", r.Header)
		}
		if r.URL.Query().Get("token") != "secret-token" {
			t.Errorf("query 未按原 URL 发送: %s", r.URL.RawQuery)
		}
		n := hits.Add(1)
		_, _ = fmt.Fprintf(w, "openapi: 3.0.3\ninfo:\n  title: hit-%d\n  version: 1\npaths: {}\n", n)
	}))
	defer srv.Close()

	src := &mcp.SpecSource{AllowPrivateUpstreams: true}
	url := srv.URL + "/openapi.yaml?token=secret-token"
	first, isYAML, err := src.ReadSpec(ctx, url)
	if err != nil || !isYAML || !strings.Contains(string(first), "hit-1") {
		t.Fatalf("首次抓取失败: isYAML=%v err=%v", isYAML, err)
	}
	second, _, err := src.ReadSpec(ctx, url)
	if err != nil || !strings.Contains(string(second), "hit-2") {
		t.Fatalf("第二次抓取必须重新过校验且不命中缓存: err=%v body=%q", err, second)
	}
	// 每次抓取都过 SSRF 校验：永久拒绝集在成功抓取之后依然被拦。
	if _, _, err := src.ReadSpec(ctx, "http://169.254.169.254/latest/meta-data/"); err == nil {
		t.Error("云元数据地址必须始终被拒绝")
	}
	// 注入策略为 false 时，即使进程级开关放行回环，字面私网地址仍拒绝。
	if _, _, err := (&mcp.SpecSource{}).ReadSpec(ctx, url); err == nil {
		t.Error("AllowPrivateUpstreams=false 时回环 spec 地址应拒绝")
	}
}

func TestParseManifestYAMLJSONIsomorphic(t *testing.T) {
	yamlDoc := []byte("sources:\n  - name: svc_a\n    spec_path: /srv/spec.yaml\n    base_url: https://api.example.test\n    auth_mode: bearer\n    credential_id: 3\n    enabled: true\n")
	jsonDoc := []byte(`{"sources":[{"name":"svc_a","spec_path":"/srv/spec.yaml","base_url":"https://api.example.test","auth_mode":"bearer","credential_id":3,"enabled":true}]}`)
	fromYAML, err := mcp.ParseManifest(yamlDoc)
	if err != nil {
		t.Fatalf("解析 YAML 清单失败: %v", err)
	}
	fromJSON, err := mcp.ParseManifest(jsonDoc)
	if err != nil {
		t.Fatalf("解析 JSON 清单失败: %v", err)
	}
	if !reflect.DeepEqual(fromYAML, fromJSON) || len(fromYAML) != 1 {
		t.Fatalf("YAML/JSON 不同构: %+v vs %+v", fromYAML, fromJSON)
	}
	if fromYAML[0].Name != "svc_a" || fromYAML[0].CredentialID != 3 || !fromYAML[0].Enabled {
		t.Errorf("清单字段丢失: %+v", fromYAML[0])
	}
}

// TestParseManifestRejectsMissingSources：缺失/null/类型错的 sources 不得被当成
// 「有意识清空」，否则启动侧会停用全部 manifest 行并清空其密钥授权。
func TestParseManifestRejectsMissingSources(t *testing.T) {
	cases := []struct {
		name string
		doc  string
	}{
		{"empty json object", `{}`},
		{"yaml scalar", "foo: bar"},
		{"json null sources", `{"sources":null}`},
		{"yaml null sources", "sources: null\n"},
		{"yaml map sources", "sources: {}\n"},
		{"json map sources", `{"sources":{}}`},
		{"yaml scalar sources", "sources: spec.yaml\n"},
		{"json scalar sources", `{"sources":"spec.yaml"}`},
		{"missing sources with other keys", `{"version":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sources, err := mcp.ParseManifest([]byte(tc.doc))
			if err == nil {
				t.Fatalf("畸形清单被当作空清单: sources=%+v err=nil", sources)
			}
			if sources != nil {
				t.Errorf("报错时不得返回条目: %+v", sources)
			}
		})
	}
	for _, doc := range []string{"sources: []\n", `{"sources":[]}`} {
		sources, err := mcp.ParseManifest([]byte(doc))
		if err != nil || len(sources) != 0 {
			t.Errorf("显式空数组应是有意识清空: doc=%q sources=%+v err=%v", doc, sources, err)
		}
	}
}

// TestSyncWithoutSnapshotRebindsGrants：进程内无快照（重启后仅用 admin import）时
// 旧/新 hash 无从比对，重同步必须删除旧授权，不能让新 spec 静默扩大组名授权。
func TestSyncWithoutSnapshotRebindsGrants(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	content := fixtureSpec(t)
	p := writeSpec(t, root, "svc.yaml", content)
	src := mcp.ManifestSource{
		Name: "svc_nosnap", SpecPath: p, BaseURL: "https://api.example.test",
		AuthMode: "none", Enabled: true,
	}
	store, _ := newTestStore(t)
	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "admin"); err != nil {
		t.Fatalf("首次 admin 同步失败: %v", err)
	}
	row := serverByName(t, store, src.Name)
	if row == nil {
		t.Fatal("未建行")
	}
	if err := store.ReplaceKeyMCPServers(ctx, 23,
		[]model.APIKeyMCPServer{{MCPServerID: row.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("建授权行失败: %v", err)
	}
	// 模拟进程内无快照且 spec 内容已变：首次同步 → 建授权 → 清快照 → 改 spec → resync。
	gw.SetSpecSnapshot(row.ID, nil)
	writeSpec(t, root, "svc.yaml", strings.Replace(content, "健康检查", "健康检查（改）", 1))
	res, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "admin")
	if err != nil {
		t.Fatalf("无快照 resync 失败: %v", err)
	}
	if res.Created != 0 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("无快照 resync 结果 = %+v", res)
	}
	assertNoGrants(t, store, 23)
	if snap := gw.SpecSnapshot(row.ID); snap == nil || snap.Hash == specHash(content) {
		t.Errorf("无快照 resync 未装入新 spec 快照: %+v", snap)
	}
}

func TestSyncManifestIdempotent(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	content := fixtureSpec(t)
	p := writeSpec(t, root, "svc.yaml", content)
	gw, store := newSyncGateway(t, root)
	sources := []mcp.ManifestSource{{
		Name: "svc_a", SpecPath: p, BaseURL: "https://api.example.test",
		AuthMode: "none", Enabled: true,
	}}

	res, err := gw.SyncManifest(ctx, sources, "system/startup")
	if err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	if res.Created != 1 || res.Updated != 0 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("首次同步结果 = %+v", res)
	}
	row := serverByName(t, store, "svc_a")
	if row == nil || row.Source != "manifest" || row.Transport != "openapi" || row.Prefix != "svc_a" {
		t.Fatalf("建行结果不符: %+v", row)
	}
	if snap := gw.SpecSnapshot(row.ID); snap == nil || snap.Hash != specHash(content) {
		t.Errorf("spec 快照未装入: %+v", snap)
	}
	if gw.Registry().ByName("svc_a") == nil {
		t.Error("同步后注册表未重载")
	}

	again, err := gw.SyncManifest(ctx, sources, "system/startup")
	if err != nil || again.Created != 0 || again.Updated != 0 || again.Skipped != 0 || len(again.Errors) != 0 {
		t.Fatalf("幂等重跑失败: %+v err=%v", again, err)
	}
	rows, err := store.ListMCPServers(ctx, false)
	if err != nil || len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("重跑重复建行: rows=%d err=%v", len(rows), err)
	}
}

func TestSyncFieldBoundaries(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	content := fixtureSpec(t)
	p1 := writeSpec(t, root, "svc1.yaml", content)
	content2 := strings.Replace(content, "健康检查", "健康检查（改）", 1)
	p2 := writeSpec(t, root, "svc2.yaml", content2)
	gw, store := newSyncGateway(t, root)

	first := []mcp.ManifestSource{{
		Name: "svc_b", SpecPath: p1, BaseURL: "https://original.example.test",
		AuthMode: "credential", CredentialID: 42, Enabled: true,
	}}
	if _, err := gw.SyncManifest(ctx, first, "system/startup"); err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	row := serverByName(t, store, "svc_b")
	if row == nil {
		t.Fatal("未建行")
	}
	id := row.ID
	// 显式密钥授权：同步不得创建，也不得在重新绑定时自动沿用。
	if err := store.ReplaceKeyMCPServers(ctx, 7, []model.APIKeyMCPServer{{MCPServerID: id, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("建授权行失败: %v", err)
	}

	second := []mcp.ManifestSource{{
		Name: "svc_b", SpecPath: p2, BaseURL: "https://changed.example.test",
		AuthMode: "bearer", CredentialID: 99, Enabled: true,
	}}
	res, err := gw.SyncManifest(ctx, second, "system/startup")
	if err != nil {
		t.Fatalf("二次同步失败: %v", err)
	}
	if res.Created != 0 || res.Updated != 1 || len(res.Errors) != 0 {
		t.Fatalf("二次同步结果 = %+v", res)
	}
	after := serverByName(t, store, "svc_b")
	if after == nil || after.ID != id || after.Source != "manifest" {
		t.Fatalf("行身份被改写: %+v", after)
	}
	if after.BaseURL != "https://original.example.test" || after.AuthMode != "credential" || after.CredentialID != 42 {
		t.Errorf("管理员自有字段被改写: %+v", after)
	}
	if after.SpecPath != p2 {
		t.Errorf("描述性字段 spec_path 未更新: %q", after.SpecPath)
	}
	if snap := gw.SpecSnapshot(id); snap == nil || snap.Hash != specHash(content2) {
		t.Errorf("spec 快照未随内容变更: %+v", snap)
	}
	grants, err := store.ListKeyMCPServers(ctx, 7)
	if err != nil || len(grants) != 0 {
		t.Errorf("spec 变化后旧授权行未被删除、或被自动重挂: %+v err=%v", grants, err)
	}

	// 不得自动重新启用。
	if _, err := store.UpdateMCPServer(ctx, id, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("停用失败: %v", err)
	}
	if _, err := gw.SyncManifest(ctx, second, "system/startup"); err != nil {
		t.Fatalf("三次同步失败: %v", err)
	}
	if row := serverByName(t, store, "svc_b"); row == nil || row.Enabled {
		t.Errorf("清单不得自动重新启用: %+v", row)
	}

	// 与 manual 同名：跳过并结构化报错，绝不复用 ID。
	manual := &model.MCPServer{
		Name: "owned", Transport: "openapi", SpecPath: p1,
		BaseURL: "https://manual.example.test", AuthMode: "none", TimeoutSeconds: 60,
	}
	if err := store.CreateMCPServer(ctx, manual); err != nil {
		t.Fatalf("建 manual 行失败: %v", err)
	}
	conflict, err := gw.SyncManifest(ctx, []mcp.ManifestSource{{
		Name: "owned", SpecPath: p2, BaseURL: "https://changed.example.test", Enabled: true,
	}}, "system/startup")
	if err != nil {
		t.Fatalf("同名冲突不应中断同步: %v", err)
	}
	if conflict.Skipped != 1 || conflict.Created != 0 || len(conflict.Errors) != 1 ||
		!strings.Contains(conflict.Errors[0], "manual") || strings.Contains(conflict.Errors[0], p2) {
		t.Fatalf("同名冲突结果不结构化: %+v", conflict)
	}
	kept := serverByName(t, store, "owned")
	if kept == nil || kept.ID != manual.ID || kept.Source != "manual" ||
		kept.BaseURL != "https://manual.example.test" || kept.SpecPath != p1 {
		t.Errorf("manual 行被覆盖: %+v", kept)
	}
}

func TestSyncWritesConfigAudit(t *testing.T) {
	ctx := context.Background()
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
	content := fixtureSpec(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(content))
	}))
	defer srv.Close()

	store, _ := newTestStore(t)
	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{AllowPrivateUpstreams: true})
	src := mcp.ManifestSource{
		Name: "svc_c", SpecPath: srv.URL + "/openapi.yaml?token=supersecret",
		BaseURL: "https://api.example.test", AuthMode: "none", Enabled: true,
	}
	res, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "system/startup")
	if err != nil || res.Created != 1 {
		t.Fatalf("同步失败: %+v err=%v", res, err)
	}
	// 清单中消失的条目只停用不删除。
	disabled, err := gw.SyncManifest(ctx, nil, "system/startup")
	if err != nil || disabled.Disabled != 1 {
		t.Fatalf("停用结果 = %+v err=%v", disabled, err)
	}
	if row := serverByName(t, store, "svc_c"); row == nil || row.Enabled {
		t.Errorf("消失条目未被停用: %+v", row)
	}

	logs, _, err := store.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{})
	if err != nil {
		t.Fatalf("读审计失败: %v", err)
	}
	creates, disables := 0, 0
	for _, log := range logs {
		if log.ActorUsername != "system/startup" || log.ResourceType != "mcp_server" {
			t.Errorf("启动同步审计 Actor/资源不符: %+v", log)
			continue
		}
		if strings.Contains(log.ChangesJSON, "supersecret") || strings.Contains(log.ChangesJSON, src.SpecPath) {
			t.Errorf("审计表回显了 URL query 或完整路径: %s", log.ChangesJSON)
		}
		if log.Action == "create" && strings.Contains(log.ChangesJSON, `"field":"spec_path"`) &&
			strings.Contains(log.ChangesJSON, `"***"`) {
			creates++
		}
		if log.Action == "update" && strings.Contains(log.ChangesJSON, `"field":"enabled"`) {
			disables++
		}
	}
	if creates == 0 || disables == 0 {
		t.Errorf("create/disable 未逐条写配置审计: %d/%d, logs=%+v", creates, disables, logs)
	}
}

func TestSyncSpecContentChangeClearsGrants(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	content := fixtureSpec(t)
	p := writeSpec(t, root, "svc.yaml", content)
	gw, store := newSyncGateway(t, root)
	src := mcp.ManifestSource{
		Name: "svc_d", SpecPath: p, BaseURL: "https://api.example.test",
		AuthMode: "none", Enabled: true,
	}
	if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "system/startup"); err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	row := serverByName(t, store, "svc_d")
	if row == nil {
		t.Fatal("未建行")
	}
	if err := store.ReplaceKeyMCPServers(ctx, 9, []model.APIKeyMCPServer{{MCPServerID: row.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("建授权行失败: %v", err)
	}

	// spec_path 与 base_url 都不变，只有文件内容（分组边界可能随之变化）。
	changed := strings.Replace(content, "健康检查", "健康检查（改）", 1)
	writeSpec(t, root, "svc.yaml", changed)
	res, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "system/startup")
	if err != nil || res.Created != 0 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("内容变更重同步结果 = %+v err=%v", res, err)
	}
	if snap := gw.SpecSnapshot(row.ID); snap == nil || snap.Hash != specHash(changed) {
		t.Errorf("快照未随内容变化: %+v", snap)
	}
	grants, err := store.ListKeyMCPServers(ctx, 9)
	if err != nil || len(grants) != 0 {
		t.Errorf("spec 内容变化后旧授权行不得沿用: %+v err=%v", grants, err)
	}
}

func TestSyncStartupActorClearsStaleGrants(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	content := fixtureSpec(t)
	p := writeSpec(t, root, "svc.yaml", content)
	src := mcp.ManifestSource{
		Name: "svc_g", SpecPath: p, BaseURL: "https://api.example.test",
		AuthMode: "none", Enabled: true,
	}
	store, _ := newTestStore(t)
	// 模拟重启前已存在的清单行与管理员授权行，本进程尚无 spec 快照。
	if _, err := store.UpsertManifestMCPServer(ctx, model.ManifestMCPServer{
		Name: src.Name, SpecPath: src.SpecPath, BaseURL: src.BaseURL,
		AuthMode: src.AuthMode, Enabled: src.Enabled,
	}); err != nil {
		t.Fatalf("预置清单行失败: %v", err)
	}
	row := serverByName(t, store, src.Name)
	if row == nil {
		t.Fatal("预置清单行未找到")
	}
	if err := store.ReplaceKeyMCPServers(ctx, 11, []model.APIKeyMCPServer{{MCPServerID: row.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("预置授权行失败: %v", err)
	}

	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	res, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "system/startup")
	if err != nil || res.Created != 0 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("启动首次同步结果 = %+v err=%v", res, err)
	}
	grants, err := store.ListKeyMCPServers(ctx, 11)
	if err != nil || len(grants) != 0 {
		t.Errorf("启动首次同步必须 fail-closed 删除旧授权行（spec 内容未变）: %+v err=%v", grants, err)
	}
	if snap := gw.SpecSnapshot(row.ID); snap == nil || snap.Hash != specHash(content) {
		t.Errorf("启动同步未装入快照: %+v", snap)
	}

	// 进程内 resync 不再一律解绑：spec hash 未变时新授权行应保留。
	if err := store.ReplaceKeyMCPServers(ctx, 11, []model.APIKeyMCPServer{{MCPServerID: row.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("重建授权行失败: %v", err)
	}
	if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "admin"); err != nil {
		t.Fatalf("进程内 resync 失败: %v", err)
	}
	grants, err = store.ListKeyMCPServers(ctx, 11)
	if err != nil || len(grants) != 1 {
		t.Errorf("内容未变的进程内 resync 不应删授权行: %+v err=%v", grants, err)
	}
}

func TestSyncSkipsBadSpec(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	good := writeSpec(t, root, "good.yaml", fixtureSpec(t))
	bad := writeSpec(t, root, "bad.yaml", "this is not an openapi document")
	gw, store := newSyncGateway(t, root)
	sources := []mcp.ManifestSource{
		{Name: "svc_e", SpecPath: good, BaseURL: "https://api.example.test", Enabled: true},
		{Name: "svc_f", SpecPath: bad, BaseURL: "https://api.example.test", Enabled: true},
	}
	res, err := gw.SyncManifest(ctx, sources, "system/startup")
	if err != nil {
		t.Fatalf("单条 spec 失败不得阻断同步: %v", err)
	}
	if res.Created != 1 || res.Skipped != 1 || len(res.Errors) != 1 {
		t.Fatalf("失败条目未被结构化跳过: %+v", res)
	}
	if strings.Contains(res.Errors[0], bad) || strings.Contains(res.Errors[0], "not an openapi") {
		t.Errorf("错误文案回显了完整路径或文件内容: %q", res.Errors[0])
	}
	if serverByName(t, store, "svc_e") == nil || serverByName(t, store, "svc_f") != nil {
		t.Error("失败条目不应建行，其余条目应继续")
	}
}

// TestSyncResultSkippedOperationSummary 断言同步响应给出按 reason 聚合的跳过摘要
// （reason / count / operationId），且不破坏既有 created/updated/disabled/skipped/errors 字段。
func TestSyncResultSkippedOperationSummary(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	data, err := os.ReadFile("testdata/external-ref.yaml")
	if err != nil {
		t.Fatalf("读取夹具失败: %v", err)
	}
	p := writeSpec(t, root, "svc.yaml", string(data))
	gw, _ := newSyncGateway(t, root)
	sources := []mcp.ManifestSource{
		{Name: "svc_sum_a", SpecPath: p, BaseURL: "https://api.example.test", Enabled: true},
		{Name: "svc_sum_b", SpecPath: p, BaseURL: "https://api.example.test", Enabled: true},
	}
	res, err := gw.SyncManifest(ctx, sources, "admin")
	if err != nil || res.Created != 2 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("同步结果 = %+v err=%v", res, err)
	}
	want := map[string]int{"external ref": 2, "multipart/form-data": 1, "non-json request body": 1}
	if len(res.SkippedOperationSummary) != len(want) {
		t.Fatalf("跳过摘要 = %+v, want %d 个 reason", res.SkippedOperationSummary, len(want))
	}
	for _, item := range res.SkippedOperationSummary {
		if want[item.Reason] != item.Count || len(item.Operations) != item.Count {
			t.Errorf("摘要 %q: count=%d operations=%v, want count=%d", item.Reason, item.Count, item.Operations, want[item.Reason])
		}
		for _, id := range item.Operations {
			if id == "" || strings.Contains(id, "/") {
				t.Errorf("摘要不应回显完整路径: %q", id)
			}
		}
	}
	// 管理面预览复用同一聚合口径，单份 spec 的计数不被多来源叠加。
	one := mcp.SpecSkippedOperationSummary(&mcp.OpenAPISpec{Skipped: []mcp.SkippedOperation{
		{ID: "op_a", Reason: "external ref"}, {ID: "op_b", Reason: "external ref"},
		{ID: "op_c", Reason: "multipart/form-data"},
	}})
	if len(one) != 2 || one[0].Reason != "external ref" || one[0].Count != 2 ||
		!reflect.DeepEqual(one[0].Operations, []string{"op_a", "op_b"}) || one[1].Count != 1 {
		t.Errorf("预览摘要 = %+v", one)
	}
}

// preseedManifestGrant 预置一条清单行与其密钥授权，模拟停机前存活的授权。
func preseedManifestGrant(t *testing.T, store *model.Store, src mcp.ManifestSource, keyID uint) *model.MCPServer {
	t.Helper()
	if _, err := store.UpsertManifestMCPServer(context.Background(), model.ManifestMCPServer{
		Name: src.Name, SpecPath: src.SpecPath, BaseURL: src.BaseURL,
		AuthMode: src.AuthMode, Enabled: src.Enabled,
	}); err != nil {
		t.Fatalf("预置清单行失败: %v", err)
	}
	row := serverByName(t, store, src.Name)
	if row == nil {
		t.Fatal("预置清单行未找到")
	}
	if err := store.ReplaceKeyMCPServers(context.Background(), keyID,
		[]model.APIKeyMCPServer{{MCPServerID: row.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("预置授权行失败: %v", err)
	}
	return row
}

func assertNoGrants(t *testing.T, store *model.Store, keyID uint) {
	t.Helper()
	grants, err := store.ListKeyMCPServers(context.Background(), keyID)
	if err != nil || len(grants) != 0 {
		t.Errorf("旧授权行应已删除: %+v err=%v", grants, err)
	}
}

func TestSyncStartupEmptyOrBadSourcesRevokesStaleGrants(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sources func(specPath string) []mcp.ManifestSource
	}{
		{name: "empty_sources", sources: func(string) []mcp.ManifestSource { return nil }},
		{name: "bad_spec_source", sources: func(specPath string) []mcp.ManifestSource {
			return []mcp.ManifestSource{{Name: "svc_h", SpecPath: specPath,
				BaseURL: "https://api.example.test", Enabled: true}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			content := fixtureSpec(t)
			p := writeSpec(t, root, "svc.yaml", content)
			bad := writeSpec(t, root, "bad.yaml", "not an openapi document")
			src := mcp.ManifestSource{
				Name: "svc_h", SpecPath: p, BaseURL: "https://api.example.test",
				AuthMode: "none", Enabled: true,
			}
			store, _ := newTestStore(t)
			row := preseedManifestGrant(t, store, src, 13)
			gw := mcp.NewGateway(store)
			gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})

			first := tc.sources(bad)
			if _, err := gw.SyncManifest(ctx, first, "system/startup"); err != nil {
				t.Fatalf("空/坏来源不得阻断启动: %v", err)
			}
			// 启动期一次性 rebind 不得被空/失败同步消耗掉。
			assertNoGrants(t, store, 13)
			if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "admin"); err != nil {
				t.Fatalf("成功 resync 失败: %v", err)
			}
			assertNoGrants(t, store, 13)
			if snap := gw.SpecSnapshot(row.ID); snap == nil || snap.Hash != specHash(content) {
				t.Errorf("成功 resync 未装入当前 spec 快照: %+v", snap)
			}
		})
	}
}

func TestSyncBaseURLDriftDoesNotRepeatedlyRevoke(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	content := fixtureSpec(t)
	p := writeSpec(t, root, "svc.yaml", content)
	store, _ := newTestStore(t)
	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	base := mcp.ManifestSource{
		Name: "svc_i", SpecPath: p, BaseURL: "https://api.example.test",
		AuthMode: "none", Enabled: true,
	}
	if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{base}, "admin"); err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	row := serverByName(t, store, base.Name)
	if row == nil {
		t.Fatal("未建行")
	}
	if err := store.ReplaceKeyMCPServers(ctx, 17,
		[]model.APIKeyMCPServer{{MCPServerID: row.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("建授权行失败: %v", err)
	}
	// 清单声明的 base_url 与库内管理员自有值不同：字段边界不更新该列，
	// 因此漂移本身不能每次 resync 都解绑授权。
	drift := base
	drift.BaseURL = "https://changed.example.test"
	for round := 1; round <= 2; round++ {
		if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{drift}, "admin"); err != nil {
			t.Fatalf("第 %d 次漂移 resync 失败: %v", round, err)
		}
		grants, err := store.ListKeyMCPServers(ctx, 17)
		if err != nil || len(grants) != 1 {
			t.Errorf("第 %d 次漂移 resync 误删授权: %+v err=%v", round, grants, err)
		}
	}
	// spec 内容变化仍按 hash 解绑，不受 base_url 漂移影响。
	writeSpec(t, root, "svc.yaml", strings.Replace(content, "健康检查", "健康检查（改）", 1))
	if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{drift}, "admin"); err != nil {
		t.Fatalf("内容变化 resync 失败: %v", err)
	}
	assertNoGrants(t, store, 17)
}

func TestSyncAuditFailureIsSystemicAndRetriesNextRound(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := writeSpec(t, root, "svc.yaml", fixtureSpec(t))
	src := mcp.ManifestSource{
		Name: "svc_j", SpecPath: p, BaseURL: "https://api.example.test",
		AuthMode: "none", Enabled: true,
	}
	store, dsn := newTestStore(t)
	db := openReadDB(t, dsn)
	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})

	// 让配置审计写入必然失败：落库与审计必须同时回滚。
	if err := db.Exec("ALTER TABLE admin_audit_logs RENAME TO admin_audit_logs_hidden").Error; err != nil {
		t.Fatalf("制造审计失败失败: %v", err)
	}
	res, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "admin")
	if err == nil {
		t.Fatal("审计写失败必须作为系统性 error 返回，不能折算成跳过")
	}
	if res.Created != 0 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Errorf("失败时计数自相矛盾: %+v", res)
	}
	if serverByName(t, store, src.Name) != nil {
		t.Error("审计失败时行必须随事务回滚")
	}
	if err := db.Exec("ALTER TABLE admin_audit_logs_hidden RENAME TO admin_audit_logs").Error; err != nil {
		t.Fatalf("恢复审计表失败: %v", err)
	}
	again, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "admin")
	if err != nil || again.Created != 1 || again.Skipped != 0 {
		t.Fatalf("下一轮同步未补齐: %+v err=%v", again, err)
	}
	logs, _, err := store.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{})
	if err != nil {
		t.Fatalf("读审计失败: %v", err)
	}
	creates := 0
	for _, log := range logs {
		if log.Action == "create" && log.ResourceName == src.Name {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("补齐后应恰有一条 create 审计, got %d, logs=%+v", creates, logs)
	}
}

// TestParseManifestRejectsTopLevelArray：顶层数组没有 sources 键，按类型错误拒绝；
// JSON 分支只认对象形态，不再误以为支持数组形态的「YAML/JSON 同构」。
func TestParseManifestRejectsTopLevelArray(t *testing.T) {
	for _, doc := range []string{
		`[]`,
		`[{"name":"svc_a","spec_path":"/srv/spec.yaml"}]`,
		"- name: svc_a\n  spec_path: /srv/spec.yaml\n",
	} {
		sources, err := mcp.ParseManifest([]byte(doc))
		if err == nil || sources != nil {
			t.Errorf("顶层数组应被拒绝: doc=%q sources=%+v err=%v", doc, sources, err)
		}
	}
	// 对象形态仍同构，显式空数组仍是有意识清空。
	for _, doc := range []string{`{"sources":[]}`, "sources: []\n",
		`{"sources":[{"name":"svc_a","spec_path":"/srv/spec.yaml"}]}`} {
		if _, err := mcp.ParseManifest([]byte(doc)); err != nil {
			t.Errorf("合法清单形态被误拒: doc=%q err=%v", doc, err)
		}
	}
}

// TestSyncBadEntryKeepsExistingRowEnabled 固定刻意的保守语义：坏条目仍计入
// present，单条失败时不停用已有 manifest 行（启动期撤销已作兜底）。
func TestSyncBadEntryKeepsExistingRowEnabled(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	good := writeSpec(t, root, "good.yaml", fixtureSpec(t))
	bad := writeSpec(t, root, "bad.yaml", "not an openapi document")
	gw, store := newSyncGateway(t, root)
	src := mcp.ManifestSource{
		Name: "svc_keep", SpecPath: good, BaseURL: "https://api.example.test", Enabled: true,
	}
	if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "admin"); err != nil {
		t.Fatalf("首次同步失败: %v", err)
	}
	row := serverByName(t, store, src.Name)
	if row == nil || !row.Enabled {
		t.Fatalf("预置启用行缺失: %+v", row)
	}
	broken := src
	broken.SpecPath = bad
	res, err := gw.SyncManifest(ctx, []mcp.ManifestSource{broken}, "admin")
	if err != nil {
		t.Fatalf("坏条目不得阻断同步: %v", err)
	}
	if res.Skipped != 1 || res.Disabled != 0 || res.Created != 0 || len(res.Errors) != 1 {
		t.Fatalf("坏条目应跳过且不停用: %+v", res)
	}
	after := serverByName(t, store, src.Name)
	if after == nil || after.ID != row.ID || !after.Enabled {
		t.Errorf("坏条目误停用已有行: %+v", after)
	}
}

// TestSyncManifestConcurrentPhaseTwoIsSerialized：并发 import 与启动同步的阶段二
// 串行化，不撞唯一键、不重复写 create 审计。
func TestSyncManifestConcurrentPhaseTwoIsSerialized(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := writeSpec(t, root, "svc.yaml", fixtureSpec(t))
	gw, store := newSyncGateway(t, root)
	sources := []mcp.ManifestSource{{
		Name: "svc_conc", SpecPath: p, BaseURL: "https://api.example.test", Enabled: true,
	}}
	const rounds = 4
	errs := make(chan error, rounds)
	var wg sync.WaitGroup
	for i := 0; i < rounds; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := gw.SyncManifest(ctx, sources, "admin")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("并发同步失败: %v", err)
		}
	}
	rows, err := store.ListMCPServers(ctx, false)
	if err != nil || len(rows) != 1 {
		t.Fatalf("并发同步应恰好建一行: rows=%+v err=%v", rows, err)
	}
	logs, _, err := store.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{})
	if err != nil {
		t.Fatalf("读审计失败: %v", err)
	}
	creates := 0
	for _, log := range logs {
		if log.Action == "create" && log.ResourceName == "svc_conc" {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("create 审计应恰有一条, got %d, logs=%+v", creates, logs)
	}
}

// TestSyncStartupActorSecondResyncKeepsNewGrants：第二次 system/startup resync
// 不得再触发启动期全量撤销（标记已消耗、快照 hash 未变）。
func TestSyncStartupActorSecondResyncKeepsNewGrants(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := writeSpec(t, root, "svc.yaml", fixtureSpec(t))
	src := mcp.ManifestSource{
		Name: "svc_second", SpecPath: p, BaseURL: "https://api.example.test",
		AuthMode: "none", Enabled: true,
	}
	store, _ := newTestStore(t)
	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "system/startup"); err != nil {
		t.Fatalf("首次启动同步失败: %v", err)
	}
	row := serverByName(t, store, src.Name)
	if row == nil {
		t.Fatal("未建行")
	}
	if err := store.ReplaceKeyMCPServers(ctx, 19,
		[]model.APIKeyMCPServer{{MCPServerID: row.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("建授权行失败: %v", err)
	}
	res, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "system/startup")
	if err != nil || res.Created != 0 || res.Updated != 0 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("第二次启动 actor resync 结果 = %+v err=%v", res, err)
	}
	grants, err := store.ListKeyMCPServers(ctx, 19)
	if err != nil || len(grants) != 1 {
		t.Errorf("第二次启动 actor resync 误删授权: %+v err=%v", grants, err)
	}
}

// TestSyncAuditMasksBaseURL：base_url 整体掩码，不落完整地址；
// 带 query 的敏感值掩码另由 buildSyncAudit 白盒用例与 TestSyncWritesConfigAudit 覆盖。
func TestSyncAuditMasksBaseURL(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := writeSpec(t, root, "svc.yaml", fixtureSpec(t))
	gw, store := newSyncGateway(t, root)
	src := mcp.ManifestSource{
		Name: "svc_mask", SpecPath: p,
		BaseURL: "https://api.example.test/v1", AuthMode: "none", Enabled: true,
	}
	if _, err := gw.SyncManifest(ctx, []mcp.ManifestSource{src}, "admin"); err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	logs, _, err := store.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{})
	if err != nil {
		t.Fatalf("读审计失败: %v", err)
	}
	found := false
	for _, log := range logs {
		if log.Action != "create" || log.ResourceName != src.Name {
			continue
		}
		if strings.Contains(log.ChangesJSON, src.BaseURL) {
			t.Errorf("审计回显了 query 或完整地址: %s", log.ChangesJSON)
		}
		var changes []struct {
			Field string `json:"field"`
			After any    `json:"after"`
		}
		if err := json.Unmarshal([]byte(log.ChangesJSON), &changes); err != nil {
			t.Fatalf("审计 changes 非法: %v", err)
		}
		for _, change := range changes {
			if change.Field == "base_url" {
				found = true
				if change.After != "***" {
					t.Errorf("base_url 未整体掩码: %v", change.After)
				}
			}
		}
	}
	if !found {
		t.Error("create 审计缺少 base_url 字段")
	}
}

// TestReadAndParseSpec：导出入口把读取与解析收敛为单一来源，nil 策略 fail-closed。
func TestReadAndParseSpec(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	content := fixtureSpec(t)
	p := writeSpec(t, root, "svc.yaml", content)
	bad := writeSpec(t, root, "bad.yaml", "not an openapi document")
	src := &mcp.SpecSource{SpecRoot: root}
	spec, err := mcp.ReadAndParseSpec(ctx, src, p)
	if err != nil || spec == nil || spec.Hash != specHash(content) {
		t.Fatalf("读取并解析失败: spec=%+v err=%v", spec, err)
	}
	for _, tc := range []struct {
		name   string
		source *mcp.SpecSource
		path   string
	}{
		{"invalid spec", src, bad},
		{"nil source", nil, p},
		{"missing spec", src, filepath.Join(root, "missing.yaml")},
	} {
		if _, err := mcp.ReadAndParseSpec(ctx, tc.source, tc.path); err == nil {
			t.Errorf("%s 应返回错误", tc.name)
		}
	}
}

// TestSpecSourceGetterAndNilReset：getter 返回注入策略，SetSpecSource(nil) 回到严格默认。
func TestSpecSourceGetterAndNilReset(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	p := writeSpec(t, root, "svc.yaml", fixtureSpec(t))
	store, _ := newTestStore(t)
	gw := mcp.NewGateway(store)
	if gw.SpecSource() != nil {
		t.Error("未装配时 getter 应返回 nil")
	}
	injected := &mcp.SpecSource{SpecRoot: root}
	gw.SetSpecSource(injected)
	if got := gw.SpecSource(); got != injected || got.SpecRoot != root {
		t.Fatalf("getter 未返回注入策略: %+v", got)
	}
	if _, _, err := gw.SpecSource().ReadSpec(ctx, p); err != nil {
		t.Errorf("注入 root 后本地规格应可读: %v", err)
	}
	gw.SetSpecSource(nil)
	if gw.SpecSource() != nil {
		t.Error("SetSpecSource(nil) 后 getter 应返回 nil")
	}
	if _, err := mcp.ReadAndParseSpec(ctx, gw.SpecSource(), p); err == nil {
		t.Error("回到严格默认后本地 spec 必须 fail-closed 拒绝")
	}
}
