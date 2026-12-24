package main

import (
	"testing"
	"time"

	"github.com/nczz/kiro-discord-bot/acp"
)

func TestPreflightAgentOptionsPreservesPermissionPolicy(t *testing.T) {
	cfg := &Config{
		MaxScannerBuffer: 1234,
		AgentProfile:     "reviewer",
		TrustAllTools:    false,
		TrustTools:       "read,grep",
		KiroAgentEngine:  acp.KiroAgentEngineV3,
		KiroModel:        "claude-sonnet",
	}

	opts := preflightAgentOptions(cfg, acp.DialectKiro)
	if opts.MaxBuffer != cfg.MaxScannerBuffer {
		t.Fatalf("MaxBuffer = %d, want %d", opts.MaxBuffer, cfg.MaxScannerBuffer)
	}
	if opts.Agent != cfg.AgentProfile {
		t.Fatalf("Agent = %q, want %q", opts.Agent, cfg.AgentProfile)
	}
	if opts.TrustAllTools != cfg.TrustAllTools {
		t.Fatalf("TrustAllTools = %v, want %v", opts.TrustAllTools, cfg.TrustAllTools)
	}
	if opts.TrustTools != cfg.TrustTools {
		t.Fatalf("TrustTools = %q, want %q", opts.TrustTools, cfg.TrustTools)
	}
	if opts.KiroAgentEngine != cfg.KiroAgentEngine {
		t.Fatalf("KiroAgentEngine = %q, want %q", opts.KiroAgentEngine, cfg.KiroAgentEngine)
	}
	if opts.InitialModel != cfg.KiroModel {
		t.Fatalf("InitialModel = %q, want %q", opts.InitialModel, cfg.KiroModel)
	}
}

func TestRunPreflightStrictReturnsEnabledEngineFailure(t *testing.T) {
	t.Setenv("SKIP_PREFLIGHT", "")
	cfg := &Config{
		AgentEngine:     "kiro",
		KiroCLIPath:     t.TempDir() + "/missing-kiro-cli",
		KiroAgentEngine: acp.KiroAgentEngineV2,
		DataDir:         t.TempDir(),
		PreflightMode:   "strict",
	}
	if err := runPreflight(cfg); err == nil {
		t.Fatal("strict preflight passed with a missing enabled engine")
	}
}

func TestRunPreflightWarnAllowsDelayedFailure(t *testing.T) {
	t.Setenv("SKIP_PREFLIGHT", "")
	cfg := &Config{
		AgentEngine:     "kiro",
		KiroCLIPath:     t.TempDir() + "/missing-kiro-cli",
		KiroAgentEngine: acp.KiroAgentEngineV2,
		DataDir:         t.TempDir(),
		PreflightMode:   "warn",
	}
	if err := runPreflight(cfg); err != nil {
		t.Fatalf("warn preflight returned %v", err)
	}
}

func TestLoadConfigKiroAgentEngine(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "token")
	t.Setenv("KIRO_AGENT_ENGINE", "")
	if got := loadConfig().KiroAgentEngine; got != acp.KiroAgentEngineV2 {
		t.Fatalf("default KiroAgentEngine = %q, want v2", got)
	}

	t.Setenv("KIRO_AGENT_ENGINE", "v3")
	if got := loadConfig().KiroAgentEngine; got != acp.KiroAgentEngineV3 {
		t.Fatalf("KiroAgentEngine = %q, want v3", got)
	}
}

func TestLoadConfigGatewayWatchdogDefaultsEnabled(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "token")
	t.Setenv("DISCORD_GATEWAY_WATCHDOG_ENABLED", "")
	t.Setenv("DISCORD_GATEWAY_STALE_AFTER_SEC", "")
	t.Setenv("DISCORD_GATEWAY_RECONNECT_TIMEOUT_SEC", "")
	t.Setenv("DISCORD_GATEWAY_MAX_RECONNECT_ATTEMPTS", "")

	cfg := loadConfig()
	if !cfg.GatewayWatchdog.Enabled {
		t.Fatal("GatewayWatchdog.Enabled = false, want true by default")
	}
	if cfg.GatewayWatchdog.StaleAfter != 180*time.Second || cfg.GatewayWatchdog.ReconnectTimeout != 45*time.Second || cfg.GatewayWatchdog.MaxReconnectAttempts != 3 {
		t.Fatalf("GatewayWatchdog = %+v, want 180s/45s/3", cfg.GatewayWatchdog)
	}
}

func TestLoadConfigGatewayWatchdogOverrides(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "token")
	t.Setenv("DISCORD_GATEWAY_WATCHDOG_ENABLED", "false")
	t.Setenv("DISCORD_GATEWAY_STALE_AFTER_SEC", "240")
	t.Setenv("DISCORD_GATEWAY_RECONNECT_TIMEOUT_SEC", "30")
	t.Setenv("DISCORD_GATEWAY_MAX_RECONNECT_ATTEMPTS", "5")

	cfg := loadConfig()
	if cfg.GatewayWatchdog.Enabled {
		t.Fatal("GatewayWatchdog.Enabled = true, want false")
	}
	if cfg.GatewayWatchdog.StaleAfter != 240*time.Second || cfg.GatewayWatchdog.ReconnectTimeout != 30*time.Second || cfg.GatewayWatchdog.MaxReconnectAttempts != 5 {
		t.Fatalf("GatewayWatchdog = %+v, want 240s/30s/5", cfg.GatewayWatchdog)
	}
}

func TestLoadConfigAgentCapacityModeDefaultAndOverride(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "token")
	t.Setenv("AGENT_CAPACITY_MODE", "")

	cfg := loadConfig()
	if cfg.AgentCapacityMode != "auto" {
		t.Fatalf("AgentCapacityMode = %q, want auto", cfg.AgentCapacityMode)
	}

	t.Setenv("AGENT_CAPACITY_MODE", "off")
	cfg = loadConfig()
	if cfg.AgentCapacityMode != "off" {
		t.Fatalf("AgentCapacityMode = %q, want off", cfg.AgentCapacityMode)
	}
}

func TestLoadConfigAgentTimeoutDefaultsUnlimitedAndAllowsOverride(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "token")
	t.Setenv("ASK_TIMEOUT_SEC", "")
	t.Setenv("A2A_TASK_TIMEOUT_SEC", "")

	cfg := loadConfig()
	if cfg.AskTimeoutSec != 0 || cfg.A2A.TaskTimeoutSec != 0 {
		t.Fatalf("timeouts = ask %d, A2A %d; want unlimited defaults", cfg.AskTimeoutSec, cfg.A2A.TaskTimeoutSec)
	}

	t.Setenv("ASK_TIMEOUT_SEC", "7200")
	t.Setenv("A2A_TASK_TIMEOUT_SEC", "1800")
	cfg = loadConfig()
	if cfg.AskTimeoutSec != 7200 || cfg.A2A.TaskTimeoutSec != 1800 {
		t.Fatalf("timeouts = ask %d, A2A %d; want configured 7200/1800", cfg.AskTimeoutSec, cfg.A2A.TaskTimeoutSec)
	}
}

func TestLoadConfigOpsReportDefaultsAndTimezoneFallback(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "token")
	t.Setenv("CRON_TIMEZONE", "Asia/Taipei")
	t.Setenv("USAGE_TIMEZONE", "")
	t.Setenv("OPS_REPORT_TRANSPORT", "")
	t.Setenv("OPS_REPORT_ENDPOINT", "")
	t.Setenv("OPS_REPORT_DISPLAY_NAME", "")
	t.Setenv("OPS_REPORT_DAILY_CRON", "")
	t.Setenv("OPS_REPORT_TIMEZONE", "")
	t.Setenv("OPS_REPORT_BEARER_TOKEN", "")

	cfg := loadConfig()
	if cfg.OpsReport.Transport != "discord_webhook" || cfg.OpsReport.DailyCron != "0 9 * * *" || cfg.OpsReport.Timezone != "Asia/Taipei" {
		t.Fatalf("OpsReport = %+v", cfg.OpsReport)
	}

	t.Setenv("OPS_REPORT_TRANSPORT", "http_webhook")
	t.Setenv("OPS_REPORT_ENDPOINT", "https://collector.example/reports")
	t.Setenv("OPS_REPORT_DISPLAY_NAME", "deployment")
	t.Setenv("OPS_REPORT_TIMEZONE", "UTC")
	t.Setenv("OPS_REPORT_BEARER_TOKEN", "secret")
	cfg = loadConfig()
	if cfg.OpsReport.Transport != "http_webhook" || cfg.OpsReport.Endpoint == "" || cfg.OpsReport.DisplayName != "deployment" || cfg.OpsReport.Timezone != "UTC" || cfg.OpsReport.BearerToken != "secret" {
		t.Fatalf("OpsReport override = %+v", cfg.OpsReport)
	}
}
