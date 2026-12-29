package bot

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/channel"
	"github.com/nczz/kiro-discord-bot/heartbeat"
	"github.com/nczz/kiro-discord-bot/internal/botegress"
	"github.com/nczz/kiro-discord-bot/internal/channelmeta"
)

type unavailableDiscordTargetTransport struct{}

func (unavailableDiscordTargetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusNotFound,
		Status:     "404 Not Found",
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"message":"Unknown Channel","code":10003}`)),
		Request:    req,
	}, nil
}

func TestThreadDeleteDisablesDynamicWorkAndClearsTargetState(t *testing.T) {
	dir := t.TempDir()
	cronStore, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	monitorStore, err := heartbeat.NewMonitorStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cronJob := &heartbeat.CronJob{ID: "cron-1", Name: "Reminder", OwnerChannelID: "parent-1", TargetChannelID: "thread-1", GuildID: "guild-1", OneShot: true, Enabled: true, RunOnce: true, NextRun: "2099-01-01T00:00:00Z", Prompt: "notify"}
	if err := cronStore.Add(cronJob); err != nil {
		t.Fatal(err)
	}
	monitorJob := &heartbeat.MonitorJob{ID: "monitor-1", Name: "Health", ChannelID: "thread-1", GuildID: "guild-1", Schedule: "*/5 * * * *", CheckPrompt: "check", NotifyWhen: "failed", Enabled: true}
	if err := monitorStore.Add(monitorJob); err != nil {
		t.Fatal(err)
	}
	manager := channel.NewManager(channel.ManagerConfig{DataDir: dir, GuildID: "guild-1", BotID: "bot-1"})
	t.Cleanup(manager.StopAll)
	manager.SetThreadListenMode("thread-1", true)
	b := &Bot{
		guildID:           "guild-1",
		dataDir:           dir,
		manager:           manager,
		cronStore:         cronStore,
		monitorStore:      monitorStore,
		discussionContext: newDiscordDiscussionContextCache(),
	}
	b.cronTask = heartbeat.NewCronTask(cronStore, nil, dir, "UTC", "guild-1", 1)
	b.monitorTask = heartbeat.NewMonitorTask(monitorStore, nil, dir, "UTC", "guild-1", 1)
	b.safeEgress = newSafeEgressTask(b)
	if _, err := botegress.WritePending(dir, botegress.Action{ID: "pending-1", Action: botegress.ActionSendMessage, ChannelID: "thread-1", Content: "stale"}); err != nil {
		t.Fatal(err)
	}
	cacheThreadParent("thread-1", "parent-1")

	thread := &discordgo.Channel{ID: "thread-1", GuildID: "guild-1", ParentID: "parent-1", Type: discordgo.ChannelTypeGuildPublicThread}
	b.handleThreadDelete(nil, &discordgo.ThreadDelete{Channel: thread})

	if got, _ := cronStore.Get(cronJob.ID); got.Enabled || got.RunOnce {
		t.Fatalf("cron remained runnable after thread deletion: %+v", got)
	}
	if got, _ := monitorStore.Get(monitorJob.ID); got.Enabled || got.RunOnce {
		t.Fatalf("monitor remained runnable after thread deletion: %+v", got)
	}
	if _, ok := manager.ThreadListenSnapshot("thread-1"); ok {
		t.Fatal("thread listen state survived deletion")
	}
	if _, ok := manager.ThreadListenMetadataFor("thread-1"); ok {
		t.Fatal("thread listen metadata survived deletion")
	}
	if actions, err := botegress.ReadPending(dir); err != nil || len(actions) != 0 {
		t.Fatalf("pending egress survived deletion: actions=%+v err=%v", actions, err)
	}
	threadParentMu.RLock()
	_, cached := threadParentCache["thread-1"]
	threadParentMu.RUnlock()
	if cached {
		t.Fatal("thread parent cache survived deletion")
	}
}
func TestChannelDeleteDisablesBoundCron(t *testing.T) {
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1", Schedule: "0 9 * * *", Prompt: "run", Enabled: true}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	b := &Bot{guildID: "guild-1", dataDir: dir, cronStore: store}
	b.cronTask = heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 1)

	b.handleChannelDelete(nil, &discordgo.ChannelDelete{Channel: &discordgo.Channel{ID: "channel-1", GuildID: "guild-1"}})

	got, ok := store.Get(job.ID)
	if !ok || got.Enabled || got.RunOnce {
		t.Fatalf("channel deletion left cron runnable: %+v ok=%v", got, ok)
	}
}

func TestCategoryDeleteDoesNotDisableChildChannelWork(t *testing.T) {
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{ID: "cron-1", Name: "Daily", OwnerChannelID: "child-channel", TargetChannelID: "child-channel", GuildID: "guild-1", Schedule: "0 9 * * *", Prompt: "run", Enabled: true}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	if err := channelmeta.Upsert(dir, channelmeta.Entry{ID: "child-channel", GuildID: "guild-1", Type: "channel", ParentChannelID: "deleted-category"}); err != nil {
		t.Fatal(err)
	}
	b := &Bot{guildID: "guild-1", dataDir: dir, cronStore: store}
	b.cronTask = heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 1)

	b.handleChannelDelete(nil, &discordgo.ChannelDelete{Channel: &discordgo.Channel{ID: "deleted-category", GuildID: "guild-1", Type: discordgo.ChannelTypeGuildCategory}})

	got, ok := store.Get(job.ID)
	if !ok || !got.Enabled {
		t.Fatalf("category deletion disabled child channel cron: %+v ok=%v", got, ok)
	}
}

func TestReadyReconciliationDisablesWorkForTargetDeletedWhileOffline(t *testing.T) {
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{ID: "cron-1", Name: "Daily", OwnerChannelID: "deleted-channel", TargetChannelID: "deleted-channel", GuildID: "guild-1", Schedule: "0 9 * * *", Prompt: "run", Enabled: true}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	ds, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	ds.Client = &http.Client{Transport: unavailableDiscordTargetTransport{}}
	b := &Bot{guildID: "guild-1", dataDir: dir, cronStore: store}
	b.cronTask = heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 1)

	b.reconcileDynamicDiscordTargets(ds, "guild-1")

	got, ok := store.Get(job.ID)
	if !ok || got.Enabled || got.RunOnce {
		t.Fatalf("offline-deleted target remained runnable: %+v ok=%v", got, ok)
	}
}

func TestDiscordTargetUnavailableKeepsTransientFailuresRetryable(t *testing.T) {
	err := &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusInternalServerError},
		Message:  &discordgo.APIErrorMessage{Code: 0, Message: "temporary failure"},
	}
	if discordTargetUnavailable(err) {
		t.Fatal("transient Discord failure was classified as a missing target")
	}
}
