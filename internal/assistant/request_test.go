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

package assistant_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/openapispec"
)

// requestTestCatalog 返回覆盖参数类型、body 声明与分类边界的人工目录。
func requestTestCatalog() *assistant.Catalog {
	body := func(required, properties []string, types map[string]string) *openapispec.OpenAPIBody {
		return &openapispec.OpenAPIBody{
			Required:      required,
			Properties:    properties,
			PropertyTypes: types,
		}
	}
	params := func(items ...openapispec.OpenAPIParam) []openapispec.OpenAPIParam {
		return items
	}
	return &assistant.Catalog{
		Ops: map[string]assistant.OpMeta{
			"get_items": {
				ID: "get_items", Method: "get", Path: "/admin/items/{id}",
				Params: params(
					openapispec.OpenAPIParam{In: "path", Name: "id", Type: "integer", Required: true},
					openapispec.OpenAPIParam{In: "query", Name: "page", Type: "integer"},
					openapispec.OpenAPIParam{In: "query", Name: "page_size", Type: "integer"},
					openapispec.OpenAPIParam{In: "query", Name: "q", Type: "string"},
					openapispec.OpenAPIParam{In: "query", Name: "tags", Type: "array"},
					openapispec.OpenAPIParam{In: "query", Name: "flag", Type: "boolean"},
					openapispec.OpenAPIParam{In: "query", Name: "ratio", Type: "number"},
				),
			},
			"get_items_alias": {
				ID: "get_items_alias", Method: "get", Path: "/admin/items/{id}",
				Params: params(
					openapispec.OpenAPIParam{In: "path", Name: "id", Type: "integer", Required: true},
				),
			},
			"get_named": {
				ID: "get_named", Method: "get", Path: "/admin/things/{name}",
				Params: params(
					openapispec.OpenAPIParam{In: "path", Name: "name", Type: "string", Required: true},
				),
			},
			"search_items": {
				ID: "search_items", Method: "get", Path: "/admin/search",
				Params: params(
					openapispec.OpenAPIParam{In: "query", Name: "q", Type: "string", Required: true},
					openapispec.OpenAPIParam{In: "query", Name: "limit", Type: "integer", Required: true},
				),
			},
			"create_item": {
				ID: "create_item", Method: "post", Path: "/admin/items",
				Body: body(
					[]string{"name"},
					[]string{"name", "count", "enabled", "meta", "ratio"},
					map[string]string{
						"name": "string", "count": "integer", "enabled": "boolean",
						"meta": "object", "ratio": "number",
					},
				),
			},
			"update_item": {
				ID: "update_item", Method: "put", Path: "/admin/items/{id}",
				Params: params(
					openapispec.OpenAPIParam{In: "path", Name: "id", Type: "integer", Required: true},
				),
				Body: body(
					[]string{"name"},
					[]string{"name", "note"},
					map[string]string{"name": "string", "note": "string"},
				),
			},
			"delete_item": {
				ID: "delete_item", Method: "delete", Path: "/admin/items/{id}",
				Params: params(
					openapispec.OpenAPIParam{In: "path", Name: "id", Type: "integer", Required: true},
				),
			},
			"create_credential": {
				ID: "create_credential", Method: "post", Path: "/admin/credentials",
				Body: body(
					[]string{"name"},
					[]string{"name", "secrets"},
					map[string]string{"name": "string", "secrets": "array"},
				),
				SecretFields: []string{"secrets[].value"},
			},
			"create_credential_strict": {
				ID: "create_credential_strict", Method: "post", Path: "/admin/credential-strict",
				Body: body(
					[]string{"name", "secrets"},
					[]string{"name", "secrets"},
					map[string]string{"name": "string", "secrets": "array"},
				),
				SecretFields: []string{"secrets[].value"},
			},
			"update_credential": {
				ID: "update_credential", Method: "put", Path: "/admin/credentials/{id}",
				Params: params(
					openapispec.OpenAPIParam{In: "path", Name: "id", Type: "integer", Required: true},
				),
				Body: body(
					nil,
					[]string{"name", "credentials"},
					map[string]string{"name": "string", "credentials": "array"},
				),
				SecretFields: []string{"credentials[].secrets[].value"},
			},
			"create_user": {
				ID: "create_user", Method: "post", Path: "/admin/users",
				Body: body(
					[]string{"email", "password"},
					[]string{"email", "password"},
					map[string]string{"email": "string", "password": "string"},
				),
				SecretFields: []string{"password"},
			},
			"put_config": {
				ID: "put_config", Method: "put", Path: "/admin/config",
				Body: body(
					nil,
					[]string{
						"config", "items", "smtp_password", "prompt_tokens",
						"api_key_prefix", "smtp_password_set", "has_password", "token_quota_rules",
					},
					map[string]string{
						"config": "object", "items": "array", "smtp_password": "string",
						"prompt_tokens": "integer", "api_key_prefix": "string",
						"smtp_password_set": "boolean", "has_password": "boolean",
						"token_quota_rules": "string",
					},
				),
				SecretFields: []string{"smtp_password"},
			},
			"get_header": {
				ID: "get_header", Method: "get", Path: "/admin/header-check",
				Params: params(
					openapispec.OpenAPIParam{In: "header", Name: "X-Request-Id", Type: "string"},
				),
			},
			"get_required_header": {
				ID: "get_required_header", Method: "get", Path: "/admin/header-required",
				Params: params(
					openapispec.OpenAPIParam{In: "header", Name: "X-Request-Id", Type: "string", Required: true},
				),
			},
			"plain_get": {
				ID: "plain_get", Method: "get", Path: "/admin/plain",
			},
			"empty_body_op": {
				ID: "empty_body_op", Method: "post", Path: "/admin/empty-body",
				Body: &openapispec.OpenAPIBody{},
			},
			"secret_query_op": {
				ID: "secret_query_op", Method: "get", Path: "/admin/secret-query",
				Params: params(
					openapispec.OpenAPIParam{In: "query", Name: "api_key", Type: "string"},
				),
				SecretFields: []string{"api_key"},
			},
			"secret_query_required_op": {
				ID: "secret_query_required_op", Method: "get", Path: "/admin/secret-query-required",
				Params: params(
					openapispec.OpenAPIParam{In: "query", Name: "api_key", Type: "string", Required: true},
				),
				SecretFields: []string{"api_key"},
			},
			"synth_export": {
				ID: "synth_export", Method: "get", Path: "/admin/synthetic/export", FileOutput: true,
			},
		},
	}
}

// requestFindOp 按方法与模板路径在真实目录中定位操作。
func requestFindOp(t *testing.T, cat *assistant.Catalog, method, path string) assistant.OpMeta {
	t.Helper()
	for _, op := range cat.Ops {
		if strings.EqualFold(op.Method, method) && op.Path == path {
			return op
		}
	}
	t.Fatalf("目录中缺少操作 %s %s", method, path)
	return assistant.OpMeta{}
}

// requestRawArgs 构造合法 JSON 参数（map 编码用于非重复键用例）。
func requestRawArgs(t *testing.T, operation string, args map[string]any) []byte {
	t.Helper()
	payload := map[string]any{"operation": operation}
	if args != nil {
		payload["arguments"] = args
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("序列化测试参数失败: %v", err)
	}
	return raw
}

// requestExpectedSHA256 按锁定格式计算期望摘要：sha256(operation + "\n" + canonical)。
func requestExpectedSHA256(operationID, canonical string) string {
	sum := sha256.Sum256([]byte(operationID + "\n" + canonical))
	return hex.EncodeToString(sum[:])
}

func TestRequestAssembleValidOperations(t *testing.T) {
	cat := requestTestCatalog()
	cases := []struct {
		name       string
		raw        string
		wantOpID   string
		wantMethod string
		wantPath   string
		wantQuery  string
		wantBody   string
		wantHead   map[string]string
		canonical  string
	}{
		{
			name:       "GET 组装查询与路径",
			raw:        `{"operation":"get_items","arguments":{"path":{"id":7},"query":{"page":2,"page_size":50,"q":"alpha","tags":["a","b"]}}}`,
			wantOpID:   "get_items",
			wantMethod: "GET",
			wantPath:   "/admin/items/7",
			wantQuery:  "page=2&page_size=50&q=alpha&tags=a&tags=b",
			wantHead:   map[string]string{},
			canonical:  `{"method":"GET","path":"/admin/items/7","raw_query":"page=2&page_size=50&q=alpha&tags=a&tags=b","body":null,"headers":{}}`,
		},
		{
			name:       "POST 规范化 body",
			raw:        `{"operation":"create_item","arguments":{"body":{"name":"widget","count":3,"enabled":true,"meta":{"b":2,"a":"x"},"ratio":1.50}}}`,
			wantOpID:   "create_item",
			wantMethod: "POST",
			wantPath:   "/admin/items",
			wantBody:   `{"count":3,"enabled":true,"meta":{"a":"x","b":2},"name":"widget","ratio":1.50}`,
			wantHead:   map[string]string{"Content-Type": "application/json"},
			canonical:  `{"method":"POST","path":"/admin/items","raw_query":"","body":{"count":3,"enabled":true,"meta":{"a":"x","b":2},"name":"widget","ratio":1.50},"headers":{"Content-Type":"application/json"}}`,
		},
		{
			name:       "PUT 组装路径与 body",
			raw:        `{"operation":"update_item","arguments":{"path":{"id":15},"body":{"name":"new","note":"hi"}}}`,
			wantOpID:   "update_item",
			wantMethod: "PUT",
			wantPath:   "/admin/items/15",
			wantBody:   `{"name":"new","note":"hi"}`,
			wantHead:   map[string]string{"Content-Type": "application/json"},
			canonical:  `{"method":"PUT","path":"/admin/items/15","raw_query":"","body":{"name":"new","note":"hi"},"headers":{"Content-Type":"application/json"}}`,
		},
		{
			name:       "DELETE 无 body",
			raw:        `{"operation":"delete_item","arguments":{"path":{"id":9}}}`,
			wantOpID:   "delete_item",
			wantMethod: "DELETE",
			wantPath:   "/admin/items/9",
			wantQuery:  "",
			wantHead:   map[string]string{},
			canonical:  `{"method":"DELETE","path":"/admin/items/9","raw_query":"","body":null,"headers":{}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv, err := assistant.BuildInvocation(cat, []byte(tc.raw))
			if err != nil {
				t.Fatalf("BuildInvocation 失败: %v", err)
			}
			if inv.Op.ID != tc.wantOpID {
				t.Fatalf("Op.ID = %q，期望 %q", inv.Op.ID, tc.wantOpID)
			}
			if inv.Req.Method != tc.wantMethod {
				t.Fatalf("Method = %q，期望 %q", inv.Req.Method, tc.wantMethod)
			}
			if inv.Req.Path != tc.wantPath {
				t.Fatalf("Path = %q，期望 %q", inv.Req.Path, tc.wantPath)
			}
			if inv.Req.RawQuery != tc.wantQuery {
				t.Fatalf("RawQuery = %q，期望 %q", inv.Req.RawQuery, tc.wantQuery)
			}
			if tc.wantBody == "" {
				if inv.Req.Body != nil {
					t.Fatalf("Body = %q，期望 nil", inv.Req.Body)
				}
			} else if string(inv.Req.Body) != tc.wantBody {
				t.Fatalf("Body = %s，期望 %s", inv.Req.Body, tc.wantBody)
			}
			if !reflect.DeepEqual(inv.Req.Headers, tc.wantHead) {
				t.Fatalf("Headers = %#v，期望 %#v", inv.Req.Headers, tc.wantHead)
			}
			for _, forbidden := range []string{"Authorization", "Cookie", "X-CSRF-Token", "X-Forwarded-For"} {
				if _, ok := inv.Req.Headers[forbidden]; ok {
					t.Fatalf("规范化请求不应包含凭据/保留头 %s", forbidden)
				}
			}
			if string(inv.Args) != tc.raw {
				t.Fatalf("Args = %s，期望保留原始 %s", inv.Args, tc.raw)
			}
			if want := requestExpectedSHA256(tc.wantOpID, tc.canonical); inv.ArgsSHA256 != want {
				t.Fatalf("ArgsSHA256 = %s，期望 %s（canonical=%s）", inv.ArgsSHA256, want, tc.canonical)
			}
		})
	}
}

func TestRequestDigestDeterministicAndOperationBound(t *testing.T) {
	cat := requestTestCatalog()
	rawA := []byte(`{"operation":"get_items","arguments":{"path":{"id":7},"query":{"page":2,"q":"a"}}}`)
	rawB := []byte(`{ "arguments" : { "query" : { "q" : "a", "page" : 2 }, "path" : { "id" : 7 } }, "operation" : "get_items" }`)
	invA, err := assistant.BuildInvocation(cat, rawA)
	if err != nil {
		t.Fatalf("BuildInvocation A 失败: %v", err)
	}
	invB, err := assistant.BuildInvocation(cat, rawB)
	if err != nil {
		t.Fatalf("BuildInvocation B 失败: %v", err)
	}
	if invA.ArgsSHA256 != invB.ArgsSHA256 {
		t.Fatalf("等价参数摘要不一致: %s != %s", invA.ArgsSHA256, invB.ArgsSHA256)
	}
	if !reflect.DeepEqual(invA.Req, invB.Req) {
		t.Fatalf("等价参数规范化请求不一致: %#v != %#v", invA.Req, invB.Req)
	}
	if reflect.DeepEqual(invA.Args, invB.Args) {
		t.Fatalf("原始 Args 应按原始字节保留")
	}

	// Args 必须是独立副本，调用方修改输入不影响 invocation。
	mutable := append([]byte(nil), rawA...)
	invC, err := assistant.BuildInvocation(cat, mutable)
	if err != nil {
		t.Fatalf("BuildInvocation C 失败: %v", err)
	}
	for i := range mutable {
		mutable[i] = ' '
	}
	if string(invC.Args) != string(rawA) {
		t.Fatalf("Args 未与入参隔离: %s", invC.Args)
	}

	// 相同规范化请求但不同 operation 必须得到不同摘要。
	rawAlias := []byte(`{"operation":"get_items_alias","arguments":{"path":{"id":7}}}`)
	invAlias, err := assistant.BuildInvocation(cat, rawAlias)
	if err != nil {
		t.Fatalf("BuildInvocation alias 失败: %v", err)
	}
	if invAlias.Req.Method != invA.Req.Method || invAlias.Req.Path != invA.Req.Path {
		t.Fatalf("别名操作规范化请求应相同: %#v", invAlias.Req)
	}
	if invAlias.ArgsSHA256 == invA.ArgsSHA256 {
		t.Fatalf("不同 operation 应产生不同摘要")
	}

	// 参数值变化必须改变摘要。
	rawChanged := []byte(`{"operation":"get_items","arguments":{"path":{"id":7},"query":{"page":2,"q":"b"}}}`)
	invChanged, err := assistant.BuildInvocation(cat, rawChanged)
	if err != nil {
		t.Fatalf("BuildInvocation changed 失败: %v", err)
	}
	if invChanged.ArgsSHA256 == invA.ArgsSHA256 {
		t.Fatalf("参数变化后摘要应变化")
	}
}

func TestRequestStrictJSONAndSchemaRejections(t *testing.T) {
	cat := requestTestCatalog()
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{name: "重复顶层键", raw: `{"operation":"get_items","operation":"delete_item","arguments":{"path":{"id":1}}}`, want: []string{"duplicate", "operation"}},
		{name: "重复嵌套 body 键", raw: `{"operation":"create_item","arguments":{"body":{"name":"a","name":"b"}}}`, want: []string{"duplicate", "name"}},
		{name: "重复 arguments 键", raw: `{"operation":"get_items","arguments":{"path":{"id":1},"path":{"id":2}}}`, want: []string{"duplicate", "path"}},
		{name: "非法 JSON", raw: `{"operation":"get_items",`, want: []string{"invalid arguments"}},
		{name: "尾随数据", raw: `{"operation":"get_items","arguments":{"path":{"id":1}}} trailing`, want: []string{"trailing"}},
		{name: "根不是对象", raw: `[]`, want: []string{"top-level", "object"}},
		{name: "根为 null", raw: `null`, want: []string{"top-level", "object"}},
		{name: "未知顶层键", raw: `{"operation":"get_items","arguments":{"path":{"id":1}},"extra":1}`, want: []string{"unknown top-level", "extra"}},
		{name: "缺失 operation", raw: `{"arguments":{}}`, want: []string{"operation", "required"}},
		{name: "operation 非字符串", raw: `{"operation":5,"arguments":{}}`, want: []string{"operation", "string"}},
		{name: "operation 为空", raw: `{"operation":"","arguments":{}}`, want: []string{"unknown operation"}},
		{name: "arguments 非对象", raw: `{"operation":"plain_get","arguments":[]}`, want: []string{"arguments", "object"}},
		{name: "arguments 为 null", raw: `{"operation":"plain_get","arguments":null}`, want: []string{"arguments", "object"}},
		{name: "未知 argument 命名空间", raw: `{"operation":"plain_get","arguments":{"params":{}}}`, want: []string{"unknown argument namespace", "params"}},
		{name: "命名空间非对象", raw: `{"operation":"plain_get","arguments":{"query":[]}}`, want: []string{"arguments.query", "object"}},
		{name: "query 为 null", raw: `{"operation":"plain_get","arguments":{"query":null}}`, want: []string{"arguments.query", "object"}},
		{name: "未知 operation", raw: `{"operation":"no_such_op","arguments":{}}`, want: []string{"unknown operation", "no_such_op"}},
		{name: "大小写变体 operation", raw: `{"operation":"GET_ITEMS","arguments":{"path":{"id":1}}}`, want: []string{"unknown operation", "GET_ITEMS"}},
		{name: "尾斜杠 operation", raw: `{"operation":"get_items/","arguments":{}}`, want: []string{"unknown operation", "get_items/"}},
		{name: "前后空白 operation", raw: `{"operation":" get_items","arguments":{}}`, want: []string{"unknown operation"}},
		{name: "GET 携带 body", raw: `{"operation":"plain_get","arguments":{"body":{}}}`, want: []string{"body", "not allowed"}},
		{name: "Body 未声明时携带 body", raw: `{"operation":"empty_body_op","arguments":{"body":{}}}`, want: []string{"body", "not allowed"}},
		{name: "缺少路径必填", raw: `{"operation":"get_items","arguments":{}}`, want: []string{"missing required", "path.id"}},
		{name: "缺少查询必填", raw: `{"operation":"search_items","arguments":{"query":{"q":"x"}}}`, want: []string{"missing required", "query.limit"}},
		{name: "缺少 header 必填", raw: `{"operation":"get_required_header","arguments":{}}`, want: []string{"missing required", "header.X-Request-Id"}},
		{name: "缺少 body 必填", raw: `{"operation":"create_item","arguments":{}}`, want: []string{"missing required", "body.name"}},
		{name: "未知路径参数", raw: `{"operation":"get_items","arguments":{"path":{"id":1,"extra":2}}}`, want: []string{"unknown path parameter", "extra"}},
		{name: "未知查询参数", raw: `{"operation":"plain_get","arguments":{"query":{"x":1}}}`, want: []string{"unknown query parameter", "x"}},
		{name: "未知 body 属性", raw: `{"operation":"create_item","arguments":{"body":{"name":"a","nope":1}}}`, want: []string{"unknown body property", "nope"}},
		{name: "未知 header", raw: `{"operation":"plain_get","arguments":{"header":{"X-Other":"v"}}}`, want: []string{"unknown header", "X-Other"}},
		{name: "路径 id 非数字字符串", raw: `{"operation":"get_items","arguments":{"path":{"id":"7"}}}`, want: []string{"path.id", "integer"}},
		{name: "路径 id 小数", raw: `{"operation":"get_items","arguments":{"path":{"id":7.0}}}`, want: []string{"path.id", "integer"}},
		{name: "路径 id null", raw: `{"operation":"get_items","arguments":{"path":{"id":null}}}`, want: []string{"path.id", "integer"}},
		{name: "查询整数为字符串", raw: `{"operation":"get_items","arguments":{"path":{"id":1},"query":{"page":"2"}}}`, want: []string{"query.page", "integer"}},
		{name: "查询布尔为字符串", raw: `{"operation":"get_items","arguments":{"path":{"id":1},"query":{"flag":"true"}}}`, want: []string{"query.flag", "boolean"}},
		{name: "查询数字为字符串", raw: `{"operation":"get_items","arguments":{"path":{"id":1},"query":{"ratio":"1.5"}}}`, want: []string{"query.ratio", "number"}},
		{name: "查询数组类型错误", raw: `{"operation":"get_items","arguments":{"path":{"id":1},"query":{"tags":"a"}}}`, want: []string{"query.tags", "array"}},
		{name: "查询数组元素为对象", raw: `{"operation":"get_items","arguments":{"path":{"id":1},"query":{"tags":[{"a":1}]}}}`, want: []string{"query.tags", "element"}},
		{name: "body 小数为整数", raw: `{"operation":"create_item","arguments":{"body":{"name":"a","count":3.5}}}`, want: []string{"body.count", "integer"}},
		{name: "body 整数为字符串", raw: `{"operation":"create_item","arguments":{"body":{"name":"a","count":"3"}}}`, want: []string{"body.count", "integer"}},
		{name: "body 布尔为字符串", raw: `{"operation":"create_item","arguments":{"body":{"name":"a","enabled":"true"}}}`, want: []string{"body.enabled", "boolean"}},
		{name: "body 对象为数组", raw: `{"operation":"create_item","arguments":{"body":{"name":"a","meta":[]}}}`, want: []string{"body.meta", "object"}},
		{name: "body 字符串为数字", raw: `{"operation":"create_item","arguments":{"body":{"name":5}}}`, want: []string{"body.name", "string"}},
		{name: "body 必填字段为 null", raw: `{"operation":"create_item","arguments":{"body":{"name":null}}}`, want: []string{"body.name", "string"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := assistant.BuildInvocation(cat, []byte(tc.raw))
			if err == nil {
				t.Fatalf("期望拒绝，实际成功")
			}
			msg := err.Error()
			for _, substr := range tc.want {
				if !strings.Contains(msg, substr) {
					t.Fatalf("错误 %q 缺少子串 %q", msg, substr)
				}
			}
		})
	}
}

func TestRequestArgumentLimits(t *testing.T) {
	cat := requestTestCatalog()
	big := `{"operation":"put_config","arguments":{"body":{"token_quota_rules":"` +
		strings.Repeat("a", 64<<10) + `"}}}`
	_, err := assistant.BuildInvocation(cat, []byte(big))
	if err == nil || !strings.Contains(err.Error(), "too large") || !strings.Contains(err.Error(), "65536") {
		t.Fatalf("超限参数应被拒绝并说明 65536 字节上限: %v", err)
	}

	deep := `{"operation":"put_config","arguments":{"body":{"config":` +
		strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70) + `}}}`
	_, err = assistant.BuildInvocation(cat, []byte(deep))
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "deep") {
		t.Fatalf("过深嵌套应被拒绝并说明 nesting too deep: %v", err)
	}
}

func TestRequestRequiredSecretFieldsAreNotModelRequired(t *testing.T) {
	cat := requestTestCatalog()
	// create_user 的 password 是必填但属于秘密字段：模型省略时仍应组装成功。
	inv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "create_user", map[string]any{
		"body": map[string]any{"email": "a@example.com"},
	}))
	if err != nil {
		t.Fatalf("省略必填秘密字段应被允许: %v", err)
	}
	if want := `{"email":"a@example.com"}`; string(inv.Req.Body) != want {
		t.Fatalf("Body = %s，期望 %s", inv.Req.Body, want)
	}

	// 非秘密必填字段仍然强制，且缺失清单不包含秘密字段。
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, "create_user", map[string]any{}))
	if err == nil {
		t.Fatalf("缺少 email 应被拒绝")
	}
	if !strings.Contains(err.Error(), "body.email") {
		t.Fatalf("错误 %q 应列出 body.email", err.Error())
	}
	if strings.Contains(err.Error(), "body.password") {
		t.Fatalf("错误 %q 不应把秘密字段列为模型必填", err.Error())
	}

	// 模型提供必填秘密字段仍需按卡片规则拒绝。
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, "create_user", map[string]any{
		"body": map[string]any{"email": "a@example.com", "password": "x"},
	}))
	if err == nil {
		t.Fatalf("模型提供 password 应被拒绝")
	}
	if !strings.Contains(err.Error(), "this argument must be entered by the administrator in the confirmation card") {
		t.Fatalf("错误 %q 缺少管理员卡片提示", err.Error())
	}
	if !strings.Contains(err.Error(), "body.password") {
		t.Fatalf("错误 %q 应标明 body.password", err.Error())
	}
}

func TestRequestRequiredSecretFields(t *testing.T) {
	cat, _ := catalogBuild(t)
	const cardMsg = "this argument must be entered by the administrator in the confirmation card"

	// 必填秘密字段：模型可省略，但管理员必须在卡片补齐。
	pwdOp := requestFindOp(t, cat, "put", "/api/user/password")
	if got, want := assistant.RequiredSecretFields(pwdOp), []string{"current_password", "new_password"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("RequiredSecretFields(密码操作) = %v，期望 %v", got, want)
	}
	inv, err := assistant.BuildInvocation(cat, requestRawArgs(t, pwdOp.ID, map[string]any{}))
	if err != nil {
		t.Fatalf("密码操作省略秘密字段应可组装: %v", err)
	}
	if inv.Req.Method != "PUT" || inv.Req.Path != "/api/user/password" {
		t.Fatalf("密码操作规范化错误: %+v", inv.Req)
	}
	if inv.ArgsSHA256 == "" {
		t.Fatalf("摘要不应为空")
	}

	// 创建用户时 password 为接口必填，进入卡片必填清单。
	userOp := requestFindOp(t, cat, "post", "/admin/users")
	if got := assistant.RequiredSecretFields(userOp); !reflect.DeepEqual(got, []string{"password"}) {
		t.Fatalf("RequiredSecretFields(创建用户) = %v，期望 [password]", got)
	}
	// 可选秘密字段仍列在卡片的 secret_fields 供按需填写，但不是必填项；留空保持接口“不修改”语义。
	settingsOp := requestFindOp(t, cat, "put", "/admin/settings")
	if got := assistant.RequiredSecretFields(settingsOp); len(got) != 0 {
		t.Fatalf("RequiredSecretFields(设置) = %v，期望无必填秘密字段", got)
	}
	if catalogSliceContains(settingsOp.SecretFields, "smtp_password") {
		t.Fatalf("设置操作 SecretFields = %v，不应包含 smtp_password（SMTP 配置已迁至 YAML）", settingsOp.SecretFields)
	}
	updateUserOp := requestFindOp(t, cat, "put", "/admin/users/{id}")
	if got := assistant.RequiredSecretFields(updateUserOp); len(got) != 0 {
		t.Fatalf("RequiredSecretFields(更新用户) = %v，期望无必填秘密字段", got)
	}
	if !catalogSliceContains(updateUserOp.SecretFields, "password") {
		t.Fatalf("更新用户操作 SecretFields = %v，应包含可选 password", updateUserOp.SecretFields)
	}

	// 嵌套秘密路径：secrets 本身是可选属性时，secrets[].value 也只是可选卡片字段。
	credOp := requestFindOp(t, cat, "post", "/admin/credentials")
	if got := assistant.RequiredSecretFields(credOp); len(got) != 0 {
		t.Fatalf("RequiredSecretFields(凭据) = %v，期望无必填秘密字段", got)
	}
	if !catalogSliceContains(credOp.SecretFields, "secrets[].value") {
		t.Fatalf("凭据操作 SecretFields = %v，应包含可选 secrets[].value", credOp.SecretFields)
	}
	if _, err := assistant.BuildInvocation(cat, requestRawArgs(t, credOp.ID, map[string]any{
		"body": map[string]any{"name": "c"},
	})); err != nil {
		t.Fatalf("凭据省略 secrets 应可组装: %v", err)
	}
	inv, err = assistant.BuildInvocation(cat, requestRawArgs(t, credOp.ID, map[string]any{
		"body": map[string]any{
			"name": "c",
			"secrets": []any{
				map[string]any{"key": "X-Api-Key", "location": "header"},
			},
		},
	}))
	if err != nil {
		t.Fatalf("凭据部分提供 secrets 应可组装: %v", err)
	}
	if !strings.Contains(string(inv.Req.Body), `"key":"X-Api-Key"`) ||
		strings.Contains(string(inv.Req.Body), `"value"`) {
		t.Fatalf("Body = %s，期望保留 key 元数据且不含 value", inv.Req.Body)
	}
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, credOp.ID, map[string]any{
		"body": map[string]any{
			"name": "c",
			"secrets": []any{
				map[string]any{"key": "X-Api-Key", "value": "SECRET_SENTINEL"},
			},
		},
	}))
	if err == nil || !strings.Contains(err.Error(), "secrets[].value") || !strings.Contains(err.Error(), cardMsg) {
		t.Fatalf("凭据 value 应被拒绝: %v", err)
	}

	// 合成操作：必填的顶层属性若是秘密路径祖先，也跳过模型必填校验。
	synth := requestTestCatalog()
	strict := synth.Ops["create_credential_strict"]
	if got, want := assistant.RequiredSecretFields(strict), []string{"secrets[].value"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("RequiredSecretFields(严格凭据) = %v，期望 %v", got, want)
	}
	if _, err := assistant.BuildInvocation(synth, requestRawArgs(t, "create_credential_strict", map[string]any{
		"body": map[string]any{"name": "c"},
	})); err != nil {
		t.Fatalf("祖先为秘密路径的必填 body 属性应可省略: %v", err)
	}
	if _, err := assistant.BuildInvocation(synth, requestRawArgs(t, "create_credential_strict", map[string]any{
		"body": map[string]any{
			"name": "c",
			"secrets": []any{
				map[string]any{"key": "X-Api-Key"},
			},
		},
	})); err != nil {
		t.Fatalf("部分提供的 secrets 应可组装: %v", err)
	}
	_, err = assistant.BuildInvocation(synth, requestRawArgs(t, "create_credential_strict", map[string]any{
		"body": map[string]any{
			"name": "c",
			"secrets": []any{
				map[string]any{"key": "X-Api-Key", "value": "SECRET_SENTINEL"},
			},
		},
	}))
	if err == nil || !strings.Contains(err.Error(), "secrets[].value") || !strings.Contains(err.Error(), cardMsg) {
		t.Fatalf("严格凭据 value 应被拒绝: %v", err)
	}

	// 必填的秘密 query 参数同样不由模型提供，但仍进入管理员填写清单。
	secretQuery := synth.Ops["secret_query_required_op"]
	if got, want := assistant.RequiredSecretFields(secretQuery), []string{"api_key"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("RequiredSecretFields(秘密查询) = %v，期望 %v", got, want)
	}
	if _, err := assistant.BuildInvocation(synth, requestRawArgs(t, "secret_query_required_op", map[string]any{})); err != nil {
		t.Fatalf("必填秘密 query 应可省略: %v", err)
	}
}

func TestRequestRejectsModelSecretFields(t *testing.T) {
	cat := requestTestCatalog()
	const cardMsg = "this argument must be entered by the administrator in the confirmation card"
	cases := []struct {
		name      string
		raw       []byte
		wantField string
	}{
		{
			name: "body password",
			raw: requestRawArgs(t, "create_user", map[string]any{
				"body": map[string]any{"email": "a@example.com", "password": "x"},
			}),
			wantField: "body.password",
		},
		{
			name: "body smtp_password",
			raw: requestRawArgs(t, "put_config", map[string]any{
				"body": map[string]any{"smtp_password": "x"},
			}),
			wantField: "body.smtp_password",
		},
		{
			name: "嵌套 password",
			raw: requestRawArgs(t, "put_config", map[string]any{
				"body": map[string]any{"config": map[string]any{"password": "x"}},
			}),
			wantField: "body.config.password",
		},
		{
			name: "secrets[].value",
			raw: requestRawArgs(t, "create_credential", map[string]any{
				"body": map[string]any{
					"name": "c",
					"secrets": []any{
						map[string]any{"key": "X-Api-Key", "value": "SECRET_SENTINEL"},
					},
				},
			}),
			wantField: "body.secrets[].value",
		},
		{
			name: "credentials[].secrets[].value",
			raw: requestRawArgs(t, "update_credential", map[string]any{
				"path": map[string]any{"id": 3},
				"body": map[string]any{
					"credentials": []any{
						map[string]any{
							"secrets": []any{map[string]any{"value": "SECRET_SENTINEL"}},
						},
					},
				},
			}),
			wantField: "body.credentials[].secrets[].value",
		},
		{
			name: "声明的秘密查询参数",
			raw: requestRawArgs(t, "secret_query_op", map[string]any{
				"query": map[string]any{"api_key": "x"},
			}),
			wantField: "query.api_key",
		},
		{
			name: "未声明的秘密查询参数",
			raw: requestRawArgs(t, "get_items", map[string]any{
				"path":  map[string]any{"id": 1},
				"query": map[string]any{"password": "x"},
			}),
			wantField: "query.password",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := assistant.BuildInvocation(cat, tc.raw)
			if err == nil {
				t.Fatalf("期望拒绝秘密字段，实际成功")
			}
			msg := err.Error()
			if !strings.Contains(msg, cardMsg) {
				t.Fatalf("错误 %q 缺少卡片提示 %q", msg, cardMsg)
			}
			if !strings.Contains(msg, tc.wantField) {
				t.Fatalf("错误 %q 应标明字段 %q", msg, tc.wantField)
			}
		})
	}
}

func TestRequestDoesNotTreatNonSecretLookalikesAsSecret(t *testing.T) {
	cat := requestTestCatalog()
	inv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "put_config", map[string]any{
		"body": map[string]any{
			"prompt_tokens":     5,
			"api_key_prefix":    "sk-ag-prefix",
			"smtp_password_set": true,
			"has_password":      true,
			"token_quota_rules": "[]",
		},
	}))
	if err != nil {
		t.Fatalf("非秘密近似字段不应被拒绝: %v", err)
	}
	for _, want := range []string{`"prompt_tokens":5`, `"api_key_prefix":"sk-ag-prefix"`, `"smtp_password_set":true`, `"has_password":true`, `"token_quota_rules":"[]"`} {
		if !strings.Contains(string(inv.Req.Body), want) {
			t.Fatalf("Body = %s，缺少 %s", inv.Req.Body, want)
		}
	}
}

func TestRequestRejectsUnsafePathValues(t *testing.T) {
	cat := requestTestCatalog()
	unsafe := []string{
		"../x", "..", "a..b", "a/b", `a\b`, "a?b", "a#b", "", ".",
		"%2f", "%2F", "a%2fb", "a%5cb", "a%5Cb",
		"a\x00b", "a\nb", "a\rb", "a\tb", "a\x7fb",
	}
	for _, value := range unsafe {
		t.Run(value, func(t *testing.T) {
			_, err := assistant.BuildInvocation(cat, requestRawArgs(t, "get_named", map[string]any{
				"path": map[string]any{"name": value},
			}))
			if err == nil {
				t.Fatalf("路径值 %q 应被拒绝", value)
			}
			if !strings.Contains(err.Error(), "name") || !strings.Contains(err.Error(), "path") {
				t.Fatalf("错误 %q 应标明路径参数 name", err.Error())
			}
		})
	}

	// 允许的字符串（空格、中文、普通百分号）经 url.URL 结构化组装，不注入新段。
	for _, value := range []string{"hello world", "中文", "a-b_c", "100%"} {
		t.Run("allow/"+value, func(t *testing.T) {
			inv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "get_named", map[string]any{
				"path": map[string]any{"name": value},
			}))
			if err != nil {
				t.Fatalf("路径值 %q 应被允许: %v", value, err)
			}
			if want := "/admin/things/" + value; inv.Req.Path != want {
				t.Fatalf("Path = %q，期望 %q", inv.Req.Path, want)
			}
			if strings.Count(inv.Req.Path, "/") != strings.Count("/admin/things/{name}", "/") {
				t.Fatalf("Path = %q 段数漂移", inv.Req.Path)
			}
		})
	}

	// 整数路径只接受 JSON 整数。
	inv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "get_items", map[string]any{
		"path": map[string]any{"id": 42},
	}))
	if err != nil {
		t.Fatalf("整数路径应成功: %v", err)
	}
	if inv.Req.Path != "/admin/items/42" {
		t.Fatalf("Path = %q，期望 /admin/items/42", inv.Req.Path)
	}
}

func TestRequestRejectsReservedHeaders(t *testing.T) {
	cat := requestTestCatalog()
	reserved := []string{
		"Authorization", "authorization", "AUTHORIZATION",
		"X-CSRF-Token", "x-csrf-token", "Cookie", "Host",
		"Content-Length", "Transfer-Encoding", "Connection",
		"Proxy-Authorization", "X-Forwarded-For", "x-forwarded-host",
		"X-Forwarded-Proto",
	}
	for _, name := range reserved {
		t.Run(name, func(t *testing.T) {
			_, err := assistant.BuildInvocation(cat, requestRawArgs(t, "plain_get", map[string]any{
				"header": map[string]any{name: "v"},
			}))
			if err == nil {
				t.Fatalf("保留 header %q 应被拒绝", name)
			}
			if !strings.Contains(err.Error(), "reserved") {
				t.Fatalf("错误 %q 应说明 reserved", err.Error())
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(name)) {
				t.Fatalf("错误 %q 应标明 header %q", err.Error(), name)
			}
		})
	}

	// 声明的非保留 header 可按大小写不敏感匹配并规范化。
	inv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "get_header", map[string]any{
		"header": map[string]any{"x-request-id": "abc-123"},
	}))
	if err != nil {
		t.Fatalf("声明 header 应成功: %v", err)
	}
	if got, want := inv.Req.Headers, map[string]string{"X-Request-Id": "abc-123"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Headers = %#v，期望 %#v", got, want)
	}

	// header 注入控制字符必须拒绝。
	for _, value := range []string{"a\r\nInjected: yes", "a\nb", "a\x00b", "a\x7fb"} {
		t.Run("control/"+value, func(t *testing.T) {
			_, err := assistant.BuildInvocation(cat, requestRawArgs(t, "get_header", map[string]any{
				"header": map[string]any{"X-Request-Id": value},
			}))
			if err == nil {
				t.Fatalf("header 控制字符值 %q 应被拒绝", value)
			}
			if !strings.Contains(err.Error(), "X-Request-Id") {
				t.Fatalf("错误 %q 应标明 header 名", err.Error())
			}
		})
	}

	// header 声明为字符串时拒绝数字值。
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, "get_header", map[string]any{
		"header": map[string]any{"X-Request-Id": 5},
	}))
	if err == nil || !strings.Contains(err.Error(), "X-Request-Id") {
		t.Fatalf("错误 %v 应标明 header 类型错误", err)
	}
}

func TestRequestQueryEncodingAndTypes(t *testing.T) {
	cat := requestTestCatalog()
	inv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "get_items", map[string]any{
		"path": map[string]any{"id": 1},
		"query": map[string]any{
			"q": "a b&c=d", "flag": false, "ratio": 1.5,
			"tags": []any{"x", "y"}, "page": 2, "page_size": 10,
		},
	}))
	if err != nil {
		t.Fatalf("查询组装应成功: %v", err)
	}
	wantQuery := "flag=false&page=2&page_size=10&q=a+b%26c%3Dd&ratio=1.5&tags=x&tags=y"
	if inv.Req.RawQuery != wantQuery {
		t.Fatalf("RawQuery = %q，期望 %q", inv.Req.RawQuery, wantQuery)
	}

	// 空数组不产生查询键；数组元素保持顺序并重复同名键。
	inv, err = assistant.BuildInvocation(cat, requestRawArgs(t, "get_items", map[string]any{
		"path":  map[string]any{"id": 1},
		"query": map[string]any{"tags": []any{}},
	}))
	if err != nil {
		t.Fatalf("空数组查询应成功: %v", err)
	}
	if inv.Req.RawQuery != "" {
		t.Fatalf("RawQuery = %q，期望空", inv.Req.RawQuery)
	}
	inv, err = assistant.BuildInvocation(cat, requestRawArgs(t, "get_items", map[string]any{
		"path":  map[string]any{"id": 1},
		"query": map[string]any{"tags": []any{1, true, "a"}},
	}))
	if err != nil {
		t.Fatalf("混合标量数组查询应成功: %v", err)
	}
	if inv.Req.RawQuery != "tags=1&tags=true&tags=a" {
		t.Fatalf("RawQuery = %q，期望 tags=1&tags=true&tags=a", inv.Req.RawQuery)
	}

	// 必填查询缺失列出参数名；必填参数值非法按类型拒绝。
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, "search_items", map[string]any{
		"query": map[string]any{"q": "x"},
	}))
	if err == nil || !strings.Contains(err.Error(), "query.limit") {
		t.Fatalf("错误 %v 应列出 query.limit", err)
	}
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, "search_items", map[string]any{
		"query": map[string]any{"q": 5, "limit": 1},
	}))
	if err == nil || !strings.Contains(err.Error(), "query.q") {
		t.Fatalf("错误 %v 应标明 query.q 类型错误", err)
	}
}

func TestRequestBodyNullEmptyAndMethodRules(t *testing.T) {
	cat := requestTestCatalog()
	// body 为 null 视为未提供 body。
	inv, err := assistant.BuildInvocation(cat, []byte(`{"operation":"plain_get","arguments":{"body":null}}`))
	if err != nil {
		t.Fatalf("GET body=null 应成功: %v", err)
	}
	if inv.Req.Body != nil || len(inv.Req.Headers) != 0 {
		t.Fatalf("Body=%q Headers=%#v，期望均为空", inv.Req.Body, inv.Req.Headers)
	}

	// body 为 {} 且存在非秘密必填属性：报必填缺失。
	_, err = assistant.BuildInvocation(cat, []byte(`{"operation":"create_item","arguments":{"body":{}}}`))
	if err == nil || !strings.Contains(err.Error(), "body.name") {
		t.Fatalf("错误 %v 应列出 body.name", err)
	}

	// body 为 {} 且无必填属性：这是显式空 JSON 对象，设置 Content-Type。
	inv, err = assistant.BuildInvocation(cat, []byte(`{"operation":"put_config","arguments":{"body":{}}}`))
	if err != nil {
		t.Fatalf("空对象 body 应成功: %v", err)
	}
	if string(inv.Req.Body) != "{}" {
		t.Fatalf("Body = %q，期望 {}", inv.Req.Body)
	}
	if got := inv.Req.Headers["Content-Type"]; got != "application/json" {
		t.Fatalf("Content-Type = %q，期望 application/json", got)
	}

	// DELETE 携带 body 必须拒绝。
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, "delete_item", map[string]any{
		"path": map[string]any{"id": 1},
		"body": map[string]any{},
	}))
	if err == nil || !strings.Contains(err.Error(), "body") {
		t.Fatalf("错误 %v 应拒绝 DELETE body", err)
	}

	// 无 body 的操作（GET）规范化 Body 必须为 nil。
	inv, err = assistant.BuildInvocation(cat, requestRawArgs(t, "get_items", map[string]any{
		"path": map[string]any{"id": 1},
	}))
	if err != nil {
		t.Fatalf("无 body GET 应成功: %v", err)
	}
	if inv.Req.Body != nil {
		t.Fatalf("Body = %q，期望 nil", inv.Req.Body)
	}
}

func TestRequestHTTPRequest(t *testing.T) {
	cat := requestTestCatalog()
	type ctxKey string
	ctx := context.WithValue(context.Background(), ctxKey("marker"), "kept")

	getInv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "get_items", map[string]any{
		"path":  map[string]any{"id": 7},
		"query": map[string]any{"q": "a b&c=d"},
	}))
	if err != nil {
		t.Fatalf("GET invocation 失败: %v", err)
	}
	req, err := getInv.Req.HTTPRequest(ctx)
	if err != nil {
		t.Fatalf("HTTPRequest GET 失败: %v", err)
	}
	if req.Method != "GET" || req.URL.Path != "/admin/items/7" {
		t.Fatalf("GET 请求 = %s %s", req.Method, req.URL.Path)
	}
	if want := "q=a+b%26c%3Dd"; req.URL.RawQuery != want {
		t.Fatalf("RawQuery = %q，期望 %q", req.URL.RawQuery, want)
	}
	if req.Body != nil {
		t.Fatalf("GET 请求 Body 应为 nil")
	}
	if req.Context().Value(ctxKey("marker")) != "kept" {
		t.Fatalf("请求未保留 context")
	}
	for _, name := range []string{"Authorization", "Cookie", "X-CSRF-Token"} {
		if req.Header.Get(name) != "" {
			t.Fatalf("辅助构造不应注入凭据头 %s", name)
		}
	}

	postInv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "create_item", map[string]any{
		"body": map[string]any{"name": "widget"},
	}))
	if err != nil {
		t.Fatalf("POST invocation 失败: %v", err)
	}
	req, err = postInv.Req.HTTPRequest(ctx)
	if err != nil {
		t.Fatalf("HTTPRequest POST 失败: %v", err)
	}
	if req.Method != "POST" || req.URL.Path != "/admin/items" {
		t.Fatalf("POST 请求 = %s %s", req.Method, req.URL.Path)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("读取请求 body 失败: %v", err)
	}
	if want := `{"name":"widget"}`; string(body) != want {
		t.Fatalf("请求 body = %s，期望 %s", body, want)
	}
	if req.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", req.Header.Get("Content-Type"))
	}
	if req.ContentLength != int64(len(body)) {
		t.Fatalf("ContentLength = %d，期望 %d", req.ContentLength, len(body))
	}

	headerInv, err := assistant.BuildInvocation(cat, requestRawArgs(t, "get_header", map[string]any{
		"header": map[string]any{"x-request-id": "abc"},
	}))
	if err != nil {
		t.Fatalf("header invocation 失败: %v", err)
	}
	req, err = headerInv.Req.HTTPRequest(ctx)
	if err != nil {
		t.Fatalf("HTTPRequest header 失败: %v", err)
	}
	if req.Header.Get("X-Request-Id") != "abc" {
		t.Fatalf("X-Request-Id = %q", req.Header.Get("X-Request-Id"))
	}
}

func TestRequestNilCatalog(t *testing.T) {
	_, err := assistant.BuildInvocation(nil, []byte(`{"operation":"plain_get","arguments":{}}`))
	if err == nil || !strings.Contains(err.Error(), "catalog") {
		t.Fatalf("错误 %v 应说明 catalog 为空", err)
	}
}

func TestRequestFileOutputNarrowing(t *testing.T) {
	cat, _ := catalogBuild(t)
	// 目录中 FileOutput 操作必须恰好是当前 OpenAPI 声明 text/csv 的 3 条（锁定收窄表范围）。
	var fileOutputKeys []string
	for _, op := range cat.Ops {
		if op.FileOutput {
			fileOutputKeys = append(fileOutputKeys, strings.ToLower(op.Method)+" "+op.Path)
		}
	}
	sort.Strings(fileOutputKeys)
	wantKeys := []string{
		"get /admin/audit-logs/export",
		"get /admin/finops/showback",
		"get /admin/usage/export",
	}
	if !reflect.DeepEqual(fileOutputKeys, wantKeys) {
		t.Fatalf("FileOutput 操作集合 = %v，期望 %v", fileOutputKeys, wantKeys)
	}

	usage := requestFindOp(t, cat, "get", "/admin/usage/export")
	audit := requestFindOp(t, cat, "get", "/admin/audit-logs/export")
	showback := requestFindOp(t, cat, "get", "/admin/finops/showback")
	cases := []struct {
		name string
		op   assistant.OpMeta
		args map[string]any
		want bool
	}{
		{"usage 缺省 csv", usage, map[string]any{}, true},
		{"usage 显式 csv", usage, map[string]any{"query": map[string]any{"format": "csv"}}, true},
		{"usage csv 带空白大小写", usage, map[string]any{"query": map[string]any{"format": " CSV "}}, true},
		{"usage 显式 json", usage, map[string]any{"query": map[string]any{"format": "json"}}, false},
		{"usage json 带空白大小写", usage, map[string]any{"query": map[string]any{"format": " JSON "}}, false},
		{"usage 未知格式按非 csv 执行", usage, map[string]any{"query": map[string]any{"format": "xml"}}, false},
		{"audit 恒为 csv", audit, map[string]any{}, true},
		{"showback 缺省 json", showback, map[string]any{"query": map[string]any{"scope": "project"}}, false},
		{"showback 显式 csv", showback, map[string]any{"query": map[string]any{"scope": "project", "format": "csv"}}, true},
		{"showback csv 带空白大小写", showback, map[string]any{"query": map[string]any{"scope": "project", "format": " CSV "}}, true},
		{"showback 显式 json", showback, map[string]any{"query": map[string]any{"scope": "project", "format": "json"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv, err := assistant.BuildInvocation(cat, requestRawArgs(t, tc.op.ID, tc.args))
			if err != nil {
				t.Fatalf("BuildInvocation 失败: %v", err)
			}
			if inv.Op.FileOutput != tc.want {
				t.Fatalf("FileOutput = %v，期望 %v", inv.Op.FileOutput, tc.want)
			}
			if original := cat.Ops[tc.op.ID]; original.FileOutput != tc.op.FileOutput {
				t.Fatalf("目录中的 OpMeta 被修改: %+v", original)
			}
		})
	}

	// audit-logs/export 即便伪造/声明了 format 参数也恒为 CSV（不因 format=json 被当成非 CSV 执行）。
	auditSynth := &assistant.Catalog{Ops: map[string]assistant.OpMeta{
		"audit_export": {
			ID: "audit_export", Method: "get", Path: "/admin/audit-logs/export", FileOutput: true,
			Params: []openapispec.OpenAPIParam{{In: "query", Name: "format", Type: "string"}},
		},
	}}
	for _, format := range []string{"json", " csv ", "CSV"} {
		inv, err := assistant.BuildInvocation(auditSynth, requestRawArgs(t, "audit_export", map[string]any{
			"query": map[string]any{"format": format},
		}))
		if err != nil {
			t.Fatalf("audit_export format=%q BuildInvocation 失败: %v", format, err)
		}
		if !inv.Op.FileOutput {
			t.Fatalf("audit-logs/export format=%q 应恒为 FileOutput=true", format)
		}
	}

	// 收窄表之外的操作保持目录中的 FileOutput 值。
	synth := requestTestCatalog()
	inv, err := assistant.BuildInvocation(synth, requestRawArgs(t, "synth_export", map[string]any{}))
	if err != nil {
		t.Fatalf("合成导出操作失败: %v", err)
	}
	if !inv.Op.FileOutput {
		t.Fatalf("表外操作应保留 FileOutput=true")
	}
	if !synth.Ops["synth_export"].FileOutput {
		t.Fatalf("目录不应被修改")
	}
}

func TestRequestRealCatalogIntegration(t *testing.T) {
	cat, _ := catalogBuild(t)

	// 真实 GET：仅 operation（arguments 可省略）即可形成请求。
	listOp := requestFindOp(t, cat, "get", "/admin/provider-models")
	inv, err := assistant.BuildInvocation(cat, []byte(`{"operation":"`+listOp.ID+`"}`))
	if err != nil {
		t.Fatalf("真实 GET 组装失败: %v", err)
	}
	if inv.Req.Method != "GET" || inv.Req.Path != "/admin/provider-models" || inv.Req.Body != nil {
		t.Fatalf("真实 GET 规范化错误: %+v", inv.Req)
	}

	// 真实路径参数：{id} 整数校验与替换。
	getOp := requestFindOp(t, cat, "get", "/admin/provider-models/{id}")
	inv, err = assistant.BuildInvocation(cat, requestRawArgs(t, getOp.ID, map[string]any{
		"path": map[string]any{"id": 7},
	}))
	if err != nil {
		t.Fatalf("真实路径参数组装失败: %v", err)
	}
	if inv.Req.Path != "/admin/provider-models/7" {
		t.Fatalf("Path = %q", inv.Req.Path)
	}
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, getOp.ID, map[string]any{
		"path": map[string]any{"id": "abc"},
	}))
	if err == nil || !strings.Contains(err.Error(), "path.id") {
		t.Fatalf("真实整数路径校验错误: %v", err)
	}

	// 真实 query：request-logs 的分页参数。
	logsOp := requestFindOp(t, cat, "get", "/admin/request-logs")
	inv, err = assistant.BuildInvocation(cat, requestRawArgs(t, logsOp.ID, map[string]any{
		"query": map[string]any{"page": 2, "page_size": 50},
	}))
	if err != nil {
		t.Fatalf("真实查询组装失败: %v", err)
	}
	if inv.Req.RawQuery != "page=2&page_size=50" {
		t.Fatalf("RawQuery = %q", inv.Req.RawQuery)
	}

	// 规范中声明但目录剔除的 X-CSRF-Token 仍按保留 header 拒绝。
	pwdOp := requestFindOp(t, cat, "put", "/api/user/password")
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, pwdOp.ID, map[string]any{
		"header": map[string]any{"X-CSRF-Token": "v"},
	}))
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("真实保留 header 应被拒绝: %v", err)
	}

	// 真实秘密字段：必填且不能由模型提供；缺失时允许形成 inv（等待管理员在卡片填写）。
	inv, err = assistant.BuildInvocation(cat, requestRawArgs(t, pwdOp.ID, map[string]any{}))
	if err != nil {
		t.Fatalf("真实密码操作省略秘密字段应成功: %v", err)
	}
	if !reflect.DeepEqual(inv.Op.SecretFields, []string{"current_password", "new_password"}) {
		t.Fatalf("SecretFields = %v", inv.Op.SecretFields)
	}
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, pwdOp.ID, map[string]any{
		"body": map[string]any{"current_password": "a", "new_password": "b"},
	}))
	if err == nil ||
		!strings.Contains(err.Error(), "current_password") ||
		!strings.Contains(err.Error(), "this argument must be entered by the administrator in the confirmation card") {
		t.Fatalf("真实秘密字段应被拒绝: %v", err)
	}

	// 真实 secrets[].value 嵌套路径拒绝。
	credOp := requestFindOp(t, cat, "post", "/admin/credentials")
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, credOp.ID, map[string]any{
		"body": map[string]any{
			"name": "c",
			"secrets": []any{
				map[string]any{"key": "X-Api-Key", "value": "SECRET_SENTINEL"},
			},
		},
	}))
	if err == nil ||
		!strings.Contains(err.Error(), "secrets[].value") ||
		!strings.Contains(err.Error(), "this argument must be entered by the administrator in the confirmation card") {
		t.Fatalf("真实 secrets[].value 应被拒绝: %v", err)
	}

	// 真实必填 query（showback scope）缺失列出参数名。
	showback := requestFindOp(t, cat, "get", "/admin/finops/showback")
	_, err = assistant.BuildInvocation(cat, requestRawArgs(t, showback.ID, map[string]any{}))
	if err == nil || !strings.Contains(err.Error(), "query.scope") {
		t.Fatalf("真实缺失必填 query 错误: %v", err)
	}
}
