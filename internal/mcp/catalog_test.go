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

// 工具目录的白盒测试：用同一 SDK 起真的 MCP 上游，验证 cursor 翻页、缓存键与并发上限。
package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"

	"github.com/tencentcloud/aigate/internal/model"
)

// catalogUpstream 是带 tools/list 计数与并发观测的 httptest 上游。
type catalogUpstream struct {
	url         string
	listCalls   atomic.Int64
	initCalls   atomic.Int64
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
}

// startCatalogUpstream 起一台真实的 Streamable HTTP MCP 上游；delay 用于放大并发窗口。
func startCatalogUpstream(t *testing.T, sdkServer *mcp.Server, delay time.Duration) *catalogUpstream {
	t.Helper()
	up := &catalogUpstream{}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return sdkServer }, nil)
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream request: %v", err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		isList := bytes.Contains(body, []byte(`"method":"tools/list"`))
		isInit := bytes.Contains(body, []byte(`"method":"initialize"`))
		if isList {
			up.listCalls.Add(1)
		}
		if isInit {
			up.initCalls.Add(1)
		}
		// initialize 与 tools/list 都占用上游 fan-out 槽位，两者一起计入并发观测。
		if isList || isInit {
			cur := up.inFlight.Add(1)
			for {
				old := up.maxInFlight.Load()
				if cur <= old || up.maxInFlight.CompareAndSwap(old, cur) {
					break
				}
			}
			if delay > 0 {
				time.Sleep(delay)
			}
			// 在进入 SDK handler 前扣减：SSE 响应会在 handler 返回前 flush，客户端收到响应后
			// 即可释放并发槽并发起下一请求，若把 handler 收尾时间计入会在高负载下虚高并发数。
			up.inFlight.Add(-1)
		}
		handler.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(wrapped)
	t.Cleanup(srv.Close)
	up.url = srv.URL
	return up
}

// newPagedSDKUpstream 构造注册了若干工具、按 pageSize 分页、可声明 ttlMs 的上游服务端。
func newPagedSDKUpstream(names []string, pageSize, ttlMS int) *mcp.Server {
	opts := &mcp.ServerOptions{PageSize: pageSize}
	if ttlMS > 0 {
		opts.SetCacheable = func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) { c.TTLMs = ttlMS }
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "catalog-upstream", Version: "v0.1.0"}, opts)
	for _, name := range names {
		mcp.AddTool(s, &mcp.Tool{Name: name},
			func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{}, nil, nil
			})
	}
	return s
}

// newCatalogServer 构造一台 none/credential 模式的服务器视图。
func newCatalogServer(id uint, name, url string, credID uint) *Server {
	srv := &Server{
		ID: id, Name: name, Prefix: name, Transport: "http", URL: url,
		AuthMode: "none", CustomHeaders: map[string]string{}, TimeoutSeconds: 60,
	}
	if credID > 0 {
		srv.AuthMode = "credential"
		srv.CredentialID = credID
	}
	return srv
}

func newCatalogScope(servers ...*Server) *Scope {
	return &Scope{KeyID: 42, UserID: 7, GroupID: 3, RequestID: "req-1", Servers: servers}
}

func catalogToolNames(tools []*mcp.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}

// openAPICatalogYAML 是目录分支用的小规格：两个 tag 组、各两个显式 operationId 的操作。
const openAPICatalogYAML = `openapi: 3.0.3
paths:
  /alpha/a:
    get:
      operationId: alpha_read
      tags: [alpha]
      summary: 读取 A
  /alpha/b:
    post:
      operationId: alpha_write
      tags: [alpha]
      summary: 创建 B
  /beta/c:
    get:
      operationId: beta_read
      tags: [beta]
      summary: 读取 C
  /beta/d:
    delete:
      operationId: beta_delete
      tags: [beta]
      summary: 删除 D
`

func openAPICatalogSpec(t *testing.T) *OpenAPISpec {
	t.Helper()
	spec, err := ParseOpenAPISpec([]byte(openAPICatalogYAML), true)
	if err != nil {
		t.Fatalf("解析目录小规格失败: %v", err)
	}
	return spec
}

// newOpenAPICatalogServer 构造一台 openapi 型运行时视图；URL 按运行时视图口径填 BaseURL。
func newOpenAPICatalogServer(id uint) *Server {
	return &Server{
		ID: id, Name: "spec_local", Prefix: "spec_local", Transport: "openapi",
		SpecPath: "/tmp/specs/local.yaml", BaseURL: "https://api.example.test",
		Source: "manual", URL: "https://api.example.test",
		AuthMode: "none", CustomHeaders: map[string]string{}, TimeoutSeconds: 60,
	}
}

func catalogOperationEnum(t *testing.T, tool *mcp.Tool) []string {
	t.Helper()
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
	if !ok {
		t.Fatalf("operation enum 类型 = %T", operation["enum"])
	}
	return enum
}

// TestFetchCatalogOpenAPIBranch 断言 openapi 型服务器不连 MCP 上游、返回本地组工具，
// 且分支位于 catalogFetchSem 占槽之后，不绕过 maxCatalogConcurrency。
func TestFetchCatalogOpenAPIBranch(t *testing.T) {
	store := newUpstreamTestStore(t)
	g := NewGateway(store)
	srv := newOpenAPICatalogServer(31)
	g.SetSpecSnapshot(srv.ID, openAPICatalogSpec(t))
	scope := newCatalogScope(srv)

	// upstreamTransport 明确拒绝 openapi transport：能成功返回组工具即证明没走 connectUpstream。
	entry, err := g.fetchCatalog(context.Background(), srv, scope)
	if err != nil {
		t.Fatalf("fetchCatalog(openapi): %v", err)
	}
	if got, want := catalogToolNames(entry.tools), []string{"alpha", "beta"}; !slices.Equal(got, want) {
		t.Fatalf("组工具 = %v, want %v", got, want)
	}
	alphaOps := catalogOperationEnum(t, entry.tools[0])
	betaOps := catalogOperationEnum(t, entry.tools[1])
	if got, want := alphaOps, []string{"alpha_read", "alpha_write"}; !slices.Equal(got, want) {
		t.Errorf("alpha 的 operation 枚举 = %v, want %v", got, want)
	}
	// 组工具枚举按 operationId 字典序生成，beta_delete 排在 beta_read 之前。
	if got, want := betaOps, []string{"beta_delete", "beta_read"}; !slices.Equal(got, want) {
		t.Errorf("beta 的 operation 枚举 = %v, want %v", got, want)
	}
	// 跨组 operation 不得串组：alpha 组不得列出 beta 组的任何操作。
	for _, op := range betaOps {
		if slices.Contains(alphaOps, op) {
			t.Errorf("alpha 组的 operation 枚举混入 beta 操作 %q", op)
		}
	}
	if entry.ttlMS != 0 {
		t.Errorf("ttlMS = %d, want 0（本地目录无上游 TTL 提示）", entry.ttlMS)
	}
	if len(entry.outcomes) != 0 {
		t.Errorf("outcomes = %v, want 空", entry.outcomes)
	}

	// 占满全局槽位：openapi 分支必须等占槽，不得绕过并发上限。
	g.invalidateCatalog()
	for i := 0; i < maxCatalogConcurrency; i++ {
		catalogFetchSem <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < maxCatalogConcurrency; i++ {
			<-catalogFetchSem
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := g.fetchCatalog(ctx, srv, scope); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("并发槽占满时 openapi 分支错误 = %v, want context.DeadlineExceeded（须等占槽，不得绕过 maxCatalogConcurrency）", err)
	}
}

// TestFetchCatalogOpenAPIMissingSnapshot 断言缺少解析快照时归既有封闭 outcome unreachable。
func TestFetchCatalogOpenAPIMissingSnapshot(t *testing.T) {
	store := newUpstreamTestStore(t)
	g := NewGateway(store)
	srv := newOpenAPICatalogServer(32)
	entry, err := g.fetchCatalog(context.Background(), srv, newCatalogScope(srv))
	if err == nil {
		t.Fatal("缺少 spec 快照时 fetchCatalog 仍成功")
	}
	if got := entry.outcomes[srv.Name]; got != "unreachable" {
		t.Errorf("outcome = %q, want unreachable", got)
	}
	if len(entry.tools) != 0 {
		t.Errorf("失败目录有 %d 个工具, want 0", len(entry.tools))
	}
	if entry.ttlMS != 0 {
		t.Errorf("ttlMS = %d, want 0", entry.ttlMS)
	}
}

// TestFetchCatalogOpenAPIEmptyAllowedOps 是 T4 §6.1 契约的回归：逐组 operation 白名单为空时
// 必须直接返回空目录，不得以空 allowedOps 调 specCatalog（那是管理面预览、完全不裁剪）。
func TestFetchCatalogOpenAPIEmptyAllowedOps(t *testing.T) {
	store := newUpstreamTestStore(t)
	g := NewGateway(store)
	srv := newOpenAPICatalogServer(34)
	// allowlist 的 op 级条目会命中组工具名，denylist 的 op 级条目不隐藏组工具；
	// 两层叠加后逐组白名单为空，但 filterTools 仍会保留 alpha 组工具。
	srv.ToolAllowlist = []string{"alpha:alpha_read"}
	srv.ToolDenylist = []string{"alpha:alpha_read"}
	g.SetSpecSnapshot(srv.ID, openAPICatalogSpec(t))
	if got := filterTools([]*mcp.Tool{{Name: "alpha"}}, srv, nil); len(got) != 1 {
		t.Fatalf("回归前提不成立：filterTools 未保留组工具 = %v", got)
	}

	entry, err := g.fetchCatalog(context.Background(), srv, newCatalogScope(srv))
	assertEmptyOpenAPICatalog(t, entry, err)

	// 密钥级 op 级条目与服务器级 op 级条目无交集时同样必须得到空目录。
	srv.ToolDenylist = nil
	ctx := context.Background()
	key := &model.APIKey{
		Name: "catalog-key", UserID: 7, GroupID: 3,
		ProxyTokenHash: model.HashToken("catalog-key"), ProxyTokenPrefix: "catalog", Enabled: true,
	}
	if err := store.CreateAPIKeyWithServiceModels(ctx, key, nil); err != nil {
		t.Fatalf("CreateAPIKeyWithServiceModels: %v", err)
	}
	if err := store.ReplaceKeyMCPServers(ctx, key.ID, []model.APIKeyMCPServer{
		{MCPServerID: srv.ID, AllowedTools: `["beta:beta_read"]`},
	}); err != nil {
		t.Fatalf("ReplaceKeyMCPServers: %v", err)
	}
	g.invalidateCatalog()
	scope := &Scope{KeyID: key.ID, UserID: 7, GroupID: 3, Servers: []*Server{srv}}
	entry, err = g.fetchCatalog(ctx, srv, scope)
	assertEmptyOpenAPICatalog(t, entry, err)
}

func assertEmptyOpenAPICatalog(t *testing.T, entry catalogEntry, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("空白名单的 fetchCatalog: %v", err)
	}
	if len(entry.tools) != 0 {
		t.Errorf("空白名单返回工具 %v, want 空目录", catalogToolNames(entry.tools))
	}
	if len(entry.outcomes) != 0 {
		t.Errorf("空白名单返回 outcomes = %v, want 空", entry.outcomes)
	}
	if entry.ttlMS != 0 {
		t.Errorf("空白名单返回 ttlMS = %d, want 0", entry.ttlMS)
	}
}

// TestSnapshotSharedAcrossScopes 断言两个 scope 共用同一份解析快照：不按 scope 重复解析，
// 也不把按 scope 裁剪后的目录写进缓存内容。
func TestSnapshotSharedAcrossScopes(t *testing.T) {
	store := newUpstreamTestStore(t)
	g := NewGateway(store)
	spec := openAPICatalogSpec(t)
	srv := newOpenAPICatalogServer(35)
	g.SetSpecSnapshot(srv.ID, spec)
	scopeA := &Scope{KeyID: 11, UserID: 1, GroupID: 1, Servers: []*Server{srv}}
	scopeB := &Scope{KeyID: 22, UserID: 2, GroupID: 2, Servers: []*Server{srv}}

	entryA, err := g.fetchCatalog(context.Background(), srv, scopeA)
	if err != nil {
		t.Fatalf("fetchCatalog(scope A): %v", err)
	}
	entryB, err := g.fetchCatalog(context.Background(), srv, scopeB)
	if err != nil {
		t.Fatalf("fetchCatalog(scope B): %v", err)
	}
	if !slices.Equal(catalogToolNames(entryA.tools), catalogToolNames(entryB.tools)) {
		t.Errorf("两个 scope 的组工具不一致: %v vs %v", catalogToolNames(entryA.tools), catalogToolNames(entryB.tools))
	}
	if got := g.SpecSnapshot(srv.ID); got != spec {
		t.Errorf("两个 scope 后快照指针被替换: %p, want %p", got, spec)
	}
	g.specMu.RLock()
	snapshots := len(g.specSnapshots)
	g.specMu.RUnlock()
	if snapshots != 1 {
		t.Errorf("进程内快照数 = %d, want 1（只解析一次）", snapshots)
	}
	// 同一 (serverID, specHash) 再解析一次也不替换共享快照。
	g.SetSpecSnapshot(srv.ID, openAPICatalogSpec(t))
	if got := g.SpecSnapshot(srv.ID); got != spec {
		t.Error("同 hash 的重复解析替换了共享快照")
	}
	c := g.catalogCache()
	c.mu.Lock()
	cached := len(c.entries)
	c.mu.Unlock()
	if cached != 0 {
		t.Errorf("目录缓存写入了 %d 份按 scope 裁剪的内容, want 0（裁剪逐请求现算）", cached)
	}
}

// TestFetchCatalogFollowsUpstreamCursor 断言上游 cursor 分页被翻完，且缓存只存完整目录。
func TestFetchCatalogFollowsUpstreamCursor(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	up := startCatalogUpstream(t, newPagedSDKUpstream([]string{"alpha", "beta", "gamma"}, 1, 0), 0)
	g := NewGateway(store)
	srv := newCatalogServer(7, "git", up.url, 0)
	scope := newCatalogScope(srv)

	entry, err := g.fetchCatalog(context.Background(), srv, scope)
	if err != nil {
		t.Fatalf("fetchCatalog: %v", err)
	}
	if got, want := catalogToolNames(entry.tools), []string{"alpha", "beta", "gamma"}; !slices.Equal(got, want) {
		t.Errorf("catalog tools = %v, want %v (all cursor pages)", got, want)
	}
	if got := up.listCalls.Load(); got != 3 {
		t.Errorf("upstream tools/list calls = %d, want 3 pages", got)
	}
	// 第二次命中网关缓存：不再发 tools/list，返回的仍是完整目录。
	entry2, err := g.fetchCatalog(context.Background(), srv, scope)
	if err != nil {
		t.Fatalf("fetchCatalog (cached): %v", err)
	}
	if got := catalogToolNames(entry2.tools); len(got) != 3 {
		t.Errorf("cached catalog tools = %v, want the full 3-tool catalog", got)
	}
	if got := up.listCalls.Load(); got != 3 {
		t.Errorf("upstream tools/list calls after cache hit = %d, want 3", got)
	}
}

// TestCatalogCacheKeyByCredential 断言同一 serverID 下不同凭据指纹各拉一次且目录不串。
func TestCatalogCacheKeyByCredential(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	credA := mustCreateUpstreamCredential(t, store, true,
		model.SecretItem{Key: "X-Api-Key", Value: "secret-a", Location: model.SecretLocationHeader})
	credB := mustCreateUpstreamCredential(t, store, true,
		model.SecretItem{Key: "X-Api-Key", Value: "secret-b", Location: model.SecretLocationHeader})

	// 上游按注入的凭据头返回不同工具名；没有凭据指纹维度时第二次会命中第一次的目录。
	sdkServer := mcp.NewServer(&mcp.Implementation{Name: "credential-upstream", Version: "v0.1.0"}, nil)
	sdkServer.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/list" {
				return next(ctx, method, req)
			}
			value := "missing"
			if extra := req.GetExtra(); extra != nil {
				value = extra.Header.Get("X-Api-Key")
			}
			return &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "tool-" + value}}}, nil
		}
	})
	up := startCatalogUpstream(t, sdkServer, 0)
	g := NewGateway(store)
	scope := newCatalogScope(newCatalogServer(7, "git", up.url, credA))

	srvA := newCatalogServer(7, "git", up.url, credA)
	entryA, err := g.fetchCatalog(context.Background(), srvA, scope)
	if err != nil {
		t.Fatalf("fetchCatalog (credential A): %v", err)
	}
	srvB := newCatalogServer(7, "git", up.url, credB)
	entryB, err := g.fetchCatalog(context.Background(), srvB, scope)
	if err != nil {
		t.Fatalf("fetchCatalog (credential B): %v", err)
	}
	if got, want := catalogToolNames(entryA.tools), []string{"tool-secret-a"}; !slices.Equal(got, want) {
		t.Errorf("credential A catalog = %v, want %v", got, want)
	}
	if got, want := catalogToolNames(entryB.tools), []string{"tool-secret-b"}; !slices.Equal(got, want) {
		t.Errorf("credential B catalog = %v, want %v", got, want)
	}
	if got := up.listCalls.Load(); got != 2 {
		t.Errorf("upstream tools/list calls = %d, want 2 (one per credential fingerprint)", got)
	}
}

// TestCatalogCacheKeyByBearerCredential 断言 bearer 模式的凭据状态也进入缓存键：
// 凭据停用后目录必须重新解析凭据并失败，不得命中旧目录。
func TestCatalogCacheKeyByBearerCredential(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	credID := mustCreateUpstreamCredential(t, store, true,
		model.SecretItem{Key: "api_key", Value: "ghp_token", Location: model.SecretLocationHeader})
	up := startCatalogUpstream(t, newPagedSDKUpstream([]string{"alpha"}, 1000, 0), 0)
	g := NewGateway(store)
	srv := newCatalogServer(18, "git", up.url, credID)
	srv.AuthMode = "bearer"
	scope := newCatalogScope(srv)

	if _, err := g.fetchCatalog(context.Background(), srv, scope); err != nil {
		t.Fatalf("fetchCatalog (bearer credential): %v", err)
	}
	if got := up.listCalls.Load(); got != 1 {
		t.Fatalf("upstream tools/list calls = %d, want 1", got)
	}
	if _, err := store.UpdateCredential(context.Background(), credID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable credential: %v", err)
	}
	entry, err := g.fetchCatalog(context.Background(), srv, scope)
	if err == nil {
		t.Fatal("fetchCatalog succeeded with a disabled bearer credential")
	}
	if got := entry.outcomes[srv.Name]; got != "unauthorized" {
		t.Errorf("outcome = %q, want unauthorized", got)
	}
	if got := up.listCalls.Load(); got != 1 {
		t.Errorf("upstream tools/list calls = %d, want 1 (cache must miss after credential change)", got)
	}
}

// TestCatalogConcurrencyAndTTL 断言 maxCatalogConcurrency 生效、ttl_ms 小于 60s 时提前过期。
func TestCatalogConcurrencyAndTTL(t *testing.T) {
	t.Run("concurrency", func(t *testing.T) {
		allowLoopbackUpstreams(t)
		store := newUpstreamTestStore(t)
		up := startCatalogUpstream(t, newPagedSDKUpstream([]string{"alpha"}, 1000, 0), 80*time.Millisecond)
		g := NewGateway(store)
		servers := make([]*Server, 0, maxCatalogConcurrency+8)
		for i := 0; i < maxCatalogConcurrency+8; i++ {
			servers = append(servers, newCatalogServer(uint(i+1), "srv", up.url, 0))
		}
		scope := newCatalogScope(servers...)

		var wg sync.WaitGroup
		errs := make(chan error, len(servers))
		for _, srv := range servers {
			wg.Add(1)
			go func(srv *Server) {
				defer wg.Done()
				entry, err := g.fetchCatalog(context.Background(), srv, scope)
				if err != nil {
					errs <- err
					return
				}
				if len(entry.tools) != 1 {
					errs <- fmt.Errorf("server %d returned %d tools, want 1", srv.ID, len(entry.tools))
				}
			}(srv)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("concurrent fetchCatalog: %v", err)
		}
		if got := up.initCalls.Load(); got != int64(len(servers)) {
			t.Errorf("upstream initialize calls = %d, want %d (握手确实被观测)", got, len(servers))
		}
		if got, want := up.maxInFlight.Load(), int64(maxCatalogConcurrency); got > want {
			t.Errorf("max concurrent initialize + tools/list = %d, want <= %d", got, want)
		}
		if got := up.maxInFlight.Load(); got < 2 {
			t.Errorf("max concurrent initialize + tools/list = %d, want real fan-out (>= 2)", got)
		}
	})

	t.Run("ttl", func(t *testing.T) {
		allowLoopbackUpstreams(t)
		store := newUpstreamTestStore(t)
		up := startCatalogUpstream(t, newPagedSDKUpstream([]string{"alpha"}, 1000, 150), 0)
		g := NewGateway(store)
		srv := newCatalogServer(9, "git", up.url, 0)
		scope := newCatalogScope(srv)

		entry, err := g.fetchCatalog(context.Background(), srv, scope)
		if err != nil {
			t.Fatalf("fetchCatalog: %v", err)
		}
		if entry.ttlMS != 150 {
			t.Errorf("entry.ttlMS = %d, want 150", entry.ttlMS)
		}
		if _, err := g.fetchCatalog(context.Background(), srv, scope); err != nil {
			t.Fatalf("fetchCatalog (fresh cache): %v", err)
		}
		if got := up.listCalls.Load(); got != 1 {
			t.Errorf("tools/list calls within ttl = %d, want 1", got)
		}
		time.Sleep(220 * time.Millisecond)
		if _, err := g.fetchCatalog(context.Background(), srv, scope); err != nil {
			t.Fatalf("fetchCatalog (expired cache): %v", err)
		}
		if got := up.listCalls.Load(); got != 2 {
			t.Errorf("tools/list calls after ttl_ms expired = %d, want 2", got)
		}
	})
}

// TestInvalidateCatalog 断言显式失效后下一次重新拉上游目录。
func TestInvalidateCatalog(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	up := startCatalogUpstream(t, newPagedSDKUpstream([]string{"alpha"}, 1000, 0), 0)
	g := NewGateway(store)
	srv := newCatalogServer(11, "git", up.url, 0)
	scope := newCatalogScope(srv)

	if _, err := g.fetchCatalog(context.Background(), srv, scope); err != nil {
		t.Fatalf("fetchCatalog: %v", err)
	}
	g.invalidateCatalog()
	if _, err := g.fetchCatalog(context.Background(), srv, scope); err != nil {
		t.Fatalf("fetchCatalog after invalidate: %v", err)
	}
	if got := up.listCalls.Load(); got != 2 {
		t.Errorf("tools/list calls after invalidate = %d, want 2", got)
	}
}

// TestFetchCatalogOutcomeKinds 断言 §8.9 的 timeout 与 unauthorized 归类。
func TestFetchCatalogOutcomeKinds(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		allowLoopbackUpstreams(t)
		store := newUpstreamTestStore(t)
		up := startCatalogUpstream(t, newPagedSDKUpstream([]string{"alpha"}, 1000, 0), 1200*time.Millisecond)
		g := NewGateway(store)
		srv := newCatalogServer(13, "git", up.url, 0)
		srv.TimeoutSeconds = 1
		entry, err := g.fetchCatalog(context.Background(), srv, newCatalogScope(srv))
		if err == nil {
			t.Fatal("fetchCatalog succeeded past timeout_seconds")
		}
		if got := entry.outcomes[srv.Name]; got != "timeout" {
			t.Errorf("outcome = %q, want timeout", got)
		}
	})

	t.Run("unauthorized", func(t *testing.T) {
		allowLoopbackUpstreams(t)
		store := newUpstreamTestStore(t)
		credID := mustCreateUpstreamCredential(t, store, false,
			model.SecretItem{Key: "X-Api-Key", Value: "secret", Location: model.SecretLocationHeader})
		up := startCatalogUpstream(t, newPagedSDKUpstream([]string{"alpha"}, 1000, 0), 0)
		g := NewGateway(store)
		srv := newCatalogServer(14, "git", up.url, credID)
		entry, err := g.fetchCatalog(context.Background(), srv, newCatalogScope(srv))
		if err == nil {
			t.Fatal("fetchCatalog succeeded with a disabled credential")
		}
		if got := entry.outcomes[srv.Name]; got != "unauthorized" {
			t.Errorf("outcome = %q, want unauthorized", got)
		}
	})

	t.Run("upstream rejects credentials", func(t *testing.T) {
		allowLoopbackUpstreams(t)
		store := newUpstreamTestStore(t)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer up.Close()
		g := NewGateway(store)
		srv := newCatalogServer(17, "git", up.URL, 0)
		entry, err := g.fetchCatalog(context.Background(), srv, newCatalogScope(srv))
		if err == nil {
			t.Fatal("fetchCatalog succeeded against a 401 upstream")
		}
		if got := entry.outcomes[srv.Name]; got != "unauthorized" {
			t.Errorf("outcome = %q, want unauthorized", got)
		}
	})
}

// TestCatalogFailureLogDoesNotLeakUpstreamDetails 断言失败日志只有结构化字段，
// 不落上游 URL/query token/响应体；原始错误仍留给内部 %w 传播。
func TestCatalogFailureLogDoesNotLeakUpstreamDetails(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	g := NewGateway(store)
	const secret = "supersecret-token"
	srv := newCatalogServer(15, "git", "http://127.0.0.1:1/mcp?token="+secret, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	_, err := g.fetchCatalog(ctx, srv, newCatalogScope(srv))
	if err == nil {
		t.Fatal("fetchCatalog succeeded against an unreachable upstream")
	}
	if !strings.Contains(err.Error(), secret) {
		t.Fatalf("internal error chain lost the raw detail: %v", err)
	}
	logged := buf.String()
	if strings.Contains(logged, secret) || strings.Contains(logged, "127.0.0.1:1") {
		t.Errorf("failure log leaked upstream URL/token: %s", logged)
	}
	if !strings.Contains(logged, "outcome=unreachable") {
		t.Errorf("failure log = %q, want a structured outcome field", logged)
	}
}

// TestFetchCatalogFailureOutcome 断言单台失败登记 outcome 且不缓存空目录。
func TestFetchCatalogFailureOutcome(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	g := NewGateway(store)
	// 端口未监听：拨号立即失败，不依赖真实网络。
	srv := newCatalogServer(12, "git", "http://127.0.0.1:1/mcp", 0)
	scope := newCatalogScope(srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	entry, err := g.fetchCatalog(ctx, srv, scope)
	if err == nil {
		t.Fatal("fetchCatalog succeeded against an unreachable upstream")
	}
	if got, want := entry.outcomes[srv.Name], "unreachable"; got != want {
		t.Errorf("outcome = %q, want %q", got, want)
	}
	if len(entry.tools) != 0 {
		t.Errorf("failed catalog has %d tools, want 0", len(entry.tools))
	}
	if !strings.Contains(err.Error(), "git") {
		t.Errorf("err = %q, want it to name the server", err.Error())
	}
}

// TestFetchCatalogCacheHitWithoutConcurrencySlot 断言纯缓存命中不占用 16 槽全局并发上限，
// 16 个卡住的 initialize 不会阻塞后续 tools/list（§8.5 / final review I2）。
func TestFetchCatalogCacheHitWithoutConcurrencySlot(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	up := startCatalogUpstream(t, newPagedSDKUpstream([]string{"alpha"}, 1000, 0), 0)
	g := NewGateway(store)
	srv := newCatalogServer(91, "git", up.url, 0)
	scope := newCatalogScope(srv)
	entry, err := g.fetchCatalog(context.Background(), srv, scope)
	if err != nil {
		t.Fatalf("fetchCatalog: %v", err)
	}
	if got, want := catalogToolNames(entry.tools), []string{"alpha"}; !slices.Equal(got, want) {
		t.Fatalf("catalog tools = %v, want %v", got, want)
	}

	// 占满全局槽位：模拟 16 个卡住的 initialize；纯缓存命中必须立即返回。
	for i := 0; i < maxCatalogConcurrency; i++ {
		catalogFetchSem <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < maxCatalogConcurrency; i++ {
			<-catalogFetchSem
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	cached, err := g.fetchCatalog(ctx, srv, scope)
	if err != nil {
		t.Fatalf("缓存命中被并发槽阻塞: %v", err)
	}
	if got, want := catalogToolNames(cached.tools), []string{"alpha"}; !slices.Equal(got, want) {
		t.Fatalf("cached catalog tools = %v, want %v", got, want)
	}
	if got := up.listCalls.Load(); got != 1 {
		t.Errorf("upstream tools/list calls = %d, want 1（缓存命中不再拉上游）", got)
	}
}

// TestFetchCatalogHTTPHandshakeTimeout 断言 timeout_seconds 作用于 http 传输的 initialize 握手。
func TestFetchCatalogHTTPHandshakeTimeout(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	handler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return newPagedSDKUpstream([]string{"alpha"}, 1000, 0) }, nil)
	// initialize 卡住 2.5 秒后放行；客户端按 timeout_seconds 取消握手时立即退出。
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream request: %v", err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(`"method":"initialize"`)) {
			select {
			case <-time.After(2500 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		handler.ServeHTTP(w, r)
	})
	up := httptest.NewServer(wrapped)
	t.Cleanup(up.Close)

	g := NewGateway(store)
	srv := newCatalogServer(92, "git", up.URL, 0)
	srv.TimeoutSeconds = 1
	entry, err := g.fetchCatalog(context.Background(), srv, newCatalogScope(srv))
	if err == nil {
		t.Fatal("timeout_seconds=1 的 http 握手未被限时，fetchCatalog 仍然成功")
	}
	if got := entry.outcomes[srv.Name]; got != "timeout" {
		t.Errorf("outcome = %q, want timeout", got)
	}
}

// TestHandleListToolsReadsGrantsOnce 断言一次 tools/list 只算一次密钥级授权：
// 多台 openapi 服务器的目录分支与聚合共用同一份，且下一次请求仍逐请求重读。
func TestHandleListToolsReadsGrantsOnce(t *testing.T) {
	store := newUpstreamTestStore(t)
	g := NewGateway(store)
	servers := []*Server{
		newOpenAPICatalogServer(41), newOpenAPICatalogServer(42), newOpenAPICatalogServer(43),
	}
	for _, srv := range servers {
		g.SetSpecSnapshot(srv.ID, openAPICatalogSpec(t))
	}
	ctx := context.Background()
	key := &model.APIKey{
		Name: "grants-once-key", UserID: 7, GroupID: 3,
		ProxyTokenHash: model.HashToken("grants-once-key"), ProxyTokenPrefix: "grants", Enabled: true,
	}
	if err := store.CreateAPIKeyWithServiceModels(ctx, key, nil); err != nil {
		t.Fatalf("CreateAPIKeyWithServiceModels: %v", err)
	}
	replaceGrants := func(allowed string) {
		t.Helper()
		rows := make([]model.APIKeyMCPServer, 0, len(servers))
		for _, srv := range servers {
			rows = append(rows, model.APIKeyMCPServer{MCPServerID: srv.ID, AllowedTools: allowed})
		}
		if err := store.ReplaceKeyMCPServers(ctx, key.ID, rows); err != nil {
			t.Fatalf("ReplaceKeyMCPServers: %v", err)
		}
	}
	replaceGrants(`["alpha:alpha_read"]`)
	scope := newCatalogScope(servers...)
	scope.KeyID = key.ID

	// GORM 查询回调统计 api_key_mcp_servers 的实际读库次数，不经任何缓存或请求级状态。
	var reads atomic.Int64
	const callbackName = "test:count-key-mcp-server-grants"
	if err := store.UnscopedDB().Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "api_key_mcp_servers" {
			reads.Add(1)
		}
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
	t.Cleanup(func() {
		_ = store.UnscopedDB().Callback().Query().After("gorm:query").Remove(callbackName)
	})

	req := &mcp.ServerRequest[*mcp.ListToolsParams]{Params: &mcp.ListToolsParams{}}
	listCtx := context.WithValue(context.Background(), scopeContextKey{}, scope)
	listTools := func() *mcp.ListToolsResult {
		t.Helper()
		res, err := g.handleListTools(listCtx, req)
		if err != nil {
			t.Fatalf("handleListTools: %v", err)
		}
		list, ok := res.(*mcp.ListToolsResult)
		if !ok {
			t.Fatalf("handleListTools 结果类型 = %T", res)
		}
		return list
	}

	first := listTools()
	if got := reads.Load(); got != 1 {
		t.Errorf("首次 tools/list 的授权读库次数 = %d, want 1", got)
	}
	if len(first.Tools) != len(servers) {
		t.Fatalf("首次 tools = %v, want 每台服务器各一个组工具", catalogToolNames(first.Tools))
	}
	if got := catalogOperationEnum(t, first.Tools[0]); !slices.Equal(got, []string{"alpha_read"}) {
		t.Errorf("首次 operation 枚举 = %v, want [alpha_read]", got)
	}

	// 授权变更在下一次 tools/list 立即生效，且仍只多读一次。
	replaceGrants(`["beta:beta_read"]`)
	second := listTools()
	if got := reads.Load(); got != 2 {
		t.Errorf("两次 tools/list 的授权读库次数 = %d, want 2", got)
	}
	if len(second.Tools) != len(servers) {
		t.Fatalf("第二次 tools = %v, want 每台服务器各一个组工具", catalogToolNames(second.Tools))
	}
	if got := catalogOperationEnum(t, second.Tools[0]); !slices.Equal(got, []string{"beta_read"}) {
		t.Errorf("第二次 operation 枚举 = %v, want [beta_read]（授权变更须即时生效）", got)
	}
}
