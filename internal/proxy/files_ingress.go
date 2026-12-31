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

// 本文件实现 Files API 代理的公共骨架与上传 / 列表端点：
// 鉴权 → 按供应商名取启用的上游代表行 → 实时解析凭据 → 构造出站请求 → 原样透传响应。
// 不解析 multipart 字段、不做用量记账、不做归属判断：文件命名空间由供应商账号共享。

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

// Files 入口的对外错误文案（恒英文）。
const (
	msgFilesInvalidMultipart      = "invalid multipart request"
	msgFilesUnknownProvider       = "provider not configured or does not support files"
	msgFilesInvalidID             = "invalid file id"
	msgFilesCredentialUnavailable = "upstream credential unavailable"
)

// filesDefaultProvider 是不带前缀的 /v1/files 恒定使用的供应商名。
const filesDefaultProvider = "openai"

// filesProviderPattern 限定前缀供应商名，避免把任意路径段当成配置键。
var filesProviderPattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// filesResponseHeaders 是允许回写的上游响应头白名单：逐跳头与敏感头一律不透传。
var filesResponseHeaders = []string{
	"Content-Type", "Content-Length", "Content-Disposition",
	"ETag", "Last-Modified", "Cache-Control",
}

// filesUpstream 是本次请求选中的上游基址与实时解析出的凭据。
type filesUpstream struct {
	baseURL, apiKey string
}

// filesForwardSpec 描述一次 Files 出站请求的差异部分。
type filesForwardSpec struct {
	method, escapedID, contentType string
	content                        bool
	body                           []byte
}

// filesProviderFromRequest 只从路由前缀取供应商名；空值表示规范路径，使用默认供应商。
func filesProviderFromRequest(r *http.Request) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	if name == "" {
		return filesDefaultProvider, true
	}
	if !filesProviderPattern.MatchString(name) {
		return "", false
	}
	return name, true
}

// escapeFileID 按 / 分段转义 file_id；空段与 . / .. 一律拒绝，防止路径穿越。
func escapeFileID(raw string) (string, bool) {
	segments := strings.Split(raw, "/")
	for i, segment := range segments {
		if segment == "" || segment == "." || segment == ".." {
			return "", false
		}
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/"), true
}

// filesTargetURL 拼出目标 URL：版本化基址 + /files + 可选 ID + 可选 /content + 原始查询串。
func filesTargetURL(up filesUpstream, escapedID string, content bool, rawQuery string) string {
	target := up.baseURL + "/files"
	if escapedID != "" {
		target += "/" + escapedID
	}
	if content {
		target += "/content"
	}
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	return target
}

// resolveFilesUpstream 选出 OpenAI 兼容的供应商代表行（id 升序第一条），归一基址并实时解析凭据。
func (h *Handler) resolveFilesUpstream(w http.ResponseWriter, r *http.Request) (filesUpstream, bool) {
	providerName, ok := filesProviderFromRequest(r)
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, msgFilesUnknownProvider)
		return filesUpstream{}, false
	}
	rows, err := h.store.ListEnabledUpModelsByProvider(r.Context(), providerName)
	if err != nil {
		logger.Error("files upstream lookup failed", "error", err, "provider", providerName)
		httpx.WriteError(w, http.StatusInternalServerError, msgInternalError)
		return filesUpstream{}, false
	}
	var rep *model.AIModel
	for i := range rows {
		if rows[i].Protocols.Contains(protocol.TypeOpenAICompletions) ||
			rows[i].Protocols.Contains(protocol.TypeOpenAIResponses) {
			rep = &rows[i]
			break
		}
	}
	if rep == nil {
		httpx.WriteError(w, http.StatusBadRequest, msgFilesUnknownProvider)
		return filesUpstream{}, false
	}
	parsed, err := url.Parse(provider.NormalizeChatBaseURL(rep.URL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		logger.Warn("files upstream base url invalid", "error", err, "provider", providerName)
		httpx.WriteError(w, http.StatusBadRequest, msgFilesUnknownProvider)
		return filesUpstream{}, false
	}
	// 只保留 scheme/host/path：userinfo、query、fragment 来自配置，不允许混进出站目标。
	baseURL := (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: parsed.Path, RawPath: parsed.RawPath}).String()
	apiKey, err := model.ResolveAPIKeyForModel(r.Context(), h.store, rep)
	if err != nil {
		if errors.Is(err, model.ErrCredentialUnavailable) {
			logger.Warn("files upstream credential unavailable", "error", err, "provider", providerName)
			httpx.WriteError(w, http.StatusBadGateway, msgFilesCredentialUnavailable)
		} else {
			logger.Error("files upstream credential lookup failed", "error", err, "provider", providerName)
			httpx.WriteError(w, http.StatusInternalServerError, msgInternalError)
		}
		return filesUpstream{}, false
	}
	return filesUpstream{baseURL: baseURL, apiKey: apiKey}, true
}

// forwardFiles 构造并发送一次 Files 出站请求：不复制客户端任何请求头，超时由 r.Context() 收口。
func (h *Handler) forwardFiles(w http.ResponseWriter, r *http.Request, up filesUpstream, spec filesForwardSpec) {
	target := filesTargetURL(up, spec.escapedID, spec.content, r.URL.RawQuery)
	var body io.Reader
	if len(spec.body) > 0 {
		body = bytes.NewReader(spec.body)
	}
	req, err := http.NewRequestWithContext(r.Context(), spec.method, target, body)
	if err != nil {
		logger.Error("files upstream request build failed", "error", err, "method", spec.method)
		httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
		return
	}
	if up.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+up.apiKey)
	}
	if spec.contentType != "" {
		req.Header.Set("Content-Type", spec.contentType)
	}
	resp, err := provider.DoSSRFProtectedRequest(req, 0)
	if err != nil {
		logger.Error("files upstream request error", "error", err, "method", spec.method)
		httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
		return
	}
	defer resp.Body.Close()
	copyFilesResponse(w, resp)
}

// filesFlushWriter 在每片上游字节写出后刷新，避免大文件下载被缓冲到 handler 结束。
type filesFlushWriter struct {
	http.ResponseWriter
	flusher http.Flusher
}

func (f filesFlushWriter) Write(p []byte) (int, error) {
	n, err := f.ResponseWriter.Write(p)
	if n > 0 && f.flusher != nil {
		f.flusher.Flush()
	}
	return n, err
}

// copyFilesResponse 透传上游状态码、白名单头与响应体；写出后失败只记日志，不再追加错误体。
func copyFilesResponse(w http.ResponseWriter, resp *http.Response) {
	for _, name := range filesResponseHeaders {
		if v := resp.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	var dst io.Writer = w
	if flusher, ok := w.(http.Flusher); ok {
		dst = filesFlushWriter{ResponseWriter: w, flusher: flusher}
	}
	if _, err := copyWithPooledBuffer(dst, resp.Body); err != nil {
		logger.Warn("files response copy failed", "status", resp.StatusCode)
	}
}

// handleFilesUpload 处理 POST /v1/files 与 POST /{provider}/v1/files。
func (h *Handler) handleFilesUpload(w http.ResponseWriter, r *http.Request) {
	if h.authKey(w, r) == nil {
		return
	}
	body, err := h.readRequestBody(r)
	if err != nil {
		if errors.Is(err, httpx.ErrBodyTooLarge) {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, msgBodyTooLarge)
		} else {
			httpx.WriteError(w, http.StatusBadRequest, msgReadRequestBody)
		}
		return
	}
	contentType := r.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		httpx.WriteError(w, http.StatusBadRequest, msgFilesInvalidMultipart)
		return
	}
	up, ok := h.resolveFilesUpstream(w, r)
	if !ok {
		return
	}
	h.forwardFiles(w, r, up, filesForwardSpec{
		method: http.MethodPost, contentType: contentType, body: body,
	})
}

// handleFilesList 处理 GET /v1/files 与 GET /{provider}/v1/files。
func (h *Handler) handleFilesList(w http.ResponseWriter, r *http.Request) {
	if h.authKey(w, r) == nil {
		return
	}
	up, ok := h.resolveFilesUpstream(w, r)
	if !ok {
		return
	}
	h.forwardFiles(w, r, up, filesForwardSpec{method: http.MethodGet})
}

// handleFilesGetByID 处理查询与内容下载：GET /v1/files/{id...} 及其前缀镜像。
// 单段 ID 的 /content 由更具体的 {id}/content 模式命中，PathValue 不含后缀，
// 故按注册模式识别；多段 ID 由 {id...} 捕获后按 /content 后缀分派。
func (h *Handler) handleFilesGetByID(w http.ResponseWriter, r *http.Request) {
	if h.authKey(w, r) == nil {
		return
	}
	raw := r.PathValue("id")
	content := strings.HasSuffix(r.Pattern, "/{id}/content")
	if strings.HasSuffix(raw, "/content") {
		content = true
		raw = strings.TrimSuffix(raw, "/content")
	}
	escapedID, ok := escapeFileID(raw)
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, msgFilesInvalidID)
		return
	}
	up, ok := h.resolveFilesUpstream(w, r)
	if !ok {
		return
	}
	h.forwardFiles(w, r, up, filesForwardSpec{
		method: http.MethodGet, escapedID: escapedID, content: content,
	})
}

// handleFilesDelete 处理删除：DELETE /v1/files/{id...} 及其前缀镜像。
// 带 /content 后缀的 ID 不是删除端点，按非法 file_id 拒绝。
func (h *Handler) handleFilesDelete(w http.ResponseWriter, r *http.Request) {
	if h.authKey(w, r) == nil {
		return
	}
	raw := r.PathValue("id")
	if strings.HasSuffix(raw, "/content") {
		httpx.WriteError(w, http.StatusBadRequest, msgFilesInvalidID)
		return
	}
	escapedID, ok := escapeFileID(raw)
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, msgFilesInvalidID)
		return
	}
	up, ok := h.resolveFilesUpstream(w, r)
	if !ok {
		return
	}
	h.forwardFiles(w, r, up, filesForwardSpec{method: http.MethodDelete, escapedID: escapedID})
}

// HandleFilesPrefixed 供根兜底 handler 在 http.NotFound 之前调用，分派 /{provider}/v1/files... 形式。
// 命中并写出响应时返回 true；不匹配时返回 false 且不写响应。
//
// Go 1.22 ServeMux 首段通配模式与部署 mux 上的 /admin/、/ui/、/api/user/ 等子树模式
// 互不具备更具体关系，注册即 panic，故前缀形式不能注册为 ServeMux 模式。此处按转义路径
// 分段逐段还原（与 ServeMux 通配段语义一致），手工补齐 PathValue 与 r.Pattern，再复用规范 handler。
func (h *Handler) HandleFilesPrefixed(w http.ResponseWriter, r *http.Request) bool {
	escaped := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	segs := strings.Split(escaped, "/")
	if len(segs) < 3 || segs[1] != "v1" || segs[2] != "files" {
		return false
	}
	for i, seg := range segs {
		unescaped, err := url.PathUnescape(seg)
		if err != nil {
			return false
		}
		segs[i] = unescaped
	}
	// 与 filesProviderFromRequest 同口径：小写归一后限定 [a-z0-9_-]{1,64}。
	provider := strings.ToLower(strings.TrimSpace(segs[0]))
	if !filesProviderPattern.MatchString(provider) {
		return false
	}
	rest := segs[3:]
	var next http.HandlerFunc
	pattern := ""
	switch {
	case r.Method == http.MethodPost && len(rest) == 0:
		next, pattern = h.handleFilesUpload, "POST /{provider}/v1/files"
	case r.Method == http.MethodGet && len(rest) == 0:
		next, pattern = h.handleFilesList, "GET /{provider}/v1/files"
	case r.Method == http.MethodGet:
		next, pattern = h.handleFilesGetByID, "GET /{provider}/v1/files/{id...}"
		// /content 结尾且前面还有 ID 段（与 {id}/content 模式一致）：去掉末段还原
		// PathValue("id")，并用更具体的模式钉住 content 判定；单段 "content" 只是普通 ID。
		if len(rest) >= 2 && rest[len(rest)-1] == "content" {
			rest = rest[:len(rest)-1]
			pattern = "GET /{provider}/v1/files/{id}/content"
		}
	case r.Method == http.MethodDelete && len(rest) > 0:
		next, pattern = h.handleFilesDelete, "DELETE /{provider}/v1/files/{id...}"
	default:
		return false
	}
	r2 := r.Clone(r.Context())
	r2.SetPathValue("provider", provider)
	r2.SetPathValue("id", strings.Join(rest, "/"))
	r2.Pattern = pattern
	h.withGroupTreeCache(next)(w, r2)
	return true
}
