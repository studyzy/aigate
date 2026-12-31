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

package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

const pngDataURIPrefix = "data:image/png;base64,"

type updateAgentProfilesRequest struct {
	Profiles json.RawMessage `json:"profiles"`
}

type updateAgentProfilesResponse struct {
	Profiles []agentua.Profile `json:"profiles"`
}

type agentIdentifyTestRequest struct {
	Rules        json.RawMessage   `json:"rules"`
	Headers      map[string]string `json:"headers"`
	SystemPrompt string            `json:"system_prompt"`
}

type agentIdentifyTestResponse struct {
	Matched          bool   `json:"matched"`
	Agent            string `json:"agent"`
	MatchedRuleIndex int    `json:"matched_rule_index"`
	RuleCount        int    `json:"rule_count"`
	Source           string `json:"source"`
	Header           string `json:"header"`
	Pattern          string `json:"pattern"`
	Icon             string `json:"icon"`
}

// handleUpdateAgentProfiles 全量替换 Agent 图标配置并刷新本实例识别引擎快照。
// 空图标项在落库前过滤，显式空数组表示清空全部自定义图标；审计只记录图标摘要，不落 base64。
func handleUpdateAgentProfiles(store *model.Store, agentUA *agentua.Engine) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req updateAgentProfilesRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		trimmed := bytes.TrimSpace(req.Profiles)
		var rawItems []json.RawMessage
		if len(trimmed) == 0 || json.Unmarshal(trimmed, &rawItems) != nil || rawItems == nil {
			httpx.WriteError(w, http.StatusBadRequest, "profiles must be a JSON array")
			return
		}
		items, err := agentua.DecodeProfiles(trimmed)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		clean := make([]agentua.Profile, 0, len(items))
		rows := make([]model.AgentProfile, 0, len(items))
		for _, p := range items {
			if p.Icon == "" {
				continue
			}
			clean = append(clean, p)
			rows = append(rows, model.AgentProfile{Name: p.Name, Icon: p.Icon})
		}

		beforeRows, err := store.ListAgentProfiles(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		beforeProfiles := make([]agentua.Profile, 0, len(beforeRows))
		for _, row := range beforeRows {
			beforeProfiles = append(beforeProfiles, agentua.Profile{Name: row.Name, Icon: row.Icon})
		}

		if err := store.ReplaceAgentProfiles(r.Context(), rows); err != nil {
			writeInternalError(w, err)
			return
		}
		// 先落审计描述再 Reload：Reload 失败返回 500 时已提交的变更仍有审计可查（由 withAudit 记录 status=500）。
		setAudit(r, auditActionUpdate, auditResourceSettings, 0, "settings",
			auditChange{Field: "agent_profiles", Before: summarizeProfiles(beforeProfiles), After: summarizeProfiles(clean)})

		if agentUA != nil {
			if err := agentUA.Reload(r.Context()); err != nil {
				logger.Error("agent profiles reload failed after admin write", "error", err)
				httpx.WriteError(w, http.StatusInternalServerError,
					"settings saved, but this instance failed to reload agent profiles: "+err.Error())
				return
			}
		}

		httpx.WriteJSON(w, http.StatusOK, updateAgentProfilesResponse{Profiles: clean})
	}
}

// summarizeProfiles 把图标配置转成 "name=图标摘要" 列表，自定义 PNG 只保留 base64 字符数。
func summarizeProfiles(items []agentua.Profile) []string {
	out := make([]string, 0, len(items))
	for _, p := range items {
		icon := p.Icon
		if strings.HasPrefix(icon, pngDataURIPrefix) {
			icon = fmt.Sprintf("custom-png:%dchars", len(strings.TrimPrefix(icon, pngDataURIPrefix)))
		}
		out = append(out, fmt.Sprintf("%s=%s", p.Name, icon))
	}
	return out
}

// handleTestAgentIdentify 用线上快照或草稿规则试算一次 Agent 识别，只读不写审计。
func handleTestAgentIdentify(agentUA *agentua.Engine) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req agentIdentifyTestRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		lowerHeaders := make(map[string]string, len(req.Headers))
		for k, v := range req.Headers {
			lowerHeaders[strings.ToLower(k)] = v
		}
		in := agentua.Input{
			HeaderValue:  func(name string) string { return lowerHeaders[strings.ToLower(name)] },
			SystemPrompt: func() string { return req.SystemPrompt },
		}

		var (
			result    agentua.MatchResult
			ruleCount int
		)
		if req.Rules != nil {
			draft, err := agentua.DecodeIdentifyRules(req.Rules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			compiled, err := agentua.CompileRules(draft)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			result = compiled.MatchInput(in)
			ruleCount = len(draft)
		} else if agentUA != nil {
			result = agentUA.Identify(in)
			_, ruleCount = agentUA.Classify("")
		} else {
			result = agentua.MatchResult{RuleIndex: -1}
		}

		icon := ""
		if result.Name != "" && agentUA != nil {
			icon = agentUA.IconFor(result.Name)
		}
		httpx.WriteJSON(w, http.StatusOK, agentIdentifyTestResponse{
			Matched:          result.RuleIndex >= 0,
			Agent:            result.Name,
			MatchedRuleIndex: result.RuleIndex,
			RuleCount:        ruleCount,
			Source:           result.Source,
			Header:           result.Header,
			Pattern:          result.Pattern,
			Icon:             icon,
		})
	}
}
