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

package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"aigate/internal/openapispec"
)

// 工具参数与快照构造上限：与设计 §6.10 的 64 KiB 工具参数预算一致。
const (
	maxToolArgsBytes = 64 << 10
	maxToolArgsDepth = 64
)

// requestSecretCardMessage 是模型提供秘密字段时的固定英文错误片段（设计 §6.4）。
const requestSecretCardMessage = "this argument must be entered by the administrator in the confirmation card"

// ToolArgs 是模型传入工具参数的结构：operation 必须是目录中的精确操作标识，
// arguments 仅包含 path/query/header/body 四个命名空间。
type ToolArgs struct {
	Operation string `json:"operation"`
	Arguments struct {
		Path   map[string]any `json:"path"`
		Query  map[string]any `json:"query"`
		Header map[string]any `json:"header"`
		Body   map[string]any `json:"body"`
	} `json:"arguments"`
}

// CanonicalRequest 是校验后的规范化 HTTP 请求快照。Method 为大写 HTTP 方法，
// Path 为未转义的解码路径，RawQuery 为编码后的查询串，Body 为规范化 JSON（无 body 时为 nil），
// Headers 仅包含非凭据 header（body 存在时含 Content-Type: application/json）。
// 凭据类 header（Authorization/Cookie/X-CSRF-Token 等）由执行器按运行上下文注入，绝不来自模型参数。
type CanonicalRequest struct {
	Method   string
	Path     string
	RawQuery string
	Body     []byte
	Headers  map[string]string
}

// Invocation 是一次已校验、可审计的操作调用。Op 是目录元数据的副本（FileOutput 已按实际参数收窄），
// Req 是用于审批与执行的规范化快照，ArgsSHA256 为 op.ID+"\n"+规范化快照 SHA-256 的十六进制，
// Args 保留原始模型参数仅供内存使用（落审批记录的是加密后的规范化快照）。
type Invocation struct {
	Op         OpMeta
	Req        CanonicalRequest
	ArgsSHA256 string
	Args       json.RawMessage
}

// requestReservedHeaders 是模型一律不得提供的保留 header（小写，大小写不敏感）；
// 除精确项外，所有 x-forwarded-* 前缀同样保留。
var requestReservedHeaders = map[string]struct{}{
	"authorization":       {},
	"x-csrf-token":        {},
	"cookie":              {},
	"host":                {},
	"content-length":      {},
	"transfer-encoding":   {},
	"connection":          {},
	"proxy-authorization": {},
}

// 可能返回 CSV 的 3 条操作与 docs/openapi.yaml 中声明 text/csv 响应的集合保持同步
// （目录/快照测试校验集合漂移）；按实际 format 参数收窄的规则在 requestNarrowFileOutput 中显式声明。

// BuildInvocation 严格解析模型参数并组装安全、可复现的调用快照。
// 拒绝重复 JSON 键、未知顶层/命名空间/参数键、未声明 operation、非法类型与必填缺失；
// 路径参数按段校验并用模板填充，query 编码，header 仅允许声明的非保留项，body 按 OpenAPI 声明校验并规范化。
// 模型提供任何秘密字段都会返回要求管理员在确认卡片填写的英文错误；秘密必填字段不由模型承担。
func BuildInvocation(c *Catalog, rawArgs []byte) (*Invocation, error) {
	if c == nil {
		return nil, errors.New("assistant catalog is nil")
	}
	if len(rawArgs) > maxToolArgsBytes {
		return nil, fmt.Errorf("invalid arguments: arguments too large (limit %d bytes)", maxToolArgsBytes)
	}
	root, err := requestDecodeJSON(rawArgs)
	if err != nil {
		return nil, err
	}
	rootObj, ok := root.(map[string]any)
	if !ok {
		return nil, errors.New("invalid arguments: top-level JSON value must be an object")
	}
	for _, key := range requestSortedKeys(rootObj) {
		if key != "operation" && key != "arguments" {
			return nil, fmt.Errorf("unknown top-level argument %q", key)
		}
	}
	opVal, ok := rootObj["operation"]
	if !ok {
		return nil, errors.New("operation is required")
	}
	opName, ok := opVal.(string)
	if !ok {
		return nil, errors.New("operation must be a string")
	}
	op, ok := c.Ops[opName]
	if !ok {
		return nil, fmt.Errorf("unknown operation %q", opName)
	}

	argsObj := map[string]any{}
	if argsVal, hasArgs := rootObj["arguments"]; hasArgs {
		parsed, ok := argsVal.(map[string]any)
		if !ok {
			return nil, errors.New("arguments must be a JSON object")
		}
		argsObj = parsed
	}
	pathArg := map[string]any{}
	queryArg := map[string]any{}
	headerArg := map[string]any{}
	bodyArg := map[string]any{}
	bodyProvided := false
	for _, namespace := range requestSortedKeys(argsObj) {
		value := argsObj[namespace]
		switch namespace {
		case "path", "query", "header":
			obj, ok := value.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("arguments.%s must be a JSON object", namespace)
			}
			switch namespace {
			case "path":
				pathArg = obj
			case "query":
				queryArg = obj
			case "header":
				headerArg = obj
			}
		case "body":
			if value == nil {
				continue
			}
			obj, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("arguments.body must be a JSON object")
			}
			bodyArg = obj
			bodyProvided = true
		default:
			return nil, fmt.Errorf("unknown argument namespace %q", namespace)
		}
	}

	pathDecls := map[string]openapispec.OpenAPIParam{}
	queryDecls := map[string]openapispec.OpenAPIParam{}
	headerDecls := map[string]openapispec.OpenAPIParam{}
	for _, p := range op.Params {
		switch strings.ToLower(p.In) {
		case "path":
			pathDecls[p.Name] = p
		case "query":
			queryDecls[p.Name] = p
		case "header":
			if requestHeaderReserved(p.Name) {
				continue
			}
			lower := strings.ToLower(p.Name)
			if _, dup := headerDecls[lower]; dup {
				return nil, fmt.Errorf("operation %q declares duplicate header parameter %q", op.ID, p.Name)
			}
			headerDecls[lower] = p
		}
	}
	placeholders := openapispec.PathTemplateParams(op.Path)
	placeholderNames := make([]string, 0, len(placeholders))
	placeholderSet := make(map[string]struct{}, len(placeholders))
	for _, ph := range placeholders {
		placeholderNames = append(placeholderNames, ph.Name)
		placeholderSet[ph.Name] = struct{}{}
		if _, ok := pathDecls[ph.Name]; !ok {
			return nil, fmt.Errorf("operation %q is missing declared path parameter %q", op.ID, ph.Name)
		}
	}
	sort.Strings(placeholderNames)
	for _, name := range sortedParamNames(pathDecls) {
		if _, ok := placeholderSet[name]; !ok {
			return nil, fmt.Errorf("operation %q declares path parameter %q not present in path template", op.ID, name)
		}
	}

	method := strings.ToLower(op.Method)

	// 第一阶段：拒绝秘密字段与未知参数；路径/查询/header 的命名空间错误先于类型校验。
	for _, key := range requestSortedKeys(pathArg) {
		if field := "path." + key; IsSecretField(field) {
			return nil, requestSecretError(field)
		}
		if _, ok := pathDecls[key]; !ok {
			return nil, fmt.Errorf("unknown path parameter %q", key)
		}
	}
	for _, key := range requestSortedKeys(queryArg) {
		if field := "query." + key; IsSecretField(field) {
			return nil, requestSecretError(field)
		}
		if _, ok := queryDecls[key]; !ok {
			return nil, fmt.Errorf("unknown query parameter %q", key)
		}
	}
	providedHeaders := make(map[string]struct{}, len(headerArg))
	for _, key := range requestSortedKeys(headerArg) {
		if requestHeaderReserved(key) {
			return nil, fmt.Errorf("header %q is reserved and cannot be provided by the model", key)
		}
		if field := "header." + key; IsSecretField(field) {
			return nil, requestSecretError(field)
		}
		lower := strings.ToLower(key)
		if _, dup := providedHeaders[lower]; dup {
			return nil, fmt.Errorf("duplicate header %q", key)
		}
		providedHeaders[lower] = struct{}{}
		if _, ok := headerDecls[lower]; !ok {
			return nil, fmt.Errorf("unknown header %q", key)
		}
	}
	if bodyProvided {
		if field, found := requestFindSecretField("body", bodyArg); found {
			return nil, requestSecretError(field)
		}
		switch method {
		case "get", "delete", "head":
			return nil, fmt.Errorf("body is not allowed for operation %q", op.ID)
		}
		if op.Body == nil || len(op.Body.Properties) == 0 {
			return nil, fmt.Errorf("body is not allowed for operation %q", op.ID)
		}
		allowed := make(map[string]struct{}, len(op.Body.Properties))
		for _, name := range op.Body.Properties {
			if name != "" {
				allowed[name] = struct{}{}
			}
		}
		for _, key := range requestSortedKeys(bodyArg) {
			if _, ok := allowed[key]; !ok {
				return nil, fmt.Errorf("unknown body property %q", key)
			}
		}
	}

	// 第二阶段：收集模型必填缺失；秘密字段（及其祖先顶层属性）不由模型提供。
	var missing []string
	for _, name := range placeholderNames {
		if _, ok := pathArg[name]; !ok {
			missing = append(missing, "path."+name)
		}
	}
	for _, p := range queryDecls {
		if !p.Required {
			continue
		}
		if requestModelRequiredSkipped("query", p.Name, op) {
			continue
		}
		if _, ok := queryArg[p.Name]; !ok {
			missing = append(missing, "query."+p.Name)
		}
	}
	for _, p := range headerDecls {
		if !p.Required {
			continue
		}
		if requestModelRequiredSkipped("header", p.Name, op) {
			continue
		}
		if _, ok := providedHeaders[strings.ToLower(p.Name)]; !ok {
			missing = append(missing, "header."+p.Name)
		}
	}
	if op.Body != nil {
		for _, name := range catalogSortedUnique(op.Body.Required) {
			if requestModelRequiredSkipped("body", name, op) {
				continue
			}
			if _, ok := bodyArg[name]; !bodyProvided || !ok {
				missing = append(missing, "body."+name)
			}
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("missing required arguments: %s", strings.Join(missing, ", "))
	}

	// 第三阶段：类型校验并构造路径、查询、header 与规范化 body。
	pathValues := make(map[string]string, len(pathArg))
	for _, key := range requestSortedKeys(pathArg) {
		p := pathDecls[key]
		value, err := requestScalarValue("path."+key, p.Type, pathArg[key])
		if err != nil {
			return nil, err
		}
		if err := requestValidatePathSegment(key, value); err != nil {
			return nil, err
		}
		pathValues[key] = value
	}
	finalPath, err := requestFillPath(op.Path, pathValues)
	if err != nil {
		return nil, err
	}
	if strings.Count(finalPath, "/") != strings.Count(op.Path, "/") {
		return nil, errors.New("invalid path parameter: substitution changed path structure")
	}

	queryValues := url.Values{}
	for _, key := range requestSortedKeys(queryArg) {
		p := queryDecls[key]
		field := "query." + key
		if strings.EqualFold(p.Type, "array") {
			items, ok := queryArg[key].([]any)
			if !ok {
				return nil, fmt.Errorf("argument %q must be an array", field)
			}
			for index, item := range items {
				encoded, err := requestAnyScalarString(item)
				if err != nil {
					return nil, fmt.Errorf("argument %q array element %d must be a string, number, or boolean", field, index)
				}
				queryValues.Add(key, encoded)
			}
			continue
		}
		encoded, err := requestScalarValue(field, p.Type, queryArg[key])
		if err != nil {
			return nil, err
		}
		queryValues.Add(key, encoded)
	}

	headers := make(map[string]string)
	for _, key := range requestSortedKeys(headerArg) {
		p := headerDecls[strings.ToLower(key)]
		encoded, err := requestScalarValue("header."+p.Name, p.Type, headerArg[key])
		if err != nil {
			return nil, err
		}
		if requestContainsControl(encoded) {
			return nil, fmt.Errorf("header %q value contains control characters", p.Name)
		}
		headers[http.CanonicalHeaderKey(p.Name)] = encoded
	}

	var bodyBytes []byte
	if bodyProvided {
		for _, key := range requestSortedKeys(bodyArg) {
			if err := requestValidateBodyValue("body."+key, op.Body.PropertyTypes[key], bodyArg[key]); err != nil {
				return nil, err
			}
		}
		raw, err := requestCanonicalJSON(bodyArg)
		if err != nil {
			return nil, fmt.Errorf("canonicalize body: %w", err)
		}
		bodyBytes = raw
		headers["Content-Type"] = "application/json"
	}
	rawQuery := queryValues.Encode()
	req := CanonicalRequest{
		Method:   strings.ToUpper(op.Method),
		Path:     finalPath,
		RawQuery: rawQuery,
		Body:     bodyBytes,
		Headers:  headers,
	}
	digest, err := requestComputeArgsSHA256(op.ID, req)
	if err != nil {
		return nil, err
	}
	inv := &Invocation{
		Op:         op,
		Req:        req,
		ArgsSHA256: digest,
		Args:       append(json.RawMessage(nil), rawArgs...),
	}
	inv.Op.FileOutput = requestNarrowFileOutput(op, queryValues)
	return inv, nil
}

// RequiredSecretFields 返回该操作需要管理员在确认卡片中填写的秘密字段路径（升序去重）。
// 来源为 OpMeta.SecretFields 中的全部秘密路径（含 secrets[].value 等嵌套路径），
// 以及 Params/Body 中 Required 且命中 IsSecretField 的参数名或属性名；
// 必填顶层属性若是 SecretFields 中秘密路径的祖先（如 secrets → secrets[].value），则列出其下属秘密路径。
func RequiredSecretFields(op OpMeta) []string {
	set := make(map[string]struct{})
	for _, field := range op.SecretFields {
		if field != "" && IsSecretField(field) {
			set[field] = struct{}{}
		}
	}
	collectUnder := func(name string) {
		for _, field := range op.SecretFields {
			if field != "" && IsSecretField(field) && requestSecretFieldChild(field, name) {
				set[field] = struct{}{}
			}
		}
	}
	for _, p := range op.Params {
		if !p.Required || p.Name == "" {
			continue
		}
		if IsSecretField(p.Name) {
			set[p.Name] = struct{}{}
			continue
		}
		collectUnder(p.Name)
	}
	if op.Body != nil {
		for _, name := range op.Body.Required {
			if name == "" {
				continue
			}
			if IsSecretField(name) {
				set[name] = struct{}{}
				continue
			}
			collectUnder(name)
		}
	}
	if len(set) == 0 {
		return nil
	}
	fields := make([]string, 0, len(set))
	for name := range set {
		fields = append(fields, name)
	}
	sort.Strings(fields)
	return fields
}

// HTTPRequest 把规范化快照组装为进程内受限 mux 可用的 *http.Request（相对路径 URL，仅 path+rawquery）。
// 请求带上规范化的非凭据 header 与 canonical JSON body；凭据头（Authorization/Cookie/X-CSRF-Token）
// 由执行器按运行上下文注入。Host 留空，测试或执行器需要时自行设置。
func (r CanonicalRequest) HTTPRequest(ctx context.Context) (*http.Request, error) {
	var body io.Reader
	if len(r.Body) > 0 {
		body = bytes.NewReader(r.Body)
	}
	u := &url.URL{Path: r.Path, RawQuery: r.RawQuery}
	req, err := http.NewRequestWithContext(ctx, r.Method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build HTTP request: %w", err)
	}
	for name, value := range r.Headers {
		req.Header.Set(name, value)
	}
	return req, nil
}

// requestDecodeJSON 使用 UseNumber 的 Token 流严格解析 JSON，递归拒绝重复对象键并限制嵌套深度。
func requestDecodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value, err := requestDecodeValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid arguments: unexpected trailing data")
	}
	return value, nil
}

func requestDecodeValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxToolArgsDepth {
		return nil, errors.New("invalid arguments: nesting too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := make(map[string]any)
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			key, ok := keyTok.(string)
			if !ok {
				return nil, errors.New("invalid arguments: object key must be a string")
			}
			if _, dup := obj[key]; dup {
				return nil, fmt.Errorf("invalid arguments: duplicate JSON key %q", key)
			}
			value, err := requestDecodeValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = value
		}
		end, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		if end != json.Delim('}') {
			return nil, errors.New("invalid arguments: malformed JSON object")
		}
		return obj, nil
	case '[':
		arr := make([]any, 0)
		for dec.More() {
			value, err := requestDecodeValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, value)
		}
		end, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		if end != json.Delim(']') {
			return nil, errors.New("invalid arguments: malformed JSON array")
		}
		return arr, nil
	default:
		return nil, errors.New("invalid arguments: unexpected JSON delimiter")
	}
}

func requestSortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedParamNames(m map[string]openapispec.OpenAPIParam) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func requestHeaderReserved(name string) bool {
	lower := strings.ToLower(name)
	if _, ok := requestReservedHeaders[lower]; ok {
		return true
	}
	return strings.HasPrefix(lower, "x-forwarded-")
}

func requestSecretError(field string) error {
	return fmt.Errorf("secret field %q: %s", field, requestSecretCardMessage)
}

// requestModelRequiredSkipped 判断必填字段是否由管理员填写而非模型承担：字段本身是秘密字段，
// 或其顶层属性名是 OpMeta.SecretFields 中秘密路径的祖先（如 secrets → secrets[].value）。
func requestModelRequiredSkipped(namespace, name string, op OpMeta) bool {
	if IsSecretField(namespace+"."+name) || IsSecretField(name) {
		return true
	}
	for _, field := range op.SecretFields {
		if field != "" && IsSecretField(field) && requestSecretFieldChild(field, name) {
			return true
		}
	}
	return false
}

// requestSecretFieldChild 判断 secretPath 是否就是 property 或其嵌套路径（点号或数组下标）。
func requestSecretFieldChild(secretPath, property string) bool {
	if secretPath == property {
		return true
	}
	return strings.HasPrefix(secretPath, property+".") || strings.HasPrefix(secretPath, property+"[")
}

// requestFindSecretField 递归查找第一个秘密字段路径；数组下标统一归一为 [] 以便路径规则匹配。
func requestFindSecretField(prefix string, value any) (string, bool) {
	switch v := value.(type) {
	case map[string]any:
		for _, key := range requestSortedKeys(v) {
			field := prefix + "." + key
			if IsSecretField(field) {
				return field, true
			}
			if found, ok := requestFindSecretField(field, v[key]); ok {
				return found, true
			}
		}
	case []any:
		for _, item := range v {
			if found, ok := requestFindSecretField(prefix+"[]", item); ok {
				return found, true
			}
		}
	}
	return "", false
}

// requestScalarValue 按 OpenAPI 标量类型校验并返回字符串形式；整数按规范十进制输出。
func requestScalarValue(field, typ string, value any) (string, error) {
	switch strings.ToLower(typ) {
	case "", "string":
		s, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("argument %q must be a string", field)
		}
		return s, nil
	case "integer":
		num, ok := value.(json.Number)
		if !ok {
			return "", fmt.Errorf("argument %q must be an integer", field)
		}
		n, err := strconv.ParseInt(string(num), 10, 64)
		if err != nil {
			return "", fmt.Errorf("argument %q must be an integer", field)
		}
		return strconv.FormatInt(n, 10), nil
	case "number":
		num, ok := value.(json.Number)
		if !ok {
			return "", fmt.Errorf("argument %q must be a number", field)
		}
		f, err := strconv.ParseFloat(string(num), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", fmt.Errorf("argument %q must be a number", field)
		}
		return string(num), nil
	case "boolean":
		b, ok := value.(bool)
		if !ok {
			return "", fmt.Errorf("argument %q must be a boolean", field)
		}
		return strconv.FormatBool(b), nil
	default:
		return "", fmt.Errorf("argument %q has unsupported type %q", field, typ)
	}
}

// requestAnyScalarString 校验查询数组元素的标量类型并返回其字符串形式。
func requestAnyScalarString(value any) (string, error) {
	switch v := value.(type) {
	case string:
		return v, nil
	case json.Number:
		return string(v), nil
	case bool:
		return strconv.FormatBool(v), nil
	default:
		return "", errors.New("must be a scalar")
	}
}

// requestValidateBodyValue 按 body 顶层属性声明校验 JSON 类型（空类型按 string 处理）。
func requestValidateBodyValue(field, typ string, value any) error {
	switch strings.ToLower(typ) {
	case "", "string":
		if _, ok := value.(string); !ok {
			return fmt.Errorf("argument %q must be a string", field)
		}
	case "integer":
		num, ok := value.(json.Number)
		if !ok {
			return fmt.Errorf("argument %q must be an integer", field)
		}
		if _, err := strconv.ParseInt(string(num), 10, 64); err != nil {
			return fmt.Errorf("argument %q must be an integer", field)
		}
	case "number":
		num, ok := value.(json.Number)
		if !ok {
			return fmt.Errorf("argument %q must be a number", field)
		}
		f, err := strconv.ParseFloat(string(num), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("argument %q must be a number", field)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("argument %q must be a boolean", field)
		}
	case "array":
		if _, ok := value.([]any); !ok {
			return fmt.Errorf("argument %q must be an array", field)
		}
	case "object":
		if _, ok := value.(map[string]any); !ok {
			return fmt.Errorf("argument %q must be an object", field)
		}
	default:
		return fmt.Errorf("argument %q has unsupported type %q", field, typ)
	}
	return nil
}

// requestValidatePathSegment 拒绝空段、穿越、查询/片段分隔符、编码斜杠与控制字符；值不参与 URL 拼接。
func requestValidatePathSegment(name, value string) error {
	if value == "" {
		return fmt.Errorf("path parameter %q must not be empty", name)
	}
	if value == "." {
		return fmt.Errorf("invalid path parameter %q: must not be %q", name, ".")
	}
	lower := strings.ToLower(value)
	for _, forbidden := range []string{"/", `\`, "..", "?", "#", "%2f", "%5c"} {
		if strings.Contains(lower, forbidden) {
			return fmt.Errorf("invalid path parameter %q: contains forbidden sequence %q", name, forbidden)
		}
	}
	if requestContainsControl(value) {
		return fmt.Errorf("invalid path parameter %q: contains control character", name)
	}
	return nil
}

func requestContainsControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// requestFillPath 单次扫描模板并替换 {name} 占位符，避免值中占位符被二次展开。
func requestFillPath(template string, values map[string]string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(template); {
		start := strings.IndexByte(template[i:], '{')
		if start < 0 {
			b.WriteString(template[i:])
			break
		}
		start += i
		end := strings.IndexByte(template[start+1:], '}')
		if end < 0 {
			b.WriteString(template[i:])
			break
		}
		end += start + 1
		b.WriteString(template[i:start])
		name := template[start+1 : end]
		value, ok := values[name]
		if !ok {
			return "", fmt.Errorf("missing path parameter %q", name)
		}
		b.WriteString(value)
		i = end + 1
	}
	return b.String(), nil
}

// requestNarrowFileOutput 按实际 format 参数收窄目录的 FileOutput 分类，不修改目录元数据。
// format 统一去空白并转小写后按操作显式判定：
//   - GET /admin/usage/export：缺省/空或 csv → CSV，json → 非 CSV（其余值按非 CSV 处理，执行器仍有 CSV 兜底）；
//   - GET /admin/audit-logs/export：恒为 CSV（无视任何伪造/额外 format 参数）；
//   - GET /admin/finops/showback：仅 csv → CSV，缺省/空/json → 非 CSV；
//   - 其余 FileOutput 操作保持目录值（true）。
func requestNarrowFileOutput(op OpMeta, query url.Values) bool {
	if !op.FileOutput {
		return false
	}
	format := strings.ToLower(strings.TrimSpace(query.Get("format")))
	switch catalogOpKey(strings.ToLower(op.Method), op.Path) {
	case catalogOpKey("get", "/admin/usage/export"):
		return format == "" || format == "csv"
	case catalogOpKey("get", "/admin/audit-logs/export"):
		return true
	case catalogOpKey("get", "/admin/finops/showback"):
		return format == "csv"
	default:
		return true
	}
}

// requestCanonicalSnapshot 是摘要使用的规范化 JSON 序列化结构，字段顺序固定：
// method, path, raw_query, body, headers；map 键由 encoding/json 按字典序输出。
type requestCanonicalSnapshot struct {
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	RawQuery string            `json:"raw_query"`
	Body     json.RawMessage   `json:"body"`
	Headers  map[string]string `json:"headers"`
}

func requestComputeArgsSHA256(operationID string, req CanonicalRequest) (string, error) {
	canonical, err := requestCanonicalJSON(requestCanonicalSnapshot{
		Method:   req.Method,
		Path:     req.Path,
		RawQuery: req.RawQuery,
		Body:     json.RawMessage(req.Body),
		Headers:  req.Headers,
	})
	if err != nil {
		return "", fmt.Errorf("canonicalize request: %w", err)
	}
	sum := sha256.Sum256([]byte(operationID + "\n" + string(canonical)))
	return hex.EncodeToString(sum[:]), nil
}

// requestCanonicalJSON 输出无尾换行、关闭 HTML 转义的紧凑 JSON；map 键由 encoding/json 按字典序输出。
func requestCanonicalJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
