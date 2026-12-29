package bot

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/channel"
	"github.com/nczz/kiro-discord-bot/heartbeat"
	"github.com/nczz/kiro-discord-bot/internal/botegress"
	L "github.com/nczz/kiro-discord-bot/locale"
)

func TestCronAdapterRecordAgentResponseDistinguishesUnsentFailure(t *testing.T) {
	dir := t.TempDir()
	store, err := audit.Open(audit.Config{DataDir: dir})
	if err != nil {
		t.Fatalf("open audit store: %v", err)
	}
	recorder := audit.NewRecorder(store, 10, nil, false)
	adapter := &cronAdapter{botNotifier{bot: &Bot{auditRecorder: recorder}}}

	adapter.RecordAgentResponse(&acp.Agent{}, &heartbeat.CronJob{
		ID:              "job-1",
		Name:            "Daily",
		GuildID:         "guild-1",
		OwnerChannelID:  "channel-1",
		TargetChannelID: "channel-1",
		CreatedBy:       "alice",
	}, "", "error", "create thread: missing access", false)
	recorder.Close()

	db, err := sql.Open("sqlite", filepath.Join(dir, "audit", "discord.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	var raw, eventType string
	if err := db.QueryRowContext(context.Background(), `SELECT raw_json, event_type FROM bot_audit_events`).Scan(&raw, &eventType); err != nil {
		t.Fatalf("query bot audit event: %v", err)
	}
	if eventType != "agent_response_failed" {
		t.Fatalf("event type = %q, want agent_response_failed", eventType)
	}
	var evt audit.BotEvent
	if err := json.Unmarshal([]byte(raw), &evt); err != nil {
		t.Fatalf("unmarshal raw event: %v", err)
	}
	if evt.Type != "agent_response_failed" || evt.Metadata["response_sent"] != false || evt.Metadata["failure_stage"] != "delivery_setup" {
		t.Fatalf("event = %+v, want unsent failure metadata", evt)
	}
}

func TestCronAdapterRecordAgentResponseStoresSentResponse(t *testing.T) {
	dir := t.TempDir()
	store, err := audit.Open(audit.Config{DataDir: dir})
	if err != nil {
		t.Fatalf("open audit store: %v", err)
	}
	recorder := audit.NewRecorder(store, 10, nil, false)
	adapter := &cronAdapter{botNotifier{bot: &Bot{auditRecorder: recorder}}}

	adapter.RecordAgentResponse(&acp.Agent{}, &heartbeat.CronJob{
		ID:              "job-1",
		Name:            "Daily",
		GuildID:         "guild-1",
		OwnerChannelID:  "channel-1",
		TargetChannelID: "channel-1",
		CreatedBy:       "alice",
	}, "thread-1", "ok", "done", true)
	recorder.Close()

	db, err := sql.Open("sqlite", filepath.Join(dir, "audit", "discord.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	var raw, eventType string
	if err := db.QueryRowContext(context.Background(), `SELECT raw_json, event_type FROM bot_audit_events`).Scan(&raw, &eventType); err != nil {
		t.Fatalf("query bot audit event: %v", err)
	}
	if eventType != "agent_response_sent" {
		t.Fatalf("event type = %q, want agent_response_sent", eventType)
	}
	var evt audit.BotEvent
	if err := json.Unmarshal([]byte(raw), &evt); err != nil {
		t.Fatalf("unmarshal raw event: %v", err)
	}
	if evt.Type != "agent_response_sent" || evt.ThreadID != "thread-1" || evt.Metadata["response_sent"] != true {
		t.Fatalf("event = %+v, want sent response metadata", evt)
	}
	if _, ok := evt.Metadata["failure_stage"]; ok {
		t.Fatalf("event metadata = %+v, failure_stage should be absent for sent responses", evt.Metadata)
	}
}

func TestCronAdapterRecordToolAuditUsesJobContext(t *testing.T) {
	dir := t.TempDir()
	store, err := audit.Open(audit.Config{DataDir: dir})
	if err != nil {
		t.Fatalf("open audit store: %v", err)
	}
	recorder := audit.NewRecorder(store, 10, nil, false)
	adapter := &cronAdapter{botNotifier{bot: &Bot{guildID: "guild-1", auditRecorder: recorder}}}

	adapter.recordCronToolAuditEvent(&acp.Agent{}, &heartbeat.CronJob{
		ID:              "job-1",
		Name:            "Daily report",
		GuildID:         "guild-1",
		OwnerChannelID:  "channel-1",
		TargetChannelID: "channel-1",
		CreatedBy:       "alice",
		CreatedByID:     "user-1",
		Model:           "model-1",
		OneShot:         true,
	}, "thread-1", "agent_tool_result", acp.ToolCallEvent{
		Kind:       "execute",
		Title:      "Run report",
		ToolCallID: "tool-1",
		Status:     "completed",
	})
	recorder.Close()

	db, err := sql.Open("sqlite", filepath.Join(dir, "audit", "discord.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	var raw string
	if err := db.QueryRowContext(context.Background(), `SELECT raw_json FROM bot_audit_events WHERE event_type='agent_tool_result'`).Scan(&raw); err != nil {
		t.Fatalf("query bot audit event: %v", err)
	}
	var evt audit.BotEvent
	if err := json.Unmarshal([]byte(raw), &evt); err != nil {
		t.Fatalf("unmarshal raw event: %v", err)
	}
	if evt.Source != "reminder" || evt.JobID != "job-1" || evt.TargetID != "thread-1" || evt.ThreadID != "thread-1" {
		t.Fatalf("event routing fields = source:%q job:%q target:%q thread:%q", evt.Source, evt.JobID, evt.TargetID, evt.ThreadID)
	}
	if evt.Model != "model-1" || evt.Command != "Run report" || evt.Status != "completed" {
		t.Fatalf("event model/command/status = %q/%q/%q", evt.Model, evt.Command, evt.Status)
	}
	if evt.Metadata["cron_job_name"] != "Daily report" || evt.Metadata["tool_call_id"] != "tool-1" || evt.Metadata["kind"] != "execute" {
		t.Fatalf("event metadata = %+v", evt.Metadata)
	}
}

func TestCronAdapterDrainSafeEgressFlushesThreadTarget(t *testing.T) {
	dir := t.TempDir()
	rt := &recordingDiscordTransport{}
	ds, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatalf("new discord session: %v", err)
	}
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{discord: ds, dataDir: dir}
	b.safeEgress = newSafeEgressTask(b)
	adapter := &cronAdapter{botNotifier{bot: b}}

	if _, err := botegress.WritePending(dir, botegress.Action{
		ID:        "cron-thread",
		Action:    botegress.ActionSendMessage,
		ChannelID: "thread-1",
		Content:   "cron tool payload",
		CreatedAt: "2026-06-12T00:00:00Z",
	}); err != nil {
		t.Fatalf("write pending: %v", err)
	}

	adapter.drainSafeEgress("thread-1")

	paths, bodies := rt.Snapshot()
	if len(paths) != 1 || !strings.Contains(paths[0], "/channels/thread-1/messages") || !strings.Contains(bodies[0], "cron tool payload") {
		t.Fatalf("unexpected drained calls: paths=%v bodies=%v", paths, bodies)
	}
	actions, err := botegress.ReadPending(dir)
	if err != nil {
		t.Fatalf("read pending: %v", err)
	}
	if len(actions) != 0 {
		t.Fatalf("pending actions = %+v, want empty", actions)
	}
}

func TestCronAdapterPrepareCronThreadAddsCreatorOnlyForNewThread(t *testing.T) {
	rt := &recordingDiscordTransport{}
	ds, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatalf("new discord session: %v", err)
	}
	ds.Client = &http.Client{Transport: rt}
	manager := channel.NewManager(channel.ManagerConfig{DataDir: t.TempDir()})
	defer manager.StopAll()
	adapter := &cronAdapter{botNotifier{bot: &Bot{discord: ds, manager: manager}}}

	threadID, created, err := adapter.prepareCronThread(ds, &heartbeat.CronJob{
		OwnerChannelID:  "channel-1",
		TargetChannelID: "channel-1",
		CreatedByID:     "user-1",
	}, "Daily report")
	if err != nil {
		t.Fatalf("prepareCronThread: %v", err)
	}
	if !created || threadID == "" {
		t.Fatalf("prepareCronThread created=%v threadID=%q, want new thread", created, threadID)
	}
	paths, _ := rt.Snapshot()
	if !containsPath(paths, "/thread-members/user-1") {
		t.Fatalf("new cron thread should add creator once; paths=%v", paths)
	}
}

func TestCronAdapterPrepareCronThreadReusesReminderDeliveryThread(t *testing.T) {
	rt := &recordingDiscordTransport{}
	ds, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	ds.Client = &http.Client{Transport: rt}
	adapter := &cronAdapter{botNotifier{bot: &Bot{discord: ds}}}

	threadID, created, err := adapter.prepareCronThread(ds, &heartbeat.CronJob{
		OwnerChannelID:  "channel-1",
		TargetChannelID: "thread-1",
	}, "Reminder")
	if err != nil {
		t.Fatal(err)
	}
	if created || threadID != "thread-1" {
		t.Fatalf("prepare targeted reminder thread = %q created=%v", threadID, created)
	}
	paths, _ := rt.Snapshot()
	if len(paths) != 0 {
		t.Fatalf("targeted reminder created a nested thread: %v", paths)
	}
}

func TestCronAdapterPrepareCronThreadDoesNotReaddCreatorForExistingThread(t *testing.T) {
	rt := &recordingDiscordTransport{}
	ds, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatalf("new discord session: %v", err)
	}
	ds.Client = &http.Client{Transport: rt}
	if err := ds.State.GuildAdd(&discordgo.Guild{ID: "guild-1"}); err != nil {
		t.Fatal(err)
	}
	if err := ds.State.ChannelAdd(&discordgo.Channel{ID: "thread-1", GuildID: "guild-1", ParentID: "channel-1", Type: discordgo.ChannelTypeGuildPublicThread}); err != nil {
		t.Fatal(err)
	}
	manager := channel.NewManager(channel.ManagerConfig{DataDir: t.TempDir()})
	defer manager.StopAll()
	adapter := &cronAdapter{botNotifier{bot: &Bot{discord: ds, manager: manager}}}

	threadID, created, err := adapter.prepareCronThread(ds, &heartbeat.CronJob{
		OwnerChannelID:  "channel-1",
		TargetChannelID: "channel-1",
		ThreadID:        "thread-1",
		CreatedByID:     "user-1",
	}, "Daily report")
	if err != nil {
		t.Fatalf("prepareCronThread: %v", err)
	}
	if created || threadID != "thread-1" {
		t.Fatalf("prepareCronThread created=%v threadID=%q, want existing thread-1", created, threadID)
	}
	paths, _ := rt.Snapshot()
	if containsPath(paths, "/thread-members/user-1") {
		t.Fatalf("existing cron thread must not re-add creator who may have left; paths=%v", paths)
	}
}

func containsPath(paths []string, fragment string) bool {
	for _, path := range paths {
		if strings.Contains(path, fragment) {
			return true
		}
	}
	return false
}

func TestBuildCronCardDisplaysRunsInCronTimezone(t *testing.T) {
	L.Load("en")
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	job := &heartbeat.CronJob{
		ID:       "job-1",
		Name:     "Daily",
		Enabled:  true,
		Schedule: "0 8 * * *",
		Prompt:   "Run report",
		LastRun:  "2026-06-13T00:30:00Z",
		NextRun:  "2026-06-14T00:30:00Z",
	}

	content, _ := buildCronCard(job, loc)

	if !strings.Contains(content, "06/13 08:30") || !strings.Contains(content, "06/14 08:30") {
		t.Fatalf("cron card did not render RFC3339 timestamps in Asia/Taipei:\n%s", content)
	}
	if strings.Contains(content, "06/13 00:30") || strings.Contains(content, "06/14 00:30") {
		t.Fatalf("cron card leaked UTC timestamps:\n%s", content)
	}
}

func TestBuildCronCardRendersOneShotReminderWithoutCronControls(t *testing.T) {
	L.Load("en")
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	job := &heartbeat.CronJob{
		ID:              "reminder-1",
		Name:            "North drill reminder",
		TargetChannelID: "thread-1",
		Enabled:         true,
		OneShot:         true,
		Prompt:          "Check mobile network drill",
		NextRun:         "2026-08-13T06:25:00Z",
	}

	content, components := buildCronCard(job, loc)

	if !strings.Contains(content, "Reminder time: 08/13 14:25") || !strings.Contains(content, "Delivery target: <#thread-1>") || strings.Contains(content, "Schedule: ``") {
		t.Fatalf("one-shot reminder card should render reminder time without empty cron schedule:\n%s", content)
	}
	if len(components) != 1 {
		t.Fatalf("components = %+v, want one actions row", components)
	}
	row, ok := components[0].(discordgo.ActionsRow)
	if !ok {
		t.Fatalf("component type = %T, want ActionsRow", components[0])
	}
	if len(row.Components) != 3 {
		t.Fatalf("one-shot reminder controls = %+v, want pause/resume, edit, and delete", row.Components)
	}
	seenEdit := false
	for _, component := range row.Components {
		button, ok := component.(discordgo.Button)
		if !ok {
			t.Fatalf("component type = %T, want Button", component)
		}
		if strings.Contains(button.CustomID, "cron_run_") {
			t.Fatalf("one-shot reminder should not expose run control %q", button.CustomID)
		}
		seenEdit = seenEdit || strings.Contains(button.CustomID, "cron_edit_")
	}
	if !seenEdit {
		t.Fatalf("one-shot reminder controls = %+v, want edit button", row.Components)
	}
}

func TestOneShotReminderEditOpensReminderModal(t *testing.T) {
	L.Load("en")
	store, err := heartbeat.NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "reminder-edit", Name: "Drink", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1",
		Prompt: "drink water", Enabled: true, OneShot: true, CreatedByID: "viewer",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339), ScheduleHuman: "+1h",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{cronStore: store, cronTask: heartbeat.NewCronTask(store, nil, t.TempDir(), "UTC", "guild-1", 5)}

	b.handleCronButton(ds, cronButtonInteraction("cron_edit_"+job.ID))

	_, bodies := waitDiscordRequests(t, rt, 1)
	body := bodies[0]
	for _, want := range []string{"reminder_edit_modal_" + job.ID, "reminder_name", "reminder_time", "reminder_content"} {
		if !strings.Contains(body, want) {
			t.Fatalf("reminder edit modal missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "cron_model") || strings.Contains(body, "cron_schedule") {
		t.Fatalf("reminder edit modal exposed recurring cron fields: %s", body)
	}
}

func TestReminderEditSubmitUsesSharedUpdateService(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "reminder-edit", Name: "Old", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1",
		Prompt: "old", Enabled: true, OneShot: true, CreatedByID: "viewer",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339), ScheduleHuman: "+1h",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	task := heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 5)
	b := &Bot{cronStore: store, cronTask: task, cronTimezone: "UTC"}
	nextRun := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	interaction := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "interaction-reminder-edit", Token: "token-reminder-edit", Type: discordgo.InteractionModalSubmit,
		GuildID: "guild-1", ChannelID: "channel-1",
		Member: &discordgo.Member{User: &discordgo.User{ID: "viewer", Username: "Viewer"}},
		Data: discordgo.ModalSubmitInteractionData{
			CustomID: "reminder_edit_modal_" + job.ID,
			Components: []discordgo.MessageComponent{
				&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "reminder_name", Value: "New"}}},
				&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "reminder_time", Value: nextRun}}},
				&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "reminder_content", Value: "new content"}}},
			},
		},
	}}

	b.handleReminderEditSubmit(ds, interaction, job.ID)

	_, bodies := waitDiscordRequests(t, rt, 1)
	if body := bodies[0]; !strings.Contains(body, `"type":7`) || !strings.Contains(body, "Reminder updated") || !strings.Contains(body, "new content") || !strings.Contains(body, "cron_edit_reminder-edit") {
		t.Fatalf("modal submit did not refresh the reminder card in place: %s", body)
	}
	got, ok := store.Get(job.ID)
	if !ok || got.Name != "New" || got.Prompt != "new content" || got.NextRun != nextRun {
		t.Fatalf("updated reminder = %+v ok=%v", got, ok)
	}
}

func TestReminderEditSubmitPreservesUnchangedRelativeDeliveryTime(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	nextRun := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	job := &heartbeat.CronJob{
		ID: "reminder-relative", Name: "Old", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1",
		Prompt: "old", Enabled: true, OneShot: true, CreatedByID: "viewer",
		NextRun: nextRun, ScheduleHuman: "+2h",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{
		cronStore:    store,
		cronTask:     heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 5),
		cronTimezone: "UTC",
	}
	interaction := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "interaction-reminder-relative", Token: "token-reminder-relative", Type: discordgo.InteractionModalSubmit,
		GuildID: "guild-1", ChannelID: "channel-1",
		Member: &discordgo.Member{User: &discordgo.User{ID: "viewer", Username: "Viewer"}},
		Data: discordgo.ModalSubmitInteractionData{
			CustomID: "reminder_edit_modal_" + job.ID,
			Components: []discordgo.MessageComponent{
				&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "reminder_name", Value: "New"}}},
				&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "reminder_time", Value: "+2h"}}},
				&discordgo.ActionsRow{Components: []discordgo.MessageComponent{&discordgo.TextInput{CustomID: "reminder_content", Value: "new content"}}},
			},
		},
	}}

	b.handleReminderEditSubmit(ds, interaction, job.ID)
	waitDiscordRequests(t, rt, 1)

	got, ok := store.Get(job.ID)
	if !ok || got.NextRun != nextRun {
		t.Fatalf("unchanged relative edit shifted next run: got %+v, want %s", got, nextRun)
	}
}

func TestOneShotReminderPauseUsesAuthenticatedUpdateService(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "reminder-pause", Name: "Drink", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1",
		Prompt: "drink water", Enabled: true, OneShot: true, CreatedByID: "viewer",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{
		cronStore: store,
		cronTask:  heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 5),
	}

	b.handleCronButton(ds, cronButtonInteraction("cron_pause_"+job.ID))

	_, bodies := waitDiscordRequests(t, rt, 1)
	updated, ok := store.Get(job.ID)
	if !ok || updated.Enabled {
		t.Fatalf("paused reminder = %+v ok=%v", updated, ok)
	}
	if body := bodies[0]; !strings.Contains(body, `"type":7`) || !strings.Contains(body, "Paused") {
		t.Fatalf("pause did not refresh the reminder card: %s", body)
	}
}

func TestCronComponentUpdatesSuppressMentionsAndRedactNames(t *testing.T) {
	L.Load("en")
	t.Setenv("CRON_CARD_SECRET", "cron-secret-value")
	store, err := heartbeat.NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []*heartbeat.CronJob{
		{ID: "job-pause", Name: "API_TOKEN=cron-secret-value <@123> @everyone", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1", Schedule: "0 8 * * *", Prompt: "API_TOKEN=cron-secret-value prompt", Enabled: true},
		{ID: "job-delete", Name: "API_TOKEN=cron-secret-value <@123> @everyone", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1", Schedule: "0 8 * * *", Prompt: "API_TOKEN=cron-secret-value prompt", Enabled: true},
	} {
		if err := store.Add(job); err != nil {
			t.Fatalf("Add cron %s: %v", job.ID, err)
		}
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, []*discordgo.PermissionOverwrite{
		userMemberManageOverwrite("viewer", discordgo.PermissionManageChannels),
	})
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{cronStore: store, cronTask: heartbeat.NewCronTask(store, nil, t.TempDir(), "UTC", "guild-1", 5)}

	b.handleCronButton(ds, cronButtonInteraction("cron_pause_job-pause"))
	b.handleCronButton(ds, cronButtonInteraction("cron_delete_job-delete"))

	_, bodies := waitDiscordRequests(t, rt, 2)
	for _, body := range bodies {
		if !strings.Contains(body, `"allowed_mentions":{`) {
			t.Fatalf("cron component update missing allowed_mentions object: %s", body)
		}
		if strings.Contains(body, "cron-secret-value") {
			t.Fatalf("cron component update leaked env secret: %s", body)
		}
	}
}

func TestCronJobsVisibleToActorHidesRecurringAndOtherCreators(t *testing.T) {
	jobs := []*heartbeat.CronJob{
		{ID: "cron", OneShot: false, CreatedByID: "creator"},
		{ID: "mine", OneShot: true, CreatedByID: "creator"},
		{ID: "other", OneShot: true, CreatedByID: "other"},
	}
	visible := cronJobsVisibleToActor(jobs, "creator", false)
	if len(visible) != 1 || visible[0].ID != "mine" {
		t.Fatalf("creator-visible jobs = %+v, want own reminder only", visible)
	}
	if managed := cronJobsVisibleToActor(jobs, "manager", true); len(managed) != len(jobs) {
		t.Fatalf("manager-visible jobs = %+v, want all jobs", managed)
	}
}

func TestCronListPaginatesStableParentInventoryForGM(t *testing.T) {
	L.Load("en")
	store, err := heartbeat.NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for index := 1; index <= 6; index++ {
		targetID := "channel-1"
		if index%2 == 0 {
			targetID = "thread-1"
		}
		if err := store.Add(&heartbeat.CronJob{
			ID: fmt.Sprintf("job-%d", index), Name: fmt.Sprintf("Job %d", index),
			OwnerChannelID: "channel-1", TargetChannelID: targetID, OneShot: true,
			Prompt: fmt.Sprintf("prompt %d", index), Enabled: true, CreatedByID: "other",
			NextRun: fmt.Sprintf("2030-01-%02dT00:00:00Z", index),
		}); err != nil {
			t.Fatal(err)
		}
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{cronStore: store, gmUserIDs: parseDiscordUserIDSet("gm")}
	interaction := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "cron-list-parent", AppID: "app-1", Token: "token-parent",
		Type: discordgo.InteractionApplicationCommand, GuildID: "guild-1", ChannelID: "channel-1",
		Member: &discordgo.Member{User: &discordgo.User{ID: "gm", Username: "GM"}},
	}}
	b.handleCronList(ds, interaction, ctxForAudit("channel-1", "channel-1", false, "guild-1", "gm", "GM"))
	_, bodies := waitDiscordRequests(t, rt, 2)
	firstPage := bodies[1]
	for _, want := range []string{"Job 1", "Job 2", "Job 3", "Job 4", "Page 1/2", "cron_page_1"} {
		if !strings.Contains(firstPage, want) {
			t.Fatalf("first cron page missing %q: %s", want, firstPage)
		}
	}
	if strings.Contains(firstPage, "Job 5") || strings.Contains(firstPage, "Job 6") {
		t.Fatalf("first cron page exceeded page size: %s", firstPage)
	}

	pageInteraction := cronButtonInteraction("cron_page_1")
	pageInteraction.Member.User.ID = "gm"
	b.handleCronButton(ds, pageInteraction)
	_, bodies = waitDiscordRequests(t, rt, 3)
	secondPage := bodies[2]
	for _, want := range []string{"Job 5", "Job 6", "Page 2/2"} {
		if !strings.Contains(secondPage, want) {
			t.Fatalf("second cron page missing %q: %s", want, secondPage)
		}
	}
	if strings.Contains(secondPage, "Job 1") {
		t.Fatalf("second cron page repeated first page: %s", secondPage)
	}
}

func TestCronListGroupsEachItemWithItsControlsBeforePagination(t *testing.T) {
	L.Load("en")
	jobs := []*heartbeat.CronJob{
		{ID: "first", Name: "First", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", OneShot: true, Prompt: "first", Enabled: true, NextRun: "2030-01-01T00:00:00Z"},
		{ID: "second", Name: "Second", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", OneShot: true, Prompt: "second", Enabled: true, NextRun: "2030-01-02T00:00:00Z"},
	}

	_, components := buildCronListPage(jobs, 0, "channel-1", "channel-1", time.UTC)
	if len(components) != 4 {
		t.Fatalf("components = %d, want header, two item containers, and navigation", len(components))
	}
	if _, ok := components[0].(discordgo.TextDisplay); !ok {
		t.Fatalf("first component = %T, want TextDisplay header", components[0])
	}
	for index, job := range jobs {
		container, ok := components[index+1].(discordgo.Container)
		if !ok {
			t.Fatalf("item %d component = %T, want Container", index+1, components[index+1])
		}
		if len(container.Components) != 2 {
			t.Fatalf("item %d children = %d, want text then controls", index+1, len(container.Components))
		}
		text, ok := container.Components[0].(discordgo.TextDisplay)
		if !ok || !strings.Contains(text.Content, job.Name) {
			t.Fatalf("item %d text = %#v, want job %q", index+1, container.Components[0], job.Name)
		}
		row, ok := cronActionRow(container.Components[1])
		if !ok {
			t.Fatalf("item %d controls = %T, want ActionsRow", index+1, container.Components[1])
		}
		for _, child := range row.Components {
			button, ok := cronButton(child)
			if !ok || !strings.HasSuffix(button.CustomID, job.ID) {
				t.Fatalf("item %d control = %#v, want only job %q controls", index+1, child, job.ID)
			}
		}
	}
	navigation, ok := cronActionRow(components[len(components)-1])
	if !ok || len(navigation.Components) != 3 {
		t.Fatalf("last component = %#v, want pagination row", components[len(components)-1])
	}
}

func TestCronListThreadShowsParentRecurringReadOnlyForGM(t *testing.T) {
	L.Load("en")
	jobs := []*heartbeat.CronJob{
		{ID: "cron", Name: "Parent recurring", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", Schedule: "0 9 * * *", Prompt: "run", Enabled: true},
		{ID: "reminder", Name: "Thread reminder", OwnerChannelID: "channel-1", TargetChannelID: "thread-1", OneShot: true, Prompt: "notify", Enabled: true, NextRun: "2030-01-01T00:00:00Z"},
	}
	content, components := buildCronListPage(jobs, 0, "channel-1", "thread-1", time.UTC)
	if !strings.Contains(content, "Parent recurring") || !strings.Contains(content, "Thread reminder") ||
		!strings.Contains(content, "Manage this parent-channel recurring task from the parent channel") {
		t.Fatalf("thread cron page content = %s", content)
	}
	customIDs := cronComponentCustomIDs(components)
	if containsString(customIDs, "cron_pause_cron") || containsString(customIDs, "cron_edit_cron") ||
		containsString(customIDs, "cron_run_cron") || containsString(customIDs, "cron_delete_cron") {
		t.Fatalf("thread recurring task exposed management controls: %v", customIDs)
	}
	if !containsString(customIDs, "cron_pause_reminder") || !containsString(customIDs, "cron_edit_reminder") {
		t.Fatalf("thread reminder controls missing: %v", customIDs)
	}
}

func TestCronListPageMutationPreservesInventoryAndNavigation(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	jobs := []*heartbeat.CronJob{
		{ID: "first", Name: "First", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", Schedule: "0 8 * * *", Prompt: "first", Enabled: true},
		{ID: "second", Name: "Second", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", Schedule: "0 9 * * *", Prompt: "second", Enabled: true},
	}
	for _, job := range jobs {
		if err := store.Add(job); err != nil {
			t.Fatal(err)
		}
	}
	_, components := buildCronListPage(store.ListByOwner("channel-1"), 0, "channel-1", "channel-1", time.UTC)
	interaction := cronButtonInteraction("cron_pause_first")
	interaction.Member.User.ID = "gm"
	interaction.Message = &discordgo.Message{Components: components}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{
		cronStore: store,
		cronTask:  heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 5),
		gmUserIDs: parseDiscordUserIDSet("gm"),
	}
	b.handleCronButton(ds, interaction)
	_, bodies := waitDiscordRequests(t, rt, 1)
	body := bodies[0]
	for _, want := range []string{"Paused", "First", "Second", "Page 1/1", "cron_page_current_0", `"flags":32768`, `"type":17`} {
		if !strings.Contains(body, want) {
			t.Fatalf("updated cron page missing %q: %s", want, body)
		}
	}
}

func TestCronListDeleteConfirmationPreservesComponentsV2AndPagination(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "delete-v2", Name: "Delete v2", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		Schedule: "0 9 * * *", Prompt: "run", Enabled: true,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	_, components := buildCronListPage([]*heartbeat.CronJob{job}, 0, "channel-1", "channel-1", time.UTC)
	request := cronButtonInteraction("cron_delete_" + job.ID)
	request.Member.User.ID = "gm"
	request.Message = &discordgo.Message{Flags: discordgo.MessageFlagsIsComponentsV2, Components: components}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{
		cronStore: store,
		cronTask:  heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 5),
		gmUserIDs: parseDiscordUserIDSet("gm"),
	}

	b.handleCronButton(ds, request)
	_, bodies := waitDiscordRequests(t, rt, 1)
	body := bodies[0]
	for _, want := range []string{`"flags":32768`, `"type":17`, "cron_delete_confirm_" + job.ID, "cron_page_current_0"} {
		if !strings.Contains(body, want) {
			t.Fatalf("components-v2 delete confirmation missing %q: %s", want, body)
		}
	}
	if !strings.Contains(body, `"content":""`) {
		t.Fatalf("components-v2 delete confirmation did not keep legacy content empty: %s", body)
	}
}

func TestCronDeleteRequiresConfirmationAndReauthorization(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "delete-me", Name: "Delete me", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		Schedule: "0 9 * * *", Prompt: "run", Enabled: true,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{
		cronStore: store,
		cronTask:  heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 5),
		gmUserIDs: parseDiscordUserIDSet("gm"),
	}

	request := cronButtonInteraction("cron_delete_" + job.ID)
	request.Member.User.ID = "gm"
	b.handleCronButton(ds, request)
	_, bodies := waitDiscordRequests(t, rt, 1)
	if _, ok := store.Get(job.ID); !ok {
		t.Fatal("first delete click removed the job without confirmation")
	}
	if body := bodies[0]; !strings.Contains(body, "Permanently delete") || !strings.Contains(body, "cron_delete_confirm_"+job.ID) {
		t.Fatalf("delete confirmation response = %s", body)
	}

	confirm := cronButtonInteraction("cron_delete_confirm_" + job.ID)
	confirm.Member.User.ID = "gm"
	b.gmUserIDs = map[string]bool{}
	b.handleCronButton(ds, confirm)
	_, bodies = waitDiscordRequests(t, rt, 3)
	if _, ok := store.Get(job.ID); !ok {
		t.Fatal("delete confirmation bypassed permission revocation")
	}
	if body := bodies[2]; !strings.Contains(body, "channel manager") {
		t.Fatalf("revoked delete confirmation response = %s", body)
	}

	b.gmUserIDs = parseDiscordUserIDSet("gm")
	b.handleCronButton(ds, confirm)
	_, bodies = waitDiscordRequests(t, rt, 4)
	if _, ok := store.Get(job.ID); ok {
		t.Fatal("authorized confirmed delete left the job in storage")
	}
	if body := bodies[3]; !strings.Contains(body, "Deleted") {
		t.Fatalf("confirmed delete response = %s", body)
	}
}

func TestReminderCreatedMessageDistinguishesAgentMode(t *testing.T) {
	L.Load("en")
	message := reminderCreatedMessage(
		time.Date(2030, time.January, 2, 9, 30, 0, 0, time.UTC),
		time.UTC,
		"thread-1",
		true,
		"check deployment",
	)
	for _, want := range []string{"2030/01/02 09:30", "UTC", "<#thread-1>", "Agent execution", "/cron-list"} {
		if !strings.Contains(message, want) {
			t.Fatalf("agent reminder confirmation missing %q: %s", want, message)
		}
	}
}

func TestLegacyCronListRedirectsWithoutExposingPrompt(t *testing.T) {
	L.Load("en")
	var reply string
	b := &Bot{}
	b.handleCronTextCommand(nil, cmdCtx{reply: func(message string) { reply = message }}, "!cron list")
	if !strings.Contains(reply, "/cron-list") || strings.Contains(reply, "Prompt") {
		t.Fatalf("legacy cron list reply = %q", reply)
	}
}

func cronComponentCustomIDs(components []discordgo.MessageComponent) []string {
	var customIDs []string
	for _, component := range components {
		switch value := component.(type) {
		case discordgo.Container:
			customIDs = append(customIDs, cronComponentCustomIDs(value.Components)...)
		case *discordgo.Container:
			if value != nil {
				customIDs = append(customIDs, cronComponentCustomIDs(value.Components)...)
			}
		default:
			row, ok := cronActionRow(component)
			if !ok {
				continue
			}
			for _, child := range row.Components {
				button, ok := cronButton(child)
				if ok {
					customIDs = append(customIDs, button.CustomID)
				}
			}
		}
	}
	return customIDs
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestCronListParentAndThreadScopesOrdinaryCreator(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []*heartbeat.CronJob{
		{ID: "cron", Name: "Manager cron", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", Schedule: "0 9 * * *", Prompt: "run", Enabled: true},
		{ID: "mine", Name: "Mine", OwnerChannelID: "channel-1", TargetChannelID: "thread-1", OneShot: true, Prompt: "mine", Enabled: true, CreatedByID: "viewer", NextRun: "2999-01-01T00:00:00Z"},
		{ID: "sibling", Name: "Sibling", OwnerChannelID: "channel-1", TargetChannelID: "thread-2", OneShot: true, Prompt: "sibling", Enabled: true, CreatedByID: "viewer", NextRun: "2999-01-01T00:00:00Z"},
		{ID: "other", Name: "Other", OwnerChannelID: "channel-1", TargetChannelID: "thread-1", OneShot: true, Prompt: "other", Enabled: true, CreatedByID: "other", NextRun: "2999-01-01T00:00:00Z"},
	} {
		if err := store.Add(job); err != nil {
			t.Fatal(err)
		}
	}

	run := func(targetID string, inThread bool) string {
		rt := &recordingDiscordTransport{}
		ds := testPeerPermissionSession(t, nil)
		ds.Client = &http.Client{Transport: rt}
		interaction := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
			ID: "cron-list-" + targetID, AppID: "app-1", Token: "token-" + targetID,
			Type: discordgo.InteractionApplicationCommand, GuildID: "guild-1", ChannelID: targetID,
			Member: &discordgo.Member{User: &discordgo.User{ID: "viewer", Username: "Viewer"}},
		}}
		b := &Bot{cronStore: store}
		auditCtx := ctxForAudit("channel-1", targetID, inThread, "guild-1", "viewer", "Viewer")
		b.handleCronList(ds, interaction, auditCtx)
		_, bodies := waitDiscordRequests(t, rt, 2)
		return strings.Join(bodies, "\n")
	}

	parent := run("channel-1", false)
	if !strings.Contains(parent, "Mine") || !strings.Contains(parent, "Sibling") ||
		strings.Contains(parent, "Manager cron") || strings.Contains(parent, "Other") {
		t.Fatalf("ordinary parent list scope:\n%s", parent)
	}
	thread := run("thread-1", true)
	if !strings.Contains(thread, "Mine") || strings.Contains(thread, "Sibling") ||
		strings.Contains(thread, "Manager cron") || strings.Contains(thread, "Other") {
		t.Fatalf("ordinary thread list scope:\n%s", thread)
	}
}

func TestThreadReminderPersistsParentOwnerAndThreadTarget(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{cronStore: store, cronTimezone: "UTC"}
	interaction := &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "remind-thread", AppID: "app-1", Token: "token-remind", Type: discordgo.InteractionApplicationCommand,
		GuildID: "guild-1", ChannelID: "thread-1",
		Member: &discordgo.Member{User: &discordgo.User{ID: "viewer", Username: "Viewer"}},
	}}
	auditCtx := ctxForAudit("channel-1", "thread-1", true, "guild-1", "viewer", "Viewer")

	b.handleRemind(ds, interaction, auditCtx, "2999-01-01 09:00", "check deployment", false)

	_, bodies := waitDiscordRequests(t, rt, 1)
	var response struct {
		Data struct {
			Content string `json:"content"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &response); err != nil {
		t.Fatalf("decode reminder confirmation: %v", err)
	}
	for _, want := range []string{"2999/01/01 09:00", "UTC", "<#thread-1>", "Notify only", "check deployment", "/cron-list"} {
		if !strings.Contains(response.Data.Content, want) {
			t.Fatalf("reminder confirmation missing %q: %s", want, response.Data.Content)
		}
	}
	jobs := store.All()
	if len(jobs) != 1 || jobs[0].OwnerChannelID != "channel-1" || jobs[0].TargetChannelID != "thread-1" || jobs[0].CreatedByID != "viewer" {
		t.Fatalf("thread reminder = %+v", jobs)
	}
}

func TestCronRecurringCardMutationReauthorizesManager(t *testing.T) {
	L.Load("en")
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		Schedule: "0 8 * * *", Prompt: "run", Enabled: true,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{cronStore: store, cronTask: heartbeat.NewCronTask(store, nil, dir, "UTC", "guild-1", 5)}

	b.handleCronButton(ds, cronButtonInteraction("cron_pause_"+job.ID))

	_, bodies := waitDiscordRequests(t, rt, 1)
	if body := bodies[0]; !strings.Contains(body, "Only the reminder creator or a channel manager") {
		t.Fatalf("unauthorized card response = %s", body)
	}
	if got, _ := store.Get(job.ID); !got.Enabled {
		t.Fatalf("unauthorized card mutation changed job: %+v", got)
	}
}

func TestCronPromptConfirmCustomIDIsOpaque(t *testing.T) {
	result := &ParsedCronJob{Name: "API_TOKEN=cron-secret-value", Schedule: "0 8 * * *", Prompt: "API_TOKEN=cron-secret-value"}
	b := &Bot{}
	customID := b.cronPromptConfirmCustomID(result)
	if !strings.HasPrefix(customID, "cronp_confirm_") {
		t.Fatalf("customID = %q, want cronp_confirm prefix", customID)
	}
	for _, leaked := range []string{"API_TOKEN", "cron-secret-value", result.Schedule} {
		if strings.Contains(customID, leaked) {
			t.Fatalf("cron prompt confirm custom_id leaked %q: %s", leaked, customID)
		}
	}
	cached, ok := b.cronPromptCache.LoadAndDelete(strings.TrimPrefix(customID, "cronp_confirm_"))
	if !ok || cached != result {
		t.Fatalf("cached result = %+v ok=%v, want original parsed result", cached, ok)
	}
}

func cronButtonInteraction(customID string) *discordgo.InteractionCreate {
	return &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID:        "interaction-" + customID,
		Token:     "token-" + customID,
		Type:      discordgo.InteractionMessageComponent,
		GuildID:   "guild-1",
		ChannelID: "channel-1",
		Member:    &discordgo.Member{User: &discordgo.User{ID: "viewer", Username: "Viewer"}},
		Data:      discordgo.MessageComponentInteractionData{CustomID: customID, ComponentType: discordgo.ButtonComponent},
	}}
}

func TestOneShotCronActionUnsupportedOnlyBlocksRun(t *testing.T) {
	oneShot := &heartbeat.CronJob{OneShot: true}
	if !oneShotCronActionUnsupported(oneShot, "run") {
		t.Fatal("one-shot run should be blocked")
	}
	for _, action := range []string{"edit", "pause", "resume", "delete"} {
		if oneShotCronActionUnsupported(oneShot, action) {
			t.Fatalf("one-shot action %q should remain allowed", action)
		}
	}
	if oneShotCronActionUnsupported(&heartbeat.CronJob{}, "run") {
		t.Fatal("recurring cron run should remain allowed")
	}
}
