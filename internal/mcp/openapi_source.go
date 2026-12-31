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

// 统一来源校验器：本地 spec root 与 http(s) OpenAPI 文档的匿名抓取。
// 供启动同步、import、CRUD 校验与 /test 复用；本包不 import internal/admin 或 internal/proxy。

package mcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
)

// specFetchTimeout 是单次 http(s) 规格抓取的有界超时（连接、重定向与读正文共用）。
// maxManifestBytes 是磁盘清单的有界读上限；清单只描述来源，不需要 10 MiB spec 预算。
const (
	specFetchTimeout = 10 * time.Second
	maxManifestBytes = 1 << 20
)

// 来源失败的哨兵值：对外只回这些固定英文文案，结构化字段另走 logger，
// 绝不回显文件内容、完整路径或上游错误链。
var (
	errSpecSourceInvalid     = errors.New("openapi spec source is invalid")
	errSpecSourceUnavailable = errors.New("openapi spec source is unavailable")
	errSpecTooLarge          = errors.New("openapi spec exceeds the size limit")
)

// SpecSource 是进程级来源策略：本地 spec root、SSRF 私网放行开关与内置只读规格字节由装配点注入。
// SpecRoot 为空时只接受 http(s) spec_path 与内置哨兵路径，全部本地路径一律拒绝。
type SpecSource struct {
	SpecRoot              string
	AllowPrivateUpstreams bool
	// BuiltinSpec 是进程内嵌的内置 OpenAPI 文档字节，仅用于 builtin: 哨兵路径；
	// 本包不 import 内置字节来源，由调用方装配注入。
	BuiltinSpec []byte
}

// SetSpecSource 装配统一来源校验器；传 nil 表示回到严格默认（无 root、不放行私网）。
func (g *Gateway) SetSpecSource(s *SpecSource) {
	g.specSourceMu.Lock()
	defer g.specSourceMu.Unlock()
	g.specSource = s
}

// SpecSource 返回当前来源策略；未装配时返回 nil。
func (g *Gateway) SpecSource() *SpecSource {
	g.specSourceMu.RLock()
	defer g.specSourceMu.RUnlock()
	return g.specSource
}

// ValidateRoot 在启动时校验受信 spec root：绝对、存在、常规目录、非符号链接、
// 非根分区、非 world-writable、属主为当前进程用户。空 root 表示 URL-only 模式。
func (s *SpecSource) ValidateRoot() error {
	if s == nil || s.SpecRoot == "" {
		return nil
	}
	root := filepath.Clean(s.SpecRoot)
	if !filepath.IsAbs(root) || root == string(filepath.Separator) {
		return errSpecSourceInvalid
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o002 != 0 {
		return errSpecSourceInvalid
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && os.Geteuid() != 0 && st.Uid != uint32(os.Geteuid()) {
		return errSpecSourceInvalid
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return errSpecSourceInvalid
	}
	return nil
}

// ReadManifest 校验并读取磁盘清单：清单与 spec root 同属受信配置，
// 必须是绝对路径下的常规文件、非符号链接、非 world-writable、属主为当前进程用户，
// 且按有界读上限取回；Lstat→Open 之间用 O_NOFOLLOW + fd 复核关闭替换窗口。
func (s *SpecSource) ReadManifest(path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return nil, errSpecSourceInvalid
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, errSpecSourceUnavailable
	}
	if err := trustedManifestInfo(info); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errSpecSourceUnavailable
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, errSpecSourceUnavailable
	}
	if err := trustedManifestInfo(opened); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil {
		return nil, errSpecSourceUnavailable
	}
	if len(data) > maxManifestBytes {
		return nil, errSpecTooLarge
	}
	return data, nil
}

// trustedManifestInfo 校验清单文件的类型、权限位与属主，与 ValidateRoot 同口径。
func trustedManifestInfo(info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o002 != 0 {
		return errSpecSourceInvalid
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && os.Geteuid() != 0 && st.Uid != uint32(os.Geteuid()) {
		return errSpecSourceInvalid
	}
	return nil
}

// ReadSpec 读取并校验一份 OpenAPI 文档，返回内容、是否 YAML 与固定英文错误。
// 本地路径逐段解析符号链接；http(s) 每次都经 provider.DoSSRFProtectedRequest，
// 绝不因缓存命中跳过校验，抓取完全匿名、不注入任何凭据或自定义头。
func (s *SpecSource) ReadSpec(ctx context.Context, specPath string) ([]byte, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// 内置哨兵路径必须先于 url.Parse：builtin: 会被解析成未知 scheme 而被误拒。
	if specPath == model.BuiltinOpenAPISpecPath {
		if s == nil || len(s.BuiltinSpec) == 0 {
			return nil, false, errSpecSourceUnavailable
		}
		return bytes.Clone(s.BuiltinSpec), true, nil
	}
	if strings.TrimSpace(specPath) == "" {
		return nil, false, errSpecSourceInvalid
	}
	u, err := url.Parse(specPath)
	if err != nil {
		return nil, false, errSpecSourceInvalid
	}
	switch u.Scheme {
	case "http", "https":
		if u.Host == "" || u.User != nil {
			return nil, false, errSpecSourceInvalid
		}
		data, err := s.readURLSpec(ctx, u)
		if err != nil {
			return nil, false, err
		}
		return data, isYAMLSpecName(u.Path), nil
	case "":
		if !filepath.IsAbs(specPath) {
			return nil, false, errSpecSourceInvalid
		}
		resolved, err := s.resolveLocalSpec(specPath)
		if err != nil {
			return nil, false, err
		}
		data, err := s.readLocalSpec(resolved)
		if err != nil {
			return nil, false, err
		}
		return data, isYAMLSpecName(resolved), nil
	default:
		return nil, false, errSpecSourceInvalid
	}
}

// ReadAndParseSpec 收敛「来源读取 + 规格解析」两步为单一入口，供清单同步与
// 管理面 loadMCPSpec 复用；source 为 nil 时按严格默认（URL-only、不放行私网）。
func ReadAndParseSpec(ctx context.Context, source *SpecSource, specPath string) (*OpenAPISpec, error) {
	if source == nil {
		source = &SpecSource{}
	}
	data, isYAML, err := source.ReadSpec(ctx, specPath)
	if err != nil {
		return nil, err
	}
	return ParseOpenAPISpec(data, isYAML)
}

// resolveLocalSpec 逐段 EvalSymlinks 并复核每段都落在 resolved root 之内，
// 最后 Lstat 断言常规文件；返回可安全打开的绝对路径。
func (s *SpecSource) resolveLocalSpec(specPath string) (string, error) {
	if s == nil || s.SpecRoot == "" {
		logger.Warn("OpenAPI 本地规格被拒绝", "reason", "empty_spec_root")
		return "", errSpecSourceInvalid
	}
	if err := s.ValidateRoot(); err != nil {
		return "", err
	}
	root := filepath.Clean(s.SpecRoot)
	cleaned := filepath.Clean(specPath)
	rel, err := filepath.Rel(root, cleaned)
	if err != nil || escapesRoot(rel) {
		return "", errSpecSourceInvalid
	}
	current := root
	for _, segment := range strings.Split(rel, string(filepath.Separator)) {
		if segment == "" || segment == "." {
			continue
		}
		current = filepath.Join(current, segment)
		resolved, err := filepath.EvalSymlinks(current)
		if err != nil {
			logger.Warn("OpenAPI 本地规格逐段解析失败", "reason", "symlink_resolve")
			return "", errSpecSourceUnavailable
		}
		step, err := filepath.Rel(root, resolved)
		if err != nil || escapesRoot(step) {
			logger.Warn("OpenAPI 本地规格符号链接逃逸", "reason", "symlink_escape")
			return "", errSpecSourceInvalid
		}
		current = resolved
	}
	info, err := os.Lstat(current)
	if err != nil || !info.Mode().IsRegular() {
		return "", errSpecSourceInvalid
	}
	return current, nil
}

// escapesRoot 判断 filepath.Rel 的结果是否越出 root。
func escapesRoot(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel)
}

// readLocalSpec 打开 resolved 路径、复核 fd 的真实归属后按 io.LimitReader 施加 10 MiB 上限。
// O_NOFOLLOW 禁止最后一段被符号链接替换；/proc/self/fd 复核关闭 Lstat→Open 的 TOCTOU 窗口。
func (s *SpecSource) readLocalSpec(resolved string) ([]byte, error) {
	f, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		logger.Warn("OpenAPI 本地规格打开失败", "reason", "open_failed")
		return nil, errSpecSourceUnavailable
	}
	defer func() { _ = f.Close() }()
	if err := verifyOpenedSpec(f, filepath.Clean(s.SpecRoot), resolved); err != nil {
		return nil, err
	}
	return readBoundedSpec(f)
}

// verifyOpenedSpec 用已打开的 fd 复核最终对象仍是 root 内的同一个常规文件；
// 任何符号链接替换、目录替换或归属漂移都会让 /proc/self/fd 指向别处，直接拒绝。
// 非 Linux 无 /proc/self/fd 时 Readlink 失败一律 fail-closed（拒绝本地规格），
// 这是刻意的平台取舍：宁可在不支持的平台上禁用本地 spec，也不放宽 fd 复核；
// 白盒测试仍覆盖合法/越界/替换三类路径，行为不变。
func verifyOpenedSpec(f *os.File, root, resolved string) error {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errSpecSourceInvalid
	}
	link, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(f.Fd())))
	if err != nil {
		logger.Warn("OpenAPI 本地规格 fd 归属不可核验", "reason", "fd_verify_unavailable")
		return errSpecSourceInvalid
	}
	final, err := filepath.EvalSymlinks(link)
	if err != nil || final != resolved {
		logger.Warn("OpenAPI 本地规格 fd 归属发生漂移", "reason", "fd_path_changed")
		return errSpecSourceInvalid
	}
	rel, err := filepath.Rel(root, final)
	if err != nil || escapesRoot(rel) {
		logger.Warn("OpenAPI 本地规格 fd 越出 root", "reason", "fd_outside_root")
		return errSpecSourceInvalid
	}
	return nil
}

// readURLSpec 用独立匿名 SSRF 安全 client 抓取文档：每次调用都过 URL 级校验，
// 拨号重解析与重定向校验由 provider.DoSSRFProtectedRequest 的 client 保证。
func (s *SpecSource) readURLSpec(ctx context.Context, u *url.URL) ([]byte, error) {
	if s == nil || !s.AllowPrivateUpstreams {
		if isLiteralPrivateHost(u.Hostname()) {
			logger.Warn("OpenAPI 规格 URL 被拒绝", "reason", "private_spec_host")
			return nil, errSpecSourceInvalid
		}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, specFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errSpecSourceInvalid
	}
	// 匿名抓取：不设置任何请求头，不注入 auth_mode / credential_id / custom_headers。
	resp, err := provider.DoSSRFProtectedRequest(req, specFetchTimeout)
	if err != nil {
		logger.Warn("OpenAPI 规格 URL 被 SSRF 校验拒绝或抓取失败", "reason", "ssrf_or_network")
		return nil, errSpecSourceUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, errSpecSourceUnavailable
	}
	return readBoundedSpec(resp.Body)
}

// readBoundedSpec 读取至多 10 MiB + 1 字节，超限即拒绝，不静默截断。
func readBoundedSpec(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxSpecBytes+1))
	if err != nil {
		return nil, errSpecSourceUnavailable
	}
	if len(data) > maxSpecBytes {
		return nil, errSpecTooLarge
	}
	return data, nil
}

// isLiteralPrivateHost 只对字面 IP / localhost 做 fail-closed 补充判定；
// 域名解析结果、永久拒绝集与拨号重解析仍全部由 provider 的出站防护负责。
func isLiteralPrivateHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsUnspecified() || ip.IsMulticast()
}

// isYAMLSpecName 按扩展名选解码器；无扩展名或非 .json 一律按 YAML（YAML 可解析 JSON）。
func isYAMLSpecName(name string) bool {
	return strings.ToLower(filepath.Ext(name)) != ".json"
}
