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

// 路径模板参数：从 OpenAPI 路径模板的 {name} 段派生必填路径参数并推断标量类型。
package openapispec

import "strings"

// PathTemplateParams 从路径模板的 {name} 段派生路径参数，按出现顺序去重；
// 段名为 id 或以 _id 结尾时类型推断为 integer，否则为 string。
func PathTemplateParams(path string) []OpenAPIParam {
	var params []OpenAPIParam
	seen := make(map[string]bool)
	for i := 0; i < len(path); {
		start := strings.IndexByte(path[i:], '{')
		if start < 0 {
			break
		}
		start += i
		end := strings.IndexByte(path[start+1:], '}')
		if end < 0 {
			break
		}
		end += start + 1
		name := path[start+1 : end]
		i = end + 1
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		typ := "string"
		if name == "id" || strings.HasSuffix(name, "_id") {
			typ = "integer"
		}
		params = append(params, OpenAPIParam{In: "path", Name: name, Type: typ, Required: true})
	}
	return params
}
