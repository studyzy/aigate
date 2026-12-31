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

// 路径模板参数派生的黑盒测试：只依赖导出的 PathTemplateParams。
package openapispec_test

import (
	"reflect"
	"testing"

	"github.com/tencentcloud/aigate/internal/openapispec"
)

func TestPathTemplateParams(t *testing.T) {
	got := openapispec.PathTemplateParams("/admin/provider-models/{id}/prices/{price_id}")
	want := []openapispec.OpenAPIParam{
		{In: "path", Name: "id", Type: "integer", Required: true},
		{In: "path", Name: "price_id", Type: "integer", Required: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PathTemplateParams = %+v, 期望 %+v", got, want)
	}
}

func TestPathTemplateParamsTypeInference(t *testing.T) {
	cases := []struct {
		name string
		path string
		want []openapispec.OpenAPIParam
	}{
		{
			name: "id 与 _id 后缀推断为 integer",
			path: "/admin/service-models/{id}/targets/{target_id}/members/{user_id}",
			want: []openapispec.OpenAPIParam{
				{In: "path", Name: "id", Type: "integer", Required: true},
				{In: "path", Name: "target_id", Type: "integer", Required: true},
				{In: "path", Name: "user_id", Type: "integer", Required: true},
			},
		},
		{
			name: "非 id 段推断为 string",
			path: "/mcp/{name}/a2a/{peer_id}/on/{date}",
			want: []openapispec.OpenAPIParam{
				{In: "path", Name: "name", Type: "string", Required: true},
				{In: "path", Name: "peer_id", Type: "integer", Required: true},
				{In: "path", Name: "date", Type: "string", Required: true},
			},
		},
		{
			name: "重复段去重",
			path: "/a/{id}/b/{id}/{name}/{name}",
			want: []openapispec.OpenAPIParam{
				{In: "path", Name: "id", Type: "integer", Required: true},
				{In: "path", Name: "name", Type: "string", Required: true},
			},
		},
		{name: "无模板段", path: "/healthz"},
		{name: "空段与未闭合花括号忽略", path: "/a/{}/b/{id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := openapispec.PathTemplateParams(tc.path)
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("PathTemplateParams(%q) = %+v, 期望 %+v", tc.path, got, tc.want)
			}
		})
	}
}
