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

package cli_test

import (
	"net/http"
	"testing"
)

// memoryBindingDataBody 是 create/update 用例经 --data 传入并期望逐字节送达的请求体。
var memoryBindingDataBody = []byte(`{"api_key_id":5,"memory_user_id":"u","team_id":"t","agent_id":"a"}`)

// TestMemoryBindingCommands 逐字覆盖 4 条 memory-binding 命令。
func TestMemoryBindingCommands(t *testing.T) {
	runCommandCases(t, []commandCase{
		{
			name:       "memory-binding list",
			args:       []string{"memory-binding", "list"},
			wantMethod: http.MethodGet,
			wantPath:   "/admin/memory/bindings",
		},
		{
			name:       "memory-binding create --data",
			args:       []string{"memory-binding", "create", "--data", string(memoryBindingDataBody)},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/memory/bindings",
			wantBody:   memoryBindingDataBody,
		},
		{
			name:       "memory-binding update --id 7 --data",
			args:       []string{"memory-binding", "update", "--id", "7", "--data", string(memoryBindingDataBody)},
			wantMethod: http.MethodPut,
			wantPath:   "/admin/memory/bindings/7",
			wantBody:   memoryBindingDataBody,
		},
		{
			name:       "memory-binding delete --id 7",
			args:       []string{"memory-binding", "delete", "--id", "7"},
			wantMethod: http.MethodDelete,
			wantPath:   "/admin/memory/bindings/7",
		},
	})
}
