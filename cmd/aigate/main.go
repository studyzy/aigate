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

// Command aigate 是 LLM 网关的单二进制入口。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/tencentcloud/aigate/internal/accounting"
	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/agentcontext"
	"github.com/tencentcloud/aigate/internal/agentgw"
	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/config"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/debugsrv"
	"github.com/tencentcloud/aigate/internal/event"
	"github.com/tencentcloud/aigate/internal/finops"
	"github.com/tencentcloud/aigate/internal/guardrail"
	_ "github.com/tencentcloud/aigate/internal/guardrail/decision"  // 空导入：init() 注册 decision_model kind
	_ "github.com/tencentcloud/aigate/internal/guardrail/httpguard" // 空导入：init() 注册 http kind
	_ "github.com/tencentcloud/aigate/internal/guardrail/keyword"   // 空导入：init() 注册 keyword kind，Start 加载快照前必须完成
	_ "github.com/tencentcloud/aigate/internal/guardrail/llmjudge"  // 空导入：init() 注册 llm_judge kind
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/mcp"
	"github.com/tencentcloud/aigate/internal/memory"
	"github.com/tencentcloud/aigate/internal/metrics"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/notify"
	"github.com/tencentcloud/aigate/internal/openapispec"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/proxy"
	"github.com/tencentcloud/aigate/internal/ratelimit"
	"github.com/tencentcloud/aigate/internal/requestlog"
	"github.com/tencentcloud/aigate/internal/routecache"
	"github.com/tencentcloud/aigate/internal/routemetrics"
	"github.com/tencentcloud/aigate/internal/tokenvault"
	"github.com/tencentcloud/aigate/internal/userapi"
	"github.com/tencentcloud/aigate/internal/version"
	"github.com/tencentcloud/aigate/internal/webui"
)

func main() {
	if err := run(); err != nil {
		logger.Error("gateway exited with error", "error", err)
		os.Exit(1)
	}
}

// hasVersionFlag 判断是否请求打印版本（在其它初始化之前解析，不依赖配置/数据库）。
func hasVersionFlag(args []string) bool {
	for _, a := range args {
		if a == "-version" || a == "--version" {
			return true
		}
	}
	return false
}

// memoryProvisionerEnabled 判断是否应构造并启动按用户开通器：仅 -memory=core 且显式开启 auto_provision 时启用。
func memoryProvisionerEnabled(cfg *config.Config, memCfg memory.Config) bool {
	return cfg != nil && cfg.Memory == "core" && memCfg.AutoProvision
}

// gatewayFeatures 是 GET /version 暴露的可选能力开关，供前端隐藏未启用的入口。
type gatewayFeatures struct {
	RequestLogs bool `json:"request_logs"`
}

// gatewayVersionInfo 在既有构建信息之外附带能力开关；内嵌 version.Info 让既有字段保持平铺。
type gatewayVersionInfo struct {
	version.Info
	Features gatewayFeatures `json:"features"`
}

// versionHandler 构造 GET /version 处理器；logs 与请求日志读接口的注册条件同为非 nil，
// 因而 features.request_logs 精确反映 /admin/request-logs 是否可用。
func versionHandler(logs requestlog.Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, gatewayVersionInfo{
			Info:     version.Get(),
			Features: gatewayFeatures{RequestLogs: logs != nil},
		})
	}
}

func run() error {
	version.Start()

	if hasVersionFlag(os.Args[1:]) {
		printVersion()
		return nil
	}

	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // 用法已打印到 stdout，正常退出
		}
		return err
	}

	// 日志输出：按配置初始化进程级 logger；失败时拒绝启动，此时错误仍由旧默认 logger 输出。
	level, err := logger.ParseLevel(cfg.LogLevel)
	if err != nil {
		return fmt.Errorf("log-level: %w", err)
	}
	if err := logger.Configure(logger.Options{
		Level:      level,
		Format:     cfg.LogFormat,
		File:       cfg.LogFile,
		Console:    cfg.LogConsole,
		AddSource:  cfg.LogAddSource,
		MaxSizeMB:  cfg.LogMaxSizeMB,
		MaxBackups: cfg.LogMaxBackups,
		MaxAgeDays: cfg.LogMaxAgeDays,
	}); err != nil {
		return fmt.Errorf("configure logger: %w", err)
	}

	loc, err := cfg.Location()
	if err != nil {
		return err
	}
	model.SetLocation(loc)

	// Memory Core 配置：仅 -memory=core 时加载并解析；-memory=none 不触碰任何记忆配置。
	memCfg, err := loadMemoryConfig(cfg)
	if err != nil {
		return err
	}

	// 主密钥：非法配置直接拒绝启动；未配置时密钥类字段明文存储并输出安全告警。
	if err := crypto.Configure(cfg.MasterKey, cfg.PreviousMasterKey, cfg.CryptoProvider); err != nil {
		return err
	}
	if !crypto.Enabled() {
		logger.Warn(
			"AIGATE_MASTER_KEY is not configured: credential secrets and upstream api keys will be " +
				"stored in plaintext; set -master-key or AIGATE_MASTER_KEY to enable encryption",
		)
	}
	if cfg.MigrateEncrypt && !crypto.Enabled() {
		return errors.New("-migrate-encrypt requires a master key (-master-key or AIGATE_MASTER_KEY)")
	}

	// SSRF 策略：生产默认拒绝私网/回环上游（配置默认 false）；-dev 下默认 true，
	// 显式 -allow-private-upstreams=true 才放行本地与内网自建模型服务。
	provider.SetAllowPrivateUpstreams(cfg.AllowPrivateUpstreams)
	// 上游连接池参数必须在 proxyHandler 创建及任何上游调用（首次求值共享 Transport）之前配置。
	provider.ConfigureUpstreamPool(provider.UpstreamPoolOptions{
		MaxIdleConnsPerHost: cfg.UpstreamMaxIdleConnsPerHost,
		HTTP2:               cfg.UpstreamHTTP2,
	})

	store, err := model.Open(cfg.DBType, cfg.DBDSN, time.Duration(cfg.LogSlowSQLThresholdMS)*time.Millisecond)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	if cfg.DBType == model.DBTypeSQLite {
		// SQLite 仅本地开发：自动建表；MySQL 生产使用 sql/init.sql。
		if err := store.AutoMigrate(); err != nil {
			return fmt.Errorf("auto migrate: %w", err)
		}
	}
	if err := store.Ping(context.Background()); err != nil {
		return fmt.Errorf("database not reachable: %w", err)
	}

	// 一次性重加密迁移：不改动其它数据，完成后直接退出（不起服务）。
	if cfg.MigrateEncrypt {
		migrated, skipped, failed, err := model.ReencryptSecrets(context.Background(), store)
		if err != nil {
			return fmt.Errorf("migrate encrypt: %w", err)
		}
		logger.Info("encryption migration finished", "migrated", migrated, "skipped", skipped, "failed", failed)
		fmt.Printf("encryption migration finished: migrated=%d skipped=%d failed=%d\n", migrated, skipped, failed)
		if failed > 0 {
			return fmt.Errorf("encryption migration incomplete: %d rows failed to encrypt", failed)
		}
		return nil
	}

	// 解析全局预算计量单位：必须早于任何可能写入默认设置行或触发自动回填的逻辑，
	// 避免存量 settings.quota_unit 的未解析空值被默认值覆盖；规则单位冲突时拒绝启动。
	unit, err := store.ResolveQuotaUnit(context.Background())
	if err != nil {
		return fmt.Errorf("resolve quota unit: %w", err)
	}
	logger.Info("quota unit ready", "quota_unit", unit)

	// 存量上游模型组一次性回填自动路由实例；失败仅告警，下次启动重试。
	if created, err := store.BackfillAutoServiceModels(context.Background()); err != nil {
		logger.Warn("auto service model backfill failed; will retry next start", "error", err)
	} else if created > 0 {
		logger.Info("auto service model backfill created service models", "count", created)
	}
	// 旧 session_workdirs 与历史用量会话一次性迁移到 sessions；失败仅告警，下次启动重试。
	if migrated, err := store.BackfillSessions(context.Background()); err != nil {
		logger.Warn("session backfill failed; will retry on next start", "error", err)
	} else if migrated > 0 {
		logger.Info("session backfill migrated sessions", "count", migrated)
	}

	boot, err := bootstrapAdmin(context.Background(), store, cfg.InitAdminToken)
	if err != nil {
		return err
	}
	// 启动安全自检：在初始管理员就绪后、开始监听前输出；计数失败仅告警，不阻断启动。
	counts, countsErr := model.CountSecretRows(context.Background(), store)
	logSecurityFindings(buildSecurityFindings(cfg, boot, counts, countsErr))

	// 配置了旧主密钥时启动后台在线轮换：在监听前开始，把旧密文逐步重加密为当前密钥。
	// defer 注册晚于 store.Close，LIFO 保证先停止轮换（cancel + 等待退出）再关库。
	defer startSecretRotation(store, secretRotationRetryInterval)()

	// 初始化阶段任何一步失败都会直接返回。每成功 Start 一个服务就登记幂等清理，
	// 按启动逆序执行且早于 store.Close 的 defer（LIFO），避免早期返回跳过排空、
	// 丢失缓冲的审计/日志行，也避免后台 goroutine 操作已关闭的 store。
	var cleanup []func(context.Context)
	addCleanup := func(fn func(context.Context)) { cleanup = append(cleanup, fn) }
	defer func() { runCleanup(cleanup) }()

	// 护栏引擎：全进程唯一实例。Start 首次加载快照失败必须拒绝启动——
	// 否则引擎会带着空快照静默运行（既没有 TTL 刷新，也没有运行记录写入器）。
	eng := guardrail.NewEngine(store)
	if err := eng.Start(context.Background()); err != nil {
		return fmt.Errorf("start guardrail engine: %w", err)
	}
	addCleanup(func(ctx context.Context) { stopGuardrail(ctx, eng) })
	// Agent 上下文策略引擎：全进程唯一实例。首次加载失败必须拒绝启动，
	// 否则策略快照长期为空且后台 TTL 刷新不会运行。
	agentContextEng := agentcontext.NewEngine(store)
	if err := agentContextEng.Start(context.Background()); err != nil {
		return fmt.Errorf("start agent context engine: %w", err)
	}
	defer agentContextEng.Stop()
	// User-Agent 规范化规则引擎：全进程唯一实例。首次加载失败必须拒绝启动，
	// 否则规则快照长期为空且后台 TTL 刷新不会运行。
	agentUAEng := agentua.NewEngine(store)
	if err := agentUAEng.Start(context.Background()); err != nil {
		return fmt.Errorf("start agent ua engine: %w", err)
	}
	defer agentUAEng.Stop()
	// Memory 集成：-memory=core 时校验 Core 凭据（不打印明文）、构造实时 TokenFunc、
	// 创建 Client 并启动绑定快照引擎；-memory=none 不构造/启动任何记忆组件，保持既有行为。
	var (
		memoryClient      *memory.Client
		memoryBindingEng  *memory.BindingEngine
		memoryProvisioner *memory.Provisioner
	)
	if cfg.Memory == "core" {
		var tokenFunc memory.TokenFunc
		if memCfg.CredentialID != 0 {
			// 启动期校验凭据存在、启用且首条 header 密钥可解密；错误信息不含明文。
			if _, err := model.ResolveCredentialSecret(context.Background(), store, memCfg.CredentialID); err != nil {
				return fmt.Errorf("resolve memory credential %d: %w", memCfg.CredentialID, err)
			}
			// 运行时每次 POST 实时解析（禁止快照）：凭据轮换/禁用无需重启。
			tokenFunc = func(ctx context.Context) (string, error) {
				secret, err := model.ResolveCredentialSecret(ctx, store, memCfg.CredentialID)
				if err != nil {
					return "", fmt.Errorf("%w: %w", memory.ErrCredentialUnavailable, err)
				}
				return secret, nil
			}
		}
		memoryClient = memory.NewClient(memCfg, tokenFunc)

		// 管理员 user_key 实时解析：凭据轮换/禁用无需重启，禁止缓存明文快照。
		adminUserKeyToken := func(ctx context.Context) (string, error) {
			return model.ResolveCredentialSecret(ctx, store, memCfg.AdminUserKeyCredentialID)
		}
		metaClient := memory.NewMetaClient(memCfg, tokenFunc)

		engineOpts := make([]memory.EngineOption, 0, 2)
		if memCfg.AutoProvision {
			sysKey, err := adminUserKeyToken(context.Background())
			if err != nil {
				return fmt.Errorf("resolve memory admin user key credential %d: %w", memCfg.AdminUserKeyCredentialID, err)
			}
			if sysKey == "" {
				return fmt.Errorf("resolve memory admin user key credential %d: credential is empty", memCfg.AdminUserKeyCredentialID)
			}
			// 启动期只读校验：确认该 user_key 有效且为 system_admin，避免开通时才发现权限不足。
			verifyCtx, cancelVerify := context.WithTimeout(context.Background(), 10*time.Second)
			verifyErr := verifyMemoryAdminUserKey(verifyCtx, metaClient, sysKey)
			cancelVerify()
			if verifyErr != nil {
				return verifyErr
			}
			engineOpts = append(engineOpts, memory.WithUserMappingStore(memoryUserMappingStore{store: store}))
			// memoryProvisioner 在下方构造；闭包内延迟读取局部变量，未初始化完成前安全跳过。
			engineOpts = append(engineOpts, memory.WithUnmappedOwnerHook(func(id uint) {
				if memoryProvisioner != nil {
					memoryProvisioner.Enqueue(id)
				}
			}))
		}
		// 内部专用 LLM key 排除与 AutoProvision 解耦：仅 core 模式即排除 memory-core-llm 与显式配置的 key。
		internalAPIKeyIDs := append([]uint(nil), memCfg.InternalAPIKeyIDs...)
		engineOpts = append(engineOpts, memory.WithInternalKeyResolver(func(ctx context.Context) ([]uint, error) {
			ids, err := listInternalMemoryLLMKeys(ctx, store)
			if err != nil {
				return nil, err
			}
			return append(ids, internalAPIKeyIDs...), nil
		}))

		// Memory 身份绑定引擎：全进程唯一实例。首次加载失败必须拒绝启动，
		// 否则绑定快照长期为空且后台 TTL 刷新不会运行。
		memoryBindingEng = memory.NewBindingEngine(memoryBindingStore{store: store}, 30*time.Second, engineOpts...)
		if err := memoryBindingEng.Start(); err != nil {
			return fmt.Errorf("start memory binding engine: %w", err)
		}
		defer memoryBindingEng.Stop()

		// auto_provision=false 时不构造、不启动开通器：避免任何 Core meta 请求与 pending 占位行，
		// 同时保持 memoryProvisioner 为 nil 使新增用户 hook 不挂载。
		if memoryProvisionerEnabled(cfg, memCfg) {
			memoryProvisioner = memory.NewProvisioner(memCfg, memory.ProvisionerDeps{
				Meta:           metaClient,
				Dir:            memoryUserDirectory{store: store},
				Repo:           memoryUserMappingRepo{store: store},
				AdminUserKeyFn: adminUserKeyToken,
				Reload:         memoryBindingEng.Reload,
			})
			memoryProvisioner.Start()
			addCleanup(func(ctx context.Context) { memoryProvisioner.Stop(ctx) })
		}
	}
	// 运行记录保留期（0 = 不清理）；保留期 > 0 时启动即清一次，此后每小时一次。
	// stop 由 defer 调用，保证任何返回路径都不留下操作已关闭 store 的 goroutine。
	stopGuardrailRunRetention := startGuardrailRunRetention(
		store,
		time.Duration(cfg.GuardrailRunRetentionDays)*24*time.Hour,
	)
	defer stopGuardrailRunRetention()

	// 计价数据源：数据面与计费写操作共用同一个实例，管理面写入后经它失效进程内缓存。
	billingSource := billing.NewStoreSource(store)
	// 同一个计价引擎同时用于同步记账与配额 cost 估算，避免两条路径的计价口径分叉。
	biller := billing.NewEngine(billingSource, loc)
	// 同步记账入口：计价、账本、outbox 与预占结算在同一事务内完成；派生投影由后台 worker 负责。
	usage := accounting.NewRecorder(store, biller)

	// 事件出口：装配进程内默认投递器（埋点方只调 event.Emit，未装配时为 no-op）。
	dispatcher := event.NewDispatcher(store, cfg.WebhookBuffer)
	// 投递记录保留期（0 天 = 不清理）；须在 Start 之前配置才会启用清理循环。
	dispatcher.SetDeliveryRetention(time.Duration(cfg.WebhookDeliveryRetentionDays) * 24 * time.Hour)
	dispatcher.Start()
	event.SetDefault(dispatcher)
	addCleanup(func(ctx context.Context) {
		event.SetDefault(nil)
		dispatcher.Stop(ctx)
	})

	// 通知服务：站内通知落库与邮件异步投递（保留期 <= 0 表示不清理历史通知）。
	// 须在告警评估器启动前装配为默认实例，否则启动首轮告警不会产生通知。
	smtpCfg := notify.SMTPConfig{
		Host:          cfg.SMTPHost,
		Port:          cfg.SMTPPort,
		Username:      cfg.SMTPUsername,
		Password:      cfg.SMTPPassword,
		From:          cfg.SMTPFrom,
		Security:      cfg.SMTPSecurity,
		PublicBaseURL: cfg.PublicBaseURL,
	}
	notifySvc := notify.NewService(store, time.Duration(cfg.NotificationRetentionDays)*24*time.Hour, smtpCfg)
	notifySvc.Start()
	notify.SetDefault(notifySvc)
	addCleanup(func(ctx context.Context) {
		notify.SetDefault(nil)
		notifySvc.Stop(ctx)
	})
	// 启动日志只报告邮件是否可用，绝不打印 SMTP 密码。
	logger.Info("notification email state", "smtp_configured", notify.SMTPConfigured(&smtpCfg))

	// 请求日志插件：装载原始配置（可能含 ES 凭据，绝不打印）、按名选择实现、启动异步写入器。
	// none 与其它实现走同一条 Open 路径；未知实现名由 Open 附上可用实现清单后拒绝启动。
	raw, err := requestlog.LoadRawConfig(cfg.RequestLogConfig, cfg.RequestLogConfigFile)
	if err != nil {
		return err
	}
	plugin, err := requestlog.Open(context.Background(), cfg.RequestLog, raw)
	if err != nil {
		return err
	}
	writer := requestlog.NewWriter(plugin)
	// R46：none 不启动 idle 写入器；停机时 Writer.Stop 内部仍会调用 Start 兜底排空，
	// 且 nonePlugin.Retention()==0 不会启动清理循环。非 none 才显式拉起消费者（R18）。
	if cfg.RequestLog != "none" {
		writer.Start()
	}
	addCleanup(func(ctx context.Context) { writer.Stop(ctx) })
	// R31：none 时传 nil，两个请求日志读接口不注册（返回 404，语义诚实）；
	// /version 的能力开关也由同一个 reader 判定，避免能力声明与路由注册不一致。
	var reader requestlog.Reader
	if cfg.RequestLog != "none" {
		reader = plugin
	}

	// Agent HTTPS 透明代理：仅配置 -proxy-addr 时构造处理器，随后与主 server 并行拉起独立监听；
	// 未配置时不构造任何代理字段/服务，也不生成 CA。代理请求日志复用同一写入器，
	// -request-log none 时传 nil 不采集（转发照常）。
	var agentProxy *proxy.ForwardProxy
	if cfg.ProxyAddr != "" {
		var proxySink requestlog.Sink
		if cfg.RequestLog != "none" {
			proxySink = writer
		}
		agentProxy, err = proxy.NewForwardProxy(store, eng, proxySink, int64(cfg.MaxRequestBodyMB)<<20)
		if err != nil {
			return fmt.Errorf("initialize agent proxy: %w", err)
		}
	}

	// 日志回调：装载原始配置（可能含 Langfuse 凭据，绝不打印）、按名选择实现、启动异步投递器。
	callbackRaw, err := callback.LoadRawConfig(cfg.CallbackConfig, cfg.CallbackConfigFile)
	if err != nil {
		return err
	}
	callbackPlugin, err := callback.Open(context.Background(), cfg.Callback, callbackRaw)
	if err != nil {
		return err
	}
	callbackDispatcher := callback.NewDispatcher(callbackPlugin)
	if cfg.Callback != "none" {
		callbackDispatcher.Start()
	}
	addCleanup(func(ctx context.Context) { callbackDispatcher.Stop(ctx) })
	// Memory 写侧回流：仅 -memory=core 且解析配置 Extract=true 时创建并启动 Dispatcher；
	// 插件直接构造（不走 callback.Register），与观测回调并行时经 Fanout 组装。
	var memoryDispatcher *callback.Dispatcher
	if memoryWriteEnabled(cfg, memCfg) {
		memoryPlugin := memory.NewPlugin(memoryClient, memoryBindingEng, memCfg)
		memoryDispatcher = callback.NewDispatcher(memoryPlugin)
		memoryDispatcher.Start()
	}
	// 中间件 sink 组合：-callback=none 时不把未启动的 callback Dispatcher 放进列表；
	// 空列表不挂中间件，1 个直传，2 个用 Fanout（callback 在前、memory 在后）。
	var callbackSink, memorySink callback.Sink
	if cfg.Callback != "none" {
		callbackSink = callbackDispatcher
	}
	if memoryDispatcher != nil {
		memorySink = memoryDispatcher
	}
	callbackSink = combineCallbackSinks(callbackSink, memorySink)

	mux := http.NewServeMux()
	// Prometheus 指标端点：与 /healthz、/version 同级，默认要求 admin token。
	metricsCollector := metrics.NewCollector()
	rules, err := metrics.LoadRules(cfg.AlertConfig, cfg.AlertConfigFile)
	if err != nil {
		return fmt.Errorf("load alert rules: %w", err)
	}
	mux.Handle("GET /metrics", metricsHandler(store, cfg.MetricsPublic, metricsCollector))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	// 构建信息：免鉴权公开，供运维脚本与镜像核对；不含配置、依赖或内部端点，
	// 仅附带可选能力开关（features）供前端隐藏未启用的入口。
	mux.HandleFunc("GET /version", versionHandler(reader))

	// Responses 有状态能力：站点级存储开关 + 保留期清理循环（保留期 0 = 永不清理）。
	proxyHandler := proxy.NewHandler(store, usage, cfg.QuotaExceededStatus)
	// 限流与路由运行态共享同一个 Redis client；未配置 URL 时各自退化为进程内实现。
	var redisClient *redis.Client
	if cfg.RedisURL != "" {
		opts, err := redis.ParseURL(cfg.RedisURL)
		if err != nil {
			return fmt.Errorf("parse redis url: %w", err)
		}
		// 开启后 ctx deadline 才会成为 socket 读写 deadline，限流与指标的超时方能生效。
		opts.ContextTimeoutEnabled = true
		redisClient = redis.NewClient(opts)
		pingCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := redisClient.Ping(pingCtx).Err(); err != nil {
			logger.Warn("redis ping failed; shared rate-limit/routing state will fail open until redis recovers", "error", err)
		}
		cancel()
	} else {
		logger.Info("redis is not configured; alert evaluation runs in single-instance mode")
	}
	// 告警聚合器：client 为 nil 时 NewAggregator 返回 nil 指针，若直接赋给接口参数会得到
	// 「非 nil 接口持有 nil 指针」，评估器会误判为集群模式，故仅在有 Redis 时装配。
	instance := metrics.NewInstanceID()
	var agg metrics.AlertAggregator
	if redisClient != nil {
		agg = metrics.NewAggregator(redisClient, instance)
	}
	eval := metrics.NewEvaluator(metricsCollector, rules, agg, instance)
	// 告警事件转成站内通知与邮件：必须在 Start 前装配。
	eval.SetAlertNotifier(notifySvc)
	metricsCollector.SetRequestHook(eval.OnRequest)
	usage.SetObserver(metricsCollector)
	proxyHandler.SetMetricsObserver(metricsCollector)
	eval.Start()
	addCleanup(func(ctx context.Context) { eval.Stop(ctx) })
	// 成本告警评估器：同样在 Start 前装配通知订阅方，评估循环按固定周期评估并驱动状态机。
	finopsEval := finops.NewEvaluator(store)
	finopsEval.SetNotifier(notifySvc)
	finopsEval.Start()
	addCleanup(func(ctx context.Context) { finopsEval.Stop(ctx) })
	logger.Info("finops cost alert evaluator started")
	// 可逆令牌化的映射存储：未配主密钥时 NewWithClient 返回 nil（tokenize 全量降级为
	// 不可逆 mask）；单实例且未配 Redis 时回退内存实现并告警。注入后 Reload 一次，
	// 让本次加载的快照条目拿到 vault（引擎首次 Start 早于此处）。
	vault := tokenvault.NewWithClient(redisClient)
	if vault != nil {
		eng.SetTokenVault(vault)
		if err := eng.Reload(context.Background()); err != nil {
			return fmt.Errorf("reload guardrail engine after tokenvault wiring: %w", err)
		}
		defer func() {
			if err := vault.Close(); err != nil {
				logger.Warn("tokenvault close failed", "error", err)
			}
		}()
	}
	var rl ratelimit.Limiter
	if redisClient != nil {
		rl = ratelimit.NewWithClient(redisClient)
	} else {
		logger.Info("redis is not configured; rate limits are enforced per instance only")
		rl = ratelimit.NewMemory()
	}
	defer rl.Close()
	proxyHandler.SetRateLimiter(rl)
	// 登录限流使用独立实例：登录 scope 键可由未认证请求控制，不能与数据面共享内存桶表，
	// 否则淘汰登录桶可能重置已认证的代理限流计数。Redis 模式下复用同一 client 跨副本共享。
	loginLimiter := ratelimit.NewMemory()
	if redisClient != nil {
		loginLimiter = ratelimit.NewWithClient(redisClient)
	}
	defer loginLimiter.Close()
	// 路由运行态指标借用同一个 client；nil 时返回内存实现，Close 不关闭借用 client。
	routeMetrics := routemetrics.NewWithClient(redisClient)
	if redisClient != nil {
		defer redisClient.Close()
	}
	defer routeMetrics.Close()
	proxyHandler.SetRouterMetrics(routeMetrics)
	// 路由决策缓存：按分类频率复用上次选中的候选。nil client 时返回内存实现，
	// Close 不关闭借用的 client（与路由运行态指标同口径）。
	routeCache := routecache.NewWithClient(redisClient)
	defer routeCache.Close()
	proxyHandler.SetRouteCache(routeCache)
	proxyHandler.SetGuardrailEngine(eng)
	proxyHandler.SetAgentContextEngine(agentContextEng)
	proxyHandler.SetAgentUAEngine(agentUAEng)
	// Memory 读侧注入：仅 -memory=core 且配置 Inject=true 时构造并装配；-memory=none 或
	// Inject=false 不构造注入器，数据面行为与改动前一致。
	if cfg.Memory == "core" && memCfg.Inject {
		proxyHandler.SetMemoryInjector(memory.NewInjector(memoryClient, memoryBindingEng, memCfg))
	}
	// auto 伪模型路由取价目：与记账共用同一个 billingSource，复用其缓存与失效机制。
	proxyHandler.SetAutoPriceSource(billingSource)
	proxyHandler.SetQuotaCostEstimator(biller)
	proxyHandler.SetQuotaFailOpen(cfg.QuotaFailOpen)
	proxyHandler.SetMaxRequestBodyBytes(int64(cfg.MaxRequestBodyMB) << 20)
	if err := proxyHandler.SetResponseStorage(cfg.AllowResponseStorage); err != nil {
		return fmt.Errorf("configure response storage: %w", err)
	}
	if err := proxyHandler.SetResponseBackgroundTimeout(cfg.ResponseBackgroundTimeout); err != nil {
		return fmt.Errorf("configure response background timeout: %w", err)
	}
	proxyHandler.StartResponseRetention(time.Duration(cfg.ResponseRetentionDays) * 24 * time.Hour)
	defer proxyHandler.StopResponseRetention()
	proxyHandler.Register(mux)
	// 供应商前缀的批处理别名用独立 mux 装配：首段通配模式与 /admin/ 等子树冲突，
	// 由根兜底 handler 按匹配到的 pattern 分发，具体 pattern 仍由根 mux 优先接管。
	batchAliases := http.NewServeMux()
	proxyHandler.RegisterBatchProviderAliases(batchAliases)
	// MCP 网关：在 proxy.NewHandler 之后装配，注册表、下游路由与审计写入器始终装配；
	// 没有登记任何 MCP 服务器时只是空注册表，不影响既有数据面。
	// 管理面路由由下方在管理助手 Runtime 就绪后统一经 admin.Register 注册，同时传入护栏引擎、
	// Agent 上下文引擎与 User-Agent 规则引擎，以注册 /admin/guardrails/*、运行记录、
	// /admin/agent-context/* 路由并支持设置里的规则热更新。
	// Memory 绑定刷新回调仅在 -memory=core 时经 adminOpts 以 WithMemoryBindingChanged 注入，
	// 使绑定写操作即时刷新快照；-memory=none 不注入任何记忆装配项。
	agw := agentgw.NewGateway(store)
	// 代理启用状态与路由策略能力随 adminOpts 一并传给受限工具 mux 与主 mux 两次注册，避免任一处漏掉。
	// 路由策略目录与预览由数据面实现、管理面经 RegisterOption 桥接，避免管理面依赖数据面内部结构。
	adminOpts := []admin.RegisterOption{
		admin.WithAgentProxyEnabled(cfg.ProxyAddr != ""),
		admin.WithRouterStrategies(proxyHandler),
		admin.WithRouterPreviewer(proxyHandler),
		admin.WithSMTP(smtpCfg),
	}
	if memoryBindingEng != nil {
		adminOpts = append(adminOpts, admin.WithMemoryBindingChanged(memoryBindingEng.Reload))
	}
	if memoryProvisioner != nil {
		adminOpts = append(adminOpts, admin.WithMemoryUserCreated(memoryProvisioner.Enqueue))
	}
	userapiOpts := []userapi.Option{
		userapi.WithAgentIconsProvider(agentUAEng.Profiles),
		userapi.WithOIDC(userapi.OIDCConfig{
			Enabled:       cfg.OIDCEnabled,
			IssuerURL:     cfg.OIDCIssuerURL,
			ClientID:      cfg.OIDCClientID,
			ClientSecret:  cfg.OIDCClientSecret,
			DisplayName:   cfg.OIDCDisplayName,
			PublicBaseURL: cfg.PublicBaseURL,
		}),
	}
	if memoryProvisioner != nil {
		userapiOpts = append(userapiOpts, userapi.WithUserCreatedHook(memoryProvisioner.Enqueue))
	}
	gw, err := registerMCPGateway(context.Background(), mux, store, billingSource, reader, cfg, eng, agentContextEng, agw, agentUAEng, adminOpts...)
	if err != nil {
		return err
	}
	addCleanup(func(ctx context.Context) {
		if err := gw.Close(ctx); err != nil {
			logger.Warn("mcp gateway close incomplete", "error", err)
		}
		if err := agw.Stop(ctx); err != nil {
			logger.Warn("agent gateway stop incomplete", "error", err)
		}
	})
	// 管理助手：工具目录、受限工具 mux 与运行时。
	// 受限 mux 只注册目录操作路由，复用管理面/用户面 handler（各自鉴权中间件仍生效），
	// 并把 /admin/assistant/*、/v1、/ui、/mcp、/a2a 等非目录路径排除在工具可达范围外。
	// 模型调用经进程内 Transport 打内层根 mux（不经过外层 requestlog/callback/metrics 中间件）。
	catalog, err := assistant.DefaultCatalog()
	if err != nil {
		return fmt.Errorf("initialize assistant catalog: %w", err)
	}
	restrictedAdminMux := http.NewServeMux()
	admin.Register(restrictedAdminMux, store, billingSource, reader, gw, eng, agw, agentContextEng, agentUAEng, adminOpts...)
	restrictedUserMux := http.NewServeMux()
	userapi.Register(restrictedUserMux, store, loginLimiter, userapiOpts...)
	toolHandler := assistant.NewRestrictedMux(catalog, restrictedAdminMux, restrictedUserMux)
	rt, err := assistant.NewRuntime(assistant.RuntimeDeps{
		Store:        store,
		Catalog:      catalog,
		ModelHandler: mux,
		ToolHandler:  toolHandler,
	})
	if err != nil {
		return fmt.Errorf("initialize assistant runtime: %w", err)
	}
	// 启动一次性恢复：上次进程异常退出遗留的 running 运行/过期审批在监听前处理。
	recoverCtx, cancelRecover := context.WithTimeout(context.Background(), assistantStartupRecoveryTimeout)
	if err := rt.Service.RecoverStale(recoverCtx); err != nil {
		logger.Warn("assistant startup recovery incomplete", "error", err)
	}
	cancelRecover()
	stopAssistantCleanup := assistant.StartCleanupLoop(context.Background(), rt.Service, assistantCleanupInterval)
	defer stopAssistantCleanup()
	// 派生投影 worker 放所有可能失败的初始化之后再启动，启动失败路径不会遗留后台 goroutine；
	// 停机时在共享 shutdownCtx 下于数据面排空后停止（见下方 stopGuardrail 之后）。
	usageWorker := accounting.NewWorker(store)
	usageWorker.Start()
	addCleanup(func(ctx context.Context) { usageWorker.Stop(ctx) })
	admin.Register(mux, store, billingSource, reader, gw, eng, agw, agentContextEng, agentUAEng, append(adminOpts, admin.WithAssistant(rt.Service))...)
	userapi.Register(mux, store, loginLimiter, userapiOpts...)

	// 管控 WebUI：静态资源挂在 /ui/，根路径跳转过去；根兜底分发供应商前缀的批处理别名、Files 与 Tools 路由，
	// 其余未匹配路径保持 404。
	mux.Handle("/ui/", webui.Handler())
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/ui/", http.StatusFound)
			return
		}
		if _, pattern := batchAliases.Handler(r); pattern != "" {
			batchAliases.ServeHTTP(w, r)
			return
		}
		if proxyHandler.HandleFilesPrefixed(w, r) {
			return
		}
		if proxyHandler.HandleToolsPrefixed(w, r) {
			return
		}
		http.NotFound(w, r)
	})

	// R2：在构造 http.Server 之前确定 Handler，不在构造后再赋值。
	// 回调必须在 requestlog 外层：先由它设置请求 ID，内层 requestlog 复用同一个 ID。
	var handler http.Handler = mux
	if cfg.RequestLog != "none" {
		handler = requestlog.Middleware(handler, writer, int64(cfg.MaxRequestBodyMB)<<20)
	}
	if callbackSink != nil {
		handler = callback.Middleware(handler, callbackSink)
	}
	// 指标中间件置于最外层：保证观测到客户端实际看到的状态码与完整墙钟耗时，
	// 且不依赖 -request-log / -callback 开关，默认部署始终生效。
	handler = metrics.Middleware(handler, metricsCollector)

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	// 代理监听是独立 http.Server：只受理代理语义，不注册主 mux 路由、不套主 mux 中间件。
	var proxySrv *http.Server
	if agentProxy != nil {
		proxySrv = &http.Server{
			Addr:              cfg.ProxyAddr,
			Handler:           agentProxy,
			ReadHeaderTimeout: 10 * time.Second,
		}
		// http.Server.Shutdown 不跟踪也不关闭 hijack 的连接：注册回调在停机时关闭在途隧道与 inspect 连接。
		proxySrv.RegisterOnShutdown(agentProxy.Close)
	}
	debugSrv, err := debugsrv.Start(cfg.DebugAddr)
	if err != nil {
		return fmt.Errorf("start debug server: %w", err)
	}
	if debugSrv != nil {
		addCleanup(func(ctx context.Context) { _ = debugSrv.Shutdown(ctx) })
		logger.Info("pprof debug server listening", "addr", debugSrv.Addr())
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 缓冲至少为 2：主 server 与代理 server 任一监听失败都需能投递而不阻塞。
	errCh := make(chan error, 2)
	go func() {
		logger.Info(
			"gateway listening",
			"addr",
			cfg.Addr,
			"db_type",
			cfg.DBType,
			"timezone",
			cfg.Timezone,
			"allow_private_upstreams",
			cfg.AllowPrivateUpstreams,
			"allow_response_storage",
			cfg.AllowResponseStorage,
			"response_retention_days",
			cfg.ResponseRetentionDays,
			"response_background_timeout",
			cfg.ResponseBackgroundTimeout.String(),
			"guardrail_run_retention_days",
			cfg.GuardrailRunRetentionDays,
			"request_log",
			cfg.RequestLog,
			"callback",
			cfg.Callback,
			"memory",
			cfg.Memory,
			"metrics_public",
			cfg.MetricsPublic,
			"quota_fail_open",
			cfg.QuotaFailOpen,
			// 配置条数；评估器还会剔除带模型过滤的规则，故不等于实际生效条数。
			"alert_rules_configured",
			len(rules),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	// 代理监听与主 server 并行启动：任一监听失败都按启动失败处理（同一 errCh）。
	if proxySrv != nil {
		go func() {
			logger.Info("agent proxy listening", "addr", cfg.ProxyAddr)
			if err := proxySrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	// 监听失败也要走同一条停机序列：否则 eng.Stop 被跳过，运行记录写入器不排空，
	// 尾部审计静默丢失。错误在序列跑完后原样返回。
	var runErr error
	select {
	case err := <-errCh:
		runErr = err
	case <-ctx.Done():
	}

	// 优雅停机：停新请求 → 关闭 MCP 下游会话并排空审计队列 → 排空请求日志与回调事件 →
	// 停告警与成本告警评估循环 → 卸载事件投递器 → 卸载通知服务并等待邮件 worker 退出 →
	// 排空护栏运行记录、停止用量派生投影 worker 并排空事件队列（共用同一 10s 停机预算）→ 退出。
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// 助手清理循环先停；随后取消在途运行并等待生命周期收尾（done 事件促使 SSE handler 结束），
	// 之后 srv.Shutdown 才能在预算内排空 HTTP 请求（顺序反了会等 SSE 超时）。
	stopAssistantCleanup()
	if err := rt.Service.Shutdown(shutdownCtx); err != nil {
		logger.Warn("assistant service shutdown incomplete", "error", err)
	}
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// 仍有在途请求（如长流式连接）未结束：超时后放行，由进程退出终止。
		logger.Warn("http server shutdown incomplete", "error", err)
	}
	// 代理监听在 srv.Shutdown 之后、同一 10s 停机预算内关闭；失败仅告警。
	// 代理会 hijack CONNECT 连接，Shutdown 只关闭监听与空闲连接，因此在同一预算内再同步 Close 一次，
	// 关闭所有在途 tunnel 与 inspect 连接（Close 幂等且不阻塞）。
	if proxySrv != nil {
		if err := proxySrv.Shutdown(shutdownCtx); err != nil {
			// 仍有未 hijack 的在途请求或连接未结束：超时后放行，由进程退出终止。
			logger.Warn("agent proxy shutdown incomplete", "error", err)
		}
		agentProxy.Close()
	}
	// 关闭 MCP 下游会话并排空审计队列：与其余 Stop 共用同一 10s 停机预算；
	// 未启用时只构造了空骨架，仍走同一条排空路径。
	if err := gw.Close(shutdownCtx); err != nil {
		logger.Warn("mcp gateway close incomplete", "error", err)
	}
	// 停止 Agent 调用审计写入器并等待排空；与其余 Stop 共用同一 10s 停机预算。
	if err := agw.Stop(shutdownCtx); err != nil {
		logger.Warn("agent gateway stop incomplete", "error", err)
	}
	// 排空请求日志：与其余 Stop 共用同一 10s 停机预算；plugin.Close() 由 writer.Stop 负责。
	writer.Stop(shutdownCtx)
	// 排空回调事件：callbackDispatcher.Stop 负责 Close 插件，同样受停机预算约束。
	callbackDispatcher.Stop(shutdownCtx)
	// 排空 Memory 回流事件：按同一停机预算在观测回调之后调用；未启用时不执行。
	if memoryDispatcher != nil {
		memoryDispatcher.Stop(shutdownCtx)
	}
	// 停止 Memory 按用户开通器：与上面组件共用同一停机预算，且早于 store.Close。
	if memoryProvisioner != nil {
		memoryProvisioner.Stop(shutdownCtx)
	}
	// 评估循环停止后才能卸载事件投递器，否则最后一轮 alert 事件会落到 no-op 出口。
	eval.Stop(shutdownCtx)
	// 先停成本告警评估循环，再卸载事件投递器，保证最后一轮告警事件与通知出口仍可用。
	finopsEval.Stop(shutdownCtx)
	event.SetDefault(nil)
	// 卸载通知默认实例并等待邮件 worker 退出（共用同一 10s 停机预算，先于 store 关闭）。
	notify.SetDefault(nil)
	notifySvc.Stop(shutdownCtx)
	// 共用同一 10s 预算，且排在 srv.Shutdown 排空数据面 handler 之后：
	// 先排空 logging_only 队列，再停引擎运行记录写入器（顺序见 stopGuardrail）。
	stopGuardrail(shutdownCtx, eng)
	// 派生投影 worker 放在 srv.Shutdown 排空数据面 handler 之后停止，仍共用同一 10s 预算。
	usageWorker.Stop(shutdownCtx)
	dispatcher.Stop(shutdownCtx)
	memoryDropped := int64(0)
	if memoryDispatcher != nil {
		memoryDropped = memoryDispatcher.Dropped()
	}
	logger.Info("stopped",
		"webhook_dropped", dispatcher.Dropped(),
		"request_log_dropped", writer.Dropped(),
		"callback_dropped", callbackDispatcher.Dropped(),
		"memory_dropped", memoryDropped,
		"mcp_dropped", gw.Dropped(),
	)
	return runErr
}

// metricsHandler 装配 /metrics：默认经 admin 鉴权，显式 public 时免鉴权供内网抓取。
func metricsHandler(store *model.Store, public bool, c *metrics.Collector) http.Handler {
	if public {
		return c.Handler()
	}
	return auth.RequireAdmin(store, c.Handler())
}

// runCleanup 按启动逆序执行已登记的幂等清理，共用同一个停机预算；
// 正常停机序列已跑过的 Stop 会立即返回，早期错误返回时则负责排空缓冲与停 goroutine。
func runCleanup(cleanup []func(context.Context)) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i := len(cleanup) - 1; i >= 0; i-- {
		cleanup[i](ctx)
	}
}

// guardrailRunPruneInterval 是护栏运行记录的清理周期（与 webhook 投递记录清理一致，每小时一次）。
const guardrailRunPruneInterval = time.Hour

// stopGuardrail 执行护栏侧的停机序列：先排空 logging_only 队列，再停引擎。
//
// eng.Stop 只排空 guardrail_runs 写入器；LoggingDispatcher 是独立的有界队列，
// 不排空它的话尾部日志副本审计会静默丢失。顺序不可交换：dispatcher 的异步扫描
// 还会写运行记录，必须先等它跑完再 close 运行记录队列。两者共用停机 ctx 预算，
// 错误只记 Warn，不中断其余 shutdown 步骤。
func stopGuardrail(ctx context.Context, eng *guardrail.Engine) {
	if err := eng.LoggingDispatcher().Stop(ctx); err != nil {
		logger.Warn("guardrail logging dispatcher drain incomplete", "error", err)
	}
	if err := eng.Stop(ctx); err != nil {
		logger.Warn("guardrail engine stop incomplete", "error", err)
	}
}

// guardrailRunPruneStopTimeout 是清理循环退出等待的兜底上界：
// 这个 defer 在 10s 停机预算之外执行，不能让底层驱动忽略 cancel 时无限挂住 run()。
const guardrailRunPruneStopTimeout = 5 * time.Second

// startGuardrailRunRetention 在 retention > 0 时启动过期运行记录清理循环。
// 返回停用函数（cancel + 有界等待 goroutine 退出），由调用方 defer；≤ 0 时不启动任何 goroutine。
// 清理 DB 调用必须带可取消的 ctx：cancel 能中止在途 DELETE，循环才会及时退出
// （既有 prune 循环用 Background 但不等待 goroutine，等待方不能照抄）。
func startGuardrailRunRetention(store *model.Store, retention time.Duration) func() {
	if retention <= 0 {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	// 启动即清一次（覆盖停机期间累积的旧记录），不依赖 goroutine 的调度时序；
	// 形态照 event/dispatcher.go 的 pruneLoop（周期清理 + 失败只 logger.Warn）。
	pruneGuardrailRuns(ctx, store, retention)
	go func() {
		defer close(done)
		ticker := time.NewTicker(guardrailRunPruneInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				pruneGuardrailRuns(ctx, store, retention)
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(guardrailRunPruneStopTimeout):
			logger.Warn("guardrail run retention loop did not stop in time")
		}
	}
}

// pruneGuardrailRuns 删除创建时间早于「现在 − 保留期」的运行记录；失败只记 Warn（不中断循环）。
func pruneGuardrailRuns(ctx context.Context, store *model.Store, retention time.Duration) {
	before := time.Now().UTC().Add(-retention)
	n, err := store.DeleteGuardrailRunsBefore(ctx, before)
	if err != nil {
		logger.Warn("prune guardrail runs failed", "error", err)
		return
	}
	if n > 0 {
		logger.Info("pruned guardrail runs", "rows", n, "retention", retention.String())
	}
}

// loadMemoryConfig 按启动期口径加载并校验 Memory Core 配置：仅 -memory=core 时读取原始配置
// （内联/文件，文件优先）并严格解析；ParseConfig 允许空 endpoint（供 {} 缺省归一），这里在
// core 模式下额外拒绝空 endpoint。none 模式返回零值配置，不触碰任何记忆配置。
func loadMemoryConfig(cfg *config.Config) (memory.Config, error) {
	if cfg == nil || cfg.Memory != "core" {
		return memory.Config{}, nil
	}
	raw, err := callback.LoadRawConfig(cfg.MemoryConfig, cfg.MemoryConfigFile)
	if err != nil {
		return memory.Config{}, fmt.Errorf("load memory config: %w", err)
	}
	parsed, err := memory.ParseConfig(raw)
	if err != nil {
		return memory.Config{}, err
	}
	if parsed.Endpoint == "" {
		return memory.Config{}, errors.New("memory endpoint is required when -memory=core")
	}
	return parsed, nil
}

// memoryWriteEnabled 判断是否应构造并启动 Memory 写侧 Dispatcher 与采集中间件：
// 仅 -memory=core 且解析配置 Extract=true 时启用；-memory=none 或 Extract=false 均不启用。
func memoryWriteEnabled(cfg *config.Config, memCfg memory.Config) bool {
	return cfg != nil && cfg.Memory == "core" && memCfg.Extract
}

// combineCallbackSinks 组合数据面采集中间件的 sink 列表：nil 项跳过；空列表返回 nil
// （调用方不挂 callback.Middleware）；1 个直接返回；2 个用 Fanout 依次转发。
// 用于同时启用观测回调与 Memory 回流，以及仅启用其一的装配场景。
func combineCallbackSinks(sinks ...callback.Sink) callback.Sink {
	active := make([]callback.Sink, 0, len(sinks))
	for _, sink := range sinks {
		if sink != nil {
			active = append(active, sink)
		}
	}
	switch len(active) {
	case 0:
		return nil
	case 1:
		return active[0]
	default:
		return callback.NewFanout(active...)
	}
}

// memoryBindingStore 把 model.Store 的未软删绑定列表适配为 memory.Store，
// 让 internal/memory 不依赖 internal/model。
type memoryBindingStore struct {
	store *model.Store
}

// ListBindings 读取全部未软删绑定并逐字段转换为 memory.Binding 快照行。
func (s memoryBindingStore) ListBindings(ctx context.Context) ([]memory.Binding, error) {
	rows, err := s.store.ListMemoryBindings(ctx)
	if err != nil {
		return nil, err
	}
	bindings := make([]memory.Binding, 0, len(rows))
	for i := range rows {
		row := &rows[i]
		bindings = append(bindings, memory.Binding{
			APIKeyID:     row.APIKeyID,
			MemoryUserID: row.MemoryUserID,
			TeamID:       row.TeamID,
			AgentID:      row.AgentID,
			TaskID:       row.TaskID,
			Enabled:      row.Enabled,
		})
	}
	return bindings, nil
}

// verifyMemoryAdminUserKey 通过只读 auth/verify 校验 sysKey 是有效的 system_admin user_key。
// auth/verify 只校验 Layer 1 Bearer（由 MetaClient 的 tokenFunc 注入），不携带 x-tdai-user-key。
func verifyMemoryAdminUserKey(ctx context.Context, metaClient *memory.MetaClient, sysKey string) error {
	data, err := metaClient.PostMeta(ctx, "/v3/meta/auth/verify", map[string]any{"user_key": sysKey}, "")
	if err != nil {
		return fmt.Errorf("verify memory admin user key: %w", err)
	}
	var parsed struct {
		Valid bool `json:"valid"`
		User  struct {
			UserType string `json:"user_type"`
		} `json:"user"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return fmt.Errorf("decode memory auth/verify response: %w", err)
	}
	if !parsed.Valid || parsed.User.UserType != "system_admin" {
		return errors.New("memory admin_user_key_credential_id does not reference a system_admin user key")
	}
	return nil
}

// registerMCPGateway 装配 MCP/Agent 网关并注册其运行时路由，返回 MCP Gateway 供停机排空。
//
// 管理面路由由 run() 在管理助手 Runtime 就绪后统一经 admin.Register 注册（主 mux 传真实助手
// 服务；受限工具 mux 只注册目录对应的路由）；MCP 网关始终装配，初始化失败时拒绝启动。
func registerMCPGateway(
	ctx context.Context,
	mux *http.ServeMux,
	store *model.Store,
	src *billing.StoreSource,
	logs requestlog.Reader,
	cfg *config.Config,
	guardrails *guardrail.Engine,
	agentContext *agentcontext.Engine,
	agw *agentgw.Gateway,
	agentUA *agentua.Engine,
	adminOpts ...admin.RegisterOption,
) (*mcp.Gateway, error) {
	gw := mcp.NewGateway(store)
	// 内置 OpenAPI 服务器经进程内处理器调用本进程根 mux；必须在路由注册前注入。
	gw.SetInProcHandler(mux)
	// 内置记录先行 ensure，失败只告警不阻断启动；同名 manual 行存在时 ensure 会跳过。
	if err := mcp.EnsureBuiltinMCPServer(ctx, store); err != nil {
		logger.Warn("ensure builtin MCP server failed; continuing startup", "error", err)
	}
	if err := gw.ReloadRegistry(ctx); err != nil {
		return nil, fmt.Errorf("initialize mcp gateway: %w", err)
	}
	// 注册表初始化之后、路由注册之前做一次启动期清单同步；来源策略对管理面 import 也生效。
	syncStartupMCPManifest(ctx, gw, cfg)
	// 内置规格快照必须在来源策略装配之后、路由注册之前装入。
	gw.LoadBuiltinSpecSnapshots(ctx)
	gw.Register(mux)
	gw.Start(cfg.MCPCallRetentionDays)
	if agw != nil {
		if err := agw.ReloadRegistry(ctx); err != nil {
			// gw.Start 已拉起审计写入器与注册表刷新；错误路径必须就地关闭，
			// 否则调用方拿不到 gw 句柄，无法排空已缓冲的审计行。
			if closeErr := gw.Close(ctx); closeErr != nil {
				logger.Warn("mcp gateway close incomplete", "error", closeErr)
			}
			return nil, fmt.Errorf("initialize agent gateway: %w", err)
		}
		agw.Register(mux)
		agw.Start(cfg.AgentCallRetentionDays)
	}
	return gw, nil
}

// assistantCleanupInterval 是管理助手后台清理（过期审批/死运行/资源保留）的周期。
const assistantCleanupInterval = 15 * time.Minute

// assistantStartupRecoveryTimeout 是启动时一次性恢复（死运行/过期审批清理）的超时上限。
const assistantStartupRecoveryTimeout = 10 * time.Second

// syncStartupMCPManifest 装配进程级来源校验器并做一次启动期清单收敛。
// 清单不可读/不可解析、单条 spec 失败与同步错误只记结构化日志，绝不阻断启动；
// 清单为空时只装配来源策略（URL-only 或受信 root），不触发停用与授权清理。
func syncStartupMCPManifest(ctx context.Context, gw *mcp.Gateway, cfg *config.Config) {
	source := &mcp.SpecSource{
		SpecRoot:              cfg.MCPOpenAPISpecRoot,
		AllowPrivateUpstreams: cfg.AllowPrivateUpstreams,
		BuiltinSpec:           openapispec.BuiltinOpenAPISnapshot(),
	}
	gw.SetSpecSource(source)
	if cfg.MCPOpenAPIManifest == "" {
		return
	}
	// 清单是受信配置：先校验权限/属主/符号链接再有界读，畸形清单只记结构化错误并跳过同步。
	data, err := source.ReadManifest(cfg.MCPOpenAPIManifest)
	if err != nil {
		logger.Warn("startup OpenAPI manifest is unreadable", "reason", "manifest_read", "error", err)
		return
	}
	sources, err := mcp.ParseManifest(data)
	if err != nil {
		logger.Warn("startup OpenAPI manifest is invalid", "reason", "manifest_parse", "error", err)
		return
	}
	// actor=system/startup 的进程内首次同步会删除 manifest 行的旧密钥授权（关闭停机窗口）。
	result, err := gw.SyncManifest(ctx, sources, "system/startup")
	if err != nil {
		logger.Warn("startup OpenAPI manifest sync failed", "reason", "sync_failed", "error", err)
		// Warn 已发且结果不可用：不再打 "sync finished"，避免日志被误读为同步成功。
		return
	}
	for _, message := range result.Errors {
		logger.Warn("startup OpenAPI manifest source skipped", "reason", "source_skipped", "message", message)
	}
	logger.Info("startup OpenAPI manifest sync finished", "declared", len(sources),
		"created", result.Created, "updated", result.Updated,
		"disabled", result.Disabled, "skipped", result.Skipped)
}

// bootstrapAdmin 确保存在初始管理员：
//   - 已存在任一 admin：跳过（指定了 -init-admin-token 时仅提示忽略）；
//   - 不存在：使用指定 token 创建，或自动生成并打印一次（明文不落库）。
//
// 返回实际采取的处置（existing / configured / generated），供启动安全自检报告使用。
func bootstrapAdmin(ctx context.Context, store *model.Store, initToken string) (bootstrapOutcome, error) {
	n, err := store.CountUsersByRole(ctx, model.RoleAdmin)
	if err != nil {
		return "", err
	}
	if n > 0 {
		if initToken != "" {
			logger.Info("admin already exists, -init-admin-token ignored")
		}
		return bootstrapExisting, nil
	}

	token := initToken
	generated := false
	if token == "" {
		t, _, _, err := model.GenerateToken(model.TokenPrefixAccess)
		if err != nil {
			return "", err
		}
		token = t
		generated = true
	}
	admin := &model.User{
		Username:     "admin",
		Role:         model.RoleAdmin,
		Enabled:      true,
		APITokenHash: model.HashToken(token),
	}
	if err := store.CreateUser(ctx, admin); err != nil {
		return "", fmt.Errorf("create bootstrap admin: %w", err)
	}
	if generated {
		fmt.Printf("initial admin token (shown once): %s\n", token)
		logger.Info("bootstrap admin created", "token", "generated")
		return bootstrapGenerated, nil
	}
	logger.Info("bootstrap admin created", "token", "from -init-admin-token")
	return bootstrapConfigured, nil
}
