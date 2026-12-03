package bot

import (
	"context"
	"strings"
	"time"

	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/channel"
	"github.com/nczz/kiro-discord-bot/heartbeat"
	"github.com/nczz/kiro-discord-bot/internal/opsreport"
	L "github.com/nczz/kiro-discord-bot/locale"
)

type opsReportAdapter struct {
	bot *Bot
}

var _ heartbeat.OpsReportDeps = (*opsReportAdapter)(nil)

func (a *opsReportAdapter) BuildOpsReport(eventID string, _, generatedAt time.Time) (opsreport.Report, error) {
	usage, err := a.bot.manager.UsageOpsSnapshot(generatedAt)
	if err != nil {
		return opsreport.Report{}, err
	}
	runtime := a.bot.manager.RuntimeStats()
	usageHealth := a.bot.manager.UsageHealth()
	usageDBStatus := "healthy"
	if !usageHealth.Healthy {
		usageDBStatus = "unhealthy"
	}
	uptimeSeconds := int64(0)
	if !a.bot.startedAt.IsZero() && generatedAt.After(a.bot.startedAt) {
		uptimeSeconds = int64(generatedAt.Sub(a.bot.startedAt).Seconds())
	}
	return opsreport.Report{
		SchemaVersion: opsreport.SchemaVersion,
		EventID:       eventID,
		DisplayName:   a.bot.opsReportConfig.DisplayName,
		GeneratedAt:   usage.GeneratedAt,
		Timezone:      usage.Location.String(),
		BotVersion:    a.bot.version,
		UptimeSeconds: uptimeSeconds,
		Runtime: opsreport.RuntimeStats{
			GatewayStatus:       a.bot.opsReportGatewayStatus(generatedAt),
			ActiveChannelAgents: runtime.ActiveChannelAgents,
			ActiveThreadAgents:  runtime.ActiveThreadAgents,
			BusyWorkers:         runtime.BusyWorkers,
			QueuedJobs:          runtime.QueuedJobs,
			UsageDatabaseStatus: usageDBStatus,
		},
		Usage: opsreport.UsageStats{
			DayToDate:    mapOpsReportWindow(usage.DayToDate),
			WeekToDate:   mapOpsReportWindow(usage.WeekToDate),
			MonthToDate:  mapOpsReportWindow(usage.MonthToDate),
			MonthEngines: mapOpsReportBuckets(usage.MonthEngines),
			MonthSources: mapOpsReportBuckets(usage.MonthSources),
		},
	}, nil
}

func (a *opsReportAdapter) DeliverOpsReport(ctx context.Context, report opsreport.Report) (opsreport.DeliveryResult, error) {
	return a.bot.opsReportSink.Deliver(ctx, report)
}

func (a *opsReportAdapter) RecordOpsReportDelivery(eventID, status, code string, attempts, statusCode int) {
	if a == nil || a.bot == nil {
		return
	}
	a.bot.recordBotAuditEvent(audit.BotEvent{
		Type:   "ops_report_delivery",
		Source: "ops_report",
		Status: status,
		Metadata: map[string]any{
			"event_id":    eventID,
			"transport":   a.bot.opsReportConfig.Transport,
			"attempts":    attempts,
			"status_code": statusCode,
			"error_code":  code,
		},
	})
}

func (b *Bot) opsReportGatewayStatus(now time.Time) string {
	status := b.gatewayStatus()
	if status.RecoveryInProgress {
		return "recovering"
	}
	cfg := heartbeat.NormalizeGatewayWatchdogConfig(b.gatewayWatchdog)
	if stale, _ := status.StaleReason(now.UTC(), cfg.StaleAfter); stale {
		return "stale"
	}
	if !status.DataReady {
		return "not_ready"
	}
	return "healthy"
}

func mapOpsReportWindow(window channel.UsageOpsWindow) opsreport.WindowStats {
	return opsreport.WindowStats{
		Start: window.Start, End: window.End, Turns: window.Turns,
		SuccessTurns: window.SuccessTurns, ErrorTurns: window.ErrorTurns, OtherTurns: window.OtherTurns,
		Users: window.Users, Targets: window.Targets, MeteredTurns: window.MeteredTurns,
		Credits: window.Credits, CostUSD: window.CostUSD, DurationMS: window.DurationMs, ContextUsage: window.ContextUsage,
	}
}

func mapOpsReportBuckets(counts []channel.UsageHistoryCount) []opsreport.Bucket {
	out := make([]opsreport.Bucket, 0, len(counts))
	for _, count := range counts {
		out = append(out, opsreport.Bucket{Name: count.Name, Turns: count.Records})
	}
	return out
}

func (b *Bot) opsReportDoctorSummary() string {
	if b == nil || !b.opsReportConfig.Enabled() {
		return L.Get("doctor.ops_report.disabled")
	}
	state := opsreport.State{}
	if b.opsReportStore != nil {
		state = b.opsReportStore.Read()
	}
	lastSuccess := L.Get("doctor.value.none")
	if !state.LastSuccessAt.IsZero() {
		lastSuccess = state.LastSuccessAt.In(b.opsReportLocation()).Format("2006-01-02 15:04:05")
	}
	pending := L.Get("doctor.value.no")
	if state.Pending != nil {
		pending = L.Get("doctor.value.yes")
	}
	lastError := opsReportErrorLabel(state.LastErrorCode)
	return L.Getf("doctor.ops_report.summary", b.opsReportConfig.Transport, b.opsReportConfig.DisplayName, b.opsReportLocation().String(), b.opsReportConfig.DailyCron, lastSuccess, pending, lastError)
}

func (b *Bot) opsReportLocation() *time.Location {
	if b == nil || strings.TrimSpace(b.opsReportConfig.Timezone) == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(b.opsReportConfig.Timezone)
	if err != nil {
		return time.Local
	}
	return loc
}

func opsReportErrorLabel(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return L.Get("doctor.value.none")
	}
	key := "doctor.ops_report.error." + code
	if translated := L.Get(key); translated != key {
		return translated
	}
	return L.Get("doctor.ops_report.error.other")
}
