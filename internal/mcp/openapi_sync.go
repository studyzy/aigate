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
	"sort"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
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
	Created                 int
	Updated                 int
	Disabled                int
	Skipped                 int
	Errors                  []string
	SkippedOperationSummary []SkippedOperationSummary
}

// SkippedOperationSummary 是按固定英文原因聚合的解析期跳过摘要；
// Operations 只回操作标识，不回显 spec 内容或完整路径。
type SkippedOperationSummary struct {
	Reason     string   `json:"reason"`
	Count      int      `json:"count"`
	Operations []string `json:"operations"`
}

// ParseManifest 解析磁盘清单（YAML 或 JSON 同构）；管理面请求体的等价 JSON
// 也复用同一结构，sources 是清单条目数组而非 spec 正文。
// sources 必须显式存在且为数组：缺失/null/类型错误一律报错，避免畸形清单被当成
// 「有意识清空」而触发启动期停用与授权清理；显式 [] 才是清空清单。
// 顶层数组没有 sources 键，按类型错误拒绝；JSON 分支只处理对象形态。
func ParseManifest(data []byte) ([]ManifestSource, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("manifest is empty")
	}
	var doc struct {
		Sources *[]ManifestSource `json:"sources" yaml:"sources"`
	}
	if trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &doc); err != nil {
			return nil, fmt.Errorf("decode json manifest: %w", err)
		}
	} else if err := yaml.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("decode yaml manifest: %w", err)
	}
	if doc.Sources == nil {
		return nil, errors.New("manifest sources are required")
	}
	return *doc.Sources, nil
}

// SpecSkippedOperationSummary 把一份 spec 的跳过清单按原因聚合，供管理面预览复用。
func SpecSkippedOperationSummary(spec *OpenAPISpec) []SkippedOperationSummary {
	return summarizeSkippedOperations([]*OpenAPISpec{spec})
}

// summarizeSkippedOperations 汇总本轮成功解析的 spec 的跳过清单；原因与标识都排序，
// 同一原因下的标识去重，故 Count 与 Operations 长度一致。
func summarizeSkippedOperations(specs []*OpenAPISpec) []SkippedOperationSummary {
	grouped := make(map[string]map[string]bool)
	for _, spec := range specs {
		if spec == nil {
			continue
		}
		for _, item := range spec.Skipped {
			if grouped[item.Reason] == nil {
				grouped[item.Reason] = make(map[string]bool)
			}
			grouped[item.Reason][item.ID] = true
		}
	}
	reasons := make([]string, 0, len(grouped))
	for reason := range grouped {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	out := make([]SkippedOperationSummary, 0, len(reasons))
	for _, reason := range reasons {
		ids := make([]string, 0, len(grouped[reason]))
		for id := range grouped[reason] {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		out = append(out, SkippedOperationSummary{Reason: reason, Count: len(ids), Operations: ids})
	}
	return out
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
	if ctx == nil {
		ctx = context.Background()
	}
	if actor == "" {
		actor = syncStartupActor
	}
	// 启动首次同步 fail-closed：停机期间 spec 内容可能已变化且无旧快照可比对，
	// 单事务删除所有 manifest 行的授权（覆盖跳过与消失条目）；标记只在成功时消耗。
	if err := g.revokeStartupGrants(ctx, actor); err != nil {
		return out, err
	}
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
	// 阶段二（顺序落库、审计、停用与注册表重载）按网关串行化：
	// admin import 与启动同步并发时的两轮 GetMCPServerByName→Upsert 否则可能
	// 撞唯一键、快照与审计口径分叉；阶段一的抓取/解析仍然并发。
	g.syncMu.Lock()
	defer g.syncMu.Unlock()

	present := make(map[string]bool, len(sources))
	seen := make(map[string]bool, len(sources))
	parsedSpecs := make([]*OpenAPISpec, 0, len(sources))
	var fatalErr error
	for i := range sources {
		item := sources[i]
		// present 按清单声明的 name 收录（含跳过/非法 name 条目）：单条失败时
		// 不据此停用已有 manifest 行。这是刻意的保守语义——启动期已由
		// revokeStartupGrants 全量撤销授权兜底，坏条目不应误伤存量行的启用状态。
		present[item.Name] = true
		p := prepared[i]
		if p.err != nil {
			skipManifestSource(&out, item.Name, p.reason)
			logger.Warn("清单来源跳过", "name", item.Name, "reason", p.reason,
				"error_kind", syncErrorKind(p.err))
			continue
		}
		// 成功解析的 spec 才贡献结构化跳过摘要，失败条目仍只走固定英文错误。
		parsedSpecs = append(parsedSpecs, p.spec)
		// name 已由 prepareManifestSource 用 validateMCPPrefix 校验，重复条目才可安全结构化回显。
		if seen[item.Name] {
			skipManifestSource(&out, item.Name, "duplicate_name")
			continue
		}
		seen[item.Name] = true
		row := model.ManifestMCPServer{
			Name: item.Name, SpecPath: item.SpecPath, BaseURL: item.BaseURL,
			AuthMode: item.AuthMode, CredentialID: item.CredentialID, Enabled: item.Enabled,
		}
		if reason, err := g.syncManifestEntry(budgetCtx, row, p.spec, actor, &out); err != nil {
			if reason == "store" {
				fatalErr = fmt.Errorf("sync manifest source %q: %w", item.Name, err)
				break
			}
			skipManifestSource(&out, item.Name, reason)
			logger.Warn("清单来源跳过", "name", item.Name, "reason", reason, "error_kind", reason)
		}
	}

	if fatalErr == nil {
		if err := g.disableMissingManifest(budgetCtx, present, actor, &out); err != nil {
			fatalErr = fmt.Errorf("disable missing manifest servers: %w", err)
		}
	}
	out.SkippedOperationSummary = summarizeSkippedOperations(parsedSpecs)
	// 注册表重载用独立有界 ctx：budgetCtx 的全局预算可能已被阶段一抓取与
	// 顺序落库耗尽，复用会让重载必然超时并伪装成系统性失败。
	reloadCtx, reloadCancel := context.WithTimeout(ctx, syncGlobalBudget)
	defer reloadCancel()
	if err := g.ReloadRegistry(reloadCtx); err != nil {
		if fatalErr == nil {
			fatalErr = fmt.Errorf("reload mcp registry after manifest sync: %w", err)
		} else {
			// 已有系统性 error 时仍明确记录重载失败，避免日志只显示前半段原因。
			logger.Warn("清单同步后注册表重载失败（已有系统性错误）", "error", err, "fatal_error", fatalErr)
		}
	}
	g.InvalidateCatalog()
	return out, fatalErr
}

// revokeStartupGrants 在进程内第一次以启动 actor 同步时，单事务删除所有
// source=manifest 行的密钥授权；失败不消耗标记且不吞错。
func (g *Gateway) revokeStartupGrants(ctx context.Context, actor string) error {
	if actor != syncStartupActor {
		return nil
	}
	g.startupSyncMu.Lock()
	defer g.startupSyncMu.Unlock()
	if g.startupSyncDone {
		return nil
	}
	if _, err := g.store.RevokeManifestServerGrants(ctx); err != nil {
		return fmt.Errorf("revoke stale manifest key grants: %w", err)
	}
	g.startupSyncDone = true
	return nil
}

// prepareManifestSource 校验清单 name、读取并解析 spec；只有固定英文错误外传，
// 文件/URL 内容与完整路径不进错误文案。
func prepareManifestSource(ctx context.Context, source *SpecSource, item ManifestSource) syncPrepared {
	if err := model.ValidateMCPPrefix(item.Name); err != nil {
		return syncPrepared{reason: "invalid_name", err: err}
	}
	// 内置哨兵路径仅保留给内置记录；清单条目一律拒绝，不解析注入的内置字节。
	if model.IsBuiltinMCPSpecPath(item.SpecPath) {
		return syncPrepared{reason: "spec_invalid", err: errSpecSourceInvalid}
	}
	sourceCtx, cancel := context.WithTimeout(ctx, syncSourceTimeout)
	defer cancel()
	spec, err := ReadAndParseSpec(sourceCtx, source, item.SpecPath)
	if err != nil {
		// 来源侧错误（读取/校验/超限）与解析侧错误分别归类，固定英文文案不变。
		reason := "spec_invalid"
		if errors.Is(err, errSpecSourceInvalid) || errors.Is(err, errSpecSourceUnavailable) ||
			errors.Is(err, errSpecTooLarge) {
			reason = "spec_unavailable"
		}
		return syncPrepared{reason: reason, err: err}
	}
	return syncPrepared{spec: spec}
}

// syncManifestEntry 落库一条来源并装入 spec 快照；返回失败原因供结构化报错。
func (g *Gateway) syncManifestEntry(ctx context.Context, row model.ManifestMCPServer, spec *OpenAPISpec, actor string, out *SyncResult) (string, error) {
	existing, err := g.store.GetMCPServerByName(ctx, row.Name)
	if err != nil && !model.IsNotFound(err) {
		return "store", fmt.Errorf("read manifest mcp server: %w", err)
	}
	var audit *model.AdminAuditLog
	if existing != nil {
		if existing.Source != "manifest" {
			return "conflict", model.ErrManifestNameConflict
		}
		// 进程内 resync 以 spec hash 变化为主判定；spec_path 会持久化故也触发重新绑定。
		// base_url 永不更新（字段级边界），漂移不构成变化，否则每次 resync 都会误删授权。
		// 进程内无快照（未配启动清单、重启后仅用 admin import）时无法比对内容，
		// 一律按重新绑定处理，避免旧授权行随新 spec 静默扩大组边界或 operation 集合。
		previous := g.SpecSnapshot(existing.ID)
		row.RebindGrants = existing.SpecPath != row.SpecPath ||
			previous == nil || previous.Hash != spec.Hash
		changes := manifestUpdateChanges(existing, &row)
		if row.RebindGrants {
			changes = append(changes, syncAuditChange{Field: "key_grants", Before: "granted", After: "revoked"})
		}
		if len(changes) > 0 {
			audit, err = buildSyncAudit(actor, syncAuditUpdate, changes)
			if err != nil {
				return "store", fmt.Errorf("build sync audit: %w", err)
			}
		}
	} else {
		audit, err = buildSyncAudit(actor, syncAuditCreate, manifestCreateChanges(&row))
		if err != nil {
			return "store", fmt.Errorf("build sync audit: %w", err)
		}
	}
	row.Audit = audit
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
	// 计数只在「行 + 审计」同事务成功之后递增。
	if created {
		out.Created++
	} else if audit != nil {
		out.Updated++
	}
	return "", nil
}

// manifestCreateChanges 描述首次创建的可配置字段（审计模板在落库事务内补资源身份）。
func manifestCreateChanges(row *model.ManifestMCPServer) []syncAuditChange {
	return []syncAuditChange{
		{Field: "name", After: row.Name},
		{Field: "spec_path", After: row.SpecPath},
		{Field: "base_url", After: row.BaseURL},
		{Field: "auth_mode", After: row.AuthMode},
		{Field: "credential_id", After: row.CredentialID},
		{Field: "source", After: "manifest"},
		{Field: "enabled", After: row.Enabled},
	}
}

// manifestUpdateChanges 只描述本轮实际变化的描述性字段与停用。
func manifestUpdateChanges(existing *model.MCPServer, row *model.ManifestMCPServer) []syncAuditChange {
	changes := make([]syncAuditChange, 0, 2)
	if existing.SpecPath != row.SpecPath {
		changes = append(changes, syncAuditChange{Field: "spec_path", Before: existing.SpecPath, After: row.SpecPath})
	}
	if !row.Enabled && existing.Enabled {
		changes = append(changes, syncAuditChange{Field: "enabled", Before: true, After: false})
	}
	return changes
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
	audits := make([]model.AdminAuditLog, 0, len(affected))
	for i := range affected {
		log, err := buildSyncAudit(actor, syncAuditUpdate, []syncAuditChange{
			{Field: "enabled", Before: true, After: false},
		})
		if err != nil {
			return fmt.Errorf("build disable audit: %w", err)
		}
		log.ResourceID = affected[i].ID
		log.ResourceName = affected[i].Name
		audits = append(audits, *log)
	}
	count, err := g.store.DisableMissingManifestServersWithAudit(ctx, names, audits)
	if err != nil {
		return err
	}
	out.Disabled = int(count)
	return nil
}

// buildSyncAudit 组装一条字段级配置审计模板；spec_path / base_url 按敏感字段表整体置掩码。
// 模板由落库事务写入，保证审计失败时行变更一并回滚。
// 序列化失败不降级为空数组，而是返回 error 由调用方作为系统性失败处理，绝不吞错。
func buildSyncAudit(actor, action string, changes []syncAuditChange) (*model.AdminAuditLog, error) {
	clean := make([]syncAuditChange, 0, len(changes))
	for _, c := range changes {
		c.Before, c.After = syncAuditValue(c.Field, c.Before), syncAuditValue(c.Field, c.After)
		clean = append(clean, c)
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return nil, fmt.Errorf("marshal sync audit changes: %w", err)
	}
	return &model.AdminAuditLog{
		ActorUsername: actor,
		Action:        action,
		ResourceType:  syncAuditResource,
		ChangesJSON:   string(raw),
		Method:        syncAuditMethod,
		Path:          syncAuditPath,
		StatusCode:    200,
	}, nil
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
