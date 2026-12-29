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

// OpenAPI 规格解析：解码期递进上限、内部 $ref 展开、操作表与跳过清单，以及按内容哈希的不可变快照。
// 只依赖标准库与 go.yaml.in/yaml/v3；不做网络 I/O，不访问数据层。

package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// 解码与解析上限：全部在解码/展开过程中递进施加，超限整份 spec 判无效。
const (
	maxSpecBytes            = 10 << 20 // 10 MiB 读取上限
	maxSpecOperations       = 2000
	maxOperationIDLen       = 128
	maxDecodeNodes          = 200000
	maxDecodeAliases        = 1000
	maxDecodeExpansionRatio = 4 // 每个输入字节最多允许 4 个解码节点，限制别名展开比
	maxDecodeDepth          = 64
	maxDecodeKeys           = 200000
	maxDecodeKeysPerMap     = 10000
	maxDecodeStringLen      = 64 << 10
	maxRefHops              = 64
	maxSchemaNodes          = 200000
)

// 不支持的操作只进入跳过清单，回固定英文原因，不回显 spec 内容。
const (
	skipReasonExternalRef    = "external ref"
	skipReasonMultipart      = "multipart/form-data"
	skipReasonFormData       = "formData parameter"
	skipReasonNonJSONBody    = "non-json request body"
	skipReasonUnresolvedRef  = "unresolved internal ref"
	skipReasonNonScalarParam = "non-scalar header or path parameter"
)

// errSpecLimit 是所有上限命中的共同哨兵，便于调用方用 errors.Is 判定并统一归类。
var errSpecLimit = errors.New("openapi spec limit exceeded")

// openapiMethods 按字典序排列，保证操作表与回落标识不依赖 spec 中的书写顺序。
var openapiMethods = []string{"delete", "get", "head", "options", "patch", "post", "put", "trace"}

// OpenAPIParam 是一个具名参数；Type 取自 schema.type（3.x）或 type（2.0）。
type OpenAPIParam struct {
	In       string
	Name     string
	Type     string
	Required bool
}

// OpenAPIBody 的 Required 与 Properties 分别是顶层必填属性名与全部顶层属性名。
type OpenAPIBody struct {
	Required   []string
	Properties []string
}

// OpenAPIOperation 是一个可调用的 REST 操作；Skipped 非空时表示该操作被排除及原因。
type OpenAPIOperation struct {
	ID, Method, Path, Summary string
	Params                    []OpenAPIParam
	Body                      *OpenAPIBody
	Tags                      []string
	Skipped                   string
}

// SkippedOperation 记录被排除操作的标识与固定英文原因。
type SkippedOperation struct {
	ID     string
	Reason string
}

// OpenAPISpec 是解析结果；Hash 为实际读到内容的 sha256 前 16 个 hex 字符。
// 调用方必须把返回的结构视为只读快照，不得原地修改。
type OpenAPISpec struct {
	Hash        string
	Operations  []OpenAPIOperation
	DerivedBase string
	Skipped     []SkippedOperation
}

// decodeBudget 在解码与别名展开过程中递进计数。
type decodeBudget struct {
	nodes    int
	maxNodes int
	aliases  int
	keys     int
	depth    int
}

func newDecodeBudget(size int) *decodeBudget {
	maxNodes := maxDecodeNodes
	if limit := size * maxDecodeExpansionRatio; limit < maxNodes {
		maxNodes = limit
	}
	return &decodeBudget{maxNodes: maxNodes}
}

func (b *decodeBudget) addNode() error {
	b.nodes++
	if b.nodes > b.maxNodes {
		return fmt.Errorf("%w: decoded nodes exceed limit", errSpecLimit)
	}
	return nil
}

func (b *decodeBudget) addAlias() error {
	b.aliases++
	if b.aliases > maxDecodeAliases {
		return fmt.Errorf("%w: yaml aliases exceed limit", errSpecLimit)
	}
	return nil
}

func (b *decodeBudget) addKey() error {
	b.keys++
	if b.keys > maxDecodeKeys {
		return fmt.Errorf("%w: mapping keys exceed limit", errSpecLimit)
	}
	return nil
}

func (b *decodeBudget) enter() error {
	b.depth++
	if b.depth > maxDecodeDepth {
		return fmt.Errorf("%w: nested depth exceeds limit", errSpecLimit)
	}
	return nil
}

func (b *decodeBudget) leave() { b.depth-- }

func (b *decodeBudget) checkString(s string) error {
	if len(s) > maxDecodeStringLen {
		return fmt.Errorf("%w: string exceeds length limit", errSpecLimit)
	}
	return nil
}

// decodeJSONSpec 用 Token 流式解码，逐 token 施加节点、展开比、深度、键数与字符串长度上限。
func decodeJSONSpec(data []byte, b *decodeBudget) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	value, err := readJSONValue(dec, b)
	if err != nil {
		return nil, fmt.Errorf("decode openapi spec: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("decode openapi spec: %w", err)
		}
		return nil, errors.New("openapi spec has trailing JSON data")
	}
	root := asMap(value)
	if root == nil {
		return nil, errors.New("openapi spec root must be an object")
	}
	return root, nil
}

func readJSONValue(dec *json.Decoder, b *decodeBudget) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			if err := b.enter(); err != nil {
				return nil, err
			}
			defer b.leave()
			if err := b.addNode(); err != nil {
				return nil, err
			}
			keys := 0
			m := make(map[string]any)
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, errors.New("openapi spec object key must be a string")
				}
				if err := b.checkString(key); err != nil {
					return nil, err
				}
				if err := b.addNode(); err != nil {
					return nil, err
				}
				if err := b.addKey(); err != nil {
					return nil, err
				}
				keys++
				if keys > maxDecodeKeysPerMap {
					return nil, fmt.Errorf("%w: keys in one mapping exceed limit", errSpecLimit)
				}
				child, err := readJSONValue(dec, b)
				if err != nil {
					return nil, err
				}
				m[key] = child
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return m, nil
		case '[':
			if err := b.enter(); err != nil {
				return nil, err
			}
			defer b.leave()
			if err := b.addNode(); err != nil {
				return nil, err
			}
			var items []any
			for dec.More() {
				child, err := readJSONValue(dec, b)
				if err != nil {
					return nil, err
				}
				items = append(items, child)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return items, nil
		default:
			return nil, errors.New("unexpected JSON delimiter")
		}
	case string:
		if err := b.checkString(v); err != nil {
			return nil, err
		}
		if err := b.addNode(); err != nil {
			return nil, err
		}
		return v, nil
	case json.Number:
		if err := b.addNode(); err != nil {
			return nil, err
		}
		f, err := strconv.ParseFloat(v.String(), 64)
		if err != nil {
			return nil, fmt.Errorf("invalid JSON number: %w", err)
		}
		return f, nil
	default:
		if err := b.addNode(); err != nil {
			return nil, err
		}
		return v, nil
	}
}

// decodeYAMLSpec 先解码成 Node 树（锚点不展开），再在受预算约束的转换中逐个展开别名。
func decodeYAMLSpec(data []byte, b *decodeBudget) (map[string]any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode openapi spec: %w", err)
	}
	value, err := convertYAMLNode(&doc, b, map[*yaml.Node]bool{})
	if err != nil {
		return nil, err
	}
	root := asMap(value)
	if root == nil {
		return nil, errors.New("openapi spec root must be a mapping")
	}
	return root, nil
}

func convertYAMLNode(n *yaml.Node, b *decodeBudget, active map[*yaml.Node]bool) (any, error) {
	if err := b.addNode(); err != nil {
		return nil, err
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, errors.New("openapi spec is empty")
		}
		return convertYAMLNode(n.Content[0], b, active)
	case yaml.AliasNode:
		if err := b.addAlias(); err != nil {
			return nil, err
		}
		if n.Alias == nil {
			return nil, errors.New("unresolved yaml alias")
		}
		if active[n.Alias] {
			return nil, fmt.Errorf("%w: recursive yaml alias", errSpecLimit)
		}
		active[n.Alias] = true
		defer delete(active, n.Alias)
		return convertYAMLNode(n.Alias, b, active)
	case yaml.MappingNode:
		if err := b.enter(); err != nil {
			return nil, err
		}
		defer b.leave()
		if len(n.Content)/2 > maxDecodeKeysPerMap {
			return nil, fmt.Errorf("%w: keys in one mapping exceed limit", errSpecLimit)
		}
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			if err := b.checkString(key); err != nil {
				return nil, err
			}
			if err := b.addKey(); err != nil {
				return nil, err
			}
			child, err := convertYAMLNode(n.Content[i+1], b, active)
			if err != nil {
				return nil, err
			}
			m[key] = child
		}
		return m, nil
	case yaml.SequenceNode:
		if err := b.enter(); err != nil {
			return nil, err
		}
		defer b.leave()
		items := make([]any, 0, len(n.Content))
		for _, child := range n.Content {
			value, err := convertYAMLNode(child, b, active)
			if err != nil {
				return nil, err
			}
			items = append(items, value)
		}
		return items, nil
	case yaml.ScalarNode:
		if err := b.checkString(n.Value); err != nil {
			return nil, err
		}
		switch n.Tag {
		case "!!bool":
			v, err := strconv.ParseBool(n.Value)
			if err != nil {
				return nil, fmt.Errorf("invalid YAML boolean: %w", err)
			}
			return v, nil
		case "!!int", "!!float":
			v, err := strconv.ParseFloat(n.Value, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid YAML number: %w", err)
			}
			return v, nil
		case "!!null":
			return nil, nil
		default:
			return n.Value, nil
		}
	default:
		return nil, errors.New("unsupported YAML node")
	}
}

// specRefs 解析内部 $ref：visited-set 阻断环，跳数与 schema 图规模递进受限；外部引用只标记跳过。
type specRefs struct {
	root     map[string]any
	hops     int
	visits   int
	external bool
}

func (r *specRefs) resetOperation() {
	r.hops = 0
	r.external = false
}

// deref 解析一个可能带 $ref 的对象及其引用链；active 是当前引用链。
func (r *specRefs) deref(v any, active map[string]bool) (any, error) {
	m := asMap(v)
	if m == nil {
		return v, nil
	}
	ref := str(m["$ref"])
	if ref == "" {
		return v, nil
	}
	return r.follow(ref, active)
}

func (r *specRefs) follow(ref string, active map[string]bool) (any, error) {
	if !strings.HasPrefix(ref, "#/") {
		r.external = true
		return nil, nil
	}
	if active[ref] {
		return nil, nil // visited-set 环检测：命中即停止展开，不报错
	}
	leave, err := r.hop()
	if err != nil {
		return nil, err
	}
	defer leave() // 链退出即归还深度，兄弟引用不累加
	target, err := r.lookup(ref)
	if err != nil {
		return nil, err
	}
	active[ref] = true
	defer delete(active, ref)
	return r.deref(target, active)
}

// hop 进入一层 $ref 链，返回退出该层的释放函数；hops 表示当前引用链深度，而非累计次数。
func (r *specRefs) hop() (func(), error) {
	r.hops++
	if r.hops > maxRefHops {
		r.hops--
		return nil, fmt.Errorf("%w: $ref hops exceed limit", errSpecLimit)
	}
	return func() { r.hops-- }, nil
}

func (r *specRefs) lookup(ref string) (any, error) {
	var cur any = r.root
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m := asMap(cur)
		if m == nil {
			return nil, errors.New("unresolved internal $ref")
		}
		next, ok := m[part]
		if !ok {
			return nil, errors.New("unresolved internal $ref")
		}
		cur = next
	}
	return cur, nil
}

// collectBody 展开 schema 图的环与组合关键字，只收集顶层属性名与必填名。
func (r *specRefs) collectBody(schema any, props, required map[string]bool) error {
	return r.walkSchema(schema, map[string]bool{}, 0, props, required)
}

func (r *specRefs) walkSchema(v any, active map[string]bool, depth int, props, required map[string]bool) error {
	r.visits++
	if r.visits > maxSchemaNodes {
		return fmt.Errorf("%w: schema graph exceeds limit", errSpecLimit)
	}
	m := asMap(v)
	if m == nil {
		return nil
	}
	if ref := str(m["$ref"]); ref != "" {
		if !strings.HasPrefix(ref, "#/") {
			r.external = true
			return nil
		}
		if active[ref] {
			return nil // visited-set 环检测：递归 schema 到此为止
		}
		leave, err := r.hop()
		if err != nil {
			return err
		}
		defer leave() // 只统计当前 schema 引用链深度
		target, err := r.lookup(ref)
		if err != nil {
			return err
		}
		active[ref] = true
		defer delete(active, ref)
		return r.walkSchema(target, active, depth, props, required)
	}
	if depth == 0 {
		for _, name := range sortedKeys(asMap(m["properties"])) {
			props[name] = true
		}
		for _, item := range asSlice(m["required"]) {
			if name, ok := item.(string); ok {
				required[name] = true
			}
		}
	}
	// 组合关键字与 $ref 合并后仍算顶层；属性与数组元素只做环检测和规模统计。
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		for _, item := range asSlice(m[key]) {
			if err := r.walkSchema(item, active, depth, props, required); err != nil {
				return err
			}
		}
	}
	for _, name := range sortedKeys(asMap(m["properties"])) {
		if err := r.walkSchema(asMap(m["properties"])[name], active, depth+1, props, required); err != nil {
			return err
		}
	}
	if items := m["items"]; items != nil {
		if err := r.walkSchema(items, active, depth+1, props, required); err != nil {
			return err
		}
	}
	return nil
}

type specParser struct {
	root    map[string]any
	refs    *specRefs
	ids     map[string]bool
	swagger bool
}

// ParseOpenAPISpec 解析 YAML 或 JSON 规格，返回绑定到实际内容哈希的不可变快照。
func ParseOpenAPISpec(data []byte, isYAML bool) (*OpenAPISpec, error) {
	if len(data) > maxSpecBytes {
		return nil, fmt.Errorf("%w: input exceeds %d bytes", errSpecLimit, maxSpecBytes)
	}
	budget := newDecodeBudget(len(data))
	var root map[string]any
	var err error
	if isYAML {
		root, err = decodeYAMLSpec(data, budget)
	} else {
		root, err = decodeJSONSpec(data, budget)
	}
	if err != nil {
		return nil, err
	}
	version := str(root["openapi"])
	swagger := false
	switch {
	case strings.HasPrefix(version, "3."):
	case str(root["swagger"]) == "2.0":
		swagger = true
	default:
		return nil, errors.New("unsupported openapi document version")
	}
	paths := asMap(root["paths"])
	if paths == nil {
		return nil, errors.New("openapi spec has no paths")
	}
	sum := sha256.Sum256(data)
	p := &specParser{
		root:    root,
		refs:    &specRefs{root: root},
		ids:     make(map[string]bool),
		swagger: swagger,
	}
	spec := &OpenAPISpec{
		Hash:        hex.EncodeToString(sum[:8]),
		DerivedBase: derivedBase(root, swagger),
	}
	operations := 0
	for _, path := range sortedKeys(paths) {
		item := asMap(paths[path])
		if item == nil {
			continue
		}
		if ref := str(item["$ref"]); ref != "" {
			operations++
			if operations > maxSpecOperations {
				return nil, fmt.Errorf("%w: operations exceed %d", errSpecLimit, maxSpecOperations)
			}
			p.refs.resetOperation()
			if !strings.HasPrefix(ref, "#/") {
				spec.Skipped = append(spec.Skipped, SkippedOperation{
					ID: p.uniqueID("", "ref", path), Reason: skipReasonExternalRef,
				})
				continue
			}
			resolved, err := p.refs.deref(item, map[string]bool{})
			if err != nil {
				return nil, err
			}
			target := asMap(resolved)
			if target == nil || p.refs.external {
				// 环或非 mapping 的内部路径引用不得静默丢弃，写入跳过清单。
				reason := skipReasonUnresolvedRef
				if p.refs.external {
					reason = skipReasonExternalRef
				}
				spec.Skipped = append(spec.Skipped, SkippedOperation{
					ID: p.uniqueID("", "ref", path), Reason: reason,
				})
				continue
			}
			item = target
		}
		pathParams := asSlice(item["parameters"])
		for _, method := range operationMethods(item) {
			operations++
			if operations > maxSpecOperations {
				return nil, fmt.Errorf("%w: operations exceed %d", errSpecLimit, maxSpecOperations)
			}
			op, reason, err := p.operation(path, method, asMap(item[method]), pathParams)
			if err != nil {
				return nil, err
			}
			if reason != "" {
				spec.Skipped = append(spec.Skipped, SkippedOperation{ID: op.ID, Reason: reason})
				continue
			}
			spec.Operations = append(spec.Operations, *op)
		}
	}
	sortSkipped(spec.Skipped)
	return spec, nil
}

func (p *specParser) operation(path, method string, raw map[string]any, pathParams []any) (*OpenAPIOperation, string, error) {
	p.refs.resetOperation()
	op := &OpenAPIOperation{
		ID:      p.uniqueID(str(raw["operationId"]), method, path),
		Method:  method,
		Path:    path,
		Summary: str(raw["summary"]),
		Tags:    stringSlice(raw["tags"]),
	}
	body, reason, err := p.requestBody(raw, pathParams)
	if err != nil {
		return nil, "", err
	}
	if reason != "" {
		return op, reason, nil
	}
	op.Body = body
	params, reason, err := p.parameters(raw, pathParams)
	if err != nil {
		return nil, "", err
	}
	if reason != "" {
		return op, reason, nil
	}
	op.Params = params
	if p.refs.external {
		return op, skipReasonExternalRef, nil
	}
	return op, "", nil
}

func (p *specParser) requestBody(raw map[string]any, pathParams []any) (*OpenAPIBody, string, error) {
	if p.swagger {
		return p.swaggerBody(raw, pathParams)
	}
	requestBody := asMap(raw["requestBody"])
	if requestBody == nil {
		return nil, "", nil
	}
	resolved, err := p.refs.deref(requestBody, map[string]bool{})
	if err != nil {
		return nil, "", err
	}
	if p.refs.external {
		return nil, skipReasonExternalRef, nil
	}
	content := asMap(asMap(resolved)["content"])
	var schema any
	hasJSON := false
	var skipReason string
	for _, media := range sortedKeys(content) {
		reason := skipReasonForMedia(media)
		if reason != "" {
			// 记录首个非 JSON 媒体的原因，仅在没有任何 JSON 媒体时才生效。
			if skipReason == "" {
				skipReason = reason
			}
			continue
		}
		hasJSON = true
		if schema == nil {
			schema = asMap(content[media])["schema"]
		}
	}
	// 同时含 JSON 与非 JSON 媒体时优先采用 JSON，全部媒体都非 JSON 才整操作跳过。
	if !hasJSON && skipReason != "" {
		return nil, skipReason, nil
	}
	return p.bodyFromSchema(schema)
}

func (p *specParser) swaggerBody(raw map[string]any, pathParams []any) (*OpenAPIBody, string, error) {
	consumes := stringSlice(raw["consumes"])
	if len(consumes) == 0 {
		consumes = stringSlice(p.root["consumes"])
	}
	for _, media := range consumes {
		if reason := skipReasonForMedia(media); reason != "" {
			return nil, reason, nil
		}
	}
	var schema any
	// Swagger 2.0 允许在 path item 上声明 in: body；与操作级参数合并，操作级后出现故优先。
	// parameters() 仍按同样的合并顺序遍历两份参数并对 in: body 做 skip，语义不变。
	for _, list := range [][]any{pathParams, asSlice(raw["parameters"])} {
		for _, item := range list {
			resolved, err := p.refs.deref(item, map[string]bool{})
			if err != nil {
				return nil, "", err
			}
			if p.refs.external {
				return nil, skipReasonExternalRef, nil
			}
			m := asMap(resolved)
			switch str(m["in"]) {
			case "formData":
				return nil, skipReasonFormData, nil
			case "body":
				schema = m["schema"]
			}
		}
	}
	return p.bodyFromSchema(schema)
}

// bodyFromSchema 展开顶层 schema，统一处理 3.x requestBody 与 2.0 in: body 的属性集合。
func (p *specParser) bodyFromSchema(schema any) (*OpenAPIBody, string, error) {
	if schema == nil {
		return nil, "", nil
	}
	props, required := make(map[string]bool), make(map[string]bool)
	if err := p.refs.collectBody(schema, props, required); err != nil {
		return nil, "", err
	}
	if p.refs.external {
		return nil, skipReasonExternalRef, nil
	}
	return &OpenAPIBody{Required: sortedTrue(required), Properties: sortedTrue(props)}, "", nil
}

// skipReasonForMedia 把非 JSON 媒体固定映射成跳过原因；JSON 媒体返回空串。
func skipReasonForMedia(media string) string {
	media = strings.ToLower(strings.TrimSpace(strings.SplitN(media, ";", 2)[0]))
	if isJSONMedia(media) {
		return ""
	}
	if strings.HasPrefix(media, "multipart/") || media == "application/x-www-form-urlencoded" {
		return skipReasonMultipart
	}
	return skipReasonNonJSONBody
}

func (p *specParser) parameters(raw map[string]any, pathParams []any) ([]OpenAPIParam, string, error) {
	merged := make(map[string]OpenAPIParam)
	for _, list := range [][]any{pathParams, asSlice(raw["parameters"])} {
		for _, item := range list {
			resolved, err := p.refs.deref(item, map[string]bool{})
			if err != nil {
				return nil, "", err
			}
			if p.refs.external {
				return nil, skipReasonExternalRef, nil
			}
			m := asMap(resolved)
			in, name := str(m["in"]), str(m["name"])
			switch in {
			case "body":
				continue // 2.0 的 in: body 已在 requestBody 中处理
			case "formData":
				return nil, skipReasonFormData, nil
			}
			if name == "" {
				continue
			}
			typ := str(m["type"])
			if s := asMap(m["schema"]); s != nil {
				if t := str(s["type"]); t != "" {
					typ = t
				} else if str(s["$ref"]) != "" && typ == "" {
					typ = "object"
				}
			}
			if typ == "" {
				typ = "string"
			}
			// header/path 参数在调用期只能由 scalarString 标量还原；array/object 声明
			// 会让「枚举里有、调用必失败」的操作进入目录，解析期就排除并公示原因。
			if (in == "header" || in == "path") && !scalarParamType(typ) {
				return nil, skipReasonNonScalarParam, nil
			}
			merged[in+"\x00"+name] = OpenAPIParam{
				In: in, Name: name, Type: typ, Required: boolVal(m["required"]),
			}
		}
	}
	keys := make([]string, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	params := make([]OpenAPIParam, 0, len(keys))
	for _, key := range keys {
		params = append(params, merged[key])
	}
	return params, "", nil
}

// scalarParamType 判定参数能否经 scalarString 还原成单个字符串值。
func scalarParamType(typ string) bool {
	switch strings.ToLower(typ) {
	case "array", "object":
		return false
	default:
		return true
	}
}

// uniqueID 优先 operationId，缺失或非法时回落 <method>_<path>，冲突追加 _2、_3 稳定去重。
func (p *specParser) uniqueID(operationID, method, path string) string {
	base := sanitizeOperationID(operationID)
	if base == "" {
		base = fallbackOperationID(method, path)
	}
	if base == "" {
		base = "operation"
	}
	if len(base) > maxOperationIDLen {
		base = base[:maxOperationIDLen]
	}
	id := base
	for n := 2; p.ids[id]; n++ {
		suffix := "_" + strconv.Itoa(n)
		cut := maxOperationIDLen - len(suffix)
		if cut > len(base) {
			cut = len(base)
		}
		if cut < 0 {
			cut = 0
		}
		id = base[:cut] + suffix
	}
	p.ids[id] = true
	return id
}

func fallbackOperationID(method, path string) string {
	var b strings.Builder
	lastSeparator := false
	for i := 0; i < len(path); i++ {
		c := path[i]
		if isIDByte(c) {
			b.WriteByte(c)
			lastSeparator = false
			continue
		}
		if !lastSeparator && b.Len() > 0 { // {id} 的括号与 . 等字符统一变成单下划线
			b.WriteByte('_')
			lastSeparator = true
		}
	}
	return sanitizeOperationID(method + "_" + strings.Trim(b.String(), "_"))
}

func sanitizeOperationID(s string) string {
	var b strings.Builder
	lastSeparator := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isIDByte(c) {
			b.WriteByte(c)
			lastSeparator = false
			continue
		}
		if !lastSeparator && b.Len() > 0 {
			b.WriteByte('_')
			lastSeparator = true
		}
	}
	return strings.Trim(b.String(), "_")
}

func isIDByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

func operationMethods(item map[string]any) []string {
	var methods []string
	for _, method := range openapiMethods {
		if _, ok := item[method]; ok {
			methods = append(methods, method)
		}
	}
	return methods
}

func derivedBase(root map[string]any, swagger bool) string {
	if swagger {
		host, basePath := str(root["host"]), str(root["basePath"])
		if host == "" {
			return basePath
		}
		scheme := "https"
		if schemes := stringSlice(root["schemes"]); len(schemes) > 0 && schemes[0] != "" {
			scheme = schemes[0]
		}
		return scheme + "://" + host + basePath
	}
	if servers := asSlice(root["servers"]); len(servers) > 0 {
		return str(asMap(servers[0])["url"])
	}
	return ""
}

const previewExampleSegment = "example"

// PreviewDerivedBaseURL 把 spec 的 servers[0].url / host+basePath 只作参考展示，
// 绝不自动生效；userinfo、query 与 fragment 一律不回显（含凭据）。
func PreviewDerivedBaseURL(spec *OpenAPISpec) string {
	if spec == nil || strings.TrimSpace(spec.DerivedBase) == "" {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(spec.DerivedBase))
	if err != nil {
		return ""
	}
	switch u.Scheme {
	case "http", "https":
		if u.Host == "" {
			return ""
		}
	case "": // 相对 servers[0].url / basePath 形态，只保留路径供参考
	default:
		return ""
	}
	return cleanPreviewURL(u).String()
}

// PreviewExampleURL 用显式 base_url 与 spec 首个可调用 operation path 拼出一个示例 URL：
// 路径占位符换成固定样例值；不回显 spec_path、query、fragment 或凭据。
func PreviewExampleURL(spec *OpenAPISpec, baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	if spec != nil && len(spec.Operations) > 0 {
		path := spec.Operations[0].Path
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		u.Path = strings.TrimSuffix(u.Path, "/") + replacePathPlaceholders(path)
		u.RawPath = ""
	}
	return cleanPreviewURL(u).String()
}

// cleanPreviewURL 只保留 scheme/host/path，供预览字段复用。
func cleanPreviewURL(u *url.URL) *url.URL {
	out := *u
	out.User = nil
	out.RawQuery, out.ForceQuery = "", false
	out.Fragment, out.RawFragment = "", ""
	out.RawPath = ""
	return &out
}

// replacePathPlaceholders 把 {id} 之类的模板段替成固定样例值，不回显模板占位符原文。
func replacePathPlaceholders(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); {
		if path[i] == '{' {
			if end := strings.IndexByte(path[i:], '}'); end > 0 {
				b.WriteString(previewExampleSegment)
				i += end + 1
				continue
			}
		}
		b.WriteByte(path[i])
		i++
	}
	return b.String()
}

func isJSONMedia(media string) bool {
	media = strings.ToLower(strings.TrimSpace(strings.SplitN(media, ";", 2)[0]))
	return media == "application/json" ||
		strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json")
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func stringSlice(v any) []string {
	var out []string
	for _, item := range asSlice(v) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedTrue(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for key, ok := range m {
		if ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// sortSkipped 让跳过清单按标识排序，不依赖 spec 中的书写顺序。
func sortSkipped(skipped []SkippedOperation) {
	sort.SliceStable(skipped, func(i, j int) bool { return skipped[i].ID < skipped[j].ID })
}
