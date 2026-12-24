package main

import (
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/nczz/kiro-discord-bot/a2a"
	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/bot"
	"github.com/nczz/kiro-discord-bot/internal/opsreport"
	"github.com/nczz/kiro-discord-bot/internal/paths"
)

type A2AConfig = a2a.Config
type botWebShareConfig = bot.WebShareConfig

type Config struct {
	DiscordToken         string
	KiroCLIPath          string
	KiroAgentEngine      acp.KiroAgentEngine
	OMPPath              string
	OMPProfile           string
	OMPSessionDir        string
	AgentEngine          string
	AgentEnginesEnabled  string
	DefaultCWD           string
	AllowedCwdRoots      string
	AskTimeoutSec        int
	QueueBufferSize      int
	DataDir              string
	StreamUpdateSec      int
	DiscordGuildID       string
	KiroModel            string
	HeartbeatSec         int
	AttRetainDays        int
	AttachmentMaxBytes   int64
	CronTimeoutMin       int
	CronTimezone         string
	UsageTimezone        string
	UsageRetentionMonths int
	BotLocale            string
	DownloadTimeoutSec   int
	ThreadAutoArchive    int
	ThreadAgentMax       int
	ThreadAgentIdleSec   int
	ChannelAgentIdleSec  int
	AgentCapacityMode    string
	MaxScannerBuffer     int // bytes, scanner buffer upper limit for kiro-cli stdout
	AgentProfile         string
	TrustAllTools        bool
	TrustTools           string
	PreflightMode        string
	BotPeers             string
	BotGMUserIDs         string
	GatewayWatchdog      bot.GatewayWatchdogConfig
	OpsReport            opsreport.Config
	UsageCreditUSDRate   float64
	UsageLimitDailyUSD   float64
	UsageLimitWeeklyUSD  float64
	UsageLimitMonthlyUSD float64
	AuditEnabled         bool
	AuditDBPath          string
	AuditRetentionDays   int
	AuditQueueSize       int
	AuditRecordContent   bool
	AuditRecordTyping    bool
	STTEnabled           bool
	STTProvider          string
	STTAPIKey            string
	STTModel             string
	STTLanguage          string
	STTMaxDurationSec    int
	A2A                  A2AConfig
	WebShare             botWebShareConfig
}

func loadConfig() *Config {
	cfg := &Config{
		DiscordToken:         mustEnv("DISCORD_TOKEN"),
		KiroCLIPath:          envOr("KIRO_CLI_PATH", "kiro-cli"),
		KiroAgentEngine:      mustKiroAgentEngine(envOr("KIRO_AGENT_ENGINE", "v2")),
		OMPPath:              envOr("OMP_PATH", "omp"),
		OMPProfile:           envOr("OMP_PROFILE", ""),
		OMPSessionDir:        envOr("OMP_SESSION_DIR", ""),
		AgentEngine:          envOr("AGENT_ENGINE", "kiro"),
		AgentEnginesEnabled:  envOr("AGENT_ENGINES_ENABLED", ""),
		DefaultCWD:           envOr("DEFAULT_CWD", "/projects"),
		AllowedCwdRoots:      envOr("ALLOWED_CWD_ROOTS", ""),
		AskTimeoutSec:        envInt("ASK_TIMEOUT_SEC", 0),
		QueueBufferSize:      envInt("QUEUE_BUFFER_SIZE", 20),
		DataDir:              envOr("DATA_DIR", "./data"),
		StreamUpdateSec:      envInt("STREAM_UPDATE_SEC", 3),
		DiscordGuildID:       envOr("DISCORD_GUILD_ID", ""),
		KiroModel:            envOr("KIRO_MODEL", ""),
		HeartbeatSec:         envInt("HEARTBEAT_SEC", 60),
		AttRetainDays:        envInt("ATTACHMENT_RETAIN_DAYS", 7),
		AttachmentMaxBytes:   int64(envPositiveInt("ATTACHMENT_MAX_MB", 25)) * 1024 * 1024,
		CronTimeoutMin:       envInt("CRON_TIMEOUT_MIN", 5),
		CronTimezone:         envOr("CRON_TIMEZONE", ""),
		UsageTimezone:        envOr("USAGE_TIMEZONE", envOr("CRON_TIMEZONE", "")),
		UsageRetentionMonths: envInt("USAGE_RETENTION_MONTHS", 0),
		BotLocale:            envOr("BOT_LOCALE", "en"),
		DownloadTimeoutSec:   envInt("DOWNLOAD_TIMEOUT_SEC", 120),
		ThreadAutoArchive:    envInt("THREAD_AUTO_ARCHIVE", 1440),
		ThreadAgentMax:       envInt("THREAD_AGENT_MAX", 0),
		ThreadAgentIdleSec:   envInt("THREAD_AGENT_IDLE_SEC", 900),
		ChannelAgentIdleSec:  envInt("CHANNEL_AGENT_IDLE_SEC", 0),
		AgentCapacityMode:    envOr("AGENT_CAPACITY_MODE", "auto"),
		MaxScannerBuffer:     envInt("MAX_SCANNER_BUFFER_MB", 64) * 1024 * 1024,
		AgentProfile:         envOr("KIRO_AGENT", ""),
		TrustAllTools:        envOr("TRUST_ALL_TOOLS", "true") == "true",
		TrustTools:           envOr("TRUST_TOOLS", ""),
		PreflightMode:        envOr("PREFLIGHT_MODE", "warn"),
		BotPeers:             envOr("BOT_PEERS", ""),
		BotGMUserIDs:         envOr("BOT_GM_USER_IDS", ""),
		GatewayWatchdog: bot.GatewayWatchdogConfig{
			Enabled:              envBool("DISCORD_GATEWAY_WATCHDOG_ENABLED", true),
			StaleAfter:           time.Duration(envPositiveInt("DISCORD_GATEWAY_STALE_AFTER_SEC", 180)) * time.Second,
			ReconnectTimeout:     time.Duration(envPositiveInt("DISCORD_GATEWAY_RECONNECT_TIMEOUT_SEC", 45)) * time.Second,
			MaxReconnectAttempts: envPositiveInt("DISCORD_GATEWAY_MAX_RECONNECT_ATTEMPTS", 3),
		},
		OpsReport: opsreport.Config{
			Transport:   envOr("OPS_REPORT_TRANSPORT", opsreport.TransportDiscordWebhook),
			Endpoint:    envOr("OPS_REPORT_ENDPOINT", ""),
			DisplayName: envOr("OPS_REPORT_DISPLAY_NAME", ""),
			DailyCron:   envOr("OPS_REPORT_DAILY_CRON", opsreport.DefaultDailyCron),
			Timezone:    envOr("OPS_REPORT_TIMEZONE", envOr("USAGE_TIMEZONE", envOr("CRON_TIMEZONE", ""))),
			BearerToken: envOr("OPS_REPORT_BEARER_TOKEN", ""),
			Timeout:     opsreport.DefaultTimeout,
		},
		UsageCreditUSDRate:   mustEnvFloat("USAGE_CREDIT_USD_RATE", 0),
		UsageLimitDailyUSD:   mustEnvFloat("USAGE_LIMIT_DAILY_USD", 0),
		UsageLimitWeeklyUSD:  mustEnvFloat("USAGE_LIMIT_WEEKLY_USD", 0),
		UsageLimitMonthlyUSD: mustEnvFloat("USAGE_LIMIT_MONTHLY_USD", 0),
		AuditEnabled:         envBool("AUDIT_LOG_ENABLED", true),
		AuditDBPath:          envOr("AUDIT_LOG_DB", ""),
		AuditRetentionDays:   envInt("AUDIT_LOG_RETENTION_DAYS", 0),
		AuditQueueSize:       envInt("AUDIT_LOG_QUEUE_SIZE", 1000),
		AuditRecordContent:   envBool("AUDIT_LOG_RECORD_CONTENT", true),
		AuditRecordTyping:    envBool("AUDIT_LOG_RECORD_TYPING", false),
		STTEnabled:           envOr("STT_ENABLED", "false") == "true",
		STTProvider:          envOr("STT_PROVIDER", "groq"),
		STTAPIKey:            envOr("STT_API_KEY", ""),
		STTModel:             envOr("STT_MODEL", ""),
		STTLanguage:          envOr("STT_LANGUAGE", ""),
		STTMaxDurationSec:    envInt("STT_MAX_DURATION_SEC", 300),
		WebShare: botWebShareConfig{
			Enabled:            envBool("WEBSHARE_ENABLED", false),
			RelayURL:           envOr("WEBSHARE_RELAY_URL", ""),
			PublicBaseURL:      envOr("WEBSHARE_PUBLIC_BASE_URL", ""),
			HostTokenFile:      envOr("WEBSHARE_HOST_TOKEN_FILE", ""),
			HostToken:          envOr("WEBSHARE_HOST_TOKEN", ""),
			MaxFrameBytes:      int64(envInt("WEBSHARE_MAX_FRAME_BYTES", 4*1024*1024)),
			ReconnectInitialMS: envInt("WEBSHARE_RECONNECT_INITIAL_MS", 1000),
			ReconnectMaxMS:     envInt("WEBSHARE_RECONNECT_MAX_MS", 30000),
		},
		A2A: A2AConfig{
			NATSURL:                      envOr("NATS_URL", ""),
			NATSCredsFile:                envOr("NATS_CREDS_FILE", ""),
			NATSToken:                    envOr("NATS_TOKEN", ""),
			NATSTLSCAFile:                envOr("NATS_TLS_CA_FILE", ""),
			AgentID:                      a2a.AgentID(envOr("A2A_AGENT_ID", "")),
			RuntimeIDMode:                a2a.RuntimeIDMode(envOr("A2A_RUNTIME_ID_MODE", "legacy")),
			AgentName:                    envOr("A2A_AGENT_NAME", ""),
			AgentDescription:             envOr("A2A_AGENT_DESCRIPTION", ""),
			TaskTimeoutSec:               envInt("A2A_TASK_TIMEOUT_SEC", 0),
			MaxDelegationDepth:           envInt("A2A_MAX_DELEGATION_DEPTH", 1),
			AutoDelegateEnabled:          envBool("A2A_AUTO_DELEGATE_ENABLED", false),
			RequireConfirmationForRemote: envBool("A2A_REQUIRE_CONFIRMATION_FOR_REMOTE", true),
			ProductionSecurity:           envBool("A2A_PRODUCTION_SECURITY", false),
			TaskRetentionDays:            envInt("A2A_TASK_RETENTION_DAYS", 30),
			ObjectRetentionDays:          envInt("A2A_OBJECT_RETENTION_DAYS", 30),
			MaxPendingTasks:              envInt("A2A_MAX_PENDING_TASKS", 100),
			MaxOutboundTasksPerChannel:   envInt("A2A_MAX_OUTBOUND_TASKS_PER_CHANNEL", 10),
			MaxInboundTasksPerChannel:    envInt("A2A_MAX_INBOUND_TASKS_PER_CHANNEL", 10),
			MaxEventRatePerMin:           envInt("A2A_MAX_EVENT_RATE_PER_MIN", 120),
		},
	}
	dataDir, err := paths.DataDir(cfg.DataDir)
	if err != nil {
		log.Fatalf("resolve DATA_DIR: %v", err)
	}
	cfg.DataDir = dataDir
	if err := validateUsageLimitConfig(cfg); err != nil {
		log.Fatal(err)
	}
	if err := cfg.A2A.ValidateStartup(); err != nil {
		log.Fatalf("invalid A2A config: %v", err)
	}
	return cfg
}

func mustKiroAgentEngine(value string) acp.KiroAgentEngine {
	engine, err := acp.ParseKiroAgentEngine(value)
	if err != nil {
		log.Fatalf("invalid KIRO_AGENT_ENGINE: %v", err)
	}
	return engine
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("missing required env: %s", key)
	}
	return v
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envFloatStrict(key string, def float64) (float64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a finite number: %w", key, err)
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("%s must be finite", key)
	}
	return n, nil
}

func mustEnvFloat(key string, def float64) float64 {
	n, err := envFloatStrict(key, def)
	if err != nil {
		log.Fatal(err)
	}
	return n
}

func envPositiveInt(key string, def int) int {
	n := envInt(key, def)
	if n <= 0 {
		return def
	}
	return n
}

func envBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	switch v {
	case "1", "true", "TRUE", "True", "yes", "YES", "on", "ON":
		return true
	case "0", "false", "FALSE", "False", "no", "NO", "off", "OFF":
		return false
	default:
		return def
	}
}

func usageLimitsEnabled(cfg *Config) bool {
	return cfg != nil && (cfg.UsageLimitDailyUSD > 0 || cfg.UsageLimitWeeklyUSD > 0 || cfg.UsageLimitMonthlyUSD > 0)
}

func validateUsageLimitConfig(cfg *Config) error {
	if cfg == nil {
		return nil
	}
	for _, item := range []struct {
		name  string
		value float64
	}{
		{"USAGE_CREDIT_USD_RATE", cfg.UsageCreditUSDRate},
		{"USAGE_LIMIT_DAILY_USD", cfg.UsageLimitDailyUSD},
		{"USAGE_LIMIT_WEEKLY_USD", cfg.UsageLimitWeeklyUSD},
		{"USAGE_LIMIT_MONTHLY_USD", cfg.UsageLimitMonthlyUSD},
	} {
		if math.IsNaN(item.value) || math.IsInf(item.value, 0) {
			return fmt.Errorf("%s must be finite", item.name)
		}
		if item.value < 0 {
			return fmt.Errorf("%s must be non-negative", item.name)
		}
	}
	if usageLimitsEnabled(cfg) && !(cfg.UsageCreditUSDRate > 0) {
		return fmt.Errorf("USAGE_CREDIT_USD_RATE must be greater than 0 when USD usage limits are enabled")
	}
	return nil
}
