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

package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/requestlog"
)

// 本文件是 Agent HTTPS 透明代理核心（ForwardProxy 的 CONNECT 认证/主机策略/tunnel、
// inspect 会话的 TLS 终结与转发）的白盒用例。
//
// 测试夹具用真实 TLS：代理用自有根 CA 动态签发 api.anthropic.com 的叶证书，
// 测试客户端信任该 CA 并经 CONNECT 访问 httptest mock 上游；mock 上游通过覆写
// fp.outbound 指到本地 127.0.0.1 端口（在启动代理监听前完成覆写，避免数据竞争）。
//
// 夹具会创建 guardrail 引擎与 SQLite store，且部分用例复用进程级护栏注册表，
// 因此不调用 t.Parallel。

// forwardTestHostsJSON 是夹具写入 Setting.ProxyHosts 的主机规则。
const forwardTestHostsJSON = `[{"host":"api.anthropic.com","action":"inspect"},{"host":"api.openai.com","action":"inspect"},{"host":"tunnel.test","action":"tunnel"}]`

// forwardProxyAuthChallengeValue 是 407 响应 Proxy-Authenticate 挑战头值（设计文档 §4.4/§4.7.1）。
const forwardProxyAuthChallengeValue = `Basic realm="AIGate"`

// forwardUpstreamRecord 记录 mock 上游收到的一次请求。
type forwardUpstreamRecord struct {
	Method        string
	Path          string
	RawQuery      string
	Host          string
	Header        http.Header
	Body          []byte
	ContentLength int64
}

// forwardProxyEnv 是 ForwardProxy 测试夹具：真实 SQLite store、普通用户与密钥、
// 信任测试 CA 的经代理 http.Client，以及记录请求的 mock 上游。
type forwardProxyEnv struct {
	t            *testing.T
	store        *model.Store
	fp           *ForwardProxy
	user         *model.User
	key          *model.APIKey
	token        string
	proxyURL     *url.URL
	proxyAddr    string
	client       *http.Client
	transport    *http.Transport
	proxySrv     *httptest.Server
	upstream     *httptest.Server
	upstreamHost string

	mu      sync.Mutex
	handler http.HandlerFunc
	records []forwardUpstreamRecord
}

// newForwardProxyEnv 创建标准夹具（不注入额外的 dial/outbound 覆写）。
func newForwardProxyEnv(t *testing.T, sink requestlog.Sink, eng *guardrail.Engine, maxBody int64) *forwardProxyEnv {
	t.Helper()
	return newForwardProxyEnvWithSetup(t, sink, eng, maxBody, nil)
}

// newForwardProxyEnvWithSetup 与 newForwardProxyEnv 相同，但在启动代理监听前调用 setup，
// 供用例覆写 fp.dial / fp.outbound；避免监听启动后并发读写 fp 字段。
func newForwardProxyEnvWithSetup(t *testing.T, sink requestlog.Sink, eng *guardrail.Engine, maxBody int64, setup func(*ForwardProxy)) *forwardProxyEnv {
	t.Helper()
	ctx := context.Background()
	store := newGuardrailTestStore(t)

	token, hash, prefix, err := model.GenerateToken(model.TokenPrefixKey)
	if err != nil {
		t.Fatalf("generate proxy key token: %v", err)
	}
	user := &model.User{Username: "proxy-user"}
	if err := store.CreateUser(ctx, user); err != nil {
		t.Fatalf("create proxy user: %v", err)
	}
	key := &model.APIKey{
		Name:             "proxy-key",
		UserID:           user.ID,
		ProxyTokenHash:   hash,
		ProxyTokenPrefix: prefix,
	}
	if err := store.CreateAPIKeyWithServiceModels(ctx, key, nil); err != nil {
		t.Fatalf("create proxy key: %v", err)
	}
	if _, err := store.UpdateSettings(ctx, map[string]any{"proxy_hosts": forwardTestHostsJSON}); err != nil {
		t.Fatalf("seed proxy hosts: %v", err)
	}

	env := &forwardProxyEnv{t: t, store: store, user: user, key: key, token: token}
	env.upstream = httptest.NewTLSServer(http.HandlerFunc(env.serveUpstream))
	env.upstreamHost = env.upstream.Listener.Addr().String()

	fp, err := NewForwardProxy(store, eng, sink, maxBody)
	if err != nil {
		t.Fatalf("NewForwardProxy: %v", err)
	}
	env.fp = fp

	outBase := env.upstream.Client()
	outClient := *outBase
	outClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	fp.outbound = func(req *http.Request) (*http.Response, error) {
		req.URL.Host = env.upstreamHost
		return outClient.Do(req)
	}
	if setup != nil {
		setup(fp)
	}

	env.proxySrv = httptest.NewServer(fp)
	env.proxyAddr = env.proxySrv.Listener.Addr().String()

	proxyURL, err := url.Parse(env.proxySrv.URL)
	if err != nil {
		t.Fatalf("parse proxy server url: %v", err)
	}
	proxyURL.User = url.UserPassword("alice", token)
	env.proxyURL = proxyURL

	roots := x509.NewCertPool()
	roots.AddCert(fp.ca.cert)
	env.transport = &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{
			RootCAs:    roots,
			MinVersion: tls.VersionTLS12,
		},
	}
	env.client = &http.Client{
		Transport: env.transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	t.Cleanup(func() {
		env.transport.CloseIdleConnections()
		env.proxySrv.Close()
		env.upstream.Close()
	})
	return env
}

// serveUpstream 记录请求后交给可选的自定义 handler；默认返回 JSON 200。
func (e *forwardProxyEnv) serveUpstream(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rec := forwardUpstreamRecord{
		Method:        r.Method,
		Path:          r.URL.Path,
		RawQuery:      r.URL.RawQuery,
		Host:          r.Host,
		Header:        r.Header.Clone(),
		Body:          body,
		ContentLength: r.ContentLength,
	}
	e.mu.Lock()
	e.records = append(e.records, rec)
	h := e.handler
	e.mu.Unlock()
	if h != nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		h(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// setUpstreamHandler 在发请求前替换 mock 上游行为。
func (e *forwardProxyEnv) setUpstreamHandler(h http.HandlerFunc) {
	e.mu.Lock()
	e.handler = h
	e.mu.Unlock()
}

// upstreamRecords 返回迄今收到的上游请求快照。
func (e *forwardProxyEnv) upstreamRecords() []forwardUpstreamRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]forwardUpstreamRecord, len(e.records))
	copy(out, e.records)
	return out
}

// upstreamRequestCount 返回迄今收到的上游请求数。
func (e *forwardProxyEnv) upstreamRequestCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.records)
}

// createKey 为夹具属主再创建一个代理密钥。
func (e *forwardProxyEnv) createKey(t *testing.T, name string) (string, *model.APIKey) {
	t.Helper()
	plain, hash, prefix, err := model.GenerateToken(model.TokenPrefixKey)
	if err != nil {
		t.Fatalf("generate key %q token: %v", name, err)
	}
	key := &model.APIKey{
		Name:             name,
		UserID:           e.user.ID,
		ProxyTokenHash:   hash,
		ProxyTokenPrefix: prefix,
	}
	if err := e.store.CreateAPIKeyWithServiceModels(context.Background(), key, nil); err != nil {
		t.Fatalf("create key %q: %v", name, err)
	}
	return plain, key
}

// newForwardKeywordEngine 创建绑定站点级 keyword 护栏的引擎，返回引擎、护栏 store 与护栏 ID。
func newForwardKeywordEngine(t *testing.T, spec KeywordGuardrailSpec) (*guardrail.Engine, *model.Store, uint) {
	t.Helper()
	store := newGuardrailTestStore(t)
	gid := CreateKeywordGuardrailForTest(t, store, spec)
	eng := StartGuardrailEngineForTest(t, store)
	return eng, store, gid
}

// forwardRawConn 是一条到代理监听器的原始 TCP 连接，保留 bufio.Reader 以读取响应与后续字节。
type forwardRawConn struct {
	conn net.Conn
	br   *bufio.Reader
}

// dialProxyRaw 直连代理监听器（不走 http.Client），清理时关闭连接。
func dialProxyRaw(t *testing.T, addr string) *forwardRawConn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial proxy %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &forwardRawConn{conn: conn, br: bufio.NewReader(conn)}
}

// sendConnect 发送 CONNECT 请求并读取响应头；authHeader 为空时不发送 Proxy-Authorization。
func (c *forwardRawConn) sendConnect(t *testing.T, authority, authHeader string) *http.Response {
	t.Helper()
	var b strings.Builder
	b.WriteString("CONNECT " + authority + " HTTP/1.1\r\n")
	b.WriteString("Host: " + authority + "\r\n")
	if authHeader != "" {
		b.WriteString("Proxy-Authorization: " + authHeader + "\r\n")
	}
	b.WriteString("\r\n")
	if _, err := c.conn.Write([]byte(b.String())); err != nil {
		t.Fatalf("write CONNECT %s: %v", authority, err)
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(c.br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read CONNECT %s response: %v", authority, err)
	}
	return resp
}

// forwardBasicAuth 构造 Basic 代理凭证头值。
func forwardBasicAuth(user, token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+token))
}

// rawBufferedConn 让 tls.Client 读取 raw conn 的 bufio.Reader（保留已缓冲字节）。
type rawBufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *rawBufferedConn) Read(p []byte) (int, error) { return c.br.Read(p) }

// assertForwardGenericResponse 断言框架级 JSON 错误信封（状态码、message、type、code）。
func assertForwardGenericResponse(t *testing.T, resp *http.Response, wantStatus int, wantMessage string) {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read error response body: %v", err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d (body=%s)", resp.StatusCode, wantStatus, body)
	}
	parsed := decodeForwardJSON(t, body)
	errObj := forwardErrorObject(t, parsed)
	if errObj["message"] != wantMessage {
		t.Fatalf("error.message = %#v, want %q (body=%s)", errObj["message"], wantMessage, body)
	}
	if errObj["type"] != "error" {
		t.Fatalf("error.type = %#v, want error", errObj["type"])
	}
	if errObj["code"] != float64(wantStatus) {
		t.Fatalf("error.code = %#v, want %d", errObj["code"], wantStatus)
	}
}

// assertForwardAuthChallenge 断言 407 只附带标准 Proxy-Authenticate 挑战头，
// 且不在响应中设置请求头 Proxy-Authorization（设计文档 §4.4/§4.7.1）。
func assertForwardAuthChallenge(t *testing.T, resp *http.Response) {
	t.Helper()
	if got := resp.Header.Get("Proxy-Authenticate"); got != forwardProxyAuthChallengeValue {
		t.Fatalf("Proxy-Authenticate = %q, want %q", got, forwardProxyAuthChallengeValue)
	}
	if got := resp.Header.Get("Proxy-Authorization"); got != "" {
		t.Fatalf("Proxy-Authorization = %q, want empty on 407 response", got)
	}
}

func TestForwardProxy_ConnectErrors(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)
	auth := forwardBasicAuth("alice", env.token)

	t.Run("non-CONNECT method is 405", func(t *testing.T) {
		resp, err := http.Get(env.proxySrv.URL + "/")
		if err != nil {
			t.Fatalf("GET proxy: %v", err)
		}
		defer resp.Body.Close()
		assertForwardGenericResponse(t, resp, http.StatusMethodNotAllowed, msgForwardMethodNotAllowed)
	})

	t.Run("missing auth is 407", func(t *testing.T) {
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "api.anthropic.com:443", "")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("status = %d, want 407", resp.StatusCode)
		}
		assertForwardAuthChallenge(t, resp)
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read 407 body: %v", err)
		}
		parsed := decodeForwardJSON(t, body)
		errObj := forwardErrorObject(t, parsed)
		if errObj["message"] != msgForwardAuthRequired {
			t.Fatalf("error.message = %#v, want %q", errObj["message"], msgForwardAuthRequired)
		}
	})

	t.Run("malformed auth header is 407", func(t *testing.T) {
		for _, header := range []string{
			"Basic !!!!",
			"Basic " + base64.StdEncoding.EncodeToString([]byte("alice:")),
			"Bearer " + env.token,
		} {
			rc := dialProxyRaw(t, env.proxyAddr)
			resp := rc.sendConnect(t, "api.anthropic.com:443", header)
			if resp.StatusCode != http.StatusProxyAuthRequired {
				resp.Body.Close()
				t.Fatalf("header %q: status = %d, want 407", header, resp.StatusCode)
			}
			assertForwardAuthChallenge(t, resp)
			resp.Body.Close()
		}
	})

	t.Run("wrong token is 407", func(t *testing.T) {
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "api.anthropic.com:443", forwardBasicAuth("alice", "sk-ag-wrong-token"))
		defer resp.Body.Close()
		assertForwardGenericExpect(t, resp, http.StatusProxyAuthRequired)
		assertForwardAuthChallenge(t, resp)
	})

	t.Run("disabled key is 407", func(t *testing.T) {
		plain, key := env.createKey(t, "disabled-key")
		if _, err := env.store.UpdateAPIKey(context.Background(), key.ID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable key: %v", err)
		}
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "api.anthropic.com:443", forwardBasicAuth("alice", plain))
		defer resp.Body.Close()
		assertForwardGenericExpect(t, resp, http.StatusProxyAuthRequired)
		assertForwardAuthChallenge(t, resp)
	})

	t.Run("expired key is 407", func(t *testing.T) {
		plain, key := env.createKey(t, "expired-key")
		if _, err := env.store.UpdateAPIKey(context.Background(), key.ID, map[string]any{"expires_at": time.Now().Add(-time.Minute).UTC()}); err != nil {
			t.Fatalf("expire key: %v", err)
		}
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "api.anthropic.com:443", forwardBasicAuth("alice", plain))
		defer resp.Body.Close()
		assertForwardGenericExpect(t, resp, http.StatusProxyAuthRequired)
		assertForwardAuthChallenge(t, resp)
	})

	t.Run("non-443 port is 400", func(t *testing.T) {
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "api.anthropic.com:8443", auth)
		defer resp.Body.Close()
		assertForwardGenericResponse(t, resp, http.StatusBadRequest, msgForwardInvalidTarget)
	})

	t.Run("userinfo authority is 400", func(t *testing.T) {
		rc := dialProxyRaw(t, env.proxyAddr)
		raw := "CONNECT alice@api.anthropic.com:443 HTTP/1.1\r\nHost: api.anthropic.com:443\r\nProxy-Authorization: " + auth + "\r\n\r\n"
		if _, err := rc.conn.Write([]byte(raw)); err != nil {
			t.Fatalf("write userinfo CONNECT: %v", err)
		}
		_ = rc.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(rc.br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatalf("read userinfo CONNECT response: %v", err)
		}
		defer resp.Body.Close()
		assertForwardGenericResponse(t, resp, http.StatusBadRequest, msgForwardInvalidTarget)
	})

	t.Run("unlisted host is 403", func(t *testing.T) {
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "evil.test:443", auth)
		defer resp.Body.Close()
		assertForwardGenericResponse(t, resp, http.StatusForbidden, msgForwardHostNotAllowed)
	})

	t.Run("invalid stored hosts fails closed with 403", func(t *testing.T) {
		if _, err := env.store.UpdateSettings(context.Background(), map[string]any{"proxy_hosts": "not-json"}); err != nil {
			t.Fatalf("corrupt proxy hosts: %v", err)
		}
		defer func() {
			if _, err := env.store.UpdateSettings(context.Background(), map[string]any{"proxy_hosts": forwardTestHostsJSON}); err != nil {
				t.Fatalf("restore proxy hosts: %v", err)
			}
		}()
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "api.anthropic.com:443", auth)
		defer resp.Body.Close()
		assertForwardGenericResponse(t, resp, http.StatusForbidden, msgForwardHostNotAllowed)
	})

	if got := env.upstreamRequestCount(); got != 0 {
		t.Fatalf("upstream received %d requests, want 0", got)
	}
}

// assertForwardGenericExpect 断言状态码且读取并丢弃响应体。
func assertForwardGenericExpect(t *testing.T, resp *http.Response, wantStatus int) {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d (body=%s)", resp.StatusCode, wantStatus, body)
	}
}

func TestForwardProxy_Tunnel(t *testing.T) {
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	t.Cleanup(func() { _ = echoLn.Close() })
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()

	var dialed atomic.Value
	env := newForwardProxyEnvWithSetup(t, nil, nil, 0, func(fp *ForwardProxy) {
		fp.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed.Store(addr)
			return net.DialTimeout("tcp", echoLn.Addr().String(), 5*time.Second)
		}
	})

	rc := dialProxyRaw(t, env.proxyAddr)
	resp := rc.sendConnect(t, "tunnel.test:443", forwardBasicAuth("alice", env.token))
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("CONNECT tunnel status = %d, want 200 (body=%s)", resp.StatusCode, body)
	}
	if got, _ := dialed.Load().(string); got != "tunnel.test:443" {
		t.Fatalf("dialed addr = %q, want tunnel.test:443", got)
	}

	payload := []byte("ping-through-tunnel")
	if _, err := rc.conn.Write(payload); err != nil {
		t.Fatalf("write tunnel payload: %v", err)
	}
	_ = rc.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(rc.br, got); err != nil {
		t.Fatalf("read echo payload: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo payload = %q, want %q", got, payload)
	}
	_ = rc.conn.Close()

	t.Run("dial failure is 502 and no 200", func(t *testing.T) {
		failEnv := newForwardProxyEnvWithSetup(t, nil, nil, 0, func(fp *ForwardProxy) {
			fp.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				return nil, errors.New("simulated dial failure")
			}
		})
		raw := dialProxyRaw(t, failEnv.proxyAddr)
		failResp := raw.sendConnect(t, "tunnel.test:443", forwardBasicAuth("alice", failEnv.token))
		defer failResp.Body.Close()
		if failResp.StatusCode == http.StatusOK {
			t.Fatal("dial failure must not return 200 Connection Established")
		}
		assertForwardGenericResponse(t, failResp, http.StatusBadGateway, msgForwardUpstreamFailed)
	})
}

func TestForwardProxy_ParseConnectHost(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		authority string
		wantHost  string
		wantOK    bool
	}{
		{"host and 443", "api.anthropic.com:443", "api.anthropic.com", true},
		{"uppercase with whitespace", "  API.Anthropic.COM:443  ", "api.anthropic.com", true},
		{"non-443 port", "api.anthropic.com:8443", "", false},
		{"missing port", "api.anthropic.com", "", false},
		{"userinfo", "alice@api.anthropic.com:443", "", false},
		{"ip literal", "127.0.0.1:443", "", false},
		{"wildcard host", "*.anthropic.com:443", "", false},
		{"empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, ok := parseForwardConnectHost(tc.authority)
			if ok != tc.wantOK || host != tc.wantHost {
				t.Fatalf("parseForwardConnectHost(%q) = (%q, %v), want (%q, %v)",
					tc.authority, host, ok, tc.wantHost, tc.wantOK)
			}
		})
	}
}

func TestForwardProxy_HostHeaderWithPort(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.anthropic.com/v1/models", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Host = "api.anthropic.com:443"
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("GET with Host:443 via proxy: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", resp.StatusCode, body)
	}
	recs := env.upstreamRecords()
	if len(recs) != 1 {
		t.Fatalf("upstream request count = %d, want 1", len(recs))
	}
	if recs[0].Host != "api.anthropic.com" {
		t.Fatalf("upstream Host = %q, want api.anthropic.com", recs[0].Host)
	}
}

func TestForwardProxy_InspectForwarding(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)
	body := `{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.anthropic.com/v1/messages?beta=1", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build POST request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "provider-secret")
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "drop")
	req.Header.Set("X-Keep", "yes")
	req.Header.Set("Proxy-Authorization", "Basic inner-proxy-secret")

	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("POST via proxy: %v", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read POST response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200 (body=%s)", resp.StatusCode, respBody)
	}
	if string(respBody) != `{"ok":true}` {
		t.Fatalf("POST response body = %q, want %q", respBody, `{"ok":true}`)
	}

	recs := env.upstreamRecords()
	if len(recs) != 1 {
		t.Fatalf("upstream request count = %d, want 1", len(recs))
	}
	rec := recs[0]
	if rec.Method != http.MethodPost {
		t.Fatalf("upstream method = %q, want POST", rec.Method)
	}
	if rec.Path != "/v1/messages" || rec.RawQuery != "beta=1" {
		t.Fatalf("upstream path/query = %q?%q, want /v1/messages?beta=1", rec.Path, rec.RawQuery)
	}
	if rec.Host != "api.anthropic.com" {
		t.Fatalf("upstream Host = %q, want api.anthropic.com", rec.Host)
	}
	if string(rec.Body) != body {
		t.Fatalf("upstream body = %q, want %q", rec.Body, body)
	}
	if rec.ContentLength != int64(len(body)) {
		t.Fatalf("upstream ContentLength = %d, want %d", rec.ContentLength, len(body))
	}
	if got := rec.Header.Get("Accept-Encoding"); got != "identity" {
		t.Fatalf("upstream Accept-Encoding = %q, want identity", got)
	}
	if got := rec.Header.Get("x-api-key"); got != "provider-secret" {
		t.Fatalf("upstream x-api-key = %q, want provider-secret", got)
	}
	if got := rec.Header.Get("X-Keep"); got != "yes" {
		t.Fatalf("upstream X-Keep = %q, want yes", got)
	}
	if got := rec.Header.Get("X-Hop"); got != "" {
		t.Fatalf("upstream X-Hop = %q, want stripped", got)
	}
	if got := rec.Header.Get("Proxy-Authorization"); got != "" {
		t.Fatalf("upstream Proxy-Authorization = %q, want stripped", got)
	}
	if got := rec.Header.Get("Connection"); got != "" {
		t.Fatalf("upstream Connection = %q, want stripped", got)
	}

	t.Run("GET non-inference path is forwarded", func(t *testing.T) {
		getReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.anthropic.com/v1/models", nil)
		if err != nil {
			t.Fatalf("build GET request: %v", err)
		}
		getResp, err := env.client.Do(getReq)
		if err != nil {
			t.Fatalf("GET via proxy: %v", err)
		}
		defer getResp.Body.Close()
		getBody, err := io.ReadAll(getResp.Body)
		if err != nil {
			t.Fatalf("read GET response: %v", err)
		}
		if getResp.StatusCode != http.StatusOK {
			t.Fatalf("GET status = %d, want 200 (body=%s)", getResp.StatusCode, getBody)
		}
		if string(getBody) != `{"ok":true}` {
			t.Fatalf("GET response body = %q", getBody)
		}
		all := env.upstreamRecords()
		if len(all) != 2 {
			t.Fatalf("upstream request count = %d, want 2", len(all))
		}
		getRec := all[1]
		if getRec.Method != http.MethodGet || getRec.Path != "/v1/models" {
			t.Fatalf("upstream GET = %s %s, want GET /v1/models", getRec.Method, getRec.Path)
		}
		if len(getRec.Body) != 0 {
			t.Fatalf("upstream GET body = %q, want empty", getRec.Body)
		}
	})
}

func TestForwardProxy_HostMismatch(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(`{"model":"x"}`))
	if err != nil {
		t.Fatalf("build mismatched request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Host = "other.test"
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("POST mismatched host via proxy: %v", err)
	}
	defer resp.Body.Close()
	assertForwardGenericResponse(t, resp, http.StatusMisdirectedRequest, msgForwardHostMismatch)
	if !resp.Close {
		t.Fatal("421 response must close the connection (resp.Close = false)")
	}
	if got := env.upstreamRequestCount(); got != 0 {
		t.Fatalf("upstream received %d requests after host mismatch, want 0", got)
	}

	t.Run("absolute-form other authority is 421", func(t *testing.T) {
		rc := dialProxyRaw(t, env.proxyAddr)
		connectResp := rc.sendConnect(t, "api.anthropic.com:443", forwardBasicAuth("alice", env.token))
		if connectResp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(connectResp.Body)
			t.Fatalf("CONNECT status = %d, want 200 (body=%s)", connectResp.StatusCode, body)
		}
		tlsConn := tls.Client(&rawBufferedConn{Conn: rc.conn, br: rc.br}, &tls.Config{
			InsecureSkipVerify: true,
			ServerName:         "api.anthropic.com",
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
		})
		t.Cleanup(func() { _ = tlsConn.Close() })
		_ = tlsConn.SetDeadline(time.Now().Add(5 * time.Second))
		if err := tlsConn.Handshake(); err != nil {
			t.Fatalf("inner TLS handshake: %v", err)
		}
		rawReq := "GET http://other.test/v1/messages HTTP/1.1\r\nHost: api.anthropic.com\r\n\r\n"
		if _, err := tlsConn.Write([]byte(rawReq)); err != nil {
			t.Fatalf("write absolute-form request: %v", err)
		}
		innerResp, err := http.ReadResponse(bufio.NewReader(tlsConn), &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read absolute-form response: %v", err)
		}
		defer innerResp.Body.Close()
		if innerResp.StatusCode != http.StatusMisdirectedRequest {
			body, _ := io.ReadAll(innerResp.Body)
			t.Fatalf("absolute-form status = %d, want 421 (body=%s)", innerResp.StatusCode, body)
		}
		if !innerResp.Close {
			t.Fatal("absolute-form 421 response must close the connection (Close = false)")
		}
		if got := env.upstreamRequestCount(); got != 0 {
			t.Fatalf("upstream received %d requests after absolute-form mismatch, want 0", got)
		}
	})
}

func TestForwardProxy_OpaqueRequestTarget(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)
	cases := []struct {
		name   string
		target string
	}{
		{"opaque host", "https:@other.test/v1/messages"},
		{"opaque host with port", "https:@other.test:8443/v1/messages"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc := dialProxyRaw(t, env.proxyAddr)
			connectResp := rc.sendConnect(t, "api.anthropic.com:443", forwardBasicAuth("alice", env.token))
			if connectResp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(connectResp.Body)
				t.Fatalf("CONNECT status = %d, want 200 (body=%s)", connectResp.StatusCode, body)
			}
			tlsConn := tls.Client(&rawBufferedConn{Conn: rc.conn, br: rc.br}, &tls.Config{
				InsecureSkipVerify: true,
				ServerName:         "api.anthropic.com",
				MinVersion:         tls.VersionTLS12,
				NextProtos:         []string{"http/1.1"},
			})
			t.Cleanup(func() { _ = tlsConn.Close() })
			_ = tlsConn.SetDeadline(time.Now().Add(5 * time.Second))
			if err := tlsConn.Handshake(); err != nil {
				t.Fatalf("inner TLS handshake: %v", err)
			}
			rawReq := "GET " + tc.target + " HTTP/1.1\r\nHost: api.anthropic.com\r\n\r\n"
			if _, err := tlsConn.Write([]byte(rawReq)); err != nil {
				t.Fatalf("write opaque request: %v", err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(tlsConn), &http.Request{Method: http.MethodGet})
			if err != nil {
				t.Fatalf("read opaque response: %v", err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read opaque response body: %v", err)
			}
			if resp.StatusCode != http.StatusMisdirectedRequest {
				t.Fatalf("status = %d, want 421 (body=%s)", resp.StatusCode, body)
			}
			parsed := decodeForwardJSON(t, body)
			errObj := forwardErrorObject(t, parsed)
			if errObj["message"] != msgForwardHostMismatch {
				t.Fatalf("error.message = %q, want %q", errObj["message"], msgForwardHostMismatch)
			}
			if !resp.Close {
				t.Fatal("opaque 421 response must close the connection (resp.Close = false)")
			}
		})
	}
	if got := env.upstreamRequestCount(); got != 0 {
		t.Fatalf("upstream received %d requests after opaque targets, want 0", got)
	}
}

func TestForwardProxy_SNIMismatch(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)
	auth := forwardBasicAuth("alice", env.token)

	for _, sni := range []string{"other.test", ""} {
		t.Run("sni="+sni, func(t *testing.T) {
			rc := dialProxyRaw(t, env.proxyAddr)
			resp := rc.sendConnect(t, "api.anthropic.com:443", auth)
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("CONNECT status = %d, want 200 (body=%s)", resp.StatusCode, body)
			}
			tlsConn := tls.Client(&rawBufferedConn{Conn: rc.conn, br: rc.br}, &tls.Config{
				InsecureSkipVerify: true,
				ServerName:         sni,
				MinVersion:         tls.VersionTLS12,
			})
			_ = tlsConn.SetDeadline(time.Now().Add(5 * time.Second))
			err := tlsConn.Handshake()
			_ = tlsConn.Close()
			if err == nil {
				t.Fatal("handshake succeeded with mismatched or empty SNI, want failure")
			}
			_ = rc.conn.Close()
		})
	}

	if got := env.upstreamRequestCount(); got != 0 {
		t.Fatalf("upstream received %d requests after SNI mismatch, want 0", got)
	}
	env.fp.ca.mu.Lock()
	_, otherIssued := env.fp.ca.leaves["other.test"]
	_, hostIssued := env.fp.ca.leaves["api.anthropic.com"]
	env.fp.ca.mu.Unlock()
	if otherIssued {
		t.Fatal("leaf certificate was issued for mismatched SNI other.test")
	}
	if hostIssued {
		t.Fatalf("SNI mismatch must reject before issuing leaf for api.anthropic.com")
	}
}

func TestForwardProxy_GuardrailBlockAndMask(t *testing.T) {
	t.Run("block returns anthropic error envelope and skips upstream", func(t *testing.T) {
		eng, _, _ := newForwardKeywordEngine(t, KeywordGuardrailSpec{
			Name:     "fwd-proxy-block",
			Hooks:    `["pre_call"]`,
			Config:   `{"words":[{"value":"forbidden","action":"block"}]}`,
			BindSite: true,
		})
		env := newForwardProxyEnv(t, nil, eng, 0)
		body := `{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"forbidden"}]}`
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(body))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("POST blocked request via proxy: %v", err)
		}
		defer resp.Body.Close()
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read block response: %v", err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", resp.StatusCode, respBody)
		}
		if got := resp.Header.Get(guardrailOutcomeHeader); got != string(guardrail.ActionBlock) {
			t.Fatalf("%s = %q, want block", guardrailOutcomeHeader, got)
		}
		parsed := decodeForwardJSON(t, respBody)
		if parsed["type"] != "error" {
			t.Fatalf("body.type = %#v, want error", parsed["type"])
		}
		errObj := forwardErrorObject(t, parsed)
		if errObj["type"] != "invalid_request_error" {
			t.Fatalf("error.type = %#v, want invalid_request_error", errObj["type"])
		}
		wantMsg := msgGuardrailBlocked + ": fwd-proxy-block"
		if errObj["message"] != wantMsg {
			t.Fatalf("error.message = %#v, want %q", errObj["message"], wantMsg)
		}
		if got := env.upstreamRequestCount(); got != 0 {
			t.Fatalf("upstream received %d requests for blocked body, want 0", got)
		}
	})

	t.Run("mask rewrites body and updates content length", func(t *testing.T) {
		eng, _, _ := newForwardKeywordEngine(t, KeywordGuardrailSpec{
			Name:     "fwd-proxy-mask",
			Hooks:    `["pre_call"]`,
			Config:   `{"mask_tag":"[MASKED]","words":[{"value":"topsecret","action":"mask"}]}`,
			BindSite: true,
		})
		env := newForwardProxyEnv(t, nil, eng, 0)
		body := `{"model":"gpt-x","messages":[{"role":"user","content":"key is topsecret ok"}]}`
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.openai.com/v1/chat/completions", strings.NewReader(body))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("POST mask request via proxy: %v", err)
		}
		defer resp.Body.Close()
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read mask response: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", resp.StatusCode, respBody)
		}
		if got := resp.Header.Get(guardrailNamesHeader); got != "fwd-proxy-mask" {
			t.Fatalf("%s = %q, want fwd-proxy-mask", guardrailNamesHeader, got)
		}
		if got := resp.Header.Get(guardrailOutcomeHeader); got != string(guardrail.ActionMask) {
			t.Fatalf("%s = %q, want mask", guardrailOutcomeHeader, got)
		}
		recs := env.upstreamRecords()
		if len(recs) != 1 {
			t.Fatalf("upstream request count = %d, want 1", len(recs))
		}
		rec := recs[0]
		if string(rec.Body) == body {
			t.Fatal("upstream received original body, want masked rewrite")
		}
		if strings.Contains(string(rec.Body), "topsecret") {
			t.Fatalf("upstream body = %q, still contains blocked keyword", rec.Body)
		}
		if !strings.Contains(string(rec.Body), "[MASKED]") {
			t.Fatalf("upstream body = %q, want mask tag", rec.Body)
		}
		if rec.ContentLength != int64(len(rec.Body)) {
			t.Fatalf("upstream ContentLength = %d, want %d (final body length)", rec.ContentLength, len(rec.Body))
		}
	})
}

func TestForwardProxy_ErrorContract(t *testing.T) {
	t.Run("body over limit is 413", func(t *testing.T) {
		env := newForwardProxyEnv(t, nil, nil, 32)
		body := `{"model":"gpt-x","messages":[{"role":"user","content":"` + strings.Repeat("a", 128) + `"}]}`
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.openai.com/v1/chat/completions", strings.NewReader(body))
		if err != nil {
			t.Fatalf("build oversized request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("POST oversized body via proxy: %v", err)
		}
		defer resp.Body.Close()
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read 413 response: %v", err)
		}
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413 (body=%s)", resp.StatusCode, respBody)
		}
		parsed := decodeForwardJSON(t, respBody)
		errObj := forwardErrorObject(t, parsed)
		if errObj["type"] != "invalid_request_error" || errObj["code"] != "request_body_too_large" {
			t.Fatalf("error = %#v, want invalid_request_error/request_body_too_large", errObj)
		}
		if errObj["message"] != msgBodyTooLarge {
			t.Fatalf("error.message = %#v, want %q", errObj["message"], msgBodyTooLarge)
		}
		if param, exists := errObj["param"]; !exists || param != nil {
			t.Fatalf("error.param = (%#v, %v), want explicit null", param, exists)
		}
		if got := env.upstreamRequestCount(); got != 0 {
			t.Fatalf("upstream received %d requests for oversized body, want 0", got)
		}
	})

	t.Run("gzip content encoding on inference route is 415", func(t *testing.T) {
		env := newForwardProxyEnv(t, nil, nil, 0)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.openai.com/v1/chat/completions", strings.NewReader(`{"model":"gpt-x"}`))
		if err != nil {
			t.Fatalf("build gzip request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", "gzip")
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("POST gzip body via proxy: %v", err)
		}
		defer resp.Body.Close()
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read 415 response: %v", err)
		}
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Fatalf("status = %d, want 415 (body=%s)", resp.StatusCode, respBody)
		}
		parsed := decodeForwardJSON(t, respBody)
		errObj := forwardErrorObject(t, parsed)
		if errObj["type"] != "invalid_request_error" || errObj["code"] != "unsupported_content_encoding" {
			t.Fatalf("error = %#v, want invalid_request_error/unsupported_content_encoding", errObj)
		}
		if errObj["message"] != msgForwardUnsupportedEncoding {
			t.Fatalf("error.message = %#v, want %q", errObj["message"], msgForwardUnsupportedEncoding)
		}
		if got := env.upstreamRequestCount(); got != 0 {
			t.Fatalf("upstream received %d requests for gzip inference body, want 0", got)
		}
	})

	t.Run("inference upstream failure is 502 protocol error", func(t *testing.T) {
		env := newForwardProxyEnvWithSetup(t, nil, nil, 0, func(fp *ForwardProxy) {
			fp.outbound = func(*http.Request) (*http.Response, error) {
				return nil, errors.New("simulated upstream failure")
			}
		})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.openai.com/v1/chat/completions", strings.NewReader(`{"model":"gpt-x"}`))
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("POST with failing upstream via proxy: %v", err)
		}
		defer resp.Body.Close()
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read 502 response: %v", err)
		}
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body=%s)", resp.StatusCode, respBody)
		}
		if strings.Contains(string(respBody), "simulated upstream failure") {
			t.Fatalf("error body leaked upstream error detail: %s", respBody)
		}
		parsed := decodeForwardJSON(t, respBody)
		errObj := forwardErrorObject(t, parsed)
		if errObj["type"] != "server_error" || errObj["code"] != "upstream_error" {
			t.Fatalf("error = %#v, want server_error/upstream_error", errObj)
		}
		if errObj["message"] != msgForwardUpstreamFailed {
			t.Fatalf("error.message = %#v, want %q", errObj["message"], msgForwardUpstreamFailed)
		}
	})

	t.Run("non-inference upstream failure is 502 generic error", func(t *testing.T) {
		env := newForwardProxyEnvWithSetup(t, nil, nil, 0, func(fp *ForwardProxy) {
			fp.outbound = func(*http.Request) (*http.Response, error) {
				return nil, errors.New("simulated upstream failure")
			}
		})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.anthropic.com/v1/models", nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("GET with failing upstream: %v", err)
		}
		defer resp.Body.Close()
		assertForwardGenericResponse(t, resp, http.StatusBadGateway, msgForwardUpstreamFailed)
	})
}

func TestForwardProxy_DuplicateContentEncoding(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)
	cases := []struct {
		name string
		set  func(http.Header)
	}{
		{"two header lines", func(h http.Header) {
			h.Add("Content-Encoding", "identity")
			h.Add("Content-Encoding", "gzip")
		}},
		{"comma separated", func(h http.Header) {
			h.Set("Content-Encoding", "identity, gzip")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.openai.com/v1/chat/completions", strings.NewReader(`{"model":"gpt-x"}`))
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			tc.set(req.Header)
			resp, err := env.client.Do(req)
			if err != nil {
				t.Fatalf("POST duplicate content-encoding via proxy: %v", err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read 415 response: %v", err)
			}
			if resp.StatusCode != http.StatusUnsupportedMediaType {
				t.Fatalf("status = %d, want 415 (body=%s)", resp.StatusCode, body)
			}
			parsed := decodeForwardJSON(t, body)
			errObj := forwardErrorObject(t, parsed)
			if errObj["type"] != "invalid_request_error" || errObj["code"] != "unsupported_content_encoding" {
				t.Fatalf("error = %#v, want invalid_request_error/unsupported_content_encoding", errObj)
			}
			if errObj["message"] != msgForwardUnsupportedEncoding {
				t.Fatalf("error.message = %q, want %q", errObj["message"], msgForwardUnsupportedEncoding)
			}
		})
	}
	if got := env.upstreamRequestCount(); got != 0 {
		t.Fatalf("upstream received %d requests with non-identity Content-Encoding, want 0", got)
	}
}

func TestForwardProxy_ChunkedInferenceBody(t *testing.T) {
	eng, guardStore, gid := newForwardKeywordEngine(t, KeywordGuardrailSpec{
		Name:     "fwd-chunked-block",
		Hooks:    `["pre_call"]`,
		Config:   `{"words":[{"value":"forbidden","action":"block"}]}`,
		BindSite: true,
	})
	env := newForwardProxyEnv(t, nil, eng, 0)
	body := `{"model":"gpt-x","messages":[{"role":"user","content":"forbidden chunked"}]}`

	sendChunked := func(t *testing.T) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.openai.com/v1/chat/completions", io.NopCloser(strings.NewReader(body)))
		if err != nil {
			t.Fatalf("build chunked request: %v", err)
		}
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/json")
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("POST chunked body via proxy: %v", err)
		}
		return resp
	}

	t.Run("guardrail sees full chunked body and blocks", func(t *testing.T) {
		resp := sendChunked(t)
		defer resp.Body.Close()
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read chunked block response: %v", err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", resp.StatusCode, respBody)
		}
		if got := resp.Header.Get(guardrailOutcomeHeader); got != string(guardrail.ActionBlock) {
			t.Fatalf("%s = %q, want block", guardrailOutcomeHeader, got)
		}
		parsed := decodeForwardJSON(t, respBody)
		errObj := forwardErrorObject(t, parsed)
		if errObj["type"] != "guardrail_violation" || errObj["code"] != "guardrail_violation" {
			t.Fatalf("error = %#v, want guardrail_violation envelope", errObj)
		}
		if got := env.upstreamRequestCount(); got != 0 {
			t.Fatalf("upstream received %d requests for blocked chunked body, want 0", got)
		}
	})

	t.Run("without guardrail full chunked body reaches upstream", func(t *testing.T) {
		if err := guardStore.ReplaceGuardrailBindings(context.Background(), gid, nil); err != nil {
			t.Fatalf("clear guardrail bindings: %v", err)
		}
		ReloadGuardrailEngineForTest(t, eng)

		resp := sendChunked(t)
		defer resp.Body.Close()
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read chunked response: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", resp.StatusCode, respBody)
		}
		recs := env.upstreamRecords()
		if len(recs) != 1 {
			t.Fatalf("upstream request count = %d, want 1", len(recs))
		}
		if string(recs[0].Body) != body {
			t.Fatalf("upstream body = %q, want %q", recs[0].Body, body)
		}
		if recs[0].ContentLength != int64(len(body)) {
			t.Fatalf("upstream ContentLength = %d, want %d", recs[0].ContentLength, len(body))
		}
	})
}

func TestForwardProxy_SSEAndCancel(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)
	release := make(chan struct{})
	upstreamCanceled := make(chan struct{})
	var secondWritten atomic.Bool

	env.setUpstreamHandler(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "flusher unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: first\n\n")
		flusher.Flush()
		select {
		case <-r.Context().Done():
			close(upstreamCanceled)
		case <-release:
			secondWritten.Store(true)
			_, _ = io.WriteString(w, "data: second\n\n")
			flusher.Flush()
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(`{"model":"claude-x","stream":true}`))
	if err != nil {
		t.Fatalf("build SSE request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("open SSE stream via proxy: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("SSE status = %d, want 200 (body=%s)", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("SSE Content-Type = %q, want text/event-stream", ct)
	}

	br := bufio.NewReader(resp.Body)
	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		line, err := br.ReadString('\n')
		if err != nil {
			errCh <- err
			return
		}
		lineCh <- line
	}()
	select {
	case line := <-lineCh:
		if line != "data: first\n" {
			t.Fatalf("first SSE line = %q, want %q", line, "data: first\n")
		}
	case err := <-errCh:
		t.Fatalf("read first SSE frame: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first SSE frame; proxy did not flush chunk")
	}
	if secondWritten.Load() {
		t.Fatal("second SSE frame written before upstream was released")
	}
	select {
	case <-upstreamCanceled:
		t.Fatal("upstream context canceled before client canceled")
	default:
	}

	cancel()
	select {
	case <-upstreamCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream request context was not canceled after client disconnect")
	}
}

func TestForwardProxy_RedirectNotFollowed(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)
	var nextHits atomic.Int32
	env.setUpstreamHandler(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			nextHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("second hop"))
			return
		}
		w.Header().Set("Location", "/next")
		w.WriteHeader(http.StatusFound)
		_, _ = w.Write([]byte("redirecting"))
	})

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.anthropic.com/redirect", nil)
	if err != nil {
		t.Fatalf("build redirect request: %v", err)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("GET redirect via proxy: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read redirect response: %v", err)
	}
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302 (body=%s)", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Location"); got != "/next" {
		t.Fatalf("Location = %q, want /next", got)
	}
	if string(body) != "redirecting" {
		t.Fatalf("body = %q, want redirecting", body)
	}
	if nextHits.Load() != 0 {
		t.Fatalf("upstream /next received %d hits, want 0 (redirect must not be followed)", nextHits.Load())
	}
	if got := env.upstreamRequestCount(); got != 1 {
		t.Fatalf("upstream request count = %d, want 1", got)
	}
}

// forwardSyncBuffer 是并发安全的日志捕获缓冲区。
type forwardSyncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *forwardSyncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *forwardSyncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// forwardFailingTransport 模拟底层连接失败，让 http.Client.Do 返回带完整 URL 的 *url.Error。
type forwardFailingTransport struct {
	err error
}

func (t forwardFailingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, t.err
}

func TestForwardProxy_OutboundErrorLogRedactsQuery(t *testing.T) {
	// 不用 t.Parallel：用例切换进程级 slog 默认 logger。
	var logs forwardSyncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	env := newForwardProxyEnvWithSetup(t, nil, nil, 0, func(fp *ForwardProxy) {
		fp.outbound = func(req *http.Request) (*http.Response, error) {
			client := &http.Client{Transport: forwardFailingTransport{err: errors.New("simulated dial failure")}}
			return client.Do(req)
		}
	})

	const querySecret = "query-secret-token-value"
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.anthropic.com/v1/models?key="+querySecret, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("GET with failing outbound via proxy: %v", err)
	}
	defer resp.Body.Close()
	assertForwardGenericResponse(t, resp, http.StatusBadGateway, msgForwardUpstreamFailed)
	if got := env.upstreamRequestCount(); got != 0 {
		t.Fatalf("upstream received %d requests, want 0", got)
	}
	logged := logs.String()
	if strings.Contains(logged, querySecret) {
		t.Fatalf("log output leaked query secret %q: %s", querySecret, logged)
	}
	if !strings.Contains(logged, "simulated dial failure") {
		t.Fatalf("log output missing sanitized upstream error: %s", logged)
	}
}

// forwardRecordingSink 记录代理采集条目，用于验证 ProxyMiddleware 的装配。
type forwardRecordingSink struct {
	mu      sync.Mutex
	entries []requestlog.Entry
	ch      chan requestlog.Entry
}

func newForwardRecordingSink() *forwardRecordingSink {
	return &forwardRecordingSink{ch: make(chan requestlog.Entry, 8)}
}

func (s *forwardRecordingSink) Submit(e requestlog.Entry) {
	s.mu.Lock()
	s.entries = append(s.entries, e)
	s.mu.Unlock()
	select {
	case s.ch <- e:
	default:
	}
}

func (s *forwardRecordingSink) snapshot() []requestlog.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]requestlog.Entry, len(s.entries))
	copy(out, s.entries)
	return out
}

func TestForwardProxy_RequestLogCapture(t *testing.T) {
	sink := newForwardRecordingSink()
	env := newForwardProxyEnv(t, sink, nil, 0)
	body := `{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "provider-secret")
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("POST with sink via proxy: %v", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", resp.StatusCode, respBody)
	}

	var e requestlog.Entry
	select {
	case e = <-sink.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for requestlog entry to be submitted")
	}
	if entries := sink.snapshot(); len(entries) != 1 {
		t.Fatalf("captured entries = %d, want 1", len(entries))
	}
	if e.Path != "https://api.anthropic.com/v1/messages" {
		t.Fatalf("entry Path = %q, want https://api.anthropic.com/v1/messages", e.Path)
	}
	if e.APIKeyHash != env.key.ProxyTokenHash {
		t.Fatalf("entry APIKeyHash = %q, want proxy key hash %q", e.APIKeyHash, env.key.ProxyTokenHash)
	}
	if e.RequestBody != body {
		t.Fatalf("entry RequestBody = %q, want %q", e.RequestBody, body)
	}
	if e.ResponseBody != `{"ok":true}` {
		t.Fatalf("entry ResponseBody = %q, want %q", e.ResponseBody, `{"ok":true}`)
	}
	if strings.Contains(strings.ToLower(e.RequestHeaders), "provider-secret") {
		t.Fatalf("provider credential leaked in RequestHeaders: %s", e.RequestHeaders)
	}
	if got := resp.Header.Get(requestlog.RequestIDHeader); got == "" || got != e.ID {
		t.Fatalf("%s = %q, entry ID = %q, want non-empty and equal", requestlog.RequestIDHeader, got, e.ID)
	}
}
