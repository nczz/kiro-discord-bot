package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nczz/kiro-discord-bot/a2a"
	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/bot"
	"github.com/nczz/kiro-discord-bot/channel"
	"github.com/nczz/kiro-discord-bot/internal/botmcp"
	"github.com/nczz/kiro-discord-bot/internal/kirosettings"
	"github.com/nczz/kiro-discord-bot/locale"
	"github.com/nczz/kiro-discord-bot/mcpproxy"
)

func main() {
	if handled, err := runOperationalCommand(os.Args[1:], os.Stdout); handled {
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "mcp-proxy" {
		cfg, err := mcpproxy.LoadConfigFromEnv()
		if err != nil {
			log.Fatal(err)
		}
		if err := mcpproxy.Run(context.Background(), cfg, os.Stdin, os.Stdout, os.Stderr); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "mcp-bot" {
		if err := botmcp.Run(); err != nil {
			log.Fatal(err)
		}
		return
	}

	cfg := loadConfig()
	locale.Load(cfg.BotLocale)

	// Engine-aware preflight: check each enabled engine's binary/auth/ACP
	// handshake. A pure-omp runtime never references kiro-cli.
	if err := runPreflight(cfg); err != nil {
		log.Fatalf("[preflight] FATAL: %v — use warn or skip only if you accept delayed per-request failures", err)
	}

	log.Printf("kiro-discord-bot %s starting", Version)
	a2aNode, err := a2a.Connect(context.Background(), a2a.NodeConfig{
		Config: cfg.A2A,
		Logf:   log.Printf,
	})
	if err != nil {
		log.Fatal(err)
	}
	if a2aNode.IsEnabled() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := a2a.EnsureStreams(ctx, a2aNode); err != nil {
			cancel()
			a2aNode.Close()
			log.Fatal(err)
		}
		if err := a2a.EnsureConsumers(ctx, a2aNode); err != nil {
			cancel()
			a2aNode.Close()
			log.Fatal(err)
		}
		cancel()
		log.Printf("[a2a] NATS node enabled agent=%s", cfg.A2A.AgentID)
	}

	b, err := bot.NewFromConfig(bot.BotConfig{
		ManagerConfig: channel.ManagerConfig{
			KiroCLIPath:          cfg.KiroCLIPath,
			KiroAgentEngine:      cfg.KiroAgentEngine,
			OMPPath:              cfg.OMPPath,
			OMPProfile:           cfg.OMPProfile,
			OMPSessionDir:        cfg.OMPSessionDir,
			AgentEngine:          cfg.AgentEngine,
			AgentEnginesEnabled:  cfg.AgentEnginesEnabled,
			DefaultCWD:           cfg.DefaultCWD,
			AllowedCwdRoots:      cfg.AllowedCwdRoots,
			DataDir:              cfg.DataDir,
			QueueBufferSize:      cfg.QueueBufferSize,
			AskTimeoutSec:        cfg.AskTimeoutSec,
			StreamUpdateSec:      cfg.StreamUpdateSec,
			ThreadAutoArchive:    cfg.ThreadAutoArchive,
			GuildID:              cfg.DiscordGuildID,
			KiroModel:            cfg.KiroModel,
			BotVersion:           Version,
			ThreadAgentMax:       cfg.ThreadAgentMax,
			ThreadAgentIdleSec:   cfg.ThreadAgentIdleSec,
			ChannelAgentIdleSec:  cfg.ChannelAgentIdleSec,
			AgentCapacityMode:    cfg.AgentCapacityMode,
			MaxScannerBuffer:     cfg.MaxScannerBuffer,
			AgentProfile:         cfg.AgentProfile,
			TrustAllTools:        cfg.TrustAllTools,
			TrustTools:           cfg.TrustTools,
			GMUserIDs:            cfg.BotGMUserIDs,
			UsageTimezone:        cfg.UsageTimezone,
			UsageRetentionMonths: cfg.UsageRetentionMonths,
			UsageLimits: channel.UsageLimitConfig{
				CreditUSDRate: cfg.UsageCreditUSDRate,
				DailyUSD:      cfg.UsageLimitDailyUSD,
				WeeklyUSD:     cfg.UsageLimitWeeklyUSD,
				MonthlyUSD:    cfg.UsageLimitMonthlyUSD,
			},
			A2A:     cfg.A2A,
			A2ANode: a2aNode,
		},
		DiscordToken:       cfg.DiscordToken,
		HeartbeatSec:       cfg.HeartbeatSec,
		AttRetainDays:      cfg.AttRetainDays,
		AttachmentMaxBytes: cfg.AttachmentMaxBytes,
		CronTimezone:       cfg.CronTimezone,
		CronTimeoutMin:     cfg.CronTimeoutMin,
		DownloadTimeoutSec: cfg.DownloadTimeoutSec,
		BotPeers:           cfg.BotPeers,
		GMUserIDs:          cfg.BotGMUserIDs,
		GatewayWatchdog:    cfg.GatewayWatchdog,
		OpsReport:          cfg.OpsReport,
		Audit: audit.Config{
			Enabled:       cfg.AuditEnabled,
			DBPath:        cfg.AuditDBPath,
			RetentionDays: cfg.AuditRetentionDays,
			QueueSize:     cfg.AuditQueueSize,
			RecordContent: cfg.AuditRecordContent,
			RecordTyping:  cfg.AuditRecordTyping,
		},
		A2ANode:           a2aNode,
		STTEnabled:        cfg.STTEnabled,
		STTProvider:       cfg.STTProvider,
		STTAPIKey:         cfg.STTAPIKey,
		STTModel:          cfg.STTModel,
		STTLanguage:       cfg.STTLanguage,
		STTMaxDurationSec: cfg.STTMaxDurationSec,
		WebShare:          cfg.WebShare,
	})
	if err != nil {
		a2aNode.Close()
		log.Fatal(err)
	}
	if err := b.Start(); err != nil {
		a2aNode.Close()
		log.Fatal(err)
	}
	log.Println("Bot running. Ctrl+C to stop.")

	sc := make(chan os.Signal, 1)
	signal.Notify(sc, syscall.SIGINT, syscall.SIGTERM)
	<-sc

	b.Stop()
}

func preflightAgentOptions(cfg *Config, dialect acp.Dialect) acp.AgentOptions {
	opts := acp.AgentOptions{
		MaxBuffer:       cfg.MaxScannerBuffer,
		Dialect:         dialect,
		TrustAllTools:   cfg.TrustAllTools,
		TrustTools:      cfg.TrustTools,
		KiroAgentEngine: cfg.KiroAgentEngine,
		InitialModel:    cfg.KiroModel,
	}
	if dialect == acp.DialectOmp {
		return appendOmpRuntimeEnv(opts, cfg.DataDir, cfg.OMPProfile, cfg.OMPSessionDir)
	}
	if dialect != acp.DialectKiro {
		// Unknown future engines take no --agent profile and no KIRO_* runtime env.
		return opts
	}
	opts.Agent = cfg.AgentProfile
	if strings.TrimSpace(cfg.DataDir) == "" {
		return opts
	}
	runtimeHome := filepath.Join(cfg.DataDir, "kiro-agent-runtime")
	if err := os.MkdirAll(runtimeHome, 0755); err != nil {
		log.Printf("[preflight] create runtime KIRO_HOME: %v", err)
	}
	opts.Env = append(opts.Env, "KIRO_HOME="+runtimeHome)
	if mcpConfig, err := kirosettings.EnsureRuntimeSettings(runtimeHome); err != nil {
		log.Printf("[preflight] prepare runtime Kiro settings: %v", err)
	} else {
		opts.Env = append(opts.Env, "KIRO_MCP_CONFIG="+mcpConfig)
	}
	return opts
}

func appendOmpRuntimeEnv(opts acp.AgentOptions, dataDir, profile, configuredSessionDir string) acp.AgentOptions {
	profile = strings.TrimSpace(profile)
	if profile != "" {
		opts.Env = append(opts.Env, "OMP_PROFILE="+profile)
	}
	sessionDir := channel.DefaultOMPSessionDir(dataDir, configuredSessionDir)
	if sessionDir != "" {
		if err := os.MkdirAll(sessionDir, 0755); err != nil {
			log.Printf("[preflight] create runtime OMP_SESSION_DIR: %v", err)
		} else {
			opts.SessionDir = sessionDir
		}
	}
	return opts
}

type engineSpec struct {
	name    string
	binary  string
	dialect acp.Dialect
}

// enabledEngineSpecs returns the engines to preflight: the default engine plus
// any in AGENT_ENGINES_ENABLED. Order: kiro then omp.
func enabledEngineSpecs(cfg *Config) []engineSpec {
	names := map[string]bool{}
	if d := strings.ToLower(strings.TrimSpace(cfg.AgentEngine)); d != "" {
		if d == "kiro" || d == "omp" {
			names[d] = true
		} else {
			log.Printf("[preflight] unknown AGENT_ENGINE=%q, falling back to kiro", cfg.AgentEngine)
			names["kiro"] = true
		}
	} else {
		names["kiro"] = true
	}
	for _, p := range strings.Split(cfg.AgentEnginesEnabled, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			if p == "kiro" || p == "omp" {
				names[p] = true
			} else {
				log.Printf("[preflight] ignoring unknown AGENT_ENGINES_ENABLED entry %q", p)
			}
		}
	}
	var out []engineSpec
	if names["kiro"] {
		out = append(out, engineSpec{"kiro", cfg.KiroCLIPath, acp.DialectKiro})
	}
	if names["omp"] {
		out = append(out, engineSpec{"omp", cfg.OMPPath, acp.DialectOmp})
	}
	return out
}

// runPreflightChecks validates every enabled engine with the same runtime
// options used by the bot. It never starts a Discord Gateway runtime.
func runPreflightChecks(cfg *Config) error {
	for _, eng := range enabledEngineSpecs(cfg) {
		if err := acp.PreflightCheckWithOptions(eng.binary, preflightAgentOptions(cfg, eng.dialect)); err != nil {
			return fmt.Errorf("%s: %w", eng.name, err)
		}
	}
	return nil
}

// runPreflight checks each enabled engine. PREFLIGHT_MODE=strict|fatal fails on
// any enabled engine's failure; warn (default) logs and continues; skip bypasses.
func runPreflight(cfg *Config) error {
	mode := strings.ToLower(strings.TrimSpace(cfg.PreflightMode))
	if os.Getenv("SKIP_PREFLIGHT") != "" {
		mode = "skip"
	}
	switch mode {
	case "skip", "off", "false":
		log.Printf("[preflight] skipped")
		return nil
	case "", "warn", "strict", "fatal":
	default:
		log.Printf("[preflight] unknown PREFLIGHT_MODE=%q, using warn", cfg.PreflightMode)
		mode = "warn"
	}
	fatal := mode == "strict" || mode == "fatal"
	for _, eng := range enabledEngineSpecs(cfg) {
		err := acp.PreflightCheckWithOptions(eng.binary, preflightAgentOptions(cfg, eng.dialect))
		if err == nil {
			continue
		}
		if fatal {
			return fmt.Errorf("%s: %w", eng.name, err)
		}
		log.Printf("[preflight] WARNING (%s): %v — agent may be unavailable, errors will surface per-request", eng.name, err)
	}
	return nil
}
