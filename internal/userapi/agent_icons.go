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

package userapi

import (
	"net/http"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
)

type agentIconsResponse struct {
	Profiles []agentua.Profile `json:"profiles"`
}

// handleListAgentIcons 返回全部 Agent 图标配置（仅 name 与 icon 两字段）。
// 装配了内存快照 provider 时优先读取快照，否则回读数据库；结果恒为非 nil 数组。
func handleListAgentIcons(store *model.Store, provider func() []agentua.Profile) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		profiles := []agentua.Profile{}
		if provider != nil {
			if got := provider(); got != nil {
				profiles = got
			}
		} else {
			rows, err := store.ListAgentProfiles(r.Context())
			if err != nil {
				writeInternalError(w, err)
				return
			}
			profiles = make([]agentua.Profile, 0, len(rows))
			for _, row := range rows {
				profiles = append(profiles, agentua.Profile{Name: row.Name, Icon: row.Icon})
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, http.StatusOK, agentIconsResponse{Profiles: profiles})
	}
}
