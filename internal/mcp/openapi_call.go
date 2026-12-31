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

// OpenAPI 组工具本地调用分发：把 operation 与 {path,query,header,body} 命名空间
// 还原成一次真实 REST 请求，复用既有凭据注入与 SSRF 出站链路，只回正文与固定文案。
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
)

const (
	// maxLocalCallBodyBytes 是 2xx 正文的读取上限；多读一个字节用于标识截断。
	maxLocalCallBodyBytes = 1 << 20
	// maxLocalCallMessageBytes 是客户端错误报文上限，不回显整份枚举。
	maxLocalCallMessageBytes  = 512
	maxLocalCallDetailNameLen = 64
	maxLocalCallHints         = 8
	maxAuditNameLen           = 255

	// 对外错误文案一律固定英文，细节只追加逐项点名的键名（不回显值、路径或 spec 内容）。
	msgOpenAPIInvalidArguments     = "invalid arguments for grouped tool call"
	msgOpenAPIUnknownOperation     = "unknown operation for grouped tool call"
	msgOpenAPIUpstreamStatus       = "upstream returned an error status"
	msgOpenAPINonTextBody          = "upstream returned non-text content"
	msgOpenAPIStreamingUnsupported = "streaming responses are not supported"
	localCallTruncatedMarker       = "\n[truncated]"
)

var (
	// errLocalCallSpec 是快照/规格不可用的内部哨兵，归 upstream_unreachable。
	errLocalCallSpec = errors.New("openapi spec snapshot is unavailable")
	// errLocalCallUnreachable 是基址、SSRF 与规格类失败的内部哨兵。
	errLocalCallUnreachable = errors.New("openapi outbound is unreachable")
	// errLocalCallIdentity 是内置进程内调用身份缺失/不一致的内部哨兵。
	errLocalCallIdentity = errors.New("in-process identity unavailable")
)

// localArgsError 只携带可点名的键名，绝不携带客户端值或上游错误链。
type localArgsError struct{ detail string }

func (e *localArgsError) Error() string { return "invalid openapi local call arguments" }

func localArgsFailure(detail string) error { return &localArgsError{detail: detail} }

// localNamespaces 是组工具 schema 里 arguments 的四个固定命名空间。
var localNamespaces = []string{"path", "query", "header", "body"}

// localCallArgs 是已解析的组工具入参。
type localCallArgs struct {
	operation  string
	namespaces map[string]map[string]any
}

// localRESTRequest 是结构化构造出的出站请求；HeaderNames 只存头名，供跨主机重定向剥头。
type localRESTRequest struct {
	Method      string
	URL         *url.URL
	Header      http.Header
	Body        []byte
	HeaderNames map[string]string
}

// localCall 处理 transport=openapi 的组工具调用（设计 §6.5 五步）：
// 解析与 operation 级复核 → 结构化 URL 与 URL 级校验 → 既有出站 client →
// 限流正文与错误映射 → 审计字段。IsError / ResultBytes 由调用分支置值。
func (g *Gateway) localCall(ctx context.Context, srv *Server, spec *OpenAPISpec, group string,
	raw json.RawMessage, grants map[uint][]string, audit *model.MCPToolCall) (*mcp.CallToolResult, error) {

	// step 1：解析 operation 与 arguments，失败一律 invalid_arguments。
	args, err := parseLocalCallArguments(raw)
	if err != nil {
		audit.ErrorKind = ErrorKindInvalidArguments
		logLocalCall(audit, srv, nil, 0)
		return nil, localInvalidParams(argsErrorMessage(err))
	}
	// boundHash 取当前 spec.Hash：授权行天然绑定当前快照，旧授权删除归清单同步。
	if spec == nil || spec.Hash == "" {
		audit.ErrorKind = ErrorKindUpstreamUnreachable
		logLocalCall(audit, srv, nil, 0)
		return nil, callUpstreamError(srv, errLocalCallSpec)
	}
	groups, err := buildGroupPlan(srv, spec)
	if err != nil {
		audit.ErrorKind = ErrorKindUpstreamUnreachable
		logLocalCall(audit, srv, nil, 0)
		return nil, callUpstreamError(srv, errLocalCallSpec)
	}
	var ids []string
	var chosen *OpenAPIOperation
	for i := range groups {
		if groups[i].name != group {
			continue
		}
		ids = groups[i].ids
		for j := range groups[i].ops {
			if groups[i].ops[j].ID == args.operation {
				op := groups[i].ops[j]
				chosen = &op
				break
			}
		}
		break
	}
	if ids == nil {
		// tool_not_found 只保留给组工具名本身不存在。
		audit.ErrorKind = ErrorKindToolNotFound
		logLocalCall(audit, srv, nil, 0)
		return nil, invalidParamsError(fmt.Sprintf("unknown tool '%s'", namespacedName(srv.Prefix, group)))
	}
	if chosen == nil {
		allowed := SpecBoundAllowedOperations(spec, spec.Hash, group, ids, srv, grants[srv.ID])
		audit.ErrorKind = ErrorKindInvalidArguments
		logLocalCall(audit, srv, nil, 0)
		return nil, localInvalidParams(msgOpenAPIUnknownOperation + formatOperationHints(args.operation, allowed))
	}
	// 审计字段在复核前落定：被拒绝的 operation 也要能在既有字符串字段里定位。
	audit.NamespacedToolName = localAuditName(srv, group, args.operation)
	// operation 级复核与列举期共用同一授权集合，且发生在凭据解析与出站之前。
	if !SpecBoundOperationAllowed(spec, spec.Hash, group, args.operation, srv, nil, grants, srv.ID) {
		audit.ErrorKind = ErrorKindForbidden
		logLocalCall(audit, srv, chosen, 0)
		return nil, invalidParamsError(fmt.Sprintf("tool '%s' is not available to this key", namespacedName(srv.Prefix, group)))
	}

	// step 2：结构化构造最终 URL 与请求；路径穿越/未声明键归 invalid_arguments。
	rest, err := buildLocalRESTRequest(srv, *chosen, args.namespaces)
	if err != nil {
		var argsErr *localArgsError
		switch {
		case errors.As(err, &argsErr):
			audit.ErrorKind = ErrorKindInvalidArguments
			logLocalCall(audit, srv, chosen, 0)
			return nil, localInvalidParams(argsErrorMessage(err))
		default: // SSRF 阻断、基址非法等归 unreachable。
			audit.ErrorKind = ErrorKindUpstreamUnreachable
			logLocalCall(audit, srv, chosen, 0)
			return nil, callUpstreamError(srv, err)
		}
	}

	// step 3：内置服务器在进程内派发根 handler；其它来源保留既有出站 client。
	builtin := srv.Source == model.MCPSourceBuiltin
	rpcCtx, cancel := context.WithTimeout(ctx, rpcTimeout(srv))
	defer cancel()
	var resp *http.Response
	if builtin {
		user, key, err := g.inProcIdentity(ctx)
		if err != nil {
			audit.ErrorKind = ErrorKindUpstreamUnreachable
			logLocalCall(audit, srv, chosen, 0)
			return nil, callUpstreamError(srv, errLocalCallIdentity)
		}
		handler := g.inProcHandlerSnapshot()
		if handler == nil {
			audit.ErrorKind = ErrorKindUpstreamUnreachable
			logLocalCall(audit, srv, chosen, 0)
			return nil, callUpstreamError(srv, errLocalCallUnreachable)
		}
		// 身份只经 context 传递；进程内请求不设置 Authorization/x-api-key 等凭据头。
		rpcCtx = auth.WithInternalIdentity(rpcCtx, user, key)
		req, err := http.NewRequestWithContext(rpcCtx, rest.Method, rest.URL.String(), bytes.NewReader(rest.Body))
		if err != nil {
			audit.ErrorKind = ErrorKindUpstreamUnreachable
			logLocalCall(audit, srv, chosen, 0)
			return nil, callUpstreamError(srv, errLocalCallUnreachable)
		}
		req.Header = rest.Header.Clone()
		resp, err = inProcServe(rpcCtx, handler, req)
		if err != nil {
			audit.ErrorKind = connectErrorKind(err)
			logLocalCall(audit, srv, chosen, 0)
			return nil, callUpstreamError(srv, err)
		}
	} else {
		// 注入头与凭据头由 authTransport 逐请求登记；spec 声明的 header 参数在此显式登记，
		// 让 stripInjectedHeaders 在跨主机重定向时无条件剥掉任意头名凭据。
		client := newUpstreamHTTPClient(srv, g.store)
		transport, ok := client.Transport.(*authTransport)
		if !ok {
			// 断言不成立时绝不继续出站：spec 声明的 header 参数头名无法登记，
			// 跨主机重定向会带出调用方头值，直接 fail-closed 归 unreachable。
			audit.ErrorKind = ErrorKindUpstreamUnreachable
			logLocalCall(audit, srv, chosen, 0)
			return nil, callUpstreamError(srv, errLocalCallUnreachable)
		}
		transport.rememberHeaders(rest.HeaderNames)
		req, err := http.NewRequestWithContext(rpcCtx, rest.Method, rest.URL.String(), bytes.NewReader(rest.Body))
		if err != nil {
			audit.ErrorKind = ErrorKindUpstreamUnreachable
			logLocalCall(audit, srv, chosen, 0)
			return nil, callUpstreamError(srv, errLocalCallUnreachable)
		}
		req.Header = rest.Header.Clone()
		// authTransport.RoundTrip 在同源请求上用 Header.Set 注入凭据，必然覆盖同名参数，
		// 因此这里先设 spec header 参数也不会覆盖注入的凭据头。
		resp, err = client.Do(req)
		if err != nil {
			audit.ErrorKind = connectErrorKind(err)
			logLocalCall(audit, srv, chosen, 0)
			return nil, callUpstreamError(srv, err)
		}
	}
	defer func() { _ = resp.Body.Close() }()
	// 内置服务器的流式响应不进入正文读取：立即关闭并取消，不等待 rpcTimeout。
	if builtin && isEventStreamContentType(resp.Header.Get("Content-Type")) {
		_ = resp.Body.Close()
		cancel()
		audit.ErrorKind = ErrorKindUpstreamError
		logLocalCall(audit, srv, chosen, resp.StatusCode)
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: msgOpenAPIStreamingUnsupported}},
		}, nil
	}

	// step 4：非 2xx 不回正文、置 IsError 与显式 ErrorKind；2xx 只包限流后的 JSON/文本正文。
	// 正文读取与错误归类完成后统一记录一次，避免提前打「完成」与审计 ErrorKind 不一致。
	defer func() { logLocalCall(audit, srv, chosen, resp.StatusCode) }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		audit.ErrorKind = ErrorKindUpstreamError
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{
				Text: fmt.Sprintf("%s: HTTP %d", msgOpenAPIUpstreamStatus, resp.StatusCode),
			}},
		}, nil
	}
	text, err := limitedTextBody(resp.Body)
	if err != nil {
		audit.ErrorKind = connectErrorKind(err)
		return nil, callUpstreamError(srv, err)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
}

// inProcIdentity 为内置进程内调用读取调用方身份：密钥与属主用户必须存在、启用且互相匹配。
// 只认 scope 引用的行，绝不使用服务器上的历史凭据或请求头；任何不一致都失败关闭。
func (g *Gateway) inProcIdentity(ctx context.Context) (*model.User, *model.APIKey, error) {
	scope, ok := scopeFromContext(ctx)
	if !ok || g.store == nil {
		return nil, nil, errLocalCallIdentity
	}
	key, err := g.store.GetAPIKeyByID(ctx, scope.KeyID)
	if err != nil || key == nil {
		return nil, nil, errLocalCallIdentity
	}
	user, err := g.store.GetUserByID(ctx, scope.UserID)
	if err != nil || user == nil {
		return nil, nil, errLocalCallIdentity
	}
	if key.UserID != user.ID || !key.Enabled || !user.Enabled {
		return nil, nil, errLocalCallIdentity
	}
	return user, key, nil
}

// isEventStreamContentType 判定响应 Content-Type 前缀是否为 SSE（大小写不敏感）。
func isEventStreamContentType(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "text/event-stream")
}

// logLocalCall 以 request_id 关联补 operation / method / path 模板 / status_code；
// 绝不写 query、body、header 值或凭据。
func logLocalCall(audit *model.MCPToolCall, srv *Server, op *OpenAPIOperation, status int) {
	fields := []any{"request_id", audit.RequestID, "server_id", srv.ID, "status_code", status,
		"error_kind", audit.ErrorKind}
	if op != nil {
		fields = append(fields, "operation", op.ID, "method", strings.ToUpper(op.Method), "path_template", op.Path)
	}
	// 2xx 也可能在正文读取失败后落到错误 kind，日志级别必须跟随审计归类。
	if status == 0 || audit.ErrorKind != ErrorKindSuccess ||
		status < http.StatusOK || status >= http.StatusMultipleChoices {
		logger.Warn("OpenAPI 组工具本地调用失败", fields...)
		return
	}
	logger.Info("OpenAPI 组工具本地调用完成", fields...)
}

// localAuditName 把 operation 记进既有字符串字段：<Prefix>-<group>/<operation>。
func localAuditName(srv *Server, group, operation string) string {
	name := namespacedName(srv.Prefix, group) + "/" + operation
	if len(name) > maxAuditNameLen {
		// varchar(255) 按 rune 边界截断，避免切断多字节 UTF-8 写入非法字符串。
		end := 0
		for i := range name {
			if i > maxAuditNameLen {
				break
			}
			end = i
		}
		name = name[:end]
	}
	return name
}

func localInvalidParams(message string) error {
	if len(message) > maxLocalCallMessageBytes {
		message = message[:maxLocalCallMessageBytes]
	}
	return invalidParamsError(message)
}

func argsErrorMessage(err error) string {
	var argsErr *localArgsError
	if errors.As(err, &argsErr) {
		return msgOpenAPIInvalidArguments + ": " + argsErr.detail
	}
	return msgOpenAPIInvalidArguments
}

// parseLocalCallArguments 严格解析顶层与 arguments 两层对象；四命名空间各自也是对象。
func parseLocalCallArguments(raw json.RawMessage) (*localCallArgs, error) {
	var top map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &top) != nil || top == nil {
		return nil, localArgsFailure("arguments must be an object")
	}
	for key := range top {
		if key != "operation" && key != "arguments" {
			return nil, localArgsFailure("unexpected key '" + safeDetailName(key) + "'")
		}
	}
	var operation string
	if err := json.Unmarshal(top["operation"], &operation); err != nil || !validOperationID(operation) {
		return nil, localArgsFailure("operation must be a valid identifier")
	}
	out := &localCallArgs{operation: operation, namespaces: make(map[string]map[string]any, len(localNamespaces))}
	for _, ns := range localNamespaces {
		out.namespaces[ns] = map[string]any{}
	}
	argsRaw, ok := top["arguments"]
	if !ok {
		return out, nil
	}
	var namespaces map[string]json.RawMessage
	if json.Unmarshal(argsRaw, &namespaces) != nil || namespaces == nil {
		return nil, localArgsFailure("arguments must be an object")
	}
	for key := range namespaces {
		if !isLocalNamespace(key) {
			return nil, localArgsFailure("unexpected key '" + safeDetailName(key) + "'")
		}
	}
	for _, ns := range localNamespaces {
		value, ok := namespaces[ns]
		if !ok {
			continue
		}
		obj, err := decodeJSONObject(value)
		if err != nil {
			return nil, localArgsFailure(ns + " must be an object")
		}
		out.namespaces[ns] = obj
	}
	return out, nil
}

func isLocalNamespace(ns string) bool {
	for _, candidate := range localNamespaces {
		if candidate == ns {
			return true
		}
	}
	return false
}

func validOperationID(id string) bool {
	if id == "" || len(id) > maxOperationIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// decodeJSONObject 用 UseNumber 解码单个 JSON 对象，拒绝 null、其它类型与尾随数据。
func decodeJSONObject(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("json object is null")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing json data")
	}
	return obj, nil
}

// safeDetailName 把报错里点名的键名收敛成有界标识符字符集，不回显任意客户端内容。
func safeDetailName(name string) string {
	if len(name) > maxLocalCallDetailNameLen {
		name = name[:maxLocalCallDetailNameLen]
	}
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '_' || r == '-' || r == '.' || r == ':' {
			return r
		}
		return '_'
	}, name)
}

// formatOperationHints 给枚举外 operation 至多 8 个最近邻提示，不回显整份枚举。
func formatOperationHints(target string, allowed []string) string {
	hints := nearestOperations(target, allowed)
	if len(hints) == 0 {
		return ""
	}
	return " (nearest: " + strings.Join(hints, ", ") + ")"
}

func nearestOperations(target string, allowed []string) []string {
	type candidate struct {
		id   string
		cost int
	}
	items := make([]candidate, 0, len(allowed))
	for _, id := range allowed {
		if id == "" {
			continue
		}
		items = append(items, candidate{id: id, cost: editDistance(target, id)})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].cost != items[j].cost {
			return items[i].cost < items[j].cost
		}
		return items[i].id < items[j].id
	})
	out := make([]string, 0, maxLocalCallHints)
	for i := range items {
		if len(out) == maxLocalCallHints {
			break
		}
		out = append(out, safeDetailName(items[i].id))
	}
	return out
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		copy(prev, cur)
	}
	return prev[len(b)]
}

// validateNamespaces 只做顶层 required、保留头与基本 type 校验；错误逐项点名。
func validateNamespaces(op OpenAPIOperation, ns map[string]map[string]any) error {
	declared := map[string]map[string]OpenAPIParam{
		"path": {}, "query": {}, "header": {},
	}
	for _, param := range op.Params {
		if params := declared[param.In]; params != nil && param.Name != "" {
			params[param.Name] = param
		}
	}
	bodyProps := map[string]bool{}
	bodyRequired := map[string]bool{}
	if op.Body != nil {
		for _, name := range op.Body.Properties {
			bodyProps[name] = true
		}
		for _, name := range op.Body.Required {
			bodyRequired[name] = true
		}
	}
	// 路径模板占位符必须来自声明的 path 参数，避免规格缺失时凭空扩张可填键。
	for _, segment := range strings.Split(op.Path, "/") {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			if _, ok := declared["path"][segment[1:len(segment)-1]]; !ok {
				return localArgsFailure("path parameter is not declared")
			}
		}
	}
	for name := range declared["header"] {
		if forbiddenHeaderName(name) {
			return localArgsFailure("header key 'header." + safeDetailName(name) + "' is reserved")
		}
	}
	for _, namespace := range localNamespaces {
		values := ns[namespace]
		legal := legalNamespaceNames(namespace, declared[namespace], bodyProps)
		for _, key := range sortedAnyKeys(values) {
			dotted := namespace + "." + safeDetailName(key)
			if namespace == "body" {
				if !bodyProps[key] {
					return localArgsFailure("unexpected key '" + dotted + "' (allowed: " + legal + ")")
				}
				continue
			}
			param, ok := declared[namespace][key]
			if !ok {
				return localArgsFailure("unexpected key '" + dotted + "' (allowed: " + legal + ")")
			}
			if checkParamType(param.Type, values[key]) != nil {
				return localArgsFailure("invalid type for key '" + dotted + "' (expected " + safeParamType(param.Type) + ")")
			}
		}
		if namespace != "body" {
			for name, param := range declared[namespace] {
				if param.Required {
					if _, ok := values[name]; !ok {
						return localArgsFailure("missing required key '" + namespace + "." + safeDetailName(name) + "'")
					}
				}
			}
			continue
		}
		for name := range bodyRequired {
			if _, ok := values[name]; !ok {
				return localArgsFailure("missing required key 'body." + safeDetailName(name) + "'")
			}
		}
	}
	return nil
}

func legalNamespaceNames(namespace string, params map[string]OpenAPIParam, bodyProps map[string]bool) string {
	names := make([]string, 0, len(params)+len(bodyProps))
	if namespace == "body" {
		for name := range bodyProps {
			names = append(names, safeDetailName(name))
		}
	} else {
		for name := range params {
			names = append(names, safeDetailName(name))
		}
	}
	sort.Strings(names)
	out := strings.Join(names, ",")
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

func safeParamType(typ string) string {
	switch strings.ToLower(typ) {
	case "integer", "number", "boolean", "array", "object":
		return strings.ToLower(typ)
	default:
		return "string"
	}
}

// checkParamType 是基本类型校验：标量可字符串化，整数/数字/布尔另做解析检查。
func checkParamType(typ string, value any) error {
	switch strings.ToLower(typ) {
	case "integer":
		if !numericValue(value, true) {
			return errors.New("integer expected")
		}
	case "number":
		if !numericValue(value, false) {
			return errors.New("number expected")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			s, ok := scalarString(value)
			if !ok || (s != "true" && s != "false") {
				return errors.New("boolean expected")
			}
		}
	case "array":
		if _, ok := value.([]any); !ok {
			return errors.New("array expected")
		}
	case "object":
		if _, ok := value.(map[string]any); !ok {
			return errors.New("object expected")
		}
	default:
		if _, ok := scalarString(value); !ok {
			return errors.New("string expected")
		}
	}
	return nil
}

func numericValue(value any, integerOnly bool) bool {
	var text string
	switch v := value.(type) {
	case json.Number:
		text = v.String()
	case string:
		text = v
	default:
		return false
	}
	if integerOnly {
		_, err := strconv.ParseInt(text, 10, 64)
		return err == nil
	}
	_, err := strconv.ParseFloat(text, 64)
	return err == nil
}

// scalarString 只允许无控制字符的标量进入 path/query/header；绝不回显值。
func scalarString(value any) (string, bool) {
	var out string
	switch v := value.(type) {
	case string:
		out = v
	case json.Number:
		out = v.String()
	case bool:
		out = strconv.FormatBool(v)
	default:
		return "", false
	}
	for _, r := range out {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return out, true
}

func queryStrings(value any) ([]string, error) {
	if list, ok := value.([]any); ok {
		out := make([]string, 0, len(list))
		for _, item := range list {
			text, ok := scalarString(item)
			if !ok {
				return nil, errors.New("invalid query value")
			}
			out = append(out, text)
		}
		return out, nil
	}
	text, ok := scalarString(value)
	if !ok {
		return nil, errors.New("invalid query value")
	}
	return []string{text}, nil
}

// forbiddenHeaderName 沿用 validateMCPServer 的禁止表（authorization / x-api-key），
// 并扩展 cookie / proxy-authorization / host / x-forwarded-* 与逐跳头。
func forbiddenHeaderName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "authorization", "x-api-key", "x-goog-api-key", "cookie", "proxy-authorization",
		"host", "content-length", "transfer-encoding", "connection":
		return true
	}
	return strings.HasPrefix(lower, "x-forwarded-")
}

func customHeaderCollision(headers map[string]string, canonical string) bool {
	for key := range headers {
		if strings.EqualFold(http.CanonicalHeaderKey(key), canonical) {
			return true
		}
	}
	return false
}

func sortedAnyKeys(values map[string]any) []string {
	out := make([]string, 0, len(values))
	for key := range values {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func localBaseURL(srv *Server) string {
	if srv.BaseURL != "" {
		return srv.BaseURL
	}
	return srv.URL
}

// buildLocalRESTRequest 校验命名空间后还原 method、结构化 URL、header 与 JSON body，
// 并登记所有注入头、凭据头与 spec 声明的 header 参数头名。
func buildLocalRESTRequest(srv *Server, op OpenAPIOperation, ns map[string]map[string]any) (*localRESTRequest, error) {
	if err := validateNamespaces(op, ns); err != nil {
		return nil, err
	}
	rest := &localRESTRequest{
		Method:      strings.ToUpper(op.Method),
		Header:      make(http.Header),
		HeaderNames: make(map[string]string),
	}
	for _, param := range op.Params {
		if param.In == "header" {
			rest.HeaderNames[http.CanonicalHeaderKey(param.Name)] = ""
		}
	}
	for key := range srv.CustomHeaders {
		rest.HeaderNames[http.CanonicalHeaderKey(key)] = ""
	}
	if srv.AuthMode == upstreamBearerMode {
		rest.HeaderNames["Authorization"] = ""
	}
	for _, key := range sortedAnyKeys(ns["header"]) {
		if forbiddenHeaderName(key) {
			return nil, localArgsFailure("header key 'header." + safeDetailName(key) + "' is reserved")
		}
		canonical := http.CanonicalHeaderKey(key)
		if customHeaderCollision(srv.CustomHeaders, canonical) ||
			(canonical == "Authorization" && srv.AuthMode == upstreamBearerMode) {
			return nil, localArgsFailure("header key 'header." + safeDetailName(key) + "' is reserved for credentials")
		}
		value, ok := scalarString(ns["header"][key])
		if !ok {
			return nil, localArgsFailure("invalid value for key 'header." + safeDetailName(key) + "'")
		}
		rest.Header.Set(canonical, value)
		rest.HeaderNames[canonical] = ""
	}
	// 内置服务器固定用进程内基址并跳过 base_url/同源校验；其它来源保持既有校验。
	builtin := srv.Source == model.MCPSourceBuiltin
	baseRaw := localBaseURL(srv)
	if builtin {
		baseRaw = inProcHost
	}
	final, err := buildFinalURLWith(baseRaw, op.Path, ns["path"], ns["query"], !builtin)
	if err != nil {
		return nil, err
	}
	if !builtin {
		// 同源基准必须与 authTransport 的 srv.URL 一致，否则凭据会静默不注入。
		if !sameUpstreamHost(final, srv.URL) {
			return nil, fmt.Errorf("%w: base url mismatch", errLocalCallUnreachable)
		}
	}
	rest.URL = final
	if len(ns["body"]) > 0 {
		body, err := json.Marshal(ns["body"])
		if err != nil {
			return nil, localArgsFailure("body must be a json object")
		}
		rest.Body = body
		rest.Header.Set("Content-Type", "application/json")
	}
	return rest, nil
}

// buildFinalURL 由 url.Parse(base_url) 克隆后只设 Path / RawPath / RawQuery：
// path 逐段转义，拒绝 /、..、编码斜杠、//、userinfo、CRLF；发请求前显式做一次
// 初始 URL 级校验，构造后再对最终 URL 做 URL 级校验并拒绝 scheme/host/port 变化。
func buildFinalURL(baseRaw, pathTemplate string, pathArgs, queryArgs map[string]any) (*url.URL, error) {
	return buildFinalURLWith(baseRaw, pathTemplate, pathArgs, queryArgs, true)
}

// buildFinalURLWith 是 buildFinalURL 的可控版本：validateOutbound 为 false 时跳过
// provider.ValidateOutboundURL（仅内置服务器的进程内基址使用），其余校验完全一致。
func buildFinalURLWith(baseRaw, pathTemplate string, pathArgs, queryArgs map[string]any, validateOutbound bool) (*url.URL, error) {
	if baseRaw == "" || strings.ContainsAny(baseRaw, "{}") || strings.ContainsAny(baseRaw, "\r\n") {
		return nil, fmt.Errorf("%w: invalid base url", errLocalCallUnreachable)
	}
	base, err := url.Parse(baseRaw)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" ||
		strings.ContainsAny(base.Path, "{}") || strings.ContainsAny(base.Path, "\r\n") {
		return nil, fmt.Errorf("%w: invalid base url", errLocalCallUnreachable)
	}
	if validateOutbound {
		if err := provider.ValidateOutboundURL(base); err != nil {
			return nil, fmt.Errorf("%w: outbound url blocked", errLocalCallUnreachable)
		}
	}
	if !strings.HasPrefix(pathTemplate, "/") {
		return nil, localArgsFailure("invalid path")
	}
	combined := strings.TrimSuffix(base.Path, "/") + "/" + strings.TrimPrefix(pathTemplate, "/")
	if strings.Contains(combined, "//") || strings.ContainsAny(combined, "\r\n") {
		return nil, localArgsFailure("invalid path")
	}
	// 根路径操作 path="/" 允许构造 Path="/"（RawPath=""）；base_url 带 path 前缀时
	// 保留前缀并以 "/" 结尾，不留空段进入 validatePathSegment。
	rootPath := pathTemplate == "/"
	segmentSource := combined
	if rootPath {
		segmentSource = strings.TrimSuffix(combined, "/")
	}
	segments := []string{}
	if segmentSource != "" {
		segments = strings.Split(strings.TrimPrefix(segmentSource, "/"), "/")
	}
	decoded := make([]string, 0, len(segments))
	escaped := make([]string, 0, len(segments))
	for _, segment := range segments {
		value := segment
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			name := segment[1 : len(segment)-1]
			raw, ok := pathArgs[name]
			if !ok {
				return nil, localArgsFailure("missing required key 'path." + safeDetailName(name) + "'")
			}
			text, ok := scalarString(raw)
			if !ok {
				return nil, localArgsFailure("invalid value for key 'path." + safeDetailName(name) + "'")
			}
			value = text
		} else {
			unescaped, err := url.PathUnescape(segment)
			if err != nil {
				return nil, localArgsFailure("invalid path")
			}
			value = unescaped
		}
		if err := validatePathSegment(value); err != nil {
			return nil, err
		}
		decoded = append(decoded, value)
		escaped = append(escaped, url.PathEscape(value))
	}
	query := url.Values{}
	for _, key := range sortedAnyKeys(queryArgs) {
		values, err := queryStrings(queryArgs[key])
		if err != nil {
			return nil, localArgsFailure("invalid value for key 'query." + safeDetailName(key) + "'")
		}
		for _, value := range values {
			query.Add(key, value)
		}
	}
	final := *base
	if len(decoded) == 0 {
		final.Path, final.RawPath = "/", ""
	} else {
		final.Path = "/" + strings.Join(decoded, "/")
		final.RawPath = "/" + strings.Join(escaped, "/")
		if rootPath {
			final.Path += "/"
			final.RawPath += "/"
		}
	}
	final.RawQuery = query.Encode()
	final.Fragment, final.ForceQuery, final.User = "", false, nil
	if final.Scheme != base.Scheme || final.Host != base.Host || final.Port() != base.Port() ||
		final.User != nil || final.Fragment != "" {
		return nil, fmt.Errorf("%w: url components changed", errLocalCallUnreachable)
	}
	if validateOutbound {
		if err := provider.ValidateOutboundURL(&final); err != nil {
			return nil, fmt.Errorf("%w: outbound url blocked", errLocalCallUnreachable)
		}
	}
	return &final, nil
}

// validatePathSegment 拒绝逐段路径穿越、编码斜杠、userinfo 混淆与 CRLF/控制字符。
func validatePathSegment(value string) error {
	if value == "" || value == "." || value == ".." ||
		strings.Contains(value, "/") || strings.Contains(value, "\\") || strings.Contains(value, "@") {
		return localArgsFailure("invalid path")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return localArgsFailure("invalid path")
		}
	}
	if strings.Contains(value, "%") {
		unescaped, err := url.PathUnescape(value)
		if err != nil || strings.ContainsAny(unescaped, "/\\") {
			return localArgsFailure("invalid path")
		}
		for _, r := range unescaped {
			if unicode.IsControl(r) {
				return localArgsFailure("invalid path")
			}
		}
	}
	return nil
}

// limitedTextBody 只包 JSON/文本正文：1 MiB 限流、截断可标识，绝不透传响应头。
func limitedTextBody(body io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxLocalCallBodyBytes+1))
	if err != nil {
		return "", err
	}
	truncated := len(data) > maxLocalCallBodyBytes
	if truncated {
		data = data[:maxLocalCallBodyBytes]
	}
	if !utf8.Valid(data) {
		return msgOpenAPINonTextBody, nil
	}
	for _, r := range string(data) {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') {
			return msgOpenAPINonTextBody, nil
		}
	}
	text := string(data)
	if truncated {
		text += localCallTruncatedMarker
	}
	return text, nil
}
