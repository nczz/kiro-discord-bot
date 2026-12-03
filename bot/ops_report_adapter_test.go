package bot

import (
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/channel"
	"github.com/nczz/kiro-discord-bot/heartbeat"
	"github.com/nczz/kiro-discord-bot/internal/opsreport"
	L "github.com/nczz/kiro-discord-bot/locale"
)

func TestOpsReportAdapterBuildsDeploymentSnapshot(t *testing.T) {
	manager := channel.NewManager(channel.ManagerConfig{DataDir: t.TempDir(), UsageTimezone: "UTC"})
	defer manager.StopAll()
	if err := manager.RecordUsage(channel.UsageRecord{
		Timestamp: "2026-12-03T08:00:00Z", GuildID: "guild", ChannelID: "channel", UserID: "user",
		Engine: "kiro", Source: "message", Status: "success", MeteringUsage: []acp.MeteringItem{{Value: 1.5, Unit: "credits"}},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	b := &Bot{
		manager: manager, version: "v-test", startedAt: now.Add(-time.Hour),
		discord:         &discordgo.Session{DataReady: true, LastHeartbeatAck: now.Add(-time.Second)},
		gatewayWatchdog: heartbeat.GatewayWatchdogConfig{Enabled: true, StaleAfter: time.Minute},
		opsReportConfig: opsreport.Config{DisplayName: "deployment"},
	}
	report, err := (&opsReportAdapter{bot: b}).BuildOpsReport("event-1", now, now)
	if err != nil {
		t.Fatal(err)
	}
	if report.EventID != "event-1" || report.DisplayName != "deployment" || report.BotVersion != "v-test" {
		t.Fatalf("identity = %+v", report)
	}
	if report.Runtime.GatewayStatus != "healthy" || report.Runtime.UsageDatabaseStatus != "healthy" {
		t.Fatalf("runtime = %+v", report.Runtime)
	}
	if report.Usage.DayToDate.Turns != 1 || report.Usage.DayToDate.Credits != 1.5 {
		t.Fatalf("day usage = %+v", report.Usage.DayToDate)
	}
}

func TestOpsReportDoctorSummaryDoesNotExposeEndpoint(t *testing.T) {
	L.Load("en")
	store, err := opsreport.OpenStateStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(opsreport.State{Initialized: true, LastErrorCode: "http_rejected"}); err != nil {
		t.Fatal(err)
	}
	b := &Bot{
		opsReportConfig: opsreport.Config{Transport: opsreport.TransportHTTPWebhook, Endpoint: "https://secret.example/hook", DisplayName: "deployment", DailyCron: "0 9 * * *", Timezone: "UTC"},
		opsReportStore:  store,
	}
	got := b.opsReportDoctorSummary()
	for _, want := range []string{"Operations reporting", "http_webhook", "deployment", "remote endpoint rejected"} {
		if !strings.Contains(got, want) {
			t.Fatalf("summary missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "secret.example") {
		t.Fatalf("summary leaked endpoint: %s", got)
	}
}
