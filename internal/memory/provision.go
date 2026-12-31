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

package memory

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tencentcloud/aigate/internal/logger"
)

// 开通器状态字符串与内部常量（不依赖 internal/model，保持包边界）。
const (
	provisionStatusActive  = "active"
	provisionStatusPending = "pending"
	provisionStatusFailed  = "failed"

	provisionQueueCap      = 1024
	provisionWorkers       = 2
	provisionLeaseTTL      = 60 * time.Second
	provisionRetryInterval = 30 * time.Second
	provisionTaskTimeout   = 45 * time.Second
	provisionTmpKeyName    = "aigate-provision-tmp"
	provisionTmpKeyTTL     = 15 * time.Minute
	provisionMaxLastErr    = 500
	provisionMaxCandLen    = 55
)

// ErrUserNotFound 表示用户不存在或已被软删除。
var ErrUserNotFound = errors.New("memory provision user not found")

// ErrLeaseBusy 表示该用户的开通租约已被其他实例持有或处于退避窗口内。
var ErrLeaseBusy = errors.New("memory provision lease busy")

// ErrMappingNotFound 表示用户尚无映射记录。
var ErrMappingNotFound = errors.New("memory user mapping not found")

var provisionCleanUsernameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)

// UserRef 是 UserDirectory 暴露的精简用户/项目视图。
type UserRef struct {
	ID       uint
	Username string
	Type     string // "user" | "project"
	Enabled  bool
}

// UserDirectory 提供用户查询与启用用户全量列举能力。
type UserDirectory interface {
	GetUser(ctx context.Context, id uint) (UserRef, error) // 不存在/已软删返回 ErrUserNotFound
	ListEnabledUsers(ctx context.Context) ([]UserRef, error)
}

// MappingRecord 是 MappingRepo 返回的映射快照（UserKeyPlain 已由适配层解密）。
type MappingRecord struct {
	UserID       uint
	MemoryUserID string
	TeamID       string
	AgentID      string
	UserKeyPlain string
	Status       string
	RetryCount   int
}

// MappingRepo 提供带 lease_token fencing 的映射仓储操作。
type MappingRepo interface {
	GetByUserID(ctx context.Context, userID uint) (*MappingRecord, error)
	Acquire(ctx context.Context, userID uint, token string, leaseUntil time.Time) (bool, error)
	Update(ctx context.Context, userID uint, leaseToken string, fields map[string]any) (bool, error)
	ListDueUserIDs(ctx context.Context, now time.Time, limit int) ([]uint, error)
}

// ProvisionerDeps 是 Provisioner 的外部依赖；敏感加解密与服务凭据解析均由回调注入。
type ProvisionerDeps struct {
	Meta           *MetaClient
	Dir            UserDirectory
	Repo           MappingRepo
	AdminUserKeyFn TokenFunc
	Reload         func()
}

// Provisioner 负责为 AIGate 用户幂等创建 Core user、个人 team 与 default agent。
type Provisioner struct {
	cfg  Config
	deps ProvisionerDeps

	baseCtx  context.Context
	cancel   context.CancelFunc
	queue    chan uint
	stopCh   chan struct{}
	stopDone chan struct{}

	startOnce sync.Once
	stopOnce  sync.Once
	wg        sync.WaitGroup

	mu      sync.Mutex
	stopped bool
}

// NewProvisioner 创建开通器。baseCtx 独立于外部请求 ctx，由 Stop 统一取消。
func NewProvisioner(cfg Config, deps ProvisionerDeps) *Provisioner {
	ctx, cancel := context.WithCancel(context.Background())
	return &Provisioner{
		cfg:      cfg,
		deps:     deps,
		baseCtx:  ctx,
		cancel:   cancel,
		queue:    make(chan uint, provisionQueueCap),
		stopCh:   make(chan struct{}),
		stopDone: make(chan struct{}),
	}
}

// Enqueue 非阻塞投递一个待开通用户；p==nil、AutoProvision 关闭、已停止或队列满时直接丢弃。
func (p *Provisioner) Enqueue(userID uint) {
	if p == nil || !p.cfg.AutoProvision {
		return
	}
	p.mu.Lock()
	stopped := p.stopped
	p.mu.Unlock()
	if stopped {
		return
	}
	select {
	case p.queue <- userID:
	default:
		logger.Warn("memory provision queue full, dropping user", "user_id", userID)
	}
}

// Start 启动 2 个 worker、1 个仅执行一次的启动存量扫描 goroutine 与 1 个周期到期重试扫描 goroutine。
func (p *Provisioner) Start() {
	if p == nil || !p.cfg.AutoProvision {
		return
	}
	p.startOnce.Do(func() {
		// wg.Add 必须与 p.stopped 检查处于同一个 p.mu 临界区，避免与 Stop 的 wg.Wait 竞态。
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.stopped {
			return
		}
		p.wg.Add(provisionWorkers + 2)
		for i := 0; i < provisionWorkers; i++ {
			go p.runWorker()
		}
		go p.runInitialScan()
		go p.runRetryLoop()
	})
}

func (p *Provisioner) runWorker() {
	defer p.wg.Done()
	for {
		select {
		case <-p.stopCh:
			return
		case <-p.baseCtx.Done():
			return
		default:
		}
		select {
		case <-p.stopCh:
			return
		case <-p.baseCtx.Done():
			return
		case userID := <-p.queue:
			if err := p.ProvisionNow(p.baseCtx, userID); err != nil && !errors.Is(err, ErrLeaseBusy) {
				logger.WarnContext(p.baseCtx, "memory provision worker task failed", "user_id", userID, "error", err)
			}
		}
	}
}

func (p *Provisioner) runInitialScan() {
	defer p.wg.Done()
	if !p.cfg.AutoProvision || p.deps.Dir == nil {
		return
	}
	users, err := p.deps.Dir.ListEnabledUsers(p.baseCtx)
	if err != nil {
		logger.WarnContext(p.baseCtx, "memory provision initial user scan failed", "error", err)
		return
	}
	for _, u := range users {
		// 存量扫描使用阻塞式投递避免队列满时静默丢用户；stopCh 关闭时立即退出。
		select {
		case p.queue <- u.ID:
		case <-p.stopCh:
			return
		}
	}
}

// runRetryLoop 每 30 秒扫描一次已到期的 pending/failed 映射并入队重试。
func (p *Provisioner) runRetryLoop() {
	defer p.wg.Done()
	ticker := time.NewTicker(provisionRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			p.enqueueDueRetries(p.baseCtx)
		case <-p.stopCh:
			return
		case <-p.baseCtx.Done():
			return
		}
	}
}

// enqueueDueRetries 拉取一批到期需要重试的用户（最多 200 个）并逐个非阻塞投递到队列；查询失败只记告警。
func (p *Provisioner) enqueueDueRetries(ctx context.Context) {
	if p.deps.Repo == nil {
		return
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	ids, err := p.deps.Repo.ListDueUserIDs(ctx, now, 200)
	if err != nil {
		logger.WarnContext(ctx, "memory provision list due retries failed", "error", err)
		return
	}
	for _, id := range ids {
		p.Enqueue(id)
	}
}

// Stop 幂等停止接收新任务，等待在途任务结束；若 ctx 到期则取消 baseCtx 中断 worker 并返回。
func (p *Provisioner) Stop(ctx context.Context) {
	if p == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.stopOnce.Do(func() {
		go func() {
			// 先在 p.mu 下置 stopped=true，阻止后续 Start 的 wg.Add 与 Enqueue 投递，再等待 wg。
			p.mu.Lock()
			p.stopped = true
			close(p.stopCh)
			p.mu.Unlock()

			done := make(chan struct{})
			go func() {
				p.wg.Wait()
				close(done)
			}()
			select {
			case <-done:
				p.cancel()
			case <-ctx.Done():
				p.cancel()
				<-done
			}
			close(p.stopDone)
		}()
	})
	select {
	case <-p.stopDone:
	case <-ctx.Done():
	}
}

// ProvisionNow 同步为指定用户执行一次完整开通流程（不经队列）。
func (p *Provisioner) ProvisionNow(ctx context.Context, userID uint) error {
	if p == nil || !p.cfg.AutoProvision {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	u, err := p.deps.Dir.GetUser(ctx, userID)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return nil
		}
		return err
	}
	if !u.Enabled {
		return nil
	}

	rec := MappingRecord{UserID: userID}
	got, err := p.deps.Repo.GetByUserID(ctx, userID)
	if err != nil {
		if !errors.Is(err, ErrMappingNotFound) {
			return err
		}
	} else if got != nil {
		if got.Status == provisionStatusActive && got.TeamID != "" && got.AgentID != "" {
			return nil
		}
		rec = *got
	}

	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		return fmt.Errorf("generate provision lease token: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)
	now := time.Now().UTC().Truncate(time.Millisecond)
	ok, err := p.deps.Repo.Acquire(ctx, userID, token, now.Add(provisionLeaseTTL))
	if err != nil {
		return err
	}
	if !ok {
		return ErrLeaseBusy
	}

	taskCtx, cancel := context.WithTimeout(p.baseCtx, provisionTaskTimeout)
	defer cancel()

	err = p.provisionWithLease(taskCtx, u, &rec, token)
	if err != nil {
		p.recordProvisionFailure(userID, token, rec.RetryCount, err)
	}
	return err
}

func (p *Provisioner) provisionWithLease(taskCtx context.Context, u UserRef, rec *MappingRecord, token string) error {
	userID := u.ID
	if p.deps.Meta == nil || p.deps.AdminUserKeyFn == nil {
		return errors.New("memory provisioner dependencies are incomplete")
	}
	sysKey, err := p.deps.AdminUserKeyFn(taskCtx)
	if err != nil {
		return fmt.Errorf("resolve admin user key: %w", err)
	}
	if sysKey == "" {
		return errors.New("admin user key is empty")
	}

	memoryUserID := rec.MemoryUserID
	userKey := rec.UserKeyPlain

	// 1. 已有 memory_user_id 时先用 user/get 校验归属仍存在（404 则清空重查）。
	if memoryUserID != "" {
		_, err := p.deps.Meta.PostMeta(taskCtx, "/v3/meta/user/get", map[string]any{"user_id": memoryUserID}, sysKey)
		if err != nil {
			var cse *CoreStatusError
			if errors.As(err, &cse) && cse.HTTPStatus == http.StatusNotFound {
				memoryUserID = ""
				// 旧 memory_user_id 已不存在，原 UserKeyPlain 属于旧用户，必须清空并立即落库防止串号。
				userKey = ""
				rec.MemoryUserID = ""
				rec.UserKeyPlain = ""
				if err := p.updateFenced(taskCtx, userID, token, map[string]any{
					"memory_user_id": "",
					"user_key_plain": "",
				}); err != nil {
					return err
				}
			} else {
				return err
			}
		}
	}

	// 2. 通过 external_id 定位已存在的同名归属用户。
	if memoryUserID == "" {
		foundID, err := p.findByExternal(taskCtx, userID, sysKey)
		if err != nil {
			return err
		}
		if foundID != "" {
			if foundID != rec.MemoryUserID {
				// 切换到不同 Memory 用户：旧密钥属于旧用户，立即清空并落库防止后续重试读回。
				userKey = ""
				rec.UserKeyPlain = ""
				rec.MemoryUserID = foundID
				if err := p.updateFenced(taskCtx, userID, token, map[string]any{
					"memory_user_id": foundID,
					"user_key_plain": "",
				}); err != nil {
					return err
				}
			}
			memoryUserID = foundID
		}
	}

	// 3. 不存在则按候选名创建；候选冲突（500/非限额 409）回查后换后缀重试。
	if memoryUserID == "" {
		baseCandidate := provisionCandidate(u)
		candidate := baseCandidate
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				candidate = provisionRetryCandidate(baseCandidate, userID, attempt)
			}
			data, createErr := p.deps.Meta.PostMeta(taskCtx, "/v3/meta/user/create", map[string]any{
				"username":      u.Username,
				"user_id":       candidate,
				"auth_provider": "aigate",
				"external_id":   externalIDFor(userID),
			}, sysKey)
			if createErr == nil {
				var parsed struct {
					UserID         string `json:"user_id"`
					DefaultUserKey string `json:"default_user_key"`
				}
				if len(bytes.TrimSpace(data)) == 0 || string(bytes.TrimSpace(data)) == "null" {
					return errors.New("user/create returned empty data")
				}
				if err := json.Unmarshal(data, &parsed); err != nil {
					return fmt.Errorf("decode user/create data: %w", err)
				}
				if parsed.UserID == "" {
					return errors.New("user/create returned empty user_id")
				}
				memoryUserID = parsed.UserID
				userKey = parsed.DefaultUserKey
				// 始终写入 user_key_plain：空值会清空旧 user_key_enc，避免旧用户密钥被读回。
				fields := map[string]any{
					"memory_user_id": memoryUserID,
					"user_key_plain": userKey,
				}
				if err := p.updateFenced(taskCtx, userID, token, fields); err != nil {
					return err
				}
				rec.MemoryUserID = memoryUserID
				rec.UserKeyPlain = userKey
				break
			}

			var cse *CoreStatusError
			if !errors.As(createErr, &cse) || (cse.HTTPStatus != http.StatusInternalServerError && cse.HTTPStatus != http.StatusConflict) {
				return createErr
			}
			if cse.HTTPStatus == http.StatusConflict && strings.Contains(cse.Message, "user_limit_exceeded") {
				return createErr
			}
			// 回查 external_id：命中说明此前已建号但响应丢失；未命中则说明候选名被外人占用。
			foundID, lookupErr := p.findByExternal(taskCtx, userID, sysKey)
			if lookupErr != nil {
				return lookupErr
			}
			if foundID != "" {
				memoryUserID = foundID
				userKey = ""
				rec.MemoryUserID = foundID
				rec.UserKeyPlain = ""
				if err := p.updateFenced(taskCtx, userID, token, map[string]any{
					"memory_user_id": foundID,
					"user_key_plain": "",
				}); err != nil {
					return err
				}
				break
			}
			if attempt == 2 {
				return createErr
			}
		}
	}

	// 4. 无持久化本人 user_key 时签发临时 user_key，并在结束时无条件吊销。
	if userKey == "" {
		tmpKey, tmpKeyID, err := p.issueTempUserKey(taskCtx, memoryUserID, sysKey)
		if err != nil {
			return err
		}
		defer func(kid string) {
			revokeCtx, cancelRevoke := context.WithTimeout(context.WithoutCancel(taskCtx), 5*time.Second)
			defer cancelRevoke()
			if _, err := p.deps.Meta.PostMeta(revokeCtx, "/v3/meta/user-key/revoke", map[string]any{"key_id": kid}, sysKey); err != nil {
				logger.WarnContext(revokeCtx, "memory provision revoke temp user key failed", "user_id", userID, "error", err)
			}
		}(tmpKeyID)
		userKey = tmpKey
	}

	// 5. 确保个人 team 并立即持久化 team_id。
	teamID, err := p.ensureTeam(taskCtx, memoryUserID, rec.TeamID, userKey)
	if err != nil {
		return err
	}
	if err := p.updateFenced(taskCtx, userID, token, map[string]any{"team_id": teamID}); err != nil {
		return err
	}
	rec.TeamID = teamID

	// 6. 确保个人 default agent。
	agentID, err := p.ensureAgent(taskCtx, teamID, memoryUserID, rec.AgentID, userKey)
	if err != nil {
		return err
	}

	// 7. 激活并刷新引擎快照。
	if err := p.updateFenced(taskCtx, userID, token, map[string]any{
		"status":         provisionStatusActive,
		"memory_user_id": memoryUserID,
		"agent_id":       agentID,
		"lease_until":    (*time.Time)(nil),
		"next_retry_at":  (*time.Time)(nil),
		"last_error":     "",
		"retry_count":    0,
	}); err != nil {
		return err
	}
	if p.deps.Reload != nil {
		p.deps.Reload()
	}
	return nil
}

func (p *Provisioner) findByExternal(ctx context.Context, userID uint, sysKey string) (string, error) {
	data, err := p.deps.Meta.PostMeta(ctx, "/v3/meta/user/find-by-external", map[string]any{
		"auth_provider": "aigate",
		"external_id":   externalIDFor(userID),
	}, sysKey)
	if err != nil {
		return "", err
	}
	if !hasJSONData(data) {
		return "", nil
	}
	var parsed struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", fmt.Errorf("decode find-by-external data: %w", err)
	}
	return parsed.UserID, nil
}

func (p *Provisioner) issueTempUserKey(ctx context.Context, memoryUserID, sysKey string) (string, string, error) {
	data, err := p.deps.Meta.PostMeta(ctx, "/v3/meta/user-key/list", map[string]any{
		"user_id": memoryUserID,
		"limit":   100,
	}, sysKey)
	if err != nil {
		return "", "", err
	}
	if hasJSONData(data) {
		var parsed struct {
			Items []struct {
				KeyID string `json:"key_id"`
				Name  string `json:"name"`
			} `json:"items"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return "", "", fmt.Errorf("decode user-key/list data: %w", err)
		}
		for _, item := range parsed.Items {
			if item.Name == provisionTmpKeyName && item.KeyID != "" {
				if _, err := p.deps.Meta.PostMeta(ctx, "/v3/meta/user-key/revoke", map[string]any{"key_id": item.KeyID}, sysKey); err != nil {
					logger.WarnContext(ctx, "memory provision pre-clean temp key failed", "key_id", item.KeyID, "error", err)
				}
			}
		}
	}

	created, err := p.deps.Meta.PostMeta(ctx, "/v3/meta/user-key/create", map[string]any{
		"user_id":    memoryUserID,
		"name":       provisionTmpKeyName,
		"expires_at": time.Now().UTC().Add(provisionTmpKeyTTL).Format(time.RFC3339),
	}, sysKey)
	if err != nil {
		return "", "", err
	}
	if !hasJSONData(created) {
		return "", "", errors.New("user-key/create returned empty data")
	}
	var parsed struct {
		KeyValue string `json:"key_value"`
		KeyID    string `json:"key_id"`
	}
	if err := json.Unmarshal(created, &parsed); err != nil {
		return "", "", fmt.Errorf("decode user-key/create data: %w", err)
	}
	if parsed.KeyValue == "" || parsed.KeyID == "" {
		return "", "", errors.New("user-key/create missing key_value or key_id")
	}
	return parsed.KeyValue, parsed.KeyID, nil
}

func (p *Provisioner) ensureTeam(ctx context.Context, memoryUserID, existingTeamID, userKey string) (string, error) {
	teamName := "aigate-personal-" + memoryUserID
	data, err := p.deps.Meta.PostMeta(ctx, "/v3/meta/team/list", map[string]any{
		"user_id": memoryUserID,
		"name":    teamName,
		"limit":   100,
	}, userKey)
	if err != nil {
		return "", err
	}
	var matched []string
	if hasJSONData(data) {
		var parsed struct {
			Items []struct {
				TeamID      string `json:"team_id"`
				Name        string `json:"name"`
				OwnerUserID string `json:"owner_user_id"`
				Status      string `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return "", fmt.Errorf("decode team/list data: %w", err)
		}
		for _, t := range parsed.Items {
			if t.OwnerUserID == memoryUserID && t.Name == teamName && t.Status == provisionStatusActive && t.TeamID != "" {
				matched = append(matched, t.TeamID)
			}
		}
	}
	if existingTeamID != "" {
		for _, id := range matched {
			if id == existingTeamID {
				return existingTeamID, nil
			}
		}
	}
	if len(matched) > 0 {
		return matched[0], nil
	}
	created, err := p.deps.Meta.PostMeta(ctx, "/v3/meta/team/create", map[string]any{
		"name":          teamName,
		"owner_user_id": memoryUserID,
	}, userKey)
	if err != nil {
		return "", err
	}
	if !hasJSONData(created) {
		return "", errors.New("team/create returned empty data")
	}
	var parsed struct {
		TeamID string `json:"team_id"`
	}
	if err := json.Unmarshal(created, &parsed); err != nil {
		return "", fmt.Errorf("decode team/create data: %w", err)
	}
	if parsed.TeamID == "" {
		return "", errors.New("team/create returned empty team_id")
	}
	return parsed.TeamID, nil
}

func (p *Provisioner) ensureAgent(ctx context.Context, teamID, memoryUserID, existingAgentID, userKey string) (string, error) {
	data, err := p.deps.Meta.PostMeta(ctx, "/v3/meta/agent/list", map[string]any{
		"team_id":       teamID,
		"owner_user_id": memoryUserID,
		"name":          "default",
		"status":        "active",
		"limit":         100,
	}, userKey)
	if err != nil {
		return "", err
	}
	var agents []string
	if hasJSONData(data) {
		var parsed struct {
			Items []struct {
				AgentID string `json:"agent_id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return "", fmt.Errorf("decode agent/list data: %w", err)
		}
		for _, a := range parsed.Items {
			if a.AgentID != "" {
				agents = append(agents, a.AgentID)
			}
		}
	}
	if existingAgentID != "" {
		for _, id := range agents {
			if id == existingAgentID {
				return existingAgentID, nil
			}
		}
	}
	if len(agents) > 0 {
		return agents[0], nil
	}
	created, err := p.deps.Meta.PostMeta(ctx, "/v3/meta/agent/create", map[string]any{
		"team_id":       teamID,
		"owner_user_id": memoryUserID,
		"name":          "default",
		"visibility":    "private",
	}, userKey)
	if err != nil {
		return "", err
	}
	if !hasJSONData(created) {
		return "", errors.New("agent/create returned empty data")
	}
	var parsed struct {
		AgentID string `json:"agent_id"`
	}
	if err := json.Unmarshal(created, &parsed); err != nil {
		return "", fmt.Errorf("decode agent/create data: %w", err)
	}
	if parsed.AgentID == "" {
		return "", errors.New("agent/create returned empty agent_id")
	}
	return parsed.AgentID, nil
}

func (p *Provisioner) updateFenced(ctx context.Context, userID uint, token string, fields map[string]any) error {
	ok, err := p.deps.Repo.Update(ctx, userID, token, fields)
	if err != nil {
		return fmt.Errorf("update memory user mapping: %w", err)
	}
	if !ok {
		return errors.New("memory provision lease lost during update")
	}
	return nil
}

func (p *Provisioner) recordProvisionFailure(userID uint, token string, retryCount int, cause error) {
	now := time.Now().UTC()
	fields := map[string]any{
		"lease_until": (*time.Time)(nil),
		"last_error":  truncateProvisionString(cause.Error(), provisionMaxLastErr),
	}
	if isPermanentProvisionError(cause) {
		next := now.Add(30 * time.Minute)
		fields["status"] = provisionStatusFailed
		fields["next_retry_at"] = &next
	} else {
		if retryCount < 0 {
			retryCount = 0
		}
		shift := retryCount
		if shift > 4 {
			shift = 4
		}
		backoff := 60 * time.Second * time.Duration(1<<uint(shift))
		if backoff > 15*time.Minute {
			backoff = 15 * time.Minute
		}
		next := now.Add(backoff)
		fields["status"] = provisionStatusPending
		fields["retry_count"] = retryCount + 1
		fields["next_retry_at"] = &next
	}
	// 用脱离取消信号的短 ctx 写失败状态，避免 taskCtx 超时导致状态无法落库。
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(p.baseCtx), 5*time.Second)
	defer cancel()
	ok, err := p.deps.Repo.Update(saveCtx, userID, token, fields)
	if err != nil {
		logger.WarnContext(saveCtx, "memory provision record failure update failed", "user_id", userID, "error", err)
	} else if !ok {
		logger.WarnContext(saveCtx, "memory provision record failure skipped (lease lost)", "user_id", userID)
	}
}

func isPermanentProvisionError(err error) bool {
	var cse *CoreStatusError
	if !errors.As(err, &cse) {
		return false
	}
	switch cse.HTTPStatus {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return true
	case http.StatusConflict:
		msg := strings.ToLower(cse.Message)
		return !strings.Contains(msg, "concurrent") && !strings.Contains(msg, "in_progress")
	default:
		return false
	}
}

func hasJSONData(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func externalIDFor(userID uint) string {
	return "aigate:" + strconv.FormatUint(uint64(userID), 10)
}

func provisionCandidate(u UserRef) string {
	var base string
	if provisionCleanUsernameRE.MatchString(u.Username) {
		base = u.Username
	} else {
		base = provisionSanitizeUsername(u.Username)
	}
	if u.Type == "project" {
		base = "p-" + base
	}
	if len(base) > provisionMaxCandLen {
		sum := sha256.Sum256([]byte(u.Username))
		suffix := "-" + hex.EncodeToString(sum[:])[:8]
		prefix := strings.TrimRight(base[:provisionMaxCandLen-len(suffix)], "-_")
		base = prefix + suffix
	}
	if base == "" {
		base = "u-" + strconv.FormatUint(uint64(u.ID), 10)
	}
	return base
}

func provisionSanitizeUsername(name string) string {
	b := []byte(name)
	out := make([]byte, len(b))
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
			out[i] = c
		default:
			out[i] = '_'
		}
	}
	s := strings.TrimRight(string(out), "_")
	if len(s) > 39 {
		s = s[:39]
	}
	sum := sha256.Sum256([]byte(name))
	return s + "-" + hex.EncodeToString(sum[:])[:8]
}

func provisionRetryCandidate(base string, userID uint, attempt int) string {
	prefix := base
	suffix := "-u" + strconv.FormatUint(uint64(userID), 10)
	if attempt > 1 {
		suffix += "-" + strconv.Itoa(attempt)
	}
	maxPrefix := 64 - len(suffix)
	if maxPrefix > provisionMaxCandLen {
		maxPrefix = provisionMaxCandLen
	}
	if len(prefix) > maxPrefix {
		prefix = prefix[:maxPrefix]
	}
	return prefix + suffix
}

func truncateProvisionString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
