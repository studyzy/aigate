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

// MCP 网关数据层：三张表（服务器、密钥级授权、工具调用审计）与对应 Store 方法。

package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 当前支持这三种鉴权模式；其余模式（passthrough / oauth2_*）由后续里程碑接入。
const (
	mcpAuthModeNone       = "none"
	mcpAuthModeCredential = "credential"
	mcpAuthModeBearer     = "bearer"
)

// MCP 上游传输类型白名单；openapi 型由本地 spec 生成目录，不连接 MCP 上游。
const (
	mcpTransportHTTP    = "http"
	mcpTransportSSE     = "sse"
	mcpTransportOpenAPI = "openapi"
)

// 内置 MCP 服务器的固定身份：source=builtin 的行由进程内置的 OpenAPI spec 生成目录，
// 名称与 spec 路径属于只读身份，不随管理面输入变化。
const (
	MCPSourceBuiltin       = "builtin"
	BuiltinMCPServerName   = "aigate"
	BuiltinOpenAPISpecPath = "builtin:aigate-openapi"
)

// 服务器记录来源：manual 由管理面/WebUI 创建，manifest 由清单同步创建；服务端赋值、只读。
const (
	mcpSourceManual   = "manual"
	mcpSourceManifest = "manifest"
)

// IsBuiltinMCPSpecPath 判断 spec 路径是否为内置 spec（builtin: 前缀）；该前缀仅保留给内置记录。
func IsBuiltinMCPSpecPath(specPath string) bool {
	return strings.HasPrefix(specPath, "builtin:")
}

// mcpPrefixRE 是工具名前缀的合法字符集：不允许 -，它是工具名分隔符。
var mcpPrefixRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.]{0,63}$`)

// ErrManifestNameConflict 表示清单条目与 source=manual 的行同名，绝不可复用其 ID。
var ErrManifestNameConflict = errors.New("mcp server name is owned by a manual record")

// mcpReservedPrefixes 是 /mcp/{name} 下被更具体静态路由占用的名字。
var mcpReservedPrefixes = map[string]bool{
	"enabled":  true,
	"sse":      true,
	"toolsets": true,
}

// MCPServer 是一台上游 MCP 服务器配置。
//
// Prefix 是工具名前缀，写入时由 Alias（空则 Name）计算并落库，唯一索引落在这一列。
// 不在 Alias 上做唯一索引：MySQL/SQLite 都会把空串当值，两台不填 alias 的服务器会插不进去；
// 而 Alias 与别的行的 Name 相同时该索引也不报错，前缀却会真冲突。
type MCPServer struct {
	ID                 uint           `gorm:"primaryKey"`
	Name               string         `gorm:"size:128;not null;default:'';uniqueIndex:uk_mcp_servers_name,priority:1"`
	Alias              string         `gorm:"size:128;not null;default:''"` // 可选展示名；空则用 Name
	Prefix             string         `gorm:"size:128;not null;default:'';uniqueIndex:uk_mcp_servers_prefix,priority:1"`
	Description        string         `gorm:"size:1024;not null;default:''"`
	Transport          string         `gorm:"size:16;not null;default:'http'"`   // http | sse | openapi
	SpecPath           string         `gorm:"size:512;not null;default:''"`      // OpenAPI 文档位置：本地绝对路径或 http(s):// URL
	BaseURL            string         `gorm:"size:512;not null;default:''"`      // 调用目标基址；openapi 型必填（内置记录除外）
	Source             string         `gorm:"size:16;not null;default:'manual'"` // manual | manifest | builtin；服务端赋值、只读
	URL                string         `gorm:"size:512;not null;default:''"`
	AuthMode           string         `gorm:"size:32;not null;default:'none'"` // none | credential | bearer | passthrough | oauth2_m2m | oauth2_user
	CredentialID       uint           `gorm:"not null;default:0;index"`
	CustomHeaders      string         `gorm:"type:text;not null"` // JSON 对象；不含密钥
	ToolAllowlist      string         `gorm:"type:text;not null"` // JSON 数组；空 = 不启用白名单
	ToolDenylist       string         `gorm:"type:text;not null"` // JSON 数组；优先于白名单
	TimeoutSeconds     int            `gorm:"not null;default:60"`
	Enabled            bool           `gorm:"not null;default:true"`
	LastProbeAt        *time.Time     `gorm:"column:last_probe_at"` // 最近一次探测完成时间（UTC）；NULL 表示从未探测
	LastProbeOK        bool           `gorm:"column:last_probe_ok;not null;default:false"`
	LastProbeLatencyMS int64          `gorm:"column:last_probe_latency_ms;not null;default:0"`
	LastProbeToolCount int            `gorm:"column:last_probe_tool_count;not null;default:0"`
	LastProbeErrorKind string         `gorm:"column:last_probe_error_kind;size:32;not null;default:''"`
	DeletedAt          gorm.DeletedAt `gorm:"not null;default:'1970-01-01 00:00:00';zerovalue:1970-01-01 00:00:00;uniqueIndex:uk_mcp_servers_name,priority:2;uniqueIndex:uk_mcp_servers_prefix,priority:2"`
	CreatedAt          time.Time      `gorm:"not null"`
	UpdatedAt          time.Time      `gorm:"not null"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (MCPServer) TableName() string { return "mcp_servers" }

// APIKeyMCPServer 是一条密钥级服务器授权。
type APIKeyMCPServer struct {
	ID           uint           `gorm:"primaryKey"`
	APIKeyID     uint           `gorm:"not null;uniqueIndex:uk_api_key_mcp_server,priority:1"`
	MCPServerID  uint           `gorm:"not null;uniqueIndex:uk_api_key_mcp_server,priority:2;index:idx_api_key_mcp_servers_mcp_server_id"`
	AllowedTools string         `gorm:"type:text;not null"` // JSON 数组；空 = 该服务器全部工具（仍受服务器级白黑名单约束）
	DeletedAt    gorm.DeletedAt `gorm:"not null;default:'1970-01-01 00:00:00';zerovalue:1970-01-01 00:00:00;uniqueIndex:uk_api_key_mcp_server,priority:3"`
	CreatedAt    time.Time      `gorm:"not null"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (APIKeyMCPServer) TableName() string { return "api_key_mcp_servers" }

// MCPToolCall 是一条 append-only 的工具调用审计行。
// 禁止加 gorm.DeletedAt：保留期清理循环依赖物理删（软删会让清理永远扫不到旧行）。
type MCPToolCall struct {
	ID                 uint      `gorm:"primaryKey"`
	RequestID          string    `gorm:"size:64;not null;default:'';index"` // 复用 X-AIGate-Request-Id
	SessionID          string    `gorm:"size:128;not null;default:''"`      // MCP 会话 id
	APIKeyID           uint      `gorm:"not null;default:0;index"`
	UserID             uint      `gorm:"not null;default:0;index"`
	GroupID            uint      `gorm:"not null;default:0;index"`
	MCPServerID        uint      `gorm:"not null;default:0;index;index:idx_mcp_tool_calls_mcp_server_created_at,priority:1"`
	MCPServerName      string    `gorm:"size:128;not null;default:''"`
	ToolName           string    `gorm:"size:191;not null;default:''"` // 上游原始名
	NamespacedToolName string    `gorm:"size:255;not null;default:''"` // {prefix}-{tool}
	ArgumentsBytes     int       `gorm:"not null;default:0"`
	ResultBytes        int       `gorm:"not null;default:0"`
	IsError            bool      `gorm:"not null;default:false"`
	ErrorKind          string    `gorm:"size:32;not null;default:''"` // 封闭枚举，见设计文档 §8.10
	LatencyMS          int       `gorm:"not null;default:0"`
	CostNanos          int64     `gorm:"not null;default:0"` // M2
	CreatedAt          time.Time `gorm:"not null;index;index:idx_mcp_tool_calls_mcp_server_created_at,priority:2"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (MCPToolCall) TableName() string { return "mcp_tool_calls" }

// effectivePrefix 返回工具名前缀：Alias 非空取 Alias，否则取 Name。
func effectivePrefix(alias, name string) string {
	if alias != "" {
		return alias
	}
	return name
}

// validateMCPServer 校验前缀、鉴权模式、传输枚举、OpenAPI 字段与自定义头；失败返回 ValidationError（映射 400）。
func validateMCPServer(srv *MCPServer) error {
	if strings.TrimSpace(srv.Name) == "" {
		return invalidInput("mcp server name is required")
	}
	if err := validateMCPPrefix(srv.Name); err != nil {
		return err
	}
	if srv.Alias != "" {
		if err := validateMCPPrefix(srv.Alias); err != nil {
			return err
		}
	}
	// auth_mode / transport 是封闭枚举：非法值不能静默按 none/http 处理。
	if srv.AuthMode == "" {
		srv.AuthMode = mcpAuthModeNone
	}
	switch srv.AuthMode {
	case mcpAuthModeNone:
		if srv.CredentialID != 0 {
			return invalidInput("credential id must be 0 when auth mode is %q", srv.AuthMode)
		}
	case mcpAuthModeCredential, mcpAuthModeBearer:
		if srv.CredentialID == 0 {
			return invalidInput("credential id is required when auth mode is %s", srv.AuthMode)
		}
	default:
		return invalidInput("auth mode must be %q, %q or %q", mcpAuthModeNone, mcpAuthModeCredential, mcpAuthModeBearer)
	}
	if srv.Source == "" {
		srv.Source = mcpSourceManual
	}
	switch srv.Source {
	case mcpSourceManual, mcpSourceManifest, MCPSourceBuiltin:
	default:
		return invalidInput("source must be %q, %q or %q", mcpSourceManual, mcpSourceManifest, MCPSourceBuiltin)
	}
	if srv.Transport == "" {
		srv.Transport = mcpTransportHTTP
	}
	switch srv.Transport {
	case mcpTransportHTTP, mcpTransportSSE, mcpTransportOpenAPI:
	default:
		return invalidInput("transport must be %q, %q or %q", mcpTransportHTTP, mcpTransportSSE, mcpTransportOpenAPI)
	}
	// openapi 型由本地 spec 生成目录：spec_path 与 base_url 都是其必填输入。
	// 涉及进程配置的 spec root 与 SSRF 策略由注入的统一来源校验器负责，本层只查形式。
	if srv.Transport == mcpTransportOpenAPI {
		if strings.TrimSpace(srv.SpecPath) == "" {
			return invalidInput("spec path is required when transport is %q", mcpTransportOpenAPI)
		}
		// 内置记录的调用目标由进程内处理器提供，因此 base_url 豁免必填。
		if srv.Source != MCPSourceBuiltin && srv.BaseURL == "" {
			return invalidInput("base url is required when transport is %q", mcpTransportOpenAPI)
		}
	}
	if srv.Source == MCPSourceBuiltin {
		// 内置记录形状固定：任何连接/鉴权字段都不允许被改写。
		if srv.Transport != mcpTransportOpenAPI {
			return invalidInput("built-in mcp server transport must be %q", mcpTransportOpenAPI)
		}
		if srv.SpecPath != BuiltinOpenAPISpecPath {
			return invalidInput("built-in mcp server spec path must be %q", BuiltinOpenAPISpecPath)
		}
		if srv.BaseURL != "" {
			return invalidInput("built-in mcp server base url must be empty")
		}
		if srv.AuthMode != mcpAuthModeNone {
			return invalidInput("built-in mcp server auth mode must be %q", mcpAuthModeNone)
		}
		if srv.CredentialID != 0 {
			return invalidInput("built-in mcp server credential id must be 0")
		}
	} else if IsBuiltinMCPSpecPath(srv.SpecPath) {
		return invalidInput("spec path with %q prefix is reserved for built-in mcp servers", "builtin:")
	}
	if srv.BaseURL != "" {
		if !isValidMCPBaseURL(srv.BaseURL) {
			return invalidInput("base url must be an absolute http(s) url without userinfo, query, fragment or variables")
		}
	}
	if strings.TrimSpace(srv.CustomHeaders) != "" {
		// value 只允许字符串：注册表把该列解码成 map[string]string，
		// 非字符串值会让合法配置在加载时被整台跳过。null 同样不是对象。
		var headers map[string]any
		if err := json.Unmarshal([]byte(srv.CustomHeaders), &headers); err != nil || headers == nil {
			return invalidInput("custom headers must be a json object")
		}
		for key, value := range headers {
			lower := strings.ToLower(key)
			if lower == "authorization" || lower == "x-api-key" {
				return invalidInput("custom headers must not set credential header %q", key)
			}
			if _, ok := value.(string); !ok {
				return invalidInput("custom headers value for %q must be a string", key)
			}
		}
	}
	return nil
}

// isValidMCPBaseURL 校验调用基址：绝对 http(s)://，无 userinfo / query / fragment / 路径变量。
func isValidMCPBaseURL(raw string) bool {
	if strings.ContainsAny(raw, "{}") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" &&
		u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

// validateMCPPrefix 校验前缀正则与路由保留字。
func validateMCPPrefix(prefix string) error {
	if !mcpPrefixRE.MatchString(prefix) {
		return invalidInput("prefix must match ^[A-Za-z0-9][A-Za-z0-9_.]{0,63}$ (hyphen is the tool-name separator)")
	}
	if mcpReservedPrefixes[prefix] {
		return invalidInput("prefix %q is a reserved route word", prefix)
	}
	return nil
}

// ValidateMCPPrefix 供统一来源校验器复用清单 name 校验，与写入侧同一口径。
func ValidateMCPPrefix(prefix string) error { return validateMCPPrefix(prefix) }

// ManifestMCPServer 是清单同步写入一台服务器的输入；字段级写入边界由
// UpsertManifestMCPServer 执行：只有首次创建可写连接/凭据/授权相关字段。
// RebindGrants 表示 spec 内容、位置或分组边界已变化，需要删除旧密钥授权行。
// Audit 是本次变更的配置审计模板，与落库在同一事务写入，失败整体回滚。
type ManifestMCPServer struct {
	Name         string
	SpecPath     string
	BaseURL      string
	AuthMode     string
	CredentialID uint
	Enabled      bool
	RebindGrants bool
	Audit        *AdminAuditLog
}

// manifestAuditFor 复制审计模板并补齐资源身份；模板为空表示本轮不写审计。
func manifestAuditFor(template *AdminAuditLog, id uint, name string) *AdminAuditLog {
	if template == nil {
		return nil
	}
	log := *template
	log.ID = 0
	log.ResourceID = id
	log.ResourceName = name
	return &log
}

// createManifestSyncAudit 在清单同步事务内插入审计行；失败随事务回滚。
func createManifestSyncAudit(tx *gorm.DB, log *AdminAuditLog) error {
	if log == nil {
		return nil
	}
	insert := *log
	insert.ID = 0
	if insert.CreatedAt.IsZero() {
		insert.CreatedAt = time.Now().UTC()
	}
	if err := tx.Create(&insert).Error; err != nil {
		return fmt.Errorf("create manifest sync audit: %w", err)
	}
	return nil
}

// UpsertManifestMCPServer 按 name 幂等收敛一条清单记录，返回是否首次创建。
// 同名 manual 行返回 ErrManifestNameConflict；后续同步只可更新 spec_path 与
// enabled=false，绝不改写管理员自有字段、绝不自动重新启用、绝不创建密钥级授权。
func (s *Store) UpsertManifestMCPServer(ctx context.Context, row ManifestMCPServer) (bool, error) {
	created := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing MCPServer
		err := tx.Where("name = ?", row.Name).First(&existing).Error
		switch {
		case err == nil:
			if existing.Source != mcpSourceManifest {
				return ErrManifestNameConflict
			}
			audit := manifestAuditFor(row.Audit, existing.ID, existing.Name)
			fields := map[string]any{}
			if existing.SpecPath != row.SpecPath {
				fields["spec_path"] = row.SpecPath
			}
			if !row.Enabled && existing.Enabled {
				fields["enabled"] = false
			}
			// 复用 DeleteMCPServer / ReplaceKeyMCPServers 的授权删除事务口径：
			// spec 变化后旧授权行不自动沿用，且与本次 upsert 同一事务。
			if row.RebindGrants {
				if err := tx.Where("mcp_server_id = ?", existing.ID).Delete(&APIKeyMCPServer{}).Error; err != nil {
					return fmt.Errorf("clear key mcp server grants: %w", err)
				}
			}
			if len(fields) > 0 {
				if err := tx.Model(&MCPServer{}).Where("id = ?", existing.ID).Updates(fields).Error; err != nil {
					return fmt.Errorf("update manifest mcp server: %w", err)
				}
				// 连接字段变化时清空探测健康缓存，与 UpdateMCPServer 口径一致。
				if _, ok := fields["spec_path"]; ok {
					if err := tx.Model(&MCPServer{}).Where("id = ?", existing.ID).UpdateColumns(map[string]any{
						"last_probe_at":         nil,
						"last_probe_ok":         false,
						"last_probe_latency_ms": int64(0),
						"last_probe_tool_count": 0,
						"last_probe_error_kind": "",
					}).Error; err != nil {
						return fmt.Errorf("clear manifest mcp server probe: %w", err)
					}
				}
			}
			// 审计与行变更/授权删除同事务：审计写失败时一并回滚，下一轮同步可重做。
			// RebindGrants 可能只有授权删除而无描述性字段变化，也必须留下配置审计。
			if err := createManifestSyncAudit(tx, audit); err != nil {
				return err
			}
			return nil
		case errors.Is(err, gorm.ErrRecordNotFound):
			srv := &MCPServer{
				Name: row.Name, Transport: mcpTransportOpenAPI,
				SpecPath: row.SpecPath, BaseURL: row.BaseURL, Source: mcpSourceManifest,
				AuthMode: row.AuthMode, CredentialID: row.CredentialID,
				Enabled: row.Enabled, TimeoutSeconds: 60,
			}
			if err := validateMCPServer(srv); err != nil {
				return err
			}
			srv.Prefix = effectivePrefix(srv.Alias, srv.Name)
			if err := tx.Create(srv).Error; err != nil {
				return fmt.Errorf("create manifest mcp server: %w", err)
			}
			if err := createManifestSyncAudit(tx, manifestAuditFor(row.Audit, srv.ID, srv.Name)); err != nil {
				return err
			}
			created = true
			return nil
		default:
			return fmt.Errorf("get manifest mcp server: %w", err)
		}
	})
	return created, err
}

// RevokeManifestServerGrants 在启动首次同步时删除全部 source=manifest 服务器对应的
// 密钥授权行（不论该条目本轮是否成功或已消失），单事务关闭停机期间的 spec 变化窗口。
func (s *Store) RevokeManifestServerGrants(ctx context.Context) (int64, error) {
	count := int64(0)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []uint
		if err := tx.Model(&MCPServer{}).Where("source = ?", mcpSourceManifest).Pluck("id", &ids).Error; err != nil {
			return fmt.Errorf("list manifest mcp server ids: %w", err)
		}
		if len(ids) == 0 {
			return nil
		}
		res := tx.Where("mcp_server_id IN ?", ids).Delete(&APIKeyMCPServer{})
		if res.Error != nil {
			return fmt.Errorf("clear manifest key mcp server grants: %w", res.Error)
		}
		count = res.RowsAffected
		return nil
	})
	return count, err
}

// DisableMissingManifestServers 只停用 source=manifest 且不在 names 中的启用行，
// 不删除、不触碰 manual 行；返回实际停用行数。
func (s *Store) DisableMissingManifestServers(ctx context.Context, names []string) (int64, error) {
	return s.DisableMissingManifestServersWithAudit(ctx, names, nil)
}

// DisableMissingManifestServersWithAudit 与 DisableMissingManifestServers 相同，
// 但把停用与逐行配置审计放进同一事务；只为实际停用的行写审计。
func (s *Store) DisableMissingManifestServersWithAudit(ctx context.Context, names []string, audits []AdminAuditLog) (int64, error) {
	count := int64(0)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		base := func() *gorm.DB {
			q := tx.Model(&MCPServer{}).Where("source = ? AND enabled = ?", mcpSourceManifest, true)
			if len(names) > 0 {
				q = q.Where("name NOT IN ?", names)
			}
			return q
		}
		var ids []uint
		if err := base().Pluck("id", &ids).Error; err != nil {
			return fmt.Errorf("list manifest servers to disable: %w", err)
		}
		if len(ids) == 0 {
			return nil
		}
		res := base().UpdateColumns(map[string]any{
			"enabled":    false,
			"updated_at": time.Now().UTC(),
		})
		if res.Error != nil {
			return fmt.Errorf("disable missing manifest servers: %w", res.Error)
		}
		count = res.RowsAffected
		disabled := make(map[uint]bool, len(ids))
		for _, id := range ids {
			disabled[id] = true
		}
		for i := range audits {
			if !disabled[audits[i].ResourceID] {
				continue
			}
			if err := createManifestSyncAudit(tx, &audits[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// CreateMCPServer 创建服务器；Prefix 由 Alias（空则 Name）算出并落库。
func (s *Store) CreateMCPServer(ctx context.Context, srv *MCPServer) error {
	if err := validateMCPServer(srv); err != nil {
		return err
	}
	srv.Prefix = effectivePrefix(srv.Alias, srv.Name)
	if err := s.db.WithContext(ctx).Create(srv).Error; err != nil {
		return fmt.Errorf("create mcp server: %w", err)
	}
	return nil
}

// GetMCPServer 按 ID 读取服务器。
func (s *Store) GetMCPServer(ctx context.Context, id uint) (*MCPServer, error) {
	var srv MCPServer
	if err := s.db.WithContext(ctx).First(&srv, id).Error; err != nil {
		return nil, err
	}
	return &srv, nil
}

// GetMCPServerByName 按 Name 读取服务器。
func (s *Store) GetMCPServerByName(ctx context.Context, name string) (*MCPServer, error) {
	var srv MCPServer
	if err := s.db.WithContext(ctx).Where("name = ?", name).First(&srv).Error; err != nil {
		return nil, err
	}
	return &srv, nil
}

// ListMCPServers 列出服务器（按 ID 升序）；enabledOnly=true 时只返回启用的。
func (s *Store) ListMCPServers(ctx context.Context, enabledOnly bool) ([]MCPServer, error) {
	q := s.db.WithContext(ctx)
	if enabledOnly {
		q = q.Where("enabled = ?", true)
	}
	var rows []MCPServer
	if err := q.Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list mcp servers: %w", err)
	}
	return rows, nil
}

// UpdateMCPServer 按字段更新服务器并返回更新后的实体；改 Name/Alias 时同步重算 Prefix。
func (s *Store) UpdateMCPServer(ctx context.Context, id uint, fields map[string]any) (*MCPServer, error) {
	return s.updateMCPServer(ctx, s.db.WithContext(ctx), id, fields)
}

// UpdateMCPServerAndRebindGrants 在单事务内更新 MCP 服务器并删除其全部密钥授权行，
// 供 spec 内容/位置变化或进程内无旧快照的管理面 PUT 使用：更新失败不误删授权，
// 授权删除失败则更新一并回滚，绝不留下「新 spec + 旧授权」的静默扩大窗口。
func (s *Store) UpdateMCPServerAndRebindGrants(ctx context.Context, id uint, fields map[string]any) (*MCPServer, error) {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := s.updateMCPServer(ctx, tx, id, fields); err != nil {
			return err
		}
		if err := tx.Where("mcp_server_id = ?", id).Delete(&APIKeyMCPServer{}).Error; err != nil {
			return fmt.Errorf("clear key mcp server grants: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetMCPServer(ctx, id)
}

// updateMCPServer 是 UpdateMCPServer 与 UpdateMCPServerAndRebindGrants 的公共写入口径；
// db 可是普通会话或事务句柄，字段校验与探测缓存清空条件只有一份。
func (s *Store) updateMCPServer(ctx context.Context, db *gorm.DB, id uint, fields map[string]any) (*MCPServer, error) {
	existing, err := s.GetMCPServer(ctx, id)
	if err != nil {
		return nil, err
	}
	// 内置记录只允许改工具白黑名单与启停；身份/连接/鉴权字段一律只读。
	// 判定放在删除 source 键之前，避免 source=manual 之类的入参被静默放行。
	if existing.Source == MCPSourceBuiltin {
		for key := range fields {
			switch key {
			case "tool_allowlist", "tool_denylist", "enabled":
			default:
				return nil, invalidInput("built-in MCP server fields are read-only")
			}
		}
	}
	merged := *existing
	merged.Name = mcpStringField(fields, "name", merged.Name)
	merged.Alias = mcpStringField(fields, "alias", merged.Alias)
	merged.AuthMode = mcpStringField(fields, "auth_mode", merged.AuthMode)
	merged.Transport = mcpStringField(fields, "transport", merged.Transport)
	merged.SpecPath = mcpStringField(fields, "spec_path", merged.SpecPath)
	merged.BaseURL = mcpStringField(fields, "base_url", merged.BaseURL)
	merged.CredentialID = mcpUintField(fields, "credential_id", merged.CredentialID)
	merged.CustomHeaders = mcpStringField(fields, "custom_headers", merged.CustomHeaders)
	merged.URL = mcpStringField(fields, "url", merged.URL)
	merged.TimeoutSeconds = mcpIntField(fields, "timeout_seconds", merged.TimeoutSeconds)
	if err := validateMCPServer(&merged); err != nil {
		return nil, err
	}
	// source 由服务端赋值、只读：不接受输入赋值。
	delete(fields, "source")
	if len(fields) > 0 {
		// 只把「fields 中实际出现且已按 merged 校验过的规范化值」写库；
		// 原始入参里类型不符的值（如 credential_id:"5"）与未知键都不得直达 SQL。
		// 同时不改写调用方的 fields（审计差异复用该 map）。
		updates := make(map[string]any, len(fields)+8)
		for key := range fields {
			value, err := mcpUpdateValue(key, existing, &merged, fields[key])
			if err != nil {
				return nil, err
			}
			updates[key] = value
		}
		updates["prefix"] = effectivePrefix(merged.Alias, merged.Name)
		// 连接字段实际变化时，旧配置下的探测结果不再可信，同一次更新里清回未探测状态。
		if existing.Transport != merged.Transport || existing.URL != merged.URL ||
			existing.SpecPath != merged.SpecPath || existing.BaseURL != merged.BaseURL ||
			existing.AuthMode != merged.AuthMode || existing.CredentialID != merged.CredentialID ||
			existing.CustomHeaders != merged.CustomHeaders || existing.TimeoutSeconds != merged.TimeoutSeconds {
			updates["last_probe_at"] = nil
			updates["last_probe_ok"] = false
			updates["last_probe_latency_ms"] = int64(0)
			updates["last_probe_tool_count"] = 0
			updates["last_probe_error_kind"] = ""
		}
		if err := db.Model(&MCPServer{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return nil, fmt.Errorf("update mcp server: %w", err)
		}
	}
	return s.GetMCPServer(ctx, id)
}

// mcpUpdateValue 返回某个允许更新字段的规范化写入值；未知键一律拒绝，
// enabled 必须是布尔值，其余类型不符时按既有口径回落到当前库值。
func mcpUpdateValue(key string, existing, merged *MCPServer, raw any) (any, error) {
	switch key {
	case "name":
		return merged.Name, nil
	case "alias":
		return merged.Alias, nil
	case "auth_mode":
		return merged.AuthMode, nil
	case "transport":
		return merged.Transport, nil
	case "spec_path":
		return merged.SpecPath, nil
	case "base_url":
		return merged.BaseURL, nil
	case "credential_id":
		return merged.CredentialID, nil
	case "custom_headers":
		return merged.CustomHeaders, nil
	case "url":
		return merged.URL, nil
	case "timeout_seconds":
		return merged.TimeoutSeconds, nil
	case "description":
		if v, ok := raw.(string); ok {
			return v, nil
		}
		return existing.Description, nil
	case "tool_allowlist":
		if v, ok := raw.(string); ok {
			return v, nil
		}
		return existing.ToolAllowlist, nil
	case "tool_denylist":
		if v, ok := raw.(string); ok {
			return v, nil
		}
		return existing.ToolDenylist, nil
	case "enabled":
		if v, ok := raw.(bool); ok {
			return v, nil
		}
		return nil, invalidInput("enabled must be a boolean")
	default:
		return nil, invalidInput("unknown mcp server field %q", key)
	}
}

// MCPProbeStatus 是一次探测的结果快照，用于写回服务器最近探测健康缓存。
type MCPProbeStatus struct {
	ProbedAt  time.Time
	OK        bool
	LatencyMS int64
	ToolCount int
	ErrorKind string
}

// UpdateMCPServerProbe 仅在服务器未被软删除且快照中的八个连接字段仍与库里一致时，
// 写入最近一次探测结果并返回是否写入；不触碰 updated_at。条件不满足返回 (false, nil)。
func (s *Store) UpdateMCPServerProbe(ctx context.Context, id uint, snapshot *MCPServer, probe MCPProbeStatus) (bool, error) {
	if snapshot == nil {
		return false, nil
	}
	res := s.db.WithContext(ctx).Model(&MCPServer{}).
		Where("id = ? AND transport = ? AND spec_path = ? AND base_url = ? AND url = ? AND auth_mode = ? AND credential_id = ? AND custom_headers = ? AND timeout_seconds = ?",
			id, snapshot.Transport, snapshot.SpecPath, snapshot.BaseURL, snapshot.URL,
			snapshot.AuthMode, snapshot.CredentialID, snapshot.CustomHeaders, snapshot.TimeoutSeconds).
		UpdateColumns(map[string]any{
			"last_probe_at":         probe.ProbedAt.UTC(),
			"last_probe_ok":         probe.OK,
			"last_probe_latency_ms": probe.LatencyMS,
			"last_probe_tool_count": probe.ToolCount,
			"last_probe_error_kind": probe.ErrorKind,
		})
	if res.Error != nil {
		return false, fmt.Errorf("update mcp server probe: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}

// mcpStringField 读取字符串类型的待更新字段，缺失或类型不符时回落现有值。
func mcpStringField(fields map[string]any, key, fallback string) string {
	if v, ok := fields[key].(string); ok {
		return v
	}
	return fallback
}

// mcpUintField 读取无符号整数类型的待更新字段，缺失或类型不符时回落现有值。
func mcpUintField(fields map[string]any, key string, fallback uint) uint {
	switch v := fields[key].(type) {
	case uint:
		return v
	case uint64:
		return uint(v)
	case int:
		if v >= 0 {
			return uint(v)
		}
	case int64:
		if v >= 0 {
			return uint(v)
		}
	}
	return fallback
}

// mcpIntField 读取整数类型的待更新字段，缺失或类型不符时回落现有值。
func mcpIntField(fields map[string]any, key string, fallback int) int {
	switch v := fields[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case uint:
		return int(v)
	case uint64:
		return int(v)
	}
	return fallback
}

// DeleteMCPServer 删除服务器，并在同一事务内清理引用它的密钥授权行；
// 内置记录不可删除，不删行也不删授权，返回 ValidationError。
func (s *Store) DeleteMCPServer(ctx context.Context, id uint) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing MCPServer
		if err := tx.First(&existing, id).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("get mcp server to delete: %w", err)
		}
		// 行不存在时保持既有语义：后续删除均为空操作，不报错。
		if existing.Source == MCPSourceBuiltin {
			return invalidInput("built-in MCP server cannot be deleted")
		}
		if err := tx.Where("mcp_server_id = ?", id).Delete(&APIKeyMCPServer{}).Error; err != nil {
			return fmt.Errorf("delete key mcp server grants: %w", err)
		}
		if err := tx.Delete(&MCPServer{}, id).Error; err != nil {
			return fmt.Errorf("delete mcp server: %w", err)
		}
		return nil
	})
}

// ReplaceKeyMCPServers 整体替换密钥的服务器授权（单事务；失败不留部分写入）。
func (s *Store) ReplaceKeyMCPServers(ctx context.Context, keyID uint, grants []APIKeyMCPServer) error {
	for i := range grants {
		if grants[i].MCPServerID == 0 {
			return invalidInput("mcp server id must be > 0")
		}
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("api_key_id = ?", keyID).Delete(&APIKeyMCPServer{}).Error; err != nil {
			return fmt.Errorf("clear key mcp server grants: %w", err)
		}
		for i := range grants {
			grants[i].ID = 0
			grants[i].APIKeyID = keyID
			// 入参也可能来自从库里扫描出来的行（带哨兵 DeletedAt 时间值）：直接 Create 会让
			// GORM 把该时间显式绑进 INSERT，SQLite 序列化成带时区偏移的文本
			// "1970-01-01 00:00:00+00:00"，与软删查询条件的哨兵文本不再相等，新行随即不可见。
			// 清零后 GORM 省略该列，由列 DEFAULT 写入同为哨兵文本的值。
			grants[i].DeletedAt = gorm.DeletedAt{}
			if err := tx.Create(&grants[i]).Error; err != nil {
				return fmt.Errorf("create key mcp server grant: %w", err)
			}
		}
		return nil
	})
}

// ListKeyMCPServers 返回密钥的全部服务器授权（按 ID 升序）。
func (s *Store) ListKeyMCPServers(ctx context.Context, keyID uint) ([]APIKeyMCPServer, error) {
	var rows []APIKeyMCPServer
	if err := s.db.WithContext(ctx).Where("api_key_id = ?", keyID).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list key mcp servers: %w", err)
	}
	return rows, nil
}

// InsertMCPToolCall 追加一条工具调用审计行。
func (s *Store) InsertMCPToolCall(ctx context.Context, call *MCPToolCall) error {
	if err := s.db.WithContext(ctx).Create(call).Error; err != nil {
		return fmt.Errorf("insert mcp tool call: %w", err)
	}
	return nil
}

// DeleteMCPToolCallsBefore 按保留期清理审计行，返回删除行数。
func (s *Store) DeleteMCPToolCallsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res := s.db.WithContext(ctx).Where("created_at < ?", s.pgTime(cutoff)).Delete(&MCPToolCall{})
	if res.Error != nil {
		return 0, fmt.Errorf("delete mcp tool calls before cutoff: %w", res.Error)
	}
	return res.RowsAffected, nil
}
