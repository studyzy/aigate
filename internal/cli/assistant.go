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
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/tencentcloud/aigate/internal/client"
)

// assistantLeaf 是 assistant 子组下一级动作的执行函数；argv 为该动作剩余的参数。
type assistantLeaf func(ctx *Context, argv []string) int

// runAssistantSubgroup 取 argv[0] 作为子动作并在 leaves 中查找，命中后把 argv[1:]
// 透传给该叶子；未命中按本地错误处理（退出 2，不发请求）。
func runAssistantSubgroup(ctx *Context, argv []string, group string, leaves map[string]assistantLeaf) int {
	if len(argv) == 0 {
		return localError(ctx.Stderr, fmt.Errorf("missing %s action (see --help)", group))
	}
	leaf, ok := leaves[argv[0]]
	if !ok {
		return localError(ctx.Stderr, fmt.Errorf("unknown %s action %q (see --help)", group, argv[0]))
	}
	return leaf(ctx, argv[1:])
}

// assistantStreamContext 为 SSE 流式命令建立可被中断信号取消的上下文；
// 返回的 stop 必须调用以释放信号监听。
func assistantStreamContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// runAssistantStream 实现 `assistant sessions stream --id <id> [--after <n>]`：
// 建立 SSE 流并把响应体逐块原样写到 stdout（不缓冲、不解析事件），--after 原样
// 作为 query 参数透传。`--id` 为任意字符串路径段（随机会话 id）。
// 退出码：EOF（收到 done 后服务端关闭）与信号/ctx 取消为 0；非 2xx 复用
// client.ExitCode（401/403→3，其它→4）；传输/读写错误为 5。
func runAssistantStream(ctx *Context, argv []string) int {
	if !ctx.IDSet {
		return localError(ctx.Stderr, errors.New("missing required --id (see --help)"))
	}
	seg := ctx.IDRaw
	if !validPathSegment(seg) {
		return localError(ctx.Stderr, fmt.Errorf("invalid --id %q: must be a single path segment", seg))
	}
	q, err := queryValues(argv, "after")
	if err != nil {
		return localError(ctx.Stderr, err)
	}
	path := "/admin/assistant/sessions/" + seg + "/stream"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}

	streamCtx, stop := assistantStreamContext()
	defer stop()
	resp, err := ctx.Client.DoStream(streamCtx, http.MethodGet, path, nil)
	if err != nil {
		if errors.Is(err, client.ErrMissingToken) {
			fmt.Fprintln(ctx.Stderr, "aigatectl: missing token: set AIGATE_ADMIN_TOKEN or AIGATE_USER_TOKEN")
			return exitLocalError
		}
		fmt.Fprintln(ctx.Stderr, "aigatectl:", err)
		return exitTransport
	}
	defer resp.Body.Close()

	if code := client.ExitCode(resp.StatusCode); code != 0 {
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			if streamCtx.Err() != nil {
				return 0
			}
			fmt.Fprintln(ctx.Stderr, "aigatectl:", fmt.Errorf("read error response: %w", readErr))
			return exitTransport
		}
		fmt.Fprintln(ctx.Stderr, client.ErrorMessage(body))
		return code
	}

	buf := make([]byte, 4096)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := ctx.Stdout.Write(buf[:n]); werr != nil {
				fmt.Fprintln(ctx.Stderr, "aigatectl:", fmt.Errorf("write stream output: %w", werr))
				return exitTransport
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) || errors.Is(readErr, context.Canceled) ||
				errors.Is(readErr, context.DeadlineExceeded) || streamCtx.Err() != nil {
				return 0
			}
			fmt.Fprintln(ctx.Stderr, "aigatectl:", fmt.Errorf("read stream: %w", readErr))
			return exitTransport
		}
	}
}

// assistantConfigLeaves 返回 assistant config 子组的 2 条动作：get 读取配置/就绪/
// 内部密钥状态，set 以 ctx.Data 保存配置（PUT）。路径逐字取自 /admin/assistant/config。
func assistantConfigLeaves() map[string]assistantLeaf {
	return map[string]assistantLeaf{
		"get": func(ctx *Context, argv []string) int {
			return execRequest(ctx, argv, client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodGet,
				Path:   "/admin/assistant/config",
			})
		},
		"set": func(ctx *Context, argv []string) int {
			return execRequest(ctx, argv, client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodPut,
				Path:   "/admin/assistant/config",
				Body:   ctx.Data,
			})
		},
	}
}

// assistantSessionLeaves 返回 assistant sessions 子组的 8 条动作。list 暴露
// --page / --page-size；create/update/messages 以 ctx.Data 为请求体；get/update/delete/
// messages/stream/cancel 的 --id 是随机会话 id 字符串，经字符串路径段辅助函数原样
// 拼入路径（不做整数校验）；stream 走 DoStream 逐块写输出（见 runAssistantStream）。
func assistantSessionLeaves() map[string]assistantLeaf {
	return map[string]assistantLeaf{
		"list": func(ctx *Context, argv []string) int {
			return execRequest(ctx, argv, client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodGet,
				Path:   "/admin/assistant/sessions",
			}, "page", "page-size")
		},
		"create": func(ctx *Context, argv []string) int {
			return execRequest(ctx, argv, client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodPost,
				Path:   "/admin/assistant/sessions",
				Body:   ctx.Data,
			})
		},
		"get": func(ctx *Context, argv []string) int {
			return execPathRequest(ctx, argv, "/admin/assistant/sessions/", client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodGet,
			})
		},
		"update": func(ctx *Context, argv []string) int {
			return execPathRequest(ctx, argv, "/admin/assistant/sessions/", client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodPut,
				Body:   ctx.Data,
			})
		},
		"delete": func(ctx *Context, argv []string) int {
			return execPathRequest(ctx, argv, "/admin/assistant/sessions/", client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodDelete,
			})
		},
		"messages": func(ctx *Context, argv []string) int {
			return execIDPathRequest(ctx, argv, "/admin/assistant/sessions/", "/messages", client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodPost,
				Body:   ctx.Data,
			})
		},
		"stream": runAssistantStream,
		"cancel": func(ctx *Context, argv []string) int {
			return execIDPathRequest(ctx, argv, "/admin/assistant/sessions/", "/cancel", client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodPost,
			})
		},
	}
}

// assistantApprovalsLeaves 返回 assistant approvals 子组的 1 条动作：decision 以
// ctx.Data 提交 approve/reason/secrets，审批 `--id` 为任意字符串路径段。
func assistantApprovalsLeaves() map[string]assistantLeaf {
	return map[string]assistantLeaf{
		"decision": func(ctx *Context, argv []string) int {
			return execIDPathRequest(ctx, argv, "/admin/assistant/approvals/", "/decision", client.Request{
				Plane:  client.PlaneAdmin,
				Method: http.MethodPost,
				Body:   ctx.Data,
			})
		},
	}
}

// assistantCommands 返回 assistant 资源的 3 个子组命令：config / sessions / approvals，
// 每条命令的 Run 再取一级动作（命令名均为三个 token，如 assistant sessions list）。
// 全部走 client.PlaneAdmin；Usage 逐行列出子动作供命令级帮助展示。
func assistantCommands() map[string]Command {
	return map[string]Command{
		"config": {
			Usage: "aigatectl assistant config <command>\n\nCommands:\n  get\n  set",
			Run: func(ctx *Context, argv []string) int {
				return runAssistantSubgroup(ctx, argv, "assistant config", assistantConfigLeaves())
			},
		},
		"sessions": {
			Usage: "aigatectl assistant sessions <command>\n\nCommands:\n  list\n  create\n  get\n  update\n  delete\n  messages\n  stream\n  cancel",
			Run: func(ctx *Context, argv []string) int {
				return runAssistantSubgroup(ctx, argv, "assistant sessions", assistantSessionLeaves())
			},
		},
		"approvals": {
			Usage: "aigatectl assistant approvals <command>\n\nCommands:\n  decision",
			Run: func(ctx *Context, argv []string) int {
				return runAssistantSubgroup(ctx, argv, "assistant approvals", assistantApprovalsLeaves())
			},
		},
	}
}

// init 把 assistant 命令表注册到全局注册表；sessions 与 approvals 的 --id 是
// 会话/审批字符串 ID，声明为字符串路径段，否则 Run 会在分发前按非法整数拒绝。
func init() {
	Register("assistant", assistantCommands())
	RegisterPathID("assistant", "sessions")
	RegisterPathID("assistant", "approvals")
}
