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

package cli

import (
	"net/http"

	"github.com/tencentcloud/aigate/internal/client"
)

// proxyCommands 返回 proxy 资源（Agent 透明代理配置）的 3 条子命令，对应
// /admin/proxy* 管理面端点：config-get 读取启用状态与主机规则，config-update
// 以 ctx.Data 作为请求体整体替换主机规则，ca 原样输出 CA 公钥证书 PEM。
// 三者都不带 query flag，全部经 execRequest 统一解析 flag、编排退出码与输出。
func proxyCommands() map[string]Command {
	return map[string]Command{
		"config-get": {
			Usage: "proxy config-get",
			Run: func(ctx *Context, argv []string) int {
				return execRequest(ctx, argv, client.Request{
					Plane:  client.PlaneAdmin,
					Method: http.MethodGet,
					Path:   "/admin/proxy/config",
					Body:   nil,
				})
			},
		},
		"config-update": {
			Usage: "proxy config-update --data <json>",
			Run: func(ctx *Context, argv []string) int {
				return execRequest(ctx, argv, client.Request{
					Plane:  client.PlaneAdmin,
					Method: http.MethodPut,
					Path:   "/admin/proxy/config",
					Body:   ctx.Data,
				})
			},
		},
		"ca": {
			Usage: "proxy ca",
			Run: func(ctx *Context, argv []string) int {
				return execRequest(ctx, argv, client.Request{
					Plane:  client.PlaneAdmin,
					Method: http.MethodGet,
					Path:   "/admin/proxy/ca",
					Body:   nil,
				})
			},
		},
	}
}

// init 把 proxy 命令表注册到全局注册表，供 cli.Run 分发。
func init() {
	Register("proxy", proxyCommands())
}
