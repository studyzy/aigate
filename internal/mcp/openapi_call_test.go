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

// 组工具本地调用分发、结构化 URL 构造、出站凭据与审计的白盒测试。
// 需要直接调用未导出的 localCall / buildFinalURL 与共享夹具，故与实现同包。
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
)

// localCallSpec 是三个操作共享一份 (serverID, specHash) 快照的最小夹具。
func localCallSpec() *OpenAPISpec {
	pathID := OpenAPIParam{In: "path", Name: "id", Type: "string", Required: true}
	limit := OpenAPIParam{In: "query", Name: "limit", Type: "integer"}
	trace := OpenAPIParam{In: "header", Name: "X-Trace", Type: "string"}
	return &OpenAPISpec{
		Hash: "spec-hash-1",
		Operations: []OpenAPIOperation{
			{
				ID: "delete_item", Method: "delete", Path: "/v1/items/{id}", Tags: []string{"items"},
				Params: []OpenAPIParam{pathID},
			},
			{
				ID: "put_item", Method: "put", Path: "/v1/items/{id}", Tags: []string{"items"},
				Params: []OpenAPIParam{pathID, limit, trace},
				Body:   &OpenAPIBody{Required: []string{"name"}, Properties: []string{"name", "tag"}},
			},
		},
	}
}

func localCallServer(baseURL string) *Server {
	return &Server{
		ID: 7, Name: "restsvc", Prefix: "restsvc", Transport: "openapi",
		URL: baseURL, BaseURL: baseURL, AuthMode: "none",
		CustomHeaders: map[string]string{}, ToolAllowlist: nil, ToolDenylist: nil,
		TimeoutSeconds: 5,
	}
}

func localCallGateway(store *model.Store) *Gateway {
	return &Gateway{store: store}
}

func localCallGrants() map[uint][]string {
	return map[uint][]string{7: {"items:put_item"}}
}

// restHit 是一次真实 REST 请求的元数据；正文只在测试内断言，绝不进实现日志。
type restHit struct {
	Method   string
	Path     string
	Escaped  string
	RawQuery string
	Header   http.Header
	Body     []byte
}

type restRecorder struct {
	mu   sync.Mutex
	hits []restHit
}

func (r *restRecorder) record(req *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hits = append(r.hits, restHit{
		Method: req.Method, Path: req.URL.Path, Escaped: req.URL.EscapedPath(),
		RawQuery: req.URL.RawQuery, Header: req.Header.Clone(), Body: body,
	})
}

func (r *restRecorder) snapshot() []restHit {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.hits)
}

// logCapture 收集 slog 记录，用于断言本地调用只记录一次且级别跟随审计归类。
type logCapture struct {
	mu      sync.Mutex
	records []slog.Record
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, r.Clone())
	return nil
}

func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func (c *logCapture) localCallRecords() []slog.Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []slog.Record{}
	for _, r := range c.records {
		if strings.HasPrefix(r.Message, "OpenAPI 组工具本地调用") {
			out = append(out, r)
		}
	}
	return out
}

func recordStringAttr(r slog.Record, key string) (string, bool) {
	got, ok := "", false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			got, ok = a.Value.String(), true
			return false
		}
		return true
	})
	return got, ok
}

func startRESTRecorder(t *testing.T, rec *restRecorder, respond func(w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		respond(w, r)
	}))
	t.Cleanup(up.Close)
	return up.URL
}

func textResult(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	data, err := json.Marshal(res.Content[0])
	if err != nil {
		return ""
	}
	var content struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &content); err != nil {
		return ""
	}
	return content.Text
}

func rpcCode(err error) int64 {
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code
	}
	return 0
}

// TestLocalCallRejectsUnauthorizedOperation 断言 operation 级复核在凭据解析与出站之前，
// 未授权归 forbidden、枚举外归 invalid_arguments、快照缺失归 unreachable。
func TestLocalCallRejectsUnauthorizedOperation(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	rec := &restRecorder{}
	base := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})
	srv := localCallServer(base)
	g := localCallGateway(store)

	cases := []struct {
		name, raw, specHash, wantKind string
		wantCode                      int64
	}{
		{"未授权操作", `{"operation":"delete_item","arguments":{"path":{"id":"1"}}}`,
			"spec-hash-1", ErrorKindForbidden, -32602},
		{"枚举外操作", `{"operation":"no_such_operation"}`, "spec-hash-1",
			ErrorKindInvalidArguments, -32602},
		{"快照哈希为空（fail-closed）", `{"operation":"put_item"}`, "",
			ErrorKindUpstreamUnreachable, -32603},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := localCallSpec()
			spec.Hash = tc.specHash
			audit := &model.MCPToolCall{RequestID: "rid-auth"}
			res, err := g.localCall(context.Background(), srv, spec, "items",
				json.RawMessage(tc.raw), localCallGrants(), audit)
			if err == nil || res != nil {
				t.Fatalf("localCall = (%v, %v), want error", res, err)
			}
			if audit.ErrorKind != tc.wantKind {
				t.Errorf("ErrorKind = %q, want %q", audit.ErrorKind, tc.wantKind)
			}
			if got := rpcCode(err); got != tc.wantCode {
				t.Errorf("JSON-RPC code = %d, want %d", got, tc.wantCode)
			}
			if got := len(err.Error()); got > 512 {
				t.Errorf("错误报文 %d 字节，超过 512 B 上限", got)
			}
		})
	}
	// 三种失败都不得触达上游：凭据解析与出站必须在复核之后。
	if hits := rec.snapshot(); len(hits) != 0 {
		t.Fatalf("上游命中 %d 次，越权/非法调用不得出站", len(hits))
	}
	// 快照为 nil 时同样 fail-closed。
	audit := &model.MCPToolCall{}
	res, err := g.localCall(context.Background(), srv, nil, "items",
		json.RawMessage(`{"operation":"put_item"}`), localCallGrants(), audit)
	if err == nil || res != nil || audit.ErrorKind != ErrorKindUpstreamUnreachable {
		t.Fatalf("nil 快照 = (%v, %v, %q), want unreachable", res, err, audit.ErrorKind)
	}
}

// TestFinalURLStructConstructionRejectsHostConfusion 断言最终 URL 只由
// url.Parse(base_url) 后设 Path/RawPath/RawQuery 构造，主机混淆与路径穿越一律拒绝，
// 且逐项钉死错误归类：参数错误归 localArgsError，基址/SSRF 失败归 unreachable 哨兵。
func TestFinalURLStructConstructionRejectsHostConfusion(t *testing.T) {
	allowLoopbackUpstreams(t)
	const base = "http://127.0.0.1:8080/prefix"
	cases := []struct {
		name, base, tmpl string
		path, query      map[string]any
		wantErr          bool
		wantUnreachable  bool
	}{
		{name: "路径值 //", base: base, tmpl: "/v1/items/{id}", path: map[string]any{"id": "//evil.example/x"}, wantErr: true},
		{name: "路径值 ..", base: base, tmpl: "/v1/items/{id}", path: map[string]any{"id": ".."}, wantErr: true},
		{name: "编码斜杠", base: base, tmpl: "/v1/items/{id}", path: map[string]any{"id": "a%2Fb"}, wantErr: true},
		{name: "编码反斜杠", base: base, tmpl: "/v1/items/{id}", path: map[string]any{"id": "a%5Cb"}, wantErr: true},
		{name: "CRLF", base: base, tmpl: "/v1/items/{id}", path: map[string]any{"id": "a\r\nX-Evil: 1"}, wantErr: true},
		{name: "userinfo", base: "http://user:pass@127.0.0.1:8080", tmpl: "/v1/items", wantErr: true, wantUnreachable: true},
		{name: "模板 //", base: base, tmpl: "/v1//items", wantErr: true},
		{name: "模板 ..", base: base, tmpl: "/v1/../admin", wantErr: true},
		{name: "模板编码斜杠", base: base, tmpl: "/v1/items%2Fadmin", wantErr: true},
		{name: "基址带变量", base: "http://127.0.0.1:8080/{env}", tmpl: "/v1/items", wantErr: true, wantUnreachable: true},
		{name: "基址带 query", base: "http://127.0.0.1:8080/prefix?next=evil", tmpl: "/v1/items", wantErr: true, wantUnreachable: true},
		{name: "非 http(s) scheme", base: "file:///etc/passwd", tmpl: "/v1/items", wantErr: true, wantUnreachable: true},
		{name: "永久拒绝集", base: "http://169.254.169.254/latest", tmpl: "/meta", wantErr: true, wantUnreachable: true},
		{
			name: "正常构造", base: base, tmpl: "/v1/items/{id}",
			path: map[string]any{"id": "a b"}, query: map[string]any{"limit": json.Number("2")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := buildFinalURL(tc.base, tc.tmpl, tc.path, tc.query)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("buildFinalURL(%q, %q) 未拒绝混淆/穿越: %s", tc.base, tc.tmpl, u)
				}
				assertFinalURLErrorKind(t, err, tc.wantUnreachable)
				return
			}
			if err != nil {
				t.Fatalf("buildFinalURL: %v", err)
			}
			if u.Scheme != "http" || u.Host != "127.0.0.1:8080" || u.Port() != "8080" || u.User != nil {
				t.Fatalf("最终 URL 主机/端口/scheme 发生变化: %s", u)
			}
			if u.Path != "/prefix/v1/items/a b" || u.RawPath != "/prefix/v1/items/a%20b" {
				t.Fatalf("Path/RawPath = %q/%q", u.Path, u.RawPath)
			}
			if u.RawQuery != "limit=2" {
				t.Fatalf("RawQuery = %q, want limit=2", u.RawQuery)
			}
		})
	}
}

// assertFinalURLErrorKind 钉死 URL 构造失败的封闭两类归类，且二者互斥。
func assertFinalURLErrorKind(t *testing.T, err error, wantUnreachable bool) {
	t.Helper()
	var argsErr *localArgsError
	unreachable := errors.Is(err, errLocalCallUnreachable)
	argsFailure := errors.As(err, &argsErr)
	if unreachable == argsFailure || unreachable != wantUnreachable {
		t.Fatalf("错误归类 = unreachable:%v / invalid_arguments:%v, want unreachable:%v (%v)",
			unreachable, argsFailure, wantUnreachable, err)
	}
}

// TestFinalURLDifferentBaseURLHostFailsClosed 钉死 base_url 与 srv.URL 不同主机时
// sameUpstreamHost 的 fail-closed 口径：归 unreachable 且零出站（仅 httptest 夹具）。
func TestFinalURLDifferentBaseURLHostFailsClosed(t *testing.T) {
	allowLoopbackUpstreams(t)
	respond := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }
	originRec := &restRecorder{}
	origin := startRESTRecorder(t, originRec, respond)
	baseRec := &restRecorder{}
	base := startRESTRecorder(t, baseRec, respond)
	srv := localCallServer(origin)
	srv.BaseURL = base

	final, err := buildFinalURL(srv.BaseURL, "/v1/items/{id}", map[string]any{"id": "1"}, nil)
	if err != nil {
		t.Fatalf("结构化构造失败: %v", err)
	}
	if sameUpstreamHost(final, srv.URL) {
		t.Fatalf("夹具未形成不同主机基准: %s vs %s", final, srv.URL)
	}
	audit := &model.MCPToolCall{RequestID: "rid-base-host"}
	res, err := localCallGateway(newUpstreamTestStore(t)).localCall(context.Background(), srv, localCallSpec(), "items",
		json.RawMessage(`{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n"}}}`),
		localCallGrants(), audit)
	if err == nil || res != nil || audit.ErrorKind != ErrorKindUpstreamUnreachable || rpcCode(err) != -32603 {
		t.Fatalf("不同主机调用 = (%v, %v, %q, %d), want unreachable", res, err, audit.ErrorKind, rpcCode(err))
	}
	if got := len(originRec.snapshot()) + len(baseRec.snapshot()); got != 0 {
		t.Fatalf("跨主机基准产生 %d 次出站，fail-closed 失效", got)
	}
}

// TestFinalURLRootPath 断言根路径操作 path="/" 可构造 Path="/"（RawPath=""），
// 且 base_url 自带 path 前缀时保留前缀，不因空段被 validatePathSegment 拒绝。
func TestFinalURLRootPath(t *testing.T) {
	allowLoopbackUpstreams(t)
	cases := []struct {
		name, base, wantPath, wantRaw string
	}{
		{"无前缀", "http://127.0.0.1:8080", "/", ""},
		{"根前缀", "http://127.0.0.1:8080/", "/", ""},
		{"带前缀", "http://127.0.0.1:8080/v1", "/v1/", "/v1/"},
		{"带前缀尾部斜杠", "http://127.0.0.1:8080/v1/", "/v1/", "/v1/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := buildFinalURL(tc.base, "/", nil, nil)
			if err != nil {
				t.Fatalf("根路径构造失败: %v", err)
			}
			if u.Path != tc.wantPath || u.RawPath != tc.wantRaw {
				t.Errorf("Path/RawPath = %q/%q, want %q/%q", u.Path, u.RawPath, tc.wantPath, tc.wantRaw)
			}
			if u.Host != "127.0.0.1:8080" || u.RawQuery != "" || u.User != nil {
				t.Errorf("根路径构造改动了 URL 其它成分: %s", u)
			}
		})
	}
}

// TestLocalCallRootPath 是根路径操作的端到端分发：组工具枚举能真正落成 GET /，
// 不再出现「枚举里有、调用必失败」。
func TestLocalCallRootPath(t *testing.T) {
	allowLoopbackUpstreams(t)
	rec := &restRecorder{}
	up := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "root-ok")
	})
	srv := localCallServer(up)
	spec := &OpenAPISpec{Hash: "root-hash", Operations: []OpenAPIOperation{
		{ID: "root_health", Method: "get", Path: "/", Tags: []string{"health"}},
	}}
	g := localCallGateway(newUpstreamTestStore(t))
	audit := &model.MCPToolCall{RequestID: "rid-root"}
	res, err := g.localCall(context.Background(), srv, spec, "health",
		json.RawMessage(`{"operation":"root_health"}`), map[uint][]string{7: {"health"}}, audit)
	if err != nil || res == nil || textResult(res) != "root-ok" {
		t.Fatalf("根路径调用 = (%v, %v), err=%v", res, textResult(res), err)
	}
	hits := rec.snapshot()
	if len(hits) != 1 || hits[0].Method != http.MethodGet || hits[0].Path != "/" {
		t.Fatalf("根路径出站请求 = %+v", hits)
	}
}

// TestArgumentsNamespaces 断言 path/query/header/body 四个命名空间分别还原到
// 结构化 URL、查询串、请求头与 JSON body，并逐项点名非法键与保留头。
func TestArgumentsNamespaces(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	rec := &restRecorder{}
	base := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Upstream-Secret", "response-header-value")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	srv := localCallServer(base)
	g := localCallGateway(store)
	spec := localCallSpec()

	okArgs := `{"operation":"put_item","arguments":{` +
		`"path":{"id":"a b"},"query":{"limit":2},` +
		`"header":{"X-Trace":"trace-1"},"body":{"name":"n","tag":"t"}}}`
	audit := &model.MCPToolCall{RequestID: "rid-ns"}
	res, err := g.localCall(context.Background(), srv, spec, "items", json.RawMessage(okArgs), localCallGrants(), audit)
	if err != nil || res == nil {
		t.Fatalf("合法调用 = (%v, %v)", res, err)
	}
	if audit.ErrorKind != ErrorKindSuccess {
		t.Errorf("成功调用 ErrorKind = %q, want 空串", audit.ErrorKind)
	}
	if got := textResult(res); got != `{"ok":true}` || strings.Contains(got, "response-header-value") {
		t.Errorf("2xx 正文 = %q，不得透传响应头", got)
	}
	hits := rec.snapshot()
	if len(hits) != 1 {
		t.Fatalf("上游命中 %d 次, want 1", len(hits))
	}
	hit := hits[0]
	if hit.Method != http.MethodPut || hit.Path != "/v1/items/a b" || hit.Escaped != "/v1/items/a%20b" {
		t.Errorf("method/path = %s %s (%s)", hit.Method, hit.Path, hit.Escaped)
	}
	if hit.RawQuery != "limit=2" {
		t.Errorf("RawQuery = %q", hit.RawQuery)
	}
	if got := hit.Header.Get("X-Trace"); got != "trace-1" {
		t.Errorf("X-Trace = %q", got)
	}
	if got := hit.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(hit.Body, &body); err != nil || body["name"] != "n" || body["tag"] != "t" {
		t.Errorf("body = %q (%v)", hit.Body, err)
	}

	invalid := []struct {
		name, raw, wantDetail string
	}{
		{"缺 body.name", `{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"tag":"t"}}}`, "body.name"},
		{"未声明 body 键", `{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n","unknown":1}}}`, "body.unknown"},
		{"未声明命名空间", `{"operation":"put_item","arguments":{"path":{"id":"1"},"extra":{}}}`, "extra"},
		{"arguments 非对象", `{"operation":"put_item","arguments":[1,2]}`, "arguments"},
		{"未声明 path 键", `{"operation":"put_item","arguments":{"path":{"id":"1","other":"x"}}}`, "path.other"},
		{"类型不符", `{"operation":"put_item","arguments":{"path":{"id":"1"},"query":{"limit":"abc"},"body":{"name":"n"}}}`, "query.limit"},
		{"路径穿越", `{"operation":"put_item","arguments":{"path":{"id":"../../admin"},"body":{"name":"n"}}}`, "invalid"},
		{"头值 CRLF", `{"operation":"put_item","arguments":{"path":{"id":"1"},"header":{"X-Trace":"a\r\nb"},"body":{"name":"n"}}}`, "header.X-Trace"},
		{"缺 path 参数", `{"operation":"put_item","arguments":{"body":{"name":"n"}}}`, "path.id"},
		{"顶层未声明键", `{"operation":"put_item","unknown":1}`, "unknown"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			audit := &model.MCPToolCall{RequestID: "rid-invalid"}
			res, err := g.localCall(context.Background(), srv, spec, "items", json.RawMessage(tc.raw), localCallGrants(), audit)
			if err == nil || res != nil {
				t.Fatalf("非法参数得到 (%v, %v)", res, err)
			}
			if audit.ErrorKind != ErrorKindInvalidArguments || rpcCode(err) != -32602 {
				t.Fatalf("ErrorKind/code = %q/%d", audit.ErrorKind, rpcCode(err))
			}
			msg := err.Error()
			if len(msg) > 512 || !strings.Contains(strings.ToLower(msg), strings.ToLower(tc.wantDetail)) {
				t.Errorf("错误文案 = %q, want ≤512 B 且含 %q", msg, tc.wantDetail)
			}
			if strings.Contains(msg, "spec-hash") || strings.Contains(msg, "/v1/items") || strings.Contains(msg, "trace-1") {
				t.Errorf("错误文案回显了内部内容: %q", msg)
			}
		})
	}
	if hits := rec.snapshot(); len(hits) != 1 {
		t.Fatalf("非法参数产生了额外出站请求: %d 次", len(hits))
	}

	// 保留头禁止表：spec 声明了 x-forwarded-* 头参数也必须拒绝。
	forbiddenSpec := &OpenAPISpec{Hash: "spec-hash-forbidden", Operations: []OpenAPIOperation{{
		ID: "get_x", Method: "get", Path: "/v1/x", Tags: []string{"items"},
		Params: []OpenAPIParam{{In: "header", Name: "X-Forwarded-For", Type: "string"}},
	}}}
	for _, key := range []string{"authorization", "x-api-key", "cookie", "proxy-authorization", "host", "x-forwarded-for"} {
		t.Run("保留头 "+key, func(t *testing.T) {
			if !forbiddenHeaderName(key) {
				t.Fatalf("%q 未在保留头禁止表", key)
			}
		})
	}
	audit = &model.MCPToolCall{}
	res, err = g.localCall(context.Background(), srv, forbiddenSpec, "items",
		json.RawMessage(`{"operation":"get_x","arguments":{"header":{"X-Forwarded-For":"1.2.3.4"}}}`),
		map[uint][]string{7: {"items"}}, audit)
	if err == nil || res != nil || audit.ErrorKind != ErrorKindInvalidArguments {
		t.Fatalf("保留头调用 = (%v, %v, %q)", res, err, audit.ErrorKind)
	}
}

// TestLocalCallAuthTransportInvariant 钉死 localCall 的断言恒真不变量：
// newUpstreamHTTPClient 必须显式包一层 *authTransport，头名登记（rememberHeaders /
// stripInjectedHeaders）才不会发生；断言不成立时 localCall 的 else 分支应 fail-closed 不出站。
func TestLocalCallAuthTransportInvariant(t *testing.T) {
	store := newUpstreamTestStore(t)
	for _, transport := range []string{"http", "sse", "openapi"} {
		t.Run(transport, func(t *testing.T) {
			srv := localCallServer("https://upstream.example.test")
			srv.Transport = transport
			client := newUpstreamHTTPClient(srv, store)
			tr, ok := client.Transport.(*authTransport)
			if !ok {
				t.Fatalf("client.Transport = %T, want *authTransport", client.Transport)
			}
			if tr.base == nil {
				t.Fatal("authTransport 未保留 SSRFSafeHTTPClient 的 base transport")
			}
			tr.rememberHeaders(map[string]string{"X-Trace": ""})
			req := httptest.NewRequest(http.MethodGet, "https://other.example.test/landed", nil)
			req.Header.Set("X-Trace", "spec-header-value")
			if got := tr.stripInjectedHeaders(req).Header.Get("X-Trace"); got != "" {
				t.Errorf("登记过的 spec header 参数头名未被剥掉: %q", got)
			}
		})
	}
}

// TestCrossHostRedirectStripsInjectedHeaders 断言跨主机重定向剥掉任意头名凭据、
// 自定义注入头与 spec 声明的 header 参数（裸 SSRF client 只删 3 个标准头，不够）。
func TestCrossHostRedirectStripsInjectedHeaders(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	credID := mustCreateUpstreamCredential(t, store, true,
		model.SecretItem{Key: "X-Arbitrary-Token", Value: "credential-secret", Location: model.SecretLocationHeader},
	)
	targetRec := &restRecorder{}
	target := startRESTRecorder(t, targetRec, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Target-Secret", "target-response-header")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "landed")
	})
	originRec := &restRecorder{}
	origin := startRESTRecorder(t, originRec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Origin-Secret", "origin-response-header")
		http.Redirect(w, r, target+"/landed", http.StatusTemporaryRedirect)
	})
	srv := localCallServer(origin)
	srv.AuthMode = "credential"
	srv.CredentialID = credID
	srv.CustomHeaders = map[string]string{"X-Custom-Injected": "custom-secret"}
	g := localCallGateway(store)
	spec := localCallSpec()
	raw := `{"operation":"put_item","arguments":{"path":{"id":"1"},"header":{"X-Trace":"spec-header-value"},"body":{"name":"n"}}}`

	audit := &model.MCPToolCall{RequestID: "rid-redirect"}
	res, err := g.localCall(context.Background(), srv, spec, "items", json.RawMessage(raw), localCallGrants(), audit)
	if err != nil || res == nil {
		t.Fatalf("跟随跨主机重定向失败: (%v, %v)", res, err)
	}
	if got := textResult(res); got != "landed" ||
		strings.Contains(got, "origin-response-header") || strings.Contains(got, "target-response-header") {
		t.Errorf("结果透传了响应头或正文异常: %q", got)
	}
	originHits := originRec.snapshot()
	targetHits := targetRec.snapshot()
	if len(originHits) != 1 || len(targetHits) != 1 {
		t.Fatalf("origin/target 命中 = %d/%d, want 1/1", len(originHits), len(targetHits))
	}
	if got := originHits[0].Header.Get("X-Arbitrary-Token"); got != "credential-secret" {
		t.Errorf("第一跳未注入任意头名凭据: %q", got)
	}
	if got := originHits[0].Header.Get("X-Custom-Injected"); got != "custom-secret" {
		t.Errorf("第一跳未注入自定义头: %q", got)
	}
	if got := originHits[0].Header.Get("X-Trace"); got != "spec-header-value" {
		t.Errorf("第一跳未还原 spec header 参数: %q", got)
	}
	for _, key := range []string{"X-Arbitrary-Token", "X-Custom-Injected", "X-Trace", "Authorization", "X-Api-Key"} {
		if got := targetHits[0].Header.Get(key); got != "" {
			t.Errorf("第二跳收到注入头 %s = %q", key, got)
		}
	}
	for _, values := range targetHits[0].Header {
		for _, value := range values {
			if strings.Contains(value, "credential-secret") || strings.Contains(value, "custom-secret") ||
				strings.Contains(value, "spec-header-value") {
				t.Errorf("第二跳泄漏了凭据头值: %q", value)
			}
		}
	}
}

// TestNon2xxSetsErrorKind 断言非 2xx 显式置 ErrorKind 且 IsError=true，
// 超时归 upstream_timeout，2xx 正文限流且截断可标识。
func TestNon2xxSetsErrorKind(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)

	t.Run("500 结果级错误", func(t *testing.T) {
		rec := &restRecorder{}
		base := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Upstream-Secret", "leak-header")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "secret-error-body")
		})
		srv := localCallServer(base)
		audit := &model.MCPToolCall{RequestID: "rid-500"}
		res, err := localCallGateway(store).localCall(context.Background(), srv, localCallSpec(), "items",
			json.RawMessage(`{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n"}}}`),
			localCallGrants(), audit)
		if err != nil || res == nil {
			t.Fatalf("500 调用 = (%v, %v)", res, err)
		}
		if !res.IsError || audit.ErrorKind != ErrorKindUpstreamError {
			t.Fatalf("IsError/ErrorKind = %v/%q", res.IsError, audit.ErrorKind)
		}
		msg := textResult(res)
		if !strings.Contains(msg, "500") || strings.Contains(msg, "secret-error-body") ||
			strings.Contains(msg, "leak-header") || strings.Contains(msg, "/v1/items") {
			t.Errorf("非 2xx 文案 = %q, want 状态 + 固定英文文案", msg)
		}
	})

	t.Run("401 固定文案", func(t *testing.T) {
		rec := &restRecorder{}
		base := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "secret-error-body")
		})
		srv := localCallServer(base)
		audit := &model.MCPToolCall{RequestID: "rid-401"}
		res, err := localCallGateway(store).localCall(context.Background(), srv, localCallSpec(), "items",
			json.RawMessage(`{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n"}}}`),
			localCallGrants(), audit)
		if err == nil || res != nil || audit.ErrorKind != ErrorKindUpstreamError {
			t.Fatalf("401 调用 = (%v, %v, %q)", res, err, audit.ErrorKind)
		}
		if err.Error() != msgMCPCredentialRejected || rpcCode(err) != -32603 {
			t.Errorf("401 文案 = %q/%d", err.Error(), rpcCode(err))
		}
	})

	t.Run("超时", func(t *testing.T) {
		rec := &restRecorder{}
		base := startRESTRecorder(t, rec, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		})
		srv := localCallServer(base)
		srv.TimeoutSeconds = 1
		audit := &model.MCPToolCall{RequestID: "rid-timeout"}
		res, err := localCallGateway(store).localCall(context.Background(), srv, localCallSpec(), "items",
			json.RawMessage(`{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n"}}}`),
			localCallGrants(), audit)
		if err == nil || res != nil || audit.ErrorKind != ErrorKindUpstreamTimeout {
			t.Fatalf("超时调用 = (%v, %v, %q)", res, err, audit.ErrorKind)
		}
	})

	t.Run("2xx 正文限流与截断", func(t *testing.T) {
		rec := &restRecorder{}
		base := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, strings.Repeat("a", (1<<20)+128))
		})
		srv := localCallServer(base)
		audit := &model.MCPToolCall{RequestID: "rid-limit"}
		res, err := localCallGateway(store).localCall(context.Background(), srv, localCallSpec(), "items",
			json.RawMessage(`{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n"}}}`),
			localCallGrants(), audit)
		if err != nil || res == nil || audit.ErrorKind != ErrorKindSuccess || res.IsError {
			t.Fatalf("限流调用 = (%v, %v, %q, %v)", res, err, audit.ErrorKind, res != nil && res.IsError)
		}
		msg := textResult(res)
		if len(msg) > (1<<20)+64 || !strings.Contains(msg, "truncated") {
			t.Errorf("1 MiB 正文未限流或截断不可标识: %d 字节", len(msg))
		}
	})
}

// TestLocalCallLogsAfterResponseBody 钉死响应处理（正文读取与错误归类）完成后统一记录一次，
// 2xx 正文读取失败不再打「完成」Info，日志级别/error_kind 与审计一致。
func TestLocalCallLogsAfterResponseBody(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	cases := []struct {
		name      string
		respond   func(w http.ResponseWriter)
		wantLevel slog.Level
		wantKind  string
	}{
		{
			name:      "2xx 正文成功",
			respond:   func(w http.ResponseWriter) { _, _ = io.WriteString(w, "ok") },
			wantLevel: slog.LevelInfo, wantKind: ErrorKindSuccess,
		},
		{
			name: "2xx 正文读取失败",
			respond: func(w http.ResponseWriter) {
				// 声明长度大于实际正文，客户端读正文时报 unexpected EOF。
				w.Header().Set("Content-Length", "64")
				_, _ = io.WriteString(w, "ok")
			},
			wantLevel: slog.LevelWarn, wantKind: ErrorKindUpstreamUnreachable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capture := &logCapture{}
			prev := slog.Default()
			slog.SetDefault(slog.New(capture))
			t.Cleanup(func() { slog.SetDefault(prev) })
			rec := &restRecorder{}
			base := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) { tc.respond(w) })
			audit := &model.MCPToolCall{RequestID: "rid-log"}
			res, err := localCallGateway(store).localCall(context.Background(), localCallServer(base), localCallSpec(), "items",
				json.RawMessage(`{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n"}}}`),
				localCallGrants(), audit)
			if audit.ErrorKind != tc.wantKind {
				t.Fatalf("ErrorKind = %q, want %q (err=%v, res=%v)", audit.ErrorKind, tc.wantKind, err, textResult(res))
			}
			if tc.wantKind == ErrorKindSuccess && (err != nil || res == nil || textResult(res) != "ok") {
				t.Fatalf("成功路径 = (%v, %v), err=%v", res, textResult(res), err)
			}
			if tc.wantKind != ErrorKindSuccess && (err == nil || res != nil) {
				t.Fatalf("失败路径 = (%v, %v)", res, err)
			}
			records := capture.localCallRecords()
			if len(records) != 1 {
				t.Fatalf("本地调用日志 %d 条, want 1", len(records))
			}
			if records[0].Level != tc.wantLevel {
				t.Errorf("日志级别 = %v, want %v", records[0].Level, tc.wantLevel)
			}
			if kind, ok := recordStringAttr(records[0], "error_kind"); !ok || kind != tc.wantKind {
				t.Errorf("error_kind = %q (ok=%v), want %q", kind, ok, tc.wantKind)
			}
			statusOK := false
			records[0].Attrs(func(a slog.Attr) bool {
				if a.Key == "status_code" && a.Value.Kind() == slog.KindInt64 &&
					a.Value.Int64() == http.StatusOK {
					statusOK = true
					return false
				}
				return true
			})
			if !statusOK {
				t.Error("status_code 缺失或非 200")
			}
		})
	}
}

// TestAuditNamespacedToolNameCarriesOperation 钉死 operation 落审计的字段与格式：
// NamespacedToolName = <Prefix>-<group>/<operation>，ToolName 仍是组名。
func TestAuditNamespacedToolNameCarriesOperation(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	rec := &restRecorder{}
	base := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})
	srv := localCallServer(base)
	audit := &model.MCPToolCall{RequestID: "rid-audit", ToolName: "items"}
	res, err := localCallGateway(store).localCall(context.Background(), srv, localCallSpec(), "items",
		json.RawMessage(`{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n"}}}`),
		localCallGrants(), audit)
	if err != nil || res == nil {
		t.Fatalf("调用 = (%v, %v)", res, err)
	}
	if audit.NamespacedToolName != "restsvc-items/put_item" {
		t.Fatalf("NamespacedToolName = %q, want restsvc-items/put_item", audit.NamespacedToolName)
	}
	if audit.ToolName != "items" {
		t.Errorf("ToolName = %q, want 组名不变", audit.ToolName)
	}
	if audit.RequestID != "rid-audit" {
		t.Errorf("RequestID 被覆盖: %q", audit.RequestID)
	}
}

// TestAuditNamespacedToolNameMultibyteTruncation 钉死 varchar(255) 按 rune 边界截断：
// 前缀/组名含多字节 UTF-8 时不得写入非法字符串，<Prefix>-<group>/<operation> 格式不变。
func TestAuditNamespacedToolNameMultibyteTruncation(t *testing.T) {
	srv := localCallServer("http://127.0.0.1:8080")
	srv.Prefix = "网关前缀"
	group := strings.Repeat("组", 90)
	full := namespacedName(srv.Prefix, group) + "/put_item"
	if len(full) <= maxAuditNameLen || utf8.ValidString(full[:maxAuditNameLen]) {
		t.Fatal("夹具未覆盖字节截断切断 rune 的情形")
	}
	name := localAuditName(srv, group, "put_item")
	if len(name) > maxAuditNameLen || len(name) < maxAuditNameLen-utf8.UTFMax+1 {
		t.Errorf("截断长度 = %d, want 接近 %d 且不超过", len(name), maxAuditNameLen)
	}
	if !utf8.ValidString(name) {
		t.Fatalf("截断产生非法 UTF-8: %q", name)
	}
	if !strings.HasPrefix(name, namespacedName(srv.Prefix, "")) {
		t.Fatalf("格式前缀丢失: %q", name)
	}
	for _, r := range strings.TrimPrefix(name, namespacedName(srv.Prefix, "")) {
		if r != '组' {
			t.Fatalf("截断尾部出现破损 rune %q: %q", r, name)
		}
	}
}

// TestValidateOutboundURL 断言导出的 URL 级校验入口沿用既有 SSRF 策略。
func TestValidateOutboundURL(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		wantErr bool
	}{
		{"file:///etc/passwd", true},
		{"http://169.254.169.254/latest/meta-data", true},
		{"http://", true},
	} {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", tc.raw, err)
		}
		if got := provider.ValidateOutboundURL(u); (got != nil) != tc.wantErr {
			t.Errorf("ValidateOutboundURL(%q) = %v, wantErr=%v", tc.raw, got, tc.wantErr)
		}
	}
}

// TestHandleCallToolOpenAPIBranch 断言分支在调用期 filterTools 复核之后、
// connectUpstream 之前，且 op 级复核不被跳过。
func TestHandleCallToolOpenAPIBranch(t *testing.T) {
	allowLoopbackUpstreams(t)
	store := newUpstreamTestStore(t)
	rec := &restRecorder{}
	base := startRESTRecorder(t, rec, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})
	g := NewGateway(store)
	srv := localCallServer(base)
	g.registry.byPrefix[srv.Prefix] = srv
	g.SetSpecSnapshot(srv.ID, localCallSpec())
	ctx := context.WithValue(context.Background(), scopeContextKey{}, &Scope{
		Servers: []*Server{srv}, RequestID: "rid-branch",
	})
	call := func(name, args string) (mcp.Result, error) {
		req := &mcp.ServerRequest[*mcp.CallToolParamsRaw]{
			Params: &mcp.CallToolParamsRaw{Name: name, Arguments: json.RawMessage(args)},
		}
		return g.handleCallTool(ctx, req)
	}
	raw := `{"operation":"put_item","arguments":{"path":{"id":"1"},"body":{"name":"n"}}}`

	res, err := call("restsvc-items", raw)
	if err != nil || res == nil {
		t.Fatalf("合法组工具调用 = (%v, %v)", res, err)
	}
	if hits := rec.snapshot(); len(hits) != 1 || hits[0].Method != http.MethodPut {
		t.Fatalf("分支未落到本地 REST 出站: %+v", hits)
	}

	// denylist 的 <group>:<operation> 条目：filterTools 仍放行组工具，op 级复核必须拒绝。
	srv.ToolDenylist = []string{"items:put_item"}
	res, err = call("restsvc-items", raw)
	if err == nil || res != nil || rpcCode(err) != -32602 {
		t.Fatalf("未授权 operation 未被复核: (%v, %v)", res, err)
	}
	// 组名 denylist：调用期 filterTools 复核先于分支拒绝。
	srv.ToolDenylist = []string{"items"}
	res, err = call("restsvc-items", raw)
	if err == nil || res != nil || rpcCode(err) != -32602 {
		t.Fatalf("调用期 filterTools 复核失效: (%v, %v)", res, err)
	}
	if hits := rec.snapshot(); len(hits) != 1 {
		t.Fatalf("被拒绝的调用仍然出站: %d 次", len(hits))
	}
}
