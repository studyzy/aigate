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

// Package providercatalog 提供编译进二进制的内置供应商与模型目录。
//
// 职责与边界：只读、无状态的目录数据，供管理面只读接口与 CLI 消费；不访问数据库、
// 不发起外部请求。快照文件由 scripts/generate_provider_catalog.py 生成后嵌入。
package providercatalog

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

// Catalog 是内置目录的顶层结构：版本号 + 供应商列表。
type Catalog struct {
	Version   string     `json:"version"`
	Providers []Provider `json:"providers"`
}

// Provider 描述一个内置供应商：元数据、默认协议与模型清单。
type Provider struct {
	Key        string   `json:"key"`
	Name       string   `json:"name"`
	DefaultURL string   `json:"default_url"`
	Protocols  []string `json:"protocols"`
	Models     []Model  `json:"models"`
}

// Model 描述一个内置模型：能力元数据与可选的参考价格。
type Model struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Protocols       []string `json:"protocols"`
	ContextWindow   int      `json:"context_window"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	SupportsImage   bool     `json:"supports_image"`
	EffortLevels    []string `json:"effort_levels"`
	Pricing         *Pricing `json:"pricing,omitempty"`
}

// Pricing 是每百万 token 的参考价格（USD 十进制字符串，缺失字段为空串）。
type Pricing struct {
	Currency             string `json:"currency"`
	InputPerMillion      string `json:"input_per_million"`
	OutputPerMillion     string `json:"output_per_million"`
	CacheReadPerMillion  string `json:"cache_read_per_million"`
	CacheWritePerMillion string `json:"cache_write_per_million"`
}

//go:embed data/providers.json
var raw []byte

// load 只解析一次嵌入快照；解析失败直接 panic（目录损坏属于构建缺陷，不应带病运行）。
var load = sync.OnceValue(func() *Catalog {
	var catalog Catalog
	if err := json.Unmarshal(raw, &catalog); err != nil {
		panic(fmt.Sprintf("providercatalog: 解析嵌入目录失败: %v", err))
	}
	return &catalog
})

// Get 返回嵌入的内置目录。返回的指针与内容在进程内共享只读，调用方不得修改。
func Get() *Catalog {
	return load()
}
