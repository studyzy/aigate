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

// 清单同步核心：按 name 幂等 upsert、字段级边界、消失条目停用与配置审计。
// 同步不创建密钥级授权；spec 内容/位置变化时删除旧授权行，避免授权静默扩大。

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"aigate/internal/model"
)

const (
	// 同步并发预算：并发只用于抓取与解析，落库与审计顺序执行。
	syncConcurrency = 4
	// 单来源有界超时与整次同步的全局预算。
	syncSourceTimeout = 15 * time.Second
	syncGlobalBudget  = 60 * time.Second
	// 启动同步的审计 actor 与资源类型。
	syncStartupActor   = "system/startup"
	syncAuditResource  = "mcp_server"
	syncAuditCreate    = "create"
	syncAuditUpdate    = "update"
	syncAuditMethod    = "SYSTEM"
	syncAuditPath      = "/mcp/manifest-sync"
	syncAuditSensitive = "***"
)

// ManifestSource 是清单里的一条服务器声明；磁盘 YAML/JSON 与管理面 JSON 同构。
type ManifestSource struct {
	Name         string `json:"name" yaml:"name"`
	SpecPath     string `json:"spec_path" yaml:"spec_path"`
	BaseURL      string `json:"base_url" yaml:"base_url"`
	AuthMode     string `json:"auth_mode" yaml:"auth_mode"`
	CredentialID uint   `json:"credential_id" yaml:"credential_id"`
	Enabled      bool   `json:"enabled" yaml:"enabled"`
}

// SyncResult 是一次同步的结果；单条失败只进 Errors/Skipped，不阻断启动。
type SyncResult struct {
	Created  int
	Updated  int
	Disabled int
	Skipped  int
	Errors   []string
}

// ParseManifest 解析磁盘清单（YAML 或 JSON 同构）；管理面请求体的等价 JSON
// 也复用同一结构，sources 是清单条目数组而非 spec 正文。
func ParseManifest(data []byte) ([]ManifestSource, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("manifest is empty")
	}
	var doc struct {
		Sources []ManifestSource `json:"sources" yaml:"sources"`
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &doc); err != nil {
			return nil, fmt.Errorf("decode json manifest: %w", err)
		}
	} else if err := yaml.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("decode yaml manifest: %w", err)
	}
	return doc.Sources, nil
}

// syncAuditChange 是配置审计的一条字段级差异；敏感来源字段整体置掩码。
type syncAuditChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// syncPrepared 是并发阶段单条来源的抓取/解析结果。
type syncPrepared struct {
	spec   *OpenAPISpec
	reason string
	err    error
}

// SyncManifest 把清单幂等收敛到 mcp_servers，成功后刷新注册表与目录缓存。
// 并发用于「单来源抓取 + 解析」（并发上限、单来源超时、全局预算）；
// 写库、授权清理、审计与停用顺序执行，避免 SQLite 写竞争与审计乱序。
func (g *Gateway) SyncManifest(ctx context.Context, sources []ManifestSource, actor string) (SyncResult, error) {
	var out SyncResult
	if g == nil || g.store == nil {
		return out, errors.New("mcp gateway store is unavailable")
	}
	if actor == "" {
		actor = syncStartupActor
	}
	// 启动首次同步 fail-closed：停机期间 spec 内容可能已变化且无旧快照可比对，
	// 因此对所有清单行删旧授权行；进程内后续 resync 仍按 spec hash 变化判定。
	startupRebind := g.claimStartupSync(actor)
	budgetCtx, cancel := context.WithTimeout(ctx, syncGlobalBudget)
	defer cancel()

	prepared := make([]syncPrepared, len(sources))
	sem := make(chan struct{}, syncConcurrency)
	var wg sync.WaitGroup
	for i := range sources {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-budgetCtx.Done():
				prepared[i] = syncPrepared{reason: "spec_unavailable", err: budgetCtx.Err()}
				return
			}
			defer func() { <-sem }()
			prepared[i] = prepareManifestSource(budgetCtx, g.SpecSource(), sources[i])
		}(i)
	}
	wg.Wait()

	present := make(map[string]bool, len(sources))
	seen := make(map[string]bool, len(sources))
	for i := range sources {
		item := sources[i]
		present[item.Name] = true
		if seen[item.Name] {
			skipManifestSource(&out, item.Name, "duplicate_name")
			continue
		}
		seen[item.Name] = true
		p := prepared[i]
		if p.err != nil {
			skipManifestSource(&out, item.Name, p.reason)
			slog.Warn("清单来源跳过", "name", item.Name, "reason", p.reason,
				"error_kind", syncErrorKind(p.err))
			continue
		}
		row := model.ManifestMCPServer{
			Name: item.Name, SpecPath: item.SpecPath, BaseURL: item.BaseURL,
			AuthMode: item.AuthMode, CredentialID: item.CredentialID, Enabled: item.Enabled,
		}
		if reason, err := g.syncManifestEntry(budgetCtx, row, p.spec, actor, startupRebind, &out); err != nil {
			skipManifestSource(&out, item.Name, reason)
			slog.Warn("清单来源跳过", "name", item.Name, "reason", reason, "error_kind", reason)
		}
	}

	if err := g.disableMissingManifest(budgetCtx, present, actor, &out); err != nil {
		return out, fmt.Errorf("disable missing manifest servers: %w", err)
	}
	if err := g.ReloadRegistry(budgetCtx); err != nil {
		return out, fmt.Errorf("reload mcp registry after manifest sync: %w", err)
	}
	g.InvalidateCatalog()
	return out, nil
}

// claimStartupSync 只在进程内第一次以启动 actor 同步时返回 true。
func (g *Gateway) claimStartupSync(actor string) bool {
	if actor != syncStartupActor {
		return false
	}
	g.startupSyncMu.Lock()
	defer g.startupSyncMu.Unlock()
	if g.startupSyncDone {
		return false
	}
	g.startupSyncDone = true
	return true
}

// prepareManifestSource 校验清单 name、读取并解析 spec；只有固定英文错误外传，
// 文件/URL 内容与完整路径不进错误文案。
func prepareManifestSource(ctx context.Context, source *SpecSource, item ManifestSource) syncPrepared {
	if err := model.ValidateMCPPrefix(item.Name); err != nil {
		return syncPrepared{reason: "invalid_name", err: err}
	}
	sourceCtx, cancel := context.WithTimeout(ctx, syncSourceTimeout)
	defer cancel()
	if source == nil {
		source = &SpecSource{}
	}
	data, isYAML, err := source.ReadSpec(sourceCtx, item.SpecPath)
	if err != nil {
		return syncPrepared{reason: "spec_unavailable", err: err}
	}
	spec, err := ParseOpenAPISpec(data, isYAML)
	if err != nil {
		return syncPrepared{reason: "spec_invalid", err: err}
	}
	return syncPrepared{spec: spec}
}

// syncManifestEntry 落库一条来源并装入 spec 快照；返回失败原因供结构化报错。
func (g *Gateway) syncManifestEntry(ctx context.Context, row model.ManifestMCPServer, spec *OpenAPISpec, actor string, startupRebind bool, out *SyncResult) (string, error) {
	existing, err := g.store.GetMCPServerByName(ctx, row.Name)
	if err != nil && !model.IsNotFound(err) {
		return "store", fmt.Errorf("read manifest mcp server: %w", err)
	}
	row.RebindGrants = startupRebind
	if existing != nil {
		if existing.Source != "manifest" {
			return "conflict", model.ErrManifestNameConflict
		}
		// spec 内容（含分组边界）、spec_path 或 base_url 变化时旧授权行不得沿用。
		previous := g.SpecSnapshot(existing.ID)
		row.RebindGrants = row.RebindGrants || existing.SpecPath != row.SpecPath ||
			existing.BaseURL != row.BaseURL ||
			(previous != nil && previous.Hash != spec.Hash)
	}
	created, err := g.store.UpsertManifestMCPServer(ctx, row)
	if err != nil {
		if errors.Is(err, model.ErrManifestNameConflict) {
			return "conflict", err
		}
		return "store", fmt.Errorf("upsert manifest mcp server: %w", err)
	}
	srv, err := g.store.GetMCPServerByName(ctx, row.Name)
	if err != nil {
		return "store", fmt.Errorf("read synced mcp server: %w", err)
	}
	g.SetSpecSnapshot(srv.ID, spec)
	if created {
		out.Created++
		if err := g.writeSyncAudit(ctx, actor, syncAuditCreate, srv, []syncAuditChange{
			{Field: "name", After: srv.Name},
			{Field: "spec_path", After: srv.SpecPath},
			{Field: "base_url", After: srv.BaseURL},
			{Field: "auth_mode", After: srv.AuthMode},
			{Field: "credential_id", After: srv.CredentialID},
			{Field: "source", After: srv.Source},
			{Field: "enabled", After: srv.Enabled},
		}); err != nil {
			return "store", err
		}
		return "", nil
	}
	// 后续同步只更新描述性字段（spec_path）与 enabled=false；其余字段与授权保持只读。
	changes := make([]syncAuditChange, 0, 2)
	if existing != nil && existing.SpecPath != srv.SpecPath {
		changes = append(changes, syncAuditChange{Field: "spec_path", Before: existing.SpecPath, After: srv.SpecPath})
	}
	if existing != nil && existing.Enabled != srv.Enabled {
		changes = append(changes, syncAuditChange{Field: "enabled", Before: existing.Enabled, After: srv.Enabled})
	}
	if len(changes) > 0 {
		out.Updated++
		if err := g.writeSyncAudit(ctx, actor, syncAuditUpdate, srv, changes); err != nil {
			return "store", err
		}
	}
	return "", nil
}

// disableMissingManifest 只停用 source=manifest 的消失条目，不删除、不重新启用。
func (g *Gateway) disableMissingManifest(ctx context.Context, present map[string]bool, actor string, out *SyncResult) error {
	rows, err := g.store.ListMCPServers(ctx, false)
	if err != nil {
		return fmt.Errorf("list mcp servers: %w", err)
	}
	names := make([]string, 0, len(present))
	for name := range present {
		names = append(names, name)
	}
	affected := make([]model.MCPServer, 0)
	for i := range rows {
		if rows[i].Source == "manifest" && rows[i].Enabled && !present[rows[i].Name] {
			affected = append(affected, rows[i])
		}
	}
	count, err := g.store.DisableMissingManifestServers(ctx, names)
	if err != nil {
		return err
	}
	out.Disabled = int(count)
	for i := range affected {
		if err := g.writeSyncAudit(ctx, actor, syncAuditUpdate, &affected[i], []syncAuditChange{
			{Field: "enabled", Before: true, After: false},
		}); err != nil {
			return err
		}
	}
	return nil
}

// writeSyncAudit 写一条字段级配置审计；spec_path / base_url 按敏感字段表整体置掩码。
func (g *Gateway) writeSyncAudit(ctx context.Context, actor, action string, srv *model.MCPServer, changes []syncAuditChange) error {
	clean := make([]syncAuditChange, 0, len(changes))
	for _, c := range changes {
		c.Before, c.After = syncAuditValue(c.Field, c.Before), syncAuditValue(c.Field, c.After)
		clean = append(clean, c)
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return fmt.Errorf("marshal manifest audit changes: %w", err)
	}
	return g.store.CreateAdminAuditLog(ctx, &model.AdminAuditLog{
		ActorUsername: actor,
		Action:        action,
		ResourceType:  syncAuditResource,
		ResourceID:    srv.ID,
		ResourceName:  srv.Name,
		ChangesJSON:   string(raw),
		Method:        syncAuditMethod,
		Path:          syncAuditPath,
		StatusCode:    200,
	})
}

// syncAuditValue 是同步侧敏感字段表：来源与目标地址不落 query / 凭据 / 完整路径。
func syncAuditValue(field string, value any) any {
	if value == nil {
		return nil
	}
	if field == "spec_path" || field == "base_url" {
		return syncAuditSensitive
	}
	return value
}

// skipManifestSource 记录固定英文文案与结构化字段，不回显文件内容或完整路径。
func skipManifestSource(out *SyncResult, name, reason string) {
	out.Skipped++
	var message string
	switch reason {
	case "invalid_name":
		message = "invalid name"
	case "spec_unavailable":
		message = "openapi spec is unavailable"
	case "spec_invalid":
		message = "openapi spec is invalid"
	case "conflict":
		message = "name is owned by a manual server"
	case "duplicate_name":
		message = "duplicate manifest name"
	default:
		message = "server registration failed"
	}
	out.Errors = append(out.Errors, fmt.Sprintf("manifest source %q: %s", name, message))
}

// syncErrorKind 把底层解析/读取错误折叠成封闭结构化分类，绝不把错误链原文写进日志。
func syncErrorKind(err error) string {
	switch {
	case errors.Is(err, errSpecSourceInvalid):
		return "source_invalid"
	case errors.Is(err, errSpecSourceUnavailable):
		return "source_unavailable"
	case errors.Is(err, errSpecTooLarge), errors.Is(err, errSpecLimit):
		return "spec_limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "spec_invalid"
	}
}
