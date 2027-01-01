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

package agentua

// 本文件实现 Agent 识别规则、图标配置与工作目录规则的快照引擎：全量加载、原子替换与后台 TTL 刷新。
//
// 并发模型：
//   - 请求路径 Parse / Classify / Identify / Profiles / IconFor / ExtractWorkdir / HasWorkdirRules
//     只做一次 atomic.Pointer 读，无锁、不访问存储；
//   - Reload 用 reloadMu 串行化，规则与图标一起加载完成后整体替换快照，失败保留旧快照；
//   - Start 首次加载成功后写入初始识别规则（仅在尚未初始化时，必要时先从旧 UA 规则迁移）并启动周期性刷新，
//     Stop 取消刷新且不等待，可重复调用。

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

// agentUASnapshotTTL 是后台快照刷新周期，让多实例部署在 30 秒内收敛。
const agentUASnapshotTTL = 30 * time.Second

// engineSnapshot 是一次加载得到的不可变快照：已编译识别规则、按规范名索引的图标配置与已编译工作目录规则。
type engineSnapshot struct {
	rules        *Rules
	profiles     map[string]Profile // key 为规范 agent name
	workdirRules *WorkdirRules
	sessionRules *SessionRules
}

// Engine 持有进程内识别规则、图标配置与工作目录规则快照，请求路径只读快照，不访问存储。
type Engine struct {
	store    *model.Store
	snapshot atomic.Pointer[engineSnapshot]
	reloadMu sync.Mutex

	startOnce sync.Once
	startErr  error
	stopOnce  sync.Once
	stopMu    sync.Mutex
	stopped   bool
	cancel    context.CancelFunc
}

// NewEngine 创建引擎；Start 或 Reload 之前 Parse/Identify/ExtractWorkdir 视快照为空，
// Profiles 为空，IconFor 返回空串，HasWorkdirRules 返回 false。
func NewEngine(store *model.Store) *Engine {
	return &Engine{store: store}
}

// Start 做首次加载（需要时迁移或写入初始识别规则）并启动后台 TTL 刷新（重复调用沿用首次结果）。
// 首次加载失败直接返回错误：启动期配置问题应暴露，而不是让引擎带着空快照静默运行。
func (e *Engine) Start(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.startOnce.Do(func() {
		e.reloadMu.Lock()
		err := e.load(ctx, true)
		e.reloadMu.Unlock()
		if err != nil {
			e.startErr = err
			return
		}
		e.stopMu.Lock()
		if e.stopped {
			e.stopMu.Unlock()
			return
		}
		refreshCtx, cancel := context.WithCancel(context.Background())
		e.cancel = cancel
		e.stopMu.Unlock()
		go e.refreshLoop(refreshCtx)
	})
	return e.startErr
}

// Stop 停止后台刷新；可重复调用，不等待刷新 goroutine 结束。
func (e *Engine) Stop() {
	if e == nil {
		return
	}
	e.stopOnce.Do(func() {
		e.stopMu.Lock()
		e.stopped = true
		cancel := e.cancel
		e.stopMu.Unlock()
		if cancel != nil {
			cancel()
		}
	})
}

// Reload 从存储加载识别规则与图标配置并原子替换快照；加载或校验失败时保留旧快照并返回错误。
func (e *Engine) Reload(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.reloadMu.Lock()
	defer e.reloadMu.Unlock()
	return e.load(ctx, false)
}

// Parse 按 User-Agent 单头规范化 Agent 标识（不匹配 system_prompt 或其他请求头规则）；
// nil 引擎、未初始化快照或未命中规则时返回空串。
func (e *Engine) Parse(userAgent string) string {
	if e == nil {
		return ""
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return ""
	}
	return snap.rules.Match(userAgent).Name
}

// Classify 返回 User-Agent 单头匹配的分类结果与当前快照的规则条数；
// nil 引擎或未初始化快照时返回未命中结果（RuleIndex 为 -1）与 0。
func (e *Engine) Classify(userAgent string) (MatchResult, int) {
	if e == nil {
		return MatchResult{RuleIndex: -1}, 0
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return MatchResult{RuleIndex: -1}, 0
	}
	return snap.rules.Match(userAgent), len(snap.rules.rules)
}

// Identify 按快照规则匹配输入（支持请求头与系统提示词）；
// nil 引擎或未初始化快照时返回未命中结果（RuleIndex 为 -1）。
func (e *Engine) Identify(in Input) MatchResult {
	if e == nil {
		return MatchResult{RuleIndex: -1}
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return MatchResult{RuleIndex: -1}
	}
	return snap.rules.MatchInput(in)
}

// Profiles 返回当前快照全部图标配置的副本切片（非 nil，按 Name 升序）；
// nil 引擎或未初始化快照时返回非 nil 空切片。
func (e *Engine) Profiles() []Profile {
	out := []Profile{}
	if e == nil {
		return out
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return out
	}
	out = make([]Profile, 0, len(snap.profiles))
	for _, p := range snap.profiles {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

// IconFor 返回指定 Agent 的图标配置（查询键做 TrimSpace + 小写归一）；
// nil 引擎、未初始化快照或未命中时返回空串。
func (e *Engine) IconFor(name string) string {
	if e == nil {
		return ""
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return ""
	}
	return snap.profiles[strings.ToLower(strings.TrimSpace(name))].Icon
}

// ExtractWorkdir 按当前快照中该 Agent 的工作目录规则从 Prompt 文本抽取工作目录；
// nil 引擎、未初始化快照、未配置规则或无命中时返回空串。
func (e *Engine) ExtractWorkdir(agent, promptText string) string {
	if e == nil {
		return ""
	}
	snap := e.snapshot.Load()
	if snap == nil || snap.workdirRules == nil {
		return ""
	}
	return snap.workdirRules.Extract(agent, promptText)
}

// HasWorkdirRules 报告当前快照是否为该 Agent 配置了工作目录规则；
// nil 引擎或未初始化快照返回 false。
func (e *Engine) HasWorkdirRules(agent string) bool {
	if e == nil {
		return false
	}
	snap := e.snapshot.Load()
	if snap == nil || snap.workdirRules == nil {
		return false
	}
	return snap.workdirRules.hasAgent(agent)
}

// ResolveSessionID 按当前快照的已配置会话识别规则，从 Agent 作用域对应的请求头取值；
// nil 引擎、未初始化快照或未命中返回空串。
func (e *Engine) ResolveSessionID(agent string, headerValue func(string) string) string {
	if e == nil {
		return ""
	}
	snap := e.snapshot.Load()
	if snap == nil || snap.sessionRules == nil {
		return ""
	}
	return snap.sessionRules.ResolveSessionID(agent, headerValue)
}

// ResolveParentSessionID 按当前快照的已配置父会话规则，从 Agent 作用域对应的请求头取值；
// nil 引擎、未初始化快照或未命中返回空串。
func (e *Engine) ResolveParentSessionID(agent string, headerValue func(string) string) string {
	if e == nil {
		return ""
	}
	snap := e.snapshot.Load()
	if snap == nil || snap.sessionRules == nil {
		return ""
	}
	return snap.sessionRules.ResolveParentSessionID(agent, headerValue)
}

// load 读取识别规则、图标配置与工作目录规则并原子替换快照；调用方必须持有 reloadMu。
// agent_identify_rules 为空串表示尚未初始化：seed 为 true 时先由旧 agent_ua_rules 迁移
// （旧规则损坏直接报错，不回退默认值），再经 SeedAgentIdentifyRules CAS 写入并回读数据库权威值
// （并发启动时以实际写入结果为准，避免本地快照与数据库不一致）；seed 为 false 时返回错误。
// agent_workdir_rules 为空串同样表示尚未初始化：seed 为 true 时校验默认种子后 CAS 写入并回读
// 权威值，seed 为 false 时返回错误；非空则解码编译，失败返回错误（Reload 保留旧快照）。
// session_identify_rules 未初始化时以同样方式写入默认会话识别规则；seed 为 true 且库中值
// 与旧默认规则完全等价时按原值 CAS 迁移为新默认（Reload 不迁移）。
func (e *Engine) load(ctx context.Context, seed bool) error {
	st, err := e.store.GetSettings(ctx)
	if err != nil {
		return fmt.Errorf("load agent_settings: %w", err)
	}
	raw := st.AgentIdentifyRules
	if seed && raw != "" && isLegacyDefaultIdentifyRules(raw) {
		replaced, err := e.store.ReplaceAgentIdentifyRulesIfEqual(ctx, raw, string(DefaultIdentifyRulesJSON()))
		if err != nil {
			return fmt.Errorf("migrate legacy default agent_identify_rules: %w", err)
		}
		if replaced {
			logger.Info("migrated legacy default agent_identify_rules")
		}
		st, err = e.store.GetSettings(ctx)
		if err != nil {
			return fmt.Errorf("load agent_identify_rules after migration: %w", err)
		}
		raw = st.AgentIdentifyRules
	}
	if raw == "" {
		if !seed {
			return errors.New("agent_identify_rules is not initialized")
		}
		migrated, err := MigrateIdentifyRules(st.AgentUARules)
		if err != nil {
			return err
		}
		// 落库前先预校验迁移结果：校验失败绝不写入非空值，避免后续启动跳过 seed 后反复失败自锁。
		if _, err := DecodeIdentifyRules([]byte(migrated)); err != nil {
			return fmt.Errorf("validate migrated agent identify rules: %w", err)
		}
		if _, err := e.store.SeedAgentIdentifyRules(ctx, migrated); err != nil {
			return fmt.Errorf("seed agent_identify_rules: %w", err)
		}
		st, err = e.store.GetSettings(ctx)
		if err != nil {
			return fmt.Errorf("load agent_identify_rules after seed: %w", err)
		}
		raw = st.AgentIdentifyRules
	}
	rules, err := DecodeIdentifyRules([]byte(raw))
	if err != nil {
		return err
	}
	compiled, err := CompileRules(rules)
	if err != nil {
		return err
	}
	workdirRaw := st.AgentWorkdirRules
	if workdirRaw == "" {
		if !seed {
			return errors.New("agent_workdir_rules is not initialized")
		}
		defaultRaw := DefaultWorkdirRulesJSON()
		defaultRules, err := DecodeWorkdirRules(defaultRaw)
		if err != nil {
			return fmt.Errorf("validate default agent_workdir_rules: %w", err)
		}
		if _, err := CompileWorkdirRules(defaultRules); err != nil {
			return fmt.Errorf("validate default agent_workdir_rules: %w", err)
		}
		if _, err := e.store.SeedAgentWorkdirRules(ctx, string(defaultRaw)); err != nil {
			return fmt.Errorf("seed agent_workdir_rules: %w", err)
		}
		st, err = e.store.GetSettings(ctx)
		if err != nil {
			return fmt.Errorf("load agent_workdir_rules after seed: %w", err)
		}
		workdirRaw = st.AgentWorkdirRules
	}
	workdirRules, err := DecodeWorkdirRules([]byte(workdirRaw))
	if err != nil {
		return err
	}
	compiledWorkdir, err := CompileWorkdirRules(workdirRules)
	if err != nil {
		return err
	}
	sessionRaw := st.SessionIdentifyRules
	if seed && sessionRaw != "" && isLegacyDefaultSessionRules(sessionRaw) {
		replaced, err := e.store.ReplaceSessionIdentifyRulesIfEqual(ctx, sessionRaw, string(DefaultSessionRulesJSON()))
		if err != nil {
			return fmt.Errorf("migrate legacy session_identify_rules: %w", err)
		}
		if replaced {
			logger.Info("migrated legacy default session_identify_rules")
		}
		st, err = e.store.GetSettings(ctx)
		if err != nil {
			return fmt.Errorf("load session_identify_rules after migration: %w", err)
		}
		sessionRaw = st.SessionIdentifyRules
	}
	if sessionRaw == "" {
		if !seed {
			return errors.New("session_identify_rules is not initialized")
		}
		defaultRaw := DefaultSessionRulesJSON()
		defaultSessionRules, err := DecodeSessionRules(defaultRaw)
		if err != nil {
			return fmt.Errorf("validate default session_identify_rules: %w", err)
		}
		if _, err := CompileSessionRules(defaultSessionRules); err != nil {
			return fmt.Errorf("validate default session_identify_rules: %w", err)
		}
		if _, err := e.store.SeedSessionIdentifyRules(ctx, string(defaultRaw)); err != nil {
			return fmt.Errorf("seed session_identify_rules: %w", err)
		}
		st, err = e.store.GetSettings(ctx)
		if err != nil {
			return fmt.Errorf("load session_identify_rules after seed: %w", err)
		}
		sessionRaw = st.SessionIdentifyRules
	}
	sessionRules, err := DecodeSessionRules([]byte(sessionRaw))
	if err != nil {
		return err
	}
	compiledSession, err := CompileSessionRules(sessionRules)
	if err != nil {
		return err
	}
	rows, err := e.store.ListAgentProfiles(ctx)
	if err != nil {
		return fmt.Errorf("list agent_profiles: %w", err)
	}
	profiles := make(map[string]Profile, len(rows))
	for _, row := range rows {
		profiles[strings.ToLower(strings.TrimSpace(row.Name))] = Profile{Name: row.Name, Icon: row.Icon}
	}
	e.snapshot.Store(&engineSnapshot{rules: compiled, profiles: profiles, workdirRules: compiledWorkdir, sessionRules: compiledSession})
	return nil
}

// refreshLoop 每 agentUASnapshotTTL 刷新一次；失败只记告警并保留旧快照
// （数据库是事实源，下一次刷新自愈）。
func (e *Engine) refreshLoop(ctx context.Context) {
	ticker := time.NewTicker(agentUASnapshotTTL)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := e.Reload(ctx); err != nil {
				logger.Warn("Agent 识别规则与图标配置快照刷新失败，保留旧快照", "error", err)
			}
		case <-ctx.Done():
			return
		}
	}
}
