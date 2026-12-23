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

// 网关骨架：启用 Agent 的只读注册表快照、卡片端点与鉴权插槽。
package agentgw

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/provider"
)

// agentRegistry 持有启用 Agent 的只读快照；Reload 整体替换，读路径由 RWMutex 保护。
type agentRegistry struct {
	mu     sync.RWMutex
	byName map[string]*model.Agent
}

// newAgentRegistry 返回一个空注册表。
func newAgentRegistry() *agentRegistry {
	return &agentRegistry{byName: map[string]*model.Agent{}}
}

// Reload 从数据层加载全部启用 Agent 并按 Name 建索引，整体替换快照；
// 单次加载失败不影响旧快照。停用或已删除的 Agent 不在快照内。
func (r *agentRegistry) Reload(ctx context.Context, store *model.Store) error {
	rows, err := store.ListAgents(ctx, true)
	if err != nil {
		return fmt.Errorf("load enabled agents: %w", err)
	}
	byName := make(map[string]*model.Agent, len(rows))
	for i := range rows {
		row := rows[i]
		if row.Name == "" {
			slog.Error("跳过名称为空的 Agent", "id", row.ID)
			continue
		}
		if existing, dup := byName[row.Name]; dup {
			slog.Error("Agent 名称冲突，跳过后来者", "name", row.Name,
				"id", row.ID, "existing_id", existing.ID)
			continue
		}
		byName[row.Name] = &row
	}
	r.mu.Lock()
	r.byName = byName
	r.mu.Unlock()
	return nil
}

// ByName 按 Agent 名查找启用快照，未命中返回 nil。
func (r *agentRegistry) ByName(name string) *model.Agent {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.byName[name]
}

// Gateway 持有数据层、启用 Agent 注册表、审计写入器与上游转发客户端。
type Gateway struct {
	store    *model.Store
	registry *agentRegistry
	writer   *CallWriter
	client   *http.Client
}

// NewGateway 创建网关骨架；注册表为空，需显式调用 ReloadRegistry 加载。
func NewGateway(store *model.Store) *Gateway {
	return &Gateway{
		store:    store,
		registry: newAgentRegistry(),
		writer:   NewCallWriter(store, defaultCallBuffer),
		client:   provider.SSRFSafeHTTPClient(),
	}
}

// Start 启动审计写入器与按小时清理循环（retentionDays <= 0 表示不清理）。
func (g *Gateway) Start(retentionDays int) {
	g.writer.Start()
	g.writer.StartPruneLoop(context.Background(), retentionDays)
}

// Stop 关闭审计队列并等待排空；ctx 到期未排空时返回 ctx 错误。
func (g *Gateway) Stop(ctx context.Context) error {
	if g.writer == nil {
		return nil
	}
	return g.writer.Stop(ctx)
}

// ReloadRegistry 同步重载注册表；管理面写操作后调用，失败回传给调用方。
func (g *Gateway) ReloadRegistry(ctx context.Context) error {
	if err := g.registry.Reload(ctx, g.store); err != nil {
		return fmt.Errorf("reload agent registry: %w", err)
	}
	return nil
}

// Register 在 mux 上注册卡片端点与 JSON-RPC 转发端点。
func (g *Gateway) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /a2a/{name}/.well-known/agent-card.json", g.handleAgentCard)
	mux.HandleFunc("GET /a2a/{name}/.well-known/agent.json", g.handleAgentCard)
	mux.HandleFunc("POST /a2a/{name}", g.handleAgentRPC)
}

// handleAgentCard 从路径取 Agent 名并交给 serveCard。
func (g *Gateway) handleAgentCard(w http.ResponseWriter, r *http.Request) {
	g.serveCard(w, r, r.PathValue("name"))
}

// serveCard 鉴权后返回改写后的 Agent 卡片：接口指向网关、认证换成网关密钥。
func (g *Gateway) serveCard(w http.ResponseWriter, r *http.Request, name string) {
	agent, _, ok := g.authorize(w, r, name)
	if !ok {
		return
	}
	card, err := RewriteCard(json.RawMessage(agent.CardJSON), BaseURL(r), agent.Name, agent.Description, agent.ProtocolVersion)
	if err != nil {
		slog.Error("改写 Agent 卡片失败", "agent", agent.Name, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(card)
}
