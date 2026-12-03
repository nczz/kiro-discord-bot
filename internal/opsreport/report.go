package opsreport

import (
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	SchemaVersion           = 1
	TransportDiscordWebhook = "discord_webhook"
	TransportHTTPWebhook    = "http_webhook"
	DefaultDailyCron        = "0 9 * * *"
	DefaultTimeout          = 10 * time.Second
	MaxDisplayNameRunes     = 80
)

// Config controls deployment-level operational reporting. An empty endpoint
// disables reporting; secrets remain transport configuration and never enter a Report.
type Config struct {
	Transport   string
	Endpoint    string
	DisplayName string
	DailyCron   string
	Timezone    string
	BearerToken string
	Timeout     time.Duration
}

func (c Config) Enabled() bool { return strings.TrimSpace(c.Endpoint) != "" }

func (c Config) Normalized() Config {
	c.Transport = strings.ToLower(strings.TrimSpace(c.Transport))
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	c.DisplayName = strings.TrimSpace(c.DisplayName)
	c.DailyCron = strings.TrimSpace(c.DailyCron)
	c.Timezone = strings.TrimSpace(c.Timezone)
	c.BearerToken = strings.TrimSpace(c.BearerToken)
	if c.Transport == "" {
		c.Transport = TransportDiscordWebhook
	}
	if c.DailyCron == "" {
		c.DailyCron = DefaultDailyCron
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	return c
}

func (c Config) Validate() error {
	c = c.Normalized()
	if !c.Enabled() {
		return nil
	}
	if c.DisplayName == "" {
		return fmt.Errorf("OPS_REPORT_DISPLAY_NAME is required when OPS_REPORT_ENDPOINT is set")
	}
	if utf8.RuneCountInString(c.DisplayName) > MaxDisplayNameRunes {
		return fmt.Errorf("OPS_REPORT_DISPLAY_NAME exceeds %d characters", MaxDisplayNameRunes)
	}
	for _, r := range c.DisplayName {
		if unicode.IsControl(r) {
			return fmt.Errorf("OPS_REPORT_DISPLAY_NAME contains control characters")
		}
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" {
		return fmt.Errorf("OPS_REPORT_ENDPOINT must be an absolute URL")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("OPS_REPORT_ENDPOINT scheme must be http or https")
	}
	if u.User != nil || u.Fragment != "" {
		return fmt.Errorf("OPS_REPORT_ENDPOINT must not contain userinfo or a fragment")
	}
	switch c.Transport {
	case TransportDiscordWebhook:
		if u.Scheme != "https" {
			return fmt.Errorf("Discord webhook endpoint must use https")
		}
		host := strings.ToLower(u.Hostname())
		if host != "discord.com" && host != "canary.discord.com" && host != "ptb.discord.com" {
			return fmt.Errorf("Discord webhook endpoint must use an official discord.com host")
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		webhookAt := -1
		for i, part := range parts {
			if part == "webhooks" {
				webhookAt = i
				break
			}
		}
		if webhookAt < 0 || len(parts) != webhookAt+3 || parts[webhookAt+1] == "" || parts[webhookAt+2] == "" {
			return fmt.Errorf("Discord webhook endpoint path is invalid")
		}
		if c.BearerToken != "" {
			return fmt.Errorf("OPS_REPORT_BEARER_TOKEN is not used by discord_webhook transport")
		}
	case TransportHTTPWebhook:
		// Generic HTTP endpoints are operator-controlled. HTTPS is recommended,
		// while HTTP remains available for private self-hosted collectors.
	default:
		return fmt.Errorf("OPS_REPORT_TRANSPORT must be %q or %q", TransportDiscordWebhook, TransportHTTPWebhook)
	}
	return nil
}

// Report is the transport-neutral payload emitted by one deployment.
type Report struct {
	SchemaVersion int          `json:"schema_version"`
	EventID       string       `json:"event_id"`
	DisplayName   string       `json:"display_name"`
	GeneratedAt   time.Time    `json:"generated_at"`
	Timezone      string       `json:"timezone"`
	BotVersion    string       `json:"bot_version"`
	UptimeSeconds int64        `json:"uptime_seconds"`
	Runtime       RuntimeStats `json:"runtime"`
	Usage         UsageStats   `json:"usage"`
}

type RuntimeStats struct {
	GatewayStatus       string `json:"gateway_status"`
	ActiveChannelAgents int    `json:"active_channel_agents"`
	ActiveThreadAgents  int    `json:"active_thread_agents"`
	BusyWorkers         int    `json:"busy_workers"`
	QueuedJobs          int    `json:"queued_jobs"`
	UsageDatabaseStatus string `json:"usage_database_status"`
}

type UsageStats struct {
	DayToDate    WindowStats `json:"day_to_date"`
	WeekToDate   WindowStats `json:"week_to_date"`
	MonthToDate  WindowStats `json:"month_to_date"`
	MonthEngines []Bucket    `json:"month_engines,omitempty"`
	MonthSources []Bucket    `json:"month_sources,omitempty"`
}

type WindowStats struct {
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	Turns        int       `json:"turns"`
	SuccessTurns int       `json:"success_turns"`
	ErrorTurns   int       `json:"error_turns"`
	OtherTurns   int       `json:"other_turns"`
	Users        int       `json:"users"`
	Targets      int       `json:"targets"`
	MeteredTurns int       `json:"metered_turns"`
	Credits      float64   `json:"credits"`
	CostUSD      float64   `json:"cost_usd"`
	DurationMS   int64     `json:"duration_ms"`
	ContextUsage float64   `json:"context_usage"`
}

type Bucket struct {
	Name  string `json:"name"`
	Turns int    `json:"turns"`
}
