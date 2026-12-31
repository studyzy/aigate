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
	"strconv"

	"github.com/tencentcloud/aigate/internal/client"
)

// memoryBindingCommands 返回 memory-binding 资源（Memory 身份绑定）的 4 条子命令，
// 对应 /admin/memory/bindings* 管理面端点。绑定 id 为正整数，经 --id 传入。
func memoryBindingCommands() map[string]Command {
	return map[string]Command{
		"list": {
			Usage: "memory-binding list",
			Run: func(ctx *Context, argv []string) int {
				return execRequest(ctx, argv, client.Request{
					Plane:  client.PlaneAdmin,
					Method: http.MethodGet,
					Path:   "/admin/memory/bindings",
				})
			},
		},
		"create": {
			Usage: "memory-binding create --data <json>",
			Run: func(ctx *Context, argv []string) int {
				return execRequest(ctx, argv, client.Request{
					Plane:  client.PlaneAdmin,
					Method: http.MethodPost,
					Path:   "/admin/memory/bindings",
					Body:   ctx.Data,
				})
			},
		},
		"update": {
			Usage: "memory-binding update --id <id> --data <json>",
			Run: func(ctx *Context, argv []string) int {
				return execIDRequest(ctx, argv, client.Request{
					Plane:  client.PlaneAdmin,
					Method: http.MethodPut,
					Path:   memoryBindingPath(ctx),
					Body:   ctx.Data,
				})
			},
		},
		"delete": {
			Usage: "memory-binding delete --id <id>",
			Run: func(ctx *Context, argv []string) int {
				return execIDRequest(ctx, argv, client.Request{
					Plane:  client.PlaneAdmin,
					Method: http.MethodDelete,
					Path:   memoryBindingPath(ctx),
				})
			},
		},
	}
}

func memoryBindingPath(ctx *Context) string {
	return "/admin/memory/bindings/" + strconv.FormatUint(ctx.ID, 10)
}

func init() {
	Register("memory-binding", memoryBindingCommands())
}
