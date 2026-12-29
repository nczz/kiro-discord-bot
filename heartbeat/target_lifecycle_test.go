package heartbeat

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCronDisableTargetCancelsRunningAndCannotBeOverwrittenByStaleFinish(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{ID: "cron-1", Name: "Daily", OwnerChannelID: "deleted-target", TargetChannelID: "deleted-target", GuildID: "guild-1", Schedule: "0 9 * * *", Prompt: "Run", Enabled: true}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	writePendingAction(t, filepath.Join(pendingDir, "create.json"), PendingAction{Action: "create", Job: &PendingJob{Name: "Replacement", OwnerChannelID: job.OwnerChannelID, TargetChannelID: job.TargetChannelID, GuildID: job.GuildID, Schedule: job.Schedule, Prompt: job.Prompt}})
	task := NewCronTask(store, &fakeCronDeps{}, dir, "UTC", "guild-1", 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	task.cancels.Store(job.ID, cancel)

	count, err := task.DisableTarget(job.TargetChannelID)
	if err != nil || count != 2 {
		t.Fatalf("DisableTarget count/error = %d/%v, want 2/nil", count, err)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("running cron context was not canceled")
	}
	task.finishJob(job, time.Now())
	got, ok := store.Get(job.ID)
	if !ok || got.Enabled || got.RunOnce || got.NextRun != "" {
		t.Fatalf("disabled cron was revived by stale finish: %+v ok=%v", got, ok)
	}
}

func TestMonitorDisableTargetCancelsRunningAndCannotBeOverwrittenByStaleFinish(t *testing.T) {
	dir := t.TempDir()
	store, err := NewMonitorStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &MonitorJob{ID: "monitor-1", Name: "Health", ChannelID: "deleted-target", GuildID: "guild-1", Schedule: "*/5 * * * *", CheckPrompt: "check", NotifyWhen: "failed", Enabled: true}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "monitor", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(MonitorPendingAction{Action: "create", Job: &MonitorJob{Name: "Replacement", ChannelID: job.ChannelID, GuildID: job.GuildID, Schedule: job.Schedule, CheckPrompt: job.CheckPrompt, NotifyWhen: job.NotifyWhen}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pendingDir, "create.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	task := NewMonitorTask(store, &fakeMonitorDeps{initialized: true}, dir, "UTC", "guild-1", 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	task.cancels.Store(job.ID, cancel)

	count, err := task.DisableTarget(job.ChannelID)
	if err != nil || count != 2 {
		t.Fatalf("DisableTarget count/error = %d/%v, want 2/nil", count, err)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("running monitor context was not canceled")
	}
	task.finishJob(job, time.Now(), false)
	got, ok := store.Get(job.ID)
	if !ok || got.Enabled || got.RunOnce || got.NextRun != "" {
		t.Fatalf("disabled monitor was revived by stale finish: %+v ok=%v", got, ok)
	}
}

func TestCronUnavailableTargetStopsBeforeAgentAllocation(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{ID: "cron-1", Name: "Daily", OwnerChannelID: "missing", TargetChannelID: "missing", GuildID: "guild-1", Schedule: "0 9 * * *", Prompt: "run", Enabled: true}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{targetUnavailable: true}
	NewCronTask(store, deps, dir, "UTC", "guild-1", 1).execute(job, time.Now())
	if deps.startCalls != 0 {
		t.Fatalf("missing target allocated %d cron agents", deps.startCalls)
	}
}

func TestMonitorUnavailableTargetStopsBeforeAgentAllocation(t *testing.T) {
	dir := t.TempDir()
	store, err := NewMonitorStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &MonitorJob{ID: "monitor-1", Name: "Health", ChannelID: "missing", GuildID: "guild-1", Schedule: "*/5 * * * *", CheckPrompt: "check", NotifyWhen: "failed", Enabled: true}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	deps := &fakeMonitorDeps{initialized: true, targetUnavailable: true}
	NewMonitorTask(store, deps, dir, "UTC", "guild-1", 1).execute(job, time.Now())
	if deps.startCalls != 0 {
		t.Fatalf("missing target allocated %d monitor agents", deps.startCalls)
	}
}
