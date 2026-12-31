package heartbeat

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/internal/channelmeta"
	L "github.com/nczz/kiro-discord-bot/locale"
)

type fakeCronDeps struct {
	askErr               error
	channelCWD           string
	uninitialized        bool
	startCalls           int
	startCWD             string
	startChannel         string
	initializedChannel   string
	cwdChannel           string
	availableTarget      string
	recordCalls          int
	recordJobID          string
	recordThread         string
	recordStatus         string
	responseCalls        int
	responseSent         bool
	responseContent      string
	notifyChannel        string
	notifyMsg            string
	notifyMentionChannel string
	notifyMentionMsg     string
	notifyMentionUser    string
	askJobID             string
	askDeadline          time.Time
	askDeadlineSet       bool
	askSent              bool
	askSentSet           bool
	noThread             bool
	usageLimitRejected   bool
	usageLimitMessage    string
	usageLimitUser       string
	rejectEmptyOwner     bool
	targetUnavailable    bool
}

func (f *fakeCronDeps) StartTempAgent(_, cwd, _, channelID string) (*acp.Agent, error) {
	f.startCalls++
	f.startCWD = cwd
	f.startChannel = channelID
	return &acp.Agent{}, nil
}

func (f *fakeCronDeps) StopTempAgent(*acp.Agent) {}
func (f *fakeCronDeps) TargetAvailable(channelID string) bool {
	f.availableTarget = channelID
	return !f.targetUnavailable
}

func (f *fakeCronDeps) ChannelInitialized(channelID string) bool {
	f.initializedChannel = channelID
	return !f.uninitialized
}

func (f *fakeCronDeps) UsageLimitRejection(_ string, userID string) (string, bool) {
	f.usageLimitUser = userID
	if f.rejectEmptyOwner && strings.TrimSpace(userID) == "" {
		return "Usage limit enforcement is enabled, but this scheduled agent job has no owner.", true
	}
	return f.usageLimitMessage, f.usageLimitRejected
}

func (f *fakeCronDeps) ChannelCWD(channelID string) string {
	f.cwdChannel = channelID
	if f.channelCWD == "" {
		return "/channel/default"
	}
	return f.channelCWD
}

func (f *fakeCronDeps) AskAgentInThread(ctx context.Context, _ *acp.Agent, job *CronJob, _, _ string) (string, string, bool, error) {
	if deadline, ok := ctx.Deadline(); ok {
		f.askDeadline = deadline
		f.askDeadlineSet = true
	}
	f.askJobID = job.ID
	threadID := "thread-1"
	if f.noThread {
		threadID = ""
	}
	responseSent := true
	if f.askSentSet {
		responseSent = f.askSent
	}
	if f.askErr != nil {
		return "", threadID, responseSent, f.askErr
	}
	return "ok", threadID, responseSent, nil
}

func (f *fakeCronDeps) RecordAgentUsage(_ *acp.Agent, job *CronJob, threadID, status string) {
	f.recordCalls++
	f.recordJobID = job.ID
	f.recordThread = threadID
	f.recordStatus = status
}

func (f *fakeCronDeps) RecordAgentResponse(_ *acp.Agent, _ *CronJob, _, _, content string, responseSent bool) {
	f.responseCalls++
	f.responseContent = content
	f.responseSent = responseSent
}
func (f *fakeCronDeps) Notify(channelID, msg string) {
	f.notifyChannel = channelID
	f.notifyMsg = msg
}

func (f *fakeCronDeps) NotifyMention(channelID, msg, userID string) {
	f.notifyMentionChannel = channelID
	f.notifyMentionMsg = msg
	f.notifyMentionUser = userID
}

func TestCronStoreMigratesLegacyThreadReminderOwner(t *testing.T) {
	dir := t.TempDir()
	if err := channelmeta.Upsert(dir, channelmeta.Entry{
		ID:              "thread-1",
		GuildID:         "guild-1",
		Type:            "thread",
		ParentChannelID: "channel-1",
	}); err != nil {
		t.Fatal(err)
	}
	cronDir := filepath.Join(dir, "cron")
	if err := os.MkdirAll(cronDir, 0755); err != nil {
		t.Fatal(err)
	}
	raw := `{"reminder-1":{"id":"reminder-1","name":"Legacy","channel_id":"thread-1","guild_id":"guild-1","prompt":"notify","enabled":true,"one_shot":true}}`
	if err := os.WriteFile(filepath.Join(cronDir, "cron.json"), []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}

	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job, ok := store.Get("reminder-1")
	if !ok {
		t.Fatal("legacy reminder missing after migration")
	}
	if job.OwnerChannelID != "channel-1" || job.TargetChannelID != "thread-1" {
		t.Fatalf("migrated reminder owner/target = %q/%q", job.OwnerChannelID, job.TargetChannelID)
	}

	persisted, err := os.ReadFile(filepath.Join(cronDir, "cron.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(persisted), `"owner_channel_id": "channel-1"`) ||
		!strings.Contains(string(persisted), `"channel_id": "thread-1"`) {
		t.Fatalf("migration was not persisted: %s", persisted)
	}
}

func TestCronStoreReconcilesLegacyReminderOwnerFromLiveState(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "reminder-1", Name: "Legacy", TargetChannelID: "thread-1",
		GuildID: "guild-1", Prompt: "notify", Enabled: true, OneShot: true,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileOwnerChannels(func(targetID string) string {
		if targetID == "thread-1" {
			return "channel-1"
		}
		return ""
	}); err != nil {
		t.Fatal(err)
	}
	got, ok := store.Get(job.ID)
	if !ok || got.OwnerChannelID != "channel-1" || got.TargetChannelID != "thread-1" {
		t.Fatalf("reconciled reminder = %+v ok=%v", got, ok)
	}
}

func TestCronStoreListForTargetScopesOwnerInventory(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []*CronJob{
		{ID: "cron", Name: "Cron", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", Schedule: "0 9 * * *"},
		{ID: "parent", Name: "Parent reminder", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", OneShot: true},
		{ID: "thread-1", Name: "Thread one", OwnerChannelID: "channel-1", TargetChannelID: "thread-1", OneShot: true},
		{ID: "thread-2", Name: "Thread two", OwnerChannelID: "channel-1", TargetChannelID: "thread-2", OneShot: true},
		{ID: "other", Name: "Other", OwnerChannelID: "channel-2", TargetChannelID: "channel-2", Schedule: "0 9 * * *"},
	} {
		if err := store.Add(job); err != nil {
			t.Fatal(err)
		}
	}

	parent := store.ListForTarget("channel-1", "channel-1")
	if len(parent) != 4 {
		t.Fatalf("parent inventory = %d jobs, want 4: %+v", len(parent), parent)
	}
	thread := store.ListForTarget("channel-1", "thread-1")
	if len(thread) != 2 {
		t.Fatalf("thread inventory = %d jobs, want recurring plus exact reminder: %+v", len(thread), thread)
	}
	got := map[string]bool{}
	for _, job := range thread {
		got[job.ID] = true
	}
	if !got["cron"] || !got["thread-1"] || got["parent"] || got["thread-2"] {
		t.Fatalf("thread inventory IDs = %+v", got)
	}
}

func TestCronStoreListsJobsByNextRunThenName(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []*CronJob{
		{ID: "no-next", Name: "Later", OwnerChannelID: "channel-1", TargetChannelID: "channel-1"},
		{ID: "second", Name: "Beta", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", NextRun: "2030-01-02T00:00:00Z"},
		{ID: "first-b", Name: "Bravo", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", NextRun: "2030-01-01T00:00:00Z"},
		{ID: "first-a", Name: "Alpha", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", NextRun: "2030-01-01T00:00:00Z"},
	} {
		if err := store.Add(job); err != nil {
			t.Fatal(err)
		}
	}
	jobs := store.ListForTarget("channel-1", "channel-1")
	got := make([]string, 0, len(jobs))
	for _, job := range jobs {
		got = append(got, job.ID)
	}
	want := []string{"first-a", "first-b", "second", "no-next"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("sorted job IDs = %v, want %v", got, want)
	}
}

func TestCronStoreResolveRecurringByOwnerRejectsAmbiguousNamesAndReminders(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []*CronJob{
		{ID: "cron-a", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", Schedule: "0 8 * * *"},
		{ID: "cron-b", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", Schedule: "0 9 * * *"},
		{ID: "cron-c", Name: "Weekly", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", Schedule: "0 8 * * 1"},
		{ID: "reminder", Name: "Weekly", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", OneShot: true},
	} {
		if err := store.Add(job); err != nil {
			t.Fatal(err)
		}
	}

	if job, err := store.ResolveRecurringByOwner("channel-1", "cron-b"); err != nil || job.ID != "cron-b" {
		t.Fatalf("resolve by ID = %+v, %v", job, err)
	}
	if _, err := store.ResolveRecurringByOwner("channel-1", "Daily"); !errors.Is(err, ErrCronLookupAmbiguous) {
		t.Fatalf("duplicate name error = %v, want ErrCronLookupAmbiguous", err)
	}
	if job, err := store.ResolveRecurringByOwner("channel-1", "Weekly"); err != nil || job.ID != "cron-c" {
		t.Fatalf("reminder should not make recurring lookup ambiguous: %+v, %v", job, err)
	}
	if _, err := store.ResolveRecurringByOwner("channel-1", "reminder"); !errors.Is(err, ErrCronLookupNotFound) {
		t.Fatalf("one-shot ID error = %v, want ErrCronLookupNotFound", err)
	}
}

func TestCronTaskDisableExecutionThreadClearsReuseWithoutDisablingJob(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		ThreadID: "execution-thread", Schedule: "0 9 * * *", Prompt: "run", Enabled: true,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	task := NewCronTask(store, &fakeCronDeps{}, dir, "UTC", "guild-1", 5)

	count, err := task.DisableTarget("execution-thread")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := store.Get(job.ID)
	if count != 0 || !ok || !got.Enabled || got.ThreadID != "" {
		t.Fatalf("execution-thread deletion count=%d job=%+v ok=%v", count, got, ok)
	}
}

func TestCronExecuteUsesOwnerRuntimeAndDeliveryTarget(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{channelCWD: "/projects/owner"}
	task := NewCronTask(store, deps, dir, "UTC", "guild-1", 5)
	job := &CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "thread-1",
		GuildID: "guild-1", Schedule: "0 9 * * *", Prompt: "run", Enabled: true,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}

	task.execute(job, time.Now().In(task.location))

	if deps.availableTarget != "thread-1" {
		t.Fatalf("availability target = %q, want thread-1", deps.availableTarget)
	}
	if deps.initializedChannel != "channel-1" || deps.cwdChannel != "channel-1" || deps.startChannel != "channel-1" {
		t.Fatalf("runtime owner channels initialized/cwd/start = %q/%q/%q", deps.initializedChannel, deps.cwdChannel, deps.startChannel)
	}
}

func TestNewCronTaskAppliesConfiguredTimeoutAndDefault(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	task := NewCronTask(store, &fakeCronDeps{}, t.TempDir(), "Asia/Taipei", "guild-1", 2)
	if task.timeout != 2*time.Minute {
		t.Fatalf("timeout = %s, want 2m", task.timeout)
	}

	task = NewCronTask(store, &fakeCronDeps{}, t.TempDir(), "Asia/Taipei", "guild-1", 0)
	if task.timeout != 5*time.Minute {
		t.Fatalf("zero timeout fallback = %s, want 5m", task.timeout)
	}

	task = NewCronTask(store, &fakeCronDeps{}, t.TempDir(), "Asia/Taipei", "guild-1", -1)
	if task.timeout != 5*time.Minute {
		t.Fatalf("negative timeout fallback = %s, want 5m", task.timeout)
	}
}

func TestParseTimeAcceptsCanonicalAbsoluteFormats(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	want := time.Date(2999, 8, 13, 14, 25, 0, 0, loc)
	for _, input := range []string{
		"2999-08-13T14:25:00+08:00",
		"2999-08-13 14:25",
		"2999/08/13 14:25",
		"2999年8月13日 14:25",
	} {
		got, err := ParseTime(input, loc)
		if err != nil {
			t.Fatalf("ParseTime(%q): %v", input, err)
		}
		if !got.Equal(want) {
			t.Fatalf("ParseTime(%q) = %s, want %s", input, got, want)
		}
	}
}

func TestParseTimeAcceptsMonthDayInCronTimezone(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	now := time.Now().In(loc)
	want := time.Date(now.Year(), 8, 13, 14, 25, 0, 0, loc)
	if want.Before(now) {
		want = want.AddDate(1, 0, 0)
	}
	for _, input := range []string{"8/13 14:25", "8月13日 14:25"} {
		got, err := ParseTime(input, loc)
		if err != nil {
			t.Fatalf("ParseTime(%q): %v", input, err)
		}
		if !got.Equal(want) {
			t.Fatalf("ParseTime(%q) = %s, want %s", input, got, want)
		}
	}
}

func TestParseTimeRejectsPastAbsoluteDate(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Taipei")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	if _, err := ParseTime("2000-01-01 09:00", loc); err == nil {
		t.Fatal("expected past absolute reminder time to be rejected")
	}
}

func TestCronExecuteUsesConfiguredTimeout(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 1)
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		Enabled:         true,
	}

	before := time.Now().Add(time.Minute)
	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))
	after := time.Now().Add(time.Minute)

	if !deps.askDeadlineSet {
		t.Fatal("AskAgentInThread context had no deadline")
	}
	if deps.askDeadline.Before(before.Add(-5*time.Second)) || deps.askDeadline.After(after.Add(5*time.Second)) {
		t.Fatalf("deadline = %s, want about one minute from execution window [%s, %s]", deps.askDeadline, before, after)
	}
}

func TestCronExecuteLocalizesTimeoutFailure(t *testing.T) {
	L.Load("zh-TW")
	t.Cleanup(func() { L.Load("en") })

	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{askErr: context.DeadlineExceeded}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 10)
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		Enabled:         true,
	}

	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))

	if strings.Contains(deps.notifyMsg, "context deadline exceeded") {
		t.Fatalf("parent notification leaked raw context error: %q", deps.notifyMsg)
	}
	if !strings.Contains(deps.notifyMsg, "執行超過 10 分鐘，已取消") {
		t.Fatalf("parent notification = %q, want localized timeout reason", deps.notifyMsg)
	}
	if deps.responseContent != "執行超過 10 分鐘，已取消" {
		t.Fatalf("recorded response = %q, want localized timeout reason", deps.responseContent)
	}
}

func TestCronExecuteRecordsAgentUsage(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		Enabled:         true,
		CreatedBy:       "alice",
		CreatedByID:     "user-1",
	}

	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))

	if deps.recordCalls != 1 {
		t.Fatalf("record calls = %d, want 1", deps.recordCalls)
	}
	if deps.recordJobID != "job-1" || deps.recordThread != "thread-1" || deps.recordStatus != "ok" {
		t.Fatalf("recorded job/thread/status = %q/%q/%q", deps.recordJobID, deps.recordThread, deps.recordStatus)
	}
	if deps.askJobID != "job-1" {
		t.Fatalf("ask job ID = %q, want job-1", deps.askJobID)
	}
	if deps.responseCalls != 1 {
		t.Fatalf("response calls = %d, want 1", deps.responseCalls)
	}
	if !deps.responseSent {
		t.Fatal("responseSent = false, want true")
	}
}

func TestCronExecuteUsesCurrentChannelCWD(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{channelCWD: "/projects/current"}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		CWD:             "/legacy/job/cwd",
		Enabled:         true,
	}

	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))

	if deps.startCWD != "/projects/current" {
		t.Fatalf("StartTempAgent cwd = %q, want current channel cwd", deps.startCWD)
	}
}

func TestCronExecuteBlocksUninitializedChannel(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{uninitialized: true}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		Enabled:         true,
	}

	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))

	if deps.startCalls != 0 {
		t.Fatalf("StartTempAgent calls = %d, want no agent start", deps.startCalls)
	}
	if deps.recordCalls != 0 || deps.responseCalls != 0 {
		t.Fatalf("record calls = %d/%d, want no agent records", deps.recordCalls, deps.responseCalls)
	}
}

func TestCronExecuteBlocksUsageLimitBeforeStartingAgent(t *testing.T) {
	L.Load("en")
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{usageLimitRejected: true, usageLimitMessage: "Usage limit reached for daily window."}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	job := &CronJob{
		ID:              "job-usage-limit",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		Enabled:         true,
		CreatedByID:     "user-1",
	}

	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))

	if deps.startCalls != 0 || deps.recordCalls != 0 || deps.responseCalls != 0 {
		t.Fatalf("usage-limit cron started/recorded agent: start=%d record=%d response=%d", deps.startCalls, deps.recordCalls, deps.responseCalls)
	}
	if !strings.Contains(deps.notifyMsg, "Usage limit reached") {
		t.Fatalf("notify = %q, want usage-limit reason", deps.notifyMsg)
	}
	history := task.loadHistory(job.ID, 10)
	if len(history) != 1 || history[0].Status != "error" || !strings.Contains(history[0].Response, "Usage limit reached") {
		t.Fatalf("history = %+v, want usage-limit error row", history)
	}
}

func TestCronExecuteBlocksMissingUsageOwnerBeforeStartingAgent(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{rejectEmptyOwner: true}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	job := &CronJob{
		ID:              "job-missing-owner",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		Enabled:         true,
	}

	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))

	if deps.usageLimitUser != "" {
		t.Fatalf("usage limit user = %q, want empty owner passed to policy", deps.usageLimitUser)
	}
	if deps.startCalls != 0 {
		t.Fatalf("StartTempAgent calls = %d, want no agent start", deps.startCalls)
	}
	if !strings.Contains(deps.notifyMsg, "no owner") {
		t.Fatalf("notify = %q, want owner-required rejection", deps.notifyMsg)
	}
}
func TestCronExecuteMarksResponseNotSentWhenSetupFails(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{askErr: context.Canceled, askSentSet: true, noThread: true}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		Enabled:         true,
	}
	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))

	if deps.responseCalls != 1 {
		t.Fatalf("response calls = %d, want 1", deps.responseCalls)
	}
	if deps.responseSent {
		t.Fatal("responseSent = true, want false when setup fails before a thread is available")
	}
}

func TestCronExecuteRecordsUnsentAgentResponse(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{askSentSet: true}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 0 * * *",
		Prompt:          "Run",
		Enabled:         true,
	}
	task.execute(job, time.Date(2026, 5, 28, 12, 0, 0, 0, task.location))

	if deps.responseCalls != 1 {
		t.Fatalf("response calls = %d, want 1", deps.responseCalls)
	}
	if deps.responseSent {
		t.Fatal("responseSent = true, want false when Discord delivery fails")
	}
	if deps.recordStatus != "ok" {
		t.Fatalf("record status = %q, want agent execution status to remain ok", deps.recordStatus)
	}
}

func TestCronExecuteOneShotReminderUsesMentionNotification(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	now := time.Date(2026, 7, 6, 14, 30, 0, 0, task.location)
	job := &CronJob{
		ID:              "reminder-1",
		Name:            "Drink water",
		TargetChannelID: "thread-1",
		GuildID:         "guild-1",
		Prompt:          "drink water",
		Enabled:         true,
		OneShot:         true,
		NextRun:         now.Format(time.RFC3339),
		MentionID:       "user-2",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}

	task.execute(job, now)

	if deps.notifyMentionChannel != "thread-1" {
		t.Fatalf("NotifyMention channel = %q, want thread-1", deps.notifyMentionChannel)
	}
	if deps.notifyMentionUser != "user-2" {
		t.Fatalf("NotifyMention user = %q, want user-2", deps.notifyMentionUser)
	}
	if deps.notifyMentionMsg != "🔔 <@user-2> drink water" {
		t.Fatalf("NotifyMention msg = %q", deps.notifyMentionMsg)
	}
	if _, ok := store.Get("reminder-1"); ok {
		t.Fatal("one-shot reminder should be removed after firing")
	}
}

func TestCronExecuteAgentOneShotReminderRemovesCompletedJob(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := &fakeCronDeps{}
	task := NewCronTask(store, deps, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	now := time.Now().In(task.location)
	job := &CronJob{
		ID: "agent-reminder-1", Name: "Check release", TargetChannelID: "channel-1", GuildID: "guild-1",
		Prompt: "check release", Enabled: true, OneShot: true, UseAgent: true,
		CreatedByID: "user-1", NextRun: now.Format(time.RFC3339),
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}

	task.execute(job, now)

	if deps.startCalls != 1 {
		t.Fatalf("agent reminder start calls = %d, want 1", deps.startCalls)
	}
	if _, ok := store.Get(job.ID); ok {
		t.Fatal("completed agent one-shot reminder should be removed")
	}
}

func TestCronBuildPromptDisplaysHistoryInCronTimezone(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task := NewCronTask(store, &fakeCronDeps{}, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 8 * * *",
		Prompt:          "Run report",
		Enabled:         true,
	}

	prompt := task.buildPrompt(job, []CronHistory{{
		Timestamp: "2026-06-13T00:30:00Z",
		Status:    "ok",
		Response:  "done",
	}})

	if !strings.Contains(prompt, "[06/13 08:30]") {
		t.Fatalf("history timestamp was not rendered in Asia/Taipei:\n%s", prompt)
	}
	if strings.Contains(prompt, "[06/13 00:30]") {
		t.Fatalf("history timestamp leaked UTC time:\n%s", prompt)
	}
}

func TestCronRecalcAllPreservesOverdueNextRun(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task := NewCronTask(store, &fakeCronDeps{}, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, task.location)
	overdue := time.Date(2026, 6, 11, 9, 0, 0, 0, task.location).Format(time.RFC3339)
	job := &CronJob{
		ID:              "job-overdue",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 9 * * *",
		Prompt:          "Run",
		Enabled:         true,
		NextRun:         overdue,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}

	task.recalcAllAt(now)

	got, ok := store.Get("job-overdue")
	if !ok {
		t.Fatal("missing job")
	}
	if got.NextRun != overdue {
		t.Fatalf("overdue next_run changed to %s, want %s", got.NextRun, overdue)
	}
	if !task.isDue(got, now) {
		t.Fatal("overdue job should remain due after startup recalculation")
	}
}

func TestCronRecalcAllRefreshesFutureNextRun(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task := NewCronTask(store, &fakeCronDeps{}, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, task.location)
	staleFuture := time.Date(2026, 6, 20, 9, 0, 0, 0, task.location).Format(time.RFC3339)
	want := time.Date(2026, 6, 12, 9, 0, 0, 0, task.location).Format(time.RFC3339)
	job := &CronJob{
		ID:              "job-future",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 9 * * *",
		Prompt:          "Run",
		Enabled:         true,
		NextRun:         staleFuture,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}

	task.recalcAllAt(now)

	got, ok := store.Get("job-future")
	if !ok {
		t.Fatal("missing job")
	}
	if got.NextRun != want {
		t.Fatalf("future next_run = %s, want %s", got.NextRun, want)
	}
}

func TestCronTaskRunIngestsPendingWhenNoJobsExist(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	writePendingAction(t, filepath.Join(pendingDir, "create.json"), PendingAction{
		Action: "create",
		Job: &PendingJob{
			Name:            "Morning check",
			Schedule:        "0 9 * * *",
			Prompt:          "run health check",
			TargetChannelID: "channel-1",
			GuildID:         "guild-1",
			CreatedBy:       "agent",
		},
	})
	task := NewCronTask(store, &fakeCronDeps{}, dir, "Asia/Taipei", "guild-1", 5)

	if !task.ShouldRun(time.Now()) {
		t.Fatal("cron task should run even with no stored jobs so pending actions can be ingested")
	}
	if err := task.Run(); err != nil {
		t.Fatal(err)
	}

	jobs := store.ListByOwner("channel-1")
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want one pending-created job", jobs)
	}
	if jobs[0].NextRun == "" {
		t.Fatalf("next_run was not calculated for pending-created job: %+v", jobs[0])
	}
	if _, err := os.Stat(filepath.Join(pendingDir, "create.json")); !os.IsNotExist(err) {
		t.Fatalf("pending action should be removed after ingest, stat err=%v", err)
	}
}

func TestCronTaskRunIngestsPendingUpdateAndRecalculatesChangedSchedule(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	oldNext := "2099-01-01T09:00:00+08:00"
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 9 * * *",
		ScheduleHuman:   "0 9 * * *",
		Prompt:          "Run",
		Enabled:         true,
		NextRun:         oldNext,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	newSchedule := "0 10 * * *"
	writePendingAction(t, filepath.Join(pendingDir, "update.json"), PendingAction{
		Action:           "update",
		JobID:            "job-1",
		ContextChannelID: "channel-1",
		Update:           &CronUpdate{Schedule: &newSchedule},
		ActorID:          "manager-1",
		CanManageChannel: true,
	})
	task := NewCronTask(store, &fakeCronDeps{}, dir, "Asia/Taipei", "guild-1", 5)

	if err := task.Run(); err != nil {
		t.Fatal(err)
	}

	got, ok := store.Get("job-1")
	if !ok {
		t.Fatal("missing updated job")
	}
	if got.Schedule != newSchedule || got.ScheduleHuman != newSchedule {
		t.Fatalf("schedule was not updated: %+v", got)
	}
	if got.NextRun == "" || got.NextRun == oldNext {
		t.Fatalf("next_run was not recalculated after changed schedule: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(pendingDir, "update.json")); !os.IsNotExist(err) {
		t.Fatalf("pending update should be removed after ingest, stat err=%v", err)
	}
}

func TestCronStoreIngestPendingValidatesAndCreatesJobs(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	writePendingAction(t, filepath.Join(pendingDir, "bad.json"), PendingAction{
		Action: "create",
		Job: &PendingJob{
			Name:            "bad",
			Schedule:        "not cron",
			Prompt:          "run",
			TargetChannelID: "channel-1",
			GuildID:         "guild-1",
		},
	})
	writePendingAction(t, filepath.Join(pendingDir, "good.json"), PendingAction{
		Action: "create",
		Job: &PendingJob{
			Name:            " good ",
			Schedule:        "0 9 * * *",
			Prompt:          " run ",
			TargetChannelID: " channel-1 ",
			GuildID:         " guild-1 ",
			CreatedBy:       " alice ",
			CreatedByID:     " user-1 ",
		},
	})

	created := store.IngestPending(nil)
	if len(created) != 1 {
		t.Fatalf("created = %+v, want one job", created)
	}
	jobs := store.ListByOwner("channel-1")
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want one job", jobs)
	}
	if jobs[0].Name != "good" || jobs[0].Prompt != "run" || jobs[0].GuildID != "guild-1" || jobs[0].CreatedBy != "alice" || jobs[0].CreatedByID != "user-1" {
		t.Fatalf("job was not normalized: %+v", jobs[0])
	}
	if _, err := os.Stat(filepath.Join(pendingDir, "bad.json")); !os.IsNotExist(err) {
		t.Fatalf("invalid pending file should be removed, stat err=%v", err)
	}
}

func TestCronStoreIngestPendingCreatesOneShotReminder(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	nextRun := time.Date(2026, 7, 6, 14, 30, 0, 0, time.FixedZone("TST", 8*3600)).Format(time.RFC3339)
	writePendingAction(t, filepath.Join(pendingDir, "reminder.json"), PendingAction{
		Action: "create_reminder",
		Job: &PendingJob{
			Name:            " drink ",
			ScheduleHuman:   " +2m ",
			Prompt:          " drink water ",
			TargetChannelID: " thread-1 ",
			GuildID:         " guild-1 ",
			CreatedBy:       " alice ",
			CreatedByID:     " user-1 ",
			NextRun:         nextRun,
			MentionID:       " user-2 ",
			OneShot:         true,
		},
	})

	created := store.IngestPending(nil)
	if len(created) != 1 {
		t.Fatalf("created = %+v, want one reminder", created)
	}
	jobs := store.ListByOwner("thread-1")
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want one thread reminder", jobs)
	}
	got := jobs[0]
	if !got.OneShot || got.UseAgent || got.Schedule != "" || got.Name != "drink" || got.Prompt != "drink water" || got.GuildID != "guild-1" || got.CreatedBy != "alice" || got.CreatedByID != "user-1" || got.MentionID != "user-2" || got.NextRun != nextRun {
		t.Fatalf("reminder was not normalized into a one-shot job: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(pendingDir, "reminder.json")); !os.IsNotExist(err) {
		t.Fatalf("pending reminder should be removed after ingest, stat err=%v", err)
	}
}

func TestCronStoreIngestPendingDeleteRequiresMatchingChannel(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID:              "job-1",
		Name:            "Daily",
		TargetChannelID: "channel-1",
		GuildID:         "guild-1",
		Schedule:        "0 9 * * *",
		Prompt:          "Run",
		Enabled:         true,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	writePendingAction(t, filepath.Join(pendingDir, "wrong-channel.json"), PendingAction{
		Action:           "delete",
		JobID:            "job-1",
		ContextChannelID: "channel-2",
	})
	store.IngestPending(nil)
	if _, ok := store.Get("job-1"); !ok {
		t.Fatal("job was deleted from the wrong channel")
	}

	writePendingAction(t, filepath.Join(pendingDir, "right-channel.json"), PendingAction{
		Action:           "delete",
		JobID:            "job-1",
		ContextChannelID: "channel-1",
	})
	store.IngestPending(nil)
	if _, ok := store.Get("job-1"); ok {
		t.Fatal("job was not deleted from the owning channel")
	}
}

func TestApplyCronUpdateValidatesBeforeMutation(t *testing.T) {
	job := &CronJob{Name: "Daily", Schedule: "0 9 * * *", ScheduleHuman: "0 9 * * *", Prompt: "Run", Enabled: true}
	empty, badSchedule := "  ", "not a cron"
	if _, err := ApplyCronUpdate(job, CronUpdate{Name: &empty, Schedule: &badSchedule}); err == nil {
		t.Fatal("expected invalid update")
	}
	if job.Name != "Daily" || job.Schedule != "0 9 * * *" {
		t.Fatalf("invalid update partially mutated job: %+v", job)
	}
	if _, err := ApplyCronUpdate(job, CronUpdate{}); err == nil {
		t.Fatal("expected empty update rejection")
	}
}

func TestApplyCronUpdateDisablesAndResumesWithoutDelete(t *testing.T) {
	job := &CronJob{ID: "job-1", Name: "Daily", Schedule: "0 9 * * *", ScheduleHuman: "0 9 * * *", Prompt: "Run", Enabled: true, NextRun: "2026-07-18T09:00:00+08:00"}
	disabled := false
	recalc, err := ApplyCronUpdate(job, CronUpdate{Enabled: &disabled})
	if err != nil || recalc || job.Enabled {
		t.Fatalf("disable result recalc=%v err=%v job=%+v", recalc, err, job)
	}
	enabled := true
	recalc, err = ApplyCronUpdate(job, CronUpdate{Enabled: &enabled})
	if err != nil || !recalc || !job.Enabled {
		t.Fatalf("resume result recalc=%v err=%v job=%+v", recalc, err, job)
	}
}

func TestApplyCronUpdateSameScheduleDoesNotRecalculate(t *testing.T) {
	job := &CronJob{ID: "job-1", Name: "Daily", Schedule: "0 9 * * *", ScheduleHuman: "0 9 * * *", Prompt: "Run", Enabled: true}
	sameSchedule := " 0 9 * * * "
	recalc, err := ApplyCronUpdate(job, CronUpdate{Schedule: &sameSchedule})
	if err != nil {
		t.Fatal(err)
	}
	if recalc {
		t.Fatalf("same schedule update requested next_run recalculation: %+v", job)
	}
	if job.Schedule != "0 9 * * *" || job.ScheduleHuman != "0 9 * * *" {
		t.Fatalf("same schedule update was not normalized: %+v", job)
	}

	newSchedule := "0 10 * * *"
	recalc, err = ApplyCronUpdate(job, CronUpdate{Schedule: &newSchedule})
	if err != nil {
		t.Fatal(err)
	}
	if !recalc || job.Schedule != newSchedule {
		t.Fatalf("changed schedule did not request recalculation: recalc=%v job=%+v", recalc, job)
	}
}

func TestCronStoreIngestPendingUpdatesOnlyOwningRecurringJob(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{ID: "job-1", Name: "Daily", TargetChannelID: "channel-1", GuildID: "guild-1", Schedule: "0 9 * * *", ScheduleHuman: "0 9 * * *", Prompt: "Run", Enabled: true}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	disabled, newPrompt := false, "Run safely"
	writePendingAction(t, filepath.Join(pendingDir, "wrong.json"), PendingAction{Action: "update", JobID: "job-1", ContextChannelID: "channel-2", Update: &CronUpdate{Enabled: &disabled}})
	store.IngestPending(nil)
	if got, _ := store.Get("job-1"); !got.Enabled {
		t.Fatal("cross-channel update disabled job")
	}
	writePendingAction(t, filepath.Join(pendingDir, "right.json"), PendingAction{Action: "update", JobID: "job-1", ContextChannelID: "channel-1", Update: &CronUpdate{Enabled: &disabled, Prompt: &newPrompt}})
	store.IngestPending(nil)
	got, ok := store.Get("job-1")
	if !ok || got.Enabled || got.Prompt != newPrompt {
		t.Fatalf("unexpected updated job: %+v", got)
	}
}

func TestApplyReminderUpdatePreservesImmutableFields(t *testing.T) {
	now := time.Now()
	oldRun := now.Add(time.Hour).Format(time.RFC3339)
	newRun := now.Add(2 * time.Hour).Format(time.RFC3339)
	job := &CronJob{
		ID: "reminder-1", Name: "Old", TargetChannelID: "thread-1", GuildID: "guild-1",
		Prompt: "old content", Enabled: true, OneShot: true, MentionID: "user-1",
		CreatedByID: "user-1", UseAgent: true, NextRun: oldRun, ScheduleHuman: "+1h",
	}
	name, scheduleHuman, content, mention := "New", "+2h", "new content", "user-2"
	if err := ApplyReminderUpdate(job, ReminderUpdate{
		Name: &name, ScheduleHuman: &scheduleHuman, NextRun: &newRun, Prompt: &content, MentionID: &mention,
	}, now); err != nil {
		t.Fatalf("ApplyReminderUpdate: %v", err)
	}
	if job.Name != name || job.ScheduleHuman != scheduleHuman || job.NextRun != newRun || job.Prompt != content || job.MentionID != mention {
		t.Fatalf("mutable fields not updated: %+v", job)
	}
	if job.ID != "reminder-1" || job.TargetChannelID != "thread-1" || job.GuildID != "guild-1" || job.CreatedByID != "user-1" || !job.UseAgent {
		t.Fatalf("immutable fields changed: %+v", job)
	}
}

func TestApplyReminderUpdateRejectsPastEnabledReminder(t *testing.T) {
	now := time.Now()
	job := &CronJob{OneShot: true, Enabled: true, NextRun: now.Add(time.Hour).Format(time.RFC3339)}
	past := now.Add(-time.Minute).Format(time.RFC3339)
	human := "one minute ago"
	err := ApplyReminderUpdate(job, ReminderUpdate{ScheduleHuman: &human, NextRun: &past}, now)
	if !errors.Is(err, ErrReminderTimePast) {
		t.Fatalf("error = %v, want ErrReminderTimePast", err)
	}
}

func TestCronTaskUpdateReminderEnforcesOwnerTargetAndRunning(t *testing.T) {
	store, err := NewCronStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "reminder-1", Name: "Reminder", TargetChannelID: "thread-1", GuildID: "guild-1",
		Prompt: "old", Enabled: true, OneShot: true, CreatedByID: "user-1",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	task := NewCronTask(store, &fakeCronDeps{}, t.TempDir(), "Asia/Taipei", "guild-1", 5)
	content := "new"
	base := ReminderUpdateRequest{JobID: job.ID, ContextChannelID: "thread-1", ActorID: "user-2", Update: ReminderUpdate{Prompt: &content}}
	if _, err := task.UpdateReminder(base); !errors.Is(err, ErrReminderForbidden) {
		t.Fatalf("non-owner error = %v, want ErrReminderForbidden", err)
	}
	base.CanManageChannel = true
	if _, err := task.UpdateReminder(base); err != nil {
		t.Fatalf("manager update: %v", err)
	}
	base.ContextChannelID = "channel-1"
	if _, err := task.UpdateReminder(base); !errors.Is(err, ErrReminderWrongTarget) {
		t.Fatalf("wrong-target error = %v, want ErrReminderWrongTarget", err)
	}
	base.ContextChannelID = "thread-1"
	task.running.Store(job.ID, true)
	defer task.running.Delete(job.ID)
	if _, err := task.UpdateReminder(base); !errors.Is(err, ErrReminderRunning) {
		t.Fatalf("running error = %v, want ErrReminderRunning", err)
	}
}

func TestCronTaskJobMutationAuthorizationScopes(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	reminder := &CronJob{
		ID: "reminder-1", Name: "Mine", OwnerChannelID: "channel-1", TargetChannelID: "thread-1",
		OneShot: true, Enabled: true, CreatedByID: "user-1",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	recurring := &CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		Schedule: "0 9 * * *", Prompt: "run", Enabled: true, CreatedByID: "user-1",
	}
	for _, job := range []*CronJob{reminder, recurring} {
		if err := store.Add(job); err != nil {
			t.Fatal(err)
		}
	}
	task := NewCronTask(store, &fakeCronDeps{}, dir, "UTC", "guild-1", 5)

	creator := JobMutationRequest{
		JobID: reminder.ID, ContextOwnerChannelID: "channel-1", ContextTargetID: "thread-1", ActorID: "user-1",
	}
	if _, err := task.SetJobEnabled(creator, false); err != nil {
		t.Fatalf("creator paused own reminder: %v", err)
	}
	sibling := creator
	sibling.ContextTargetID = "thread-2"
	if _, err := task.AuthorizeJobMutation(sibling); !errors.Is(err, ErrCronMutationWrongTarget) {
		t.Fatalf("sibling-thread authorization error = %v", err)
	}
	creator.JobID = recurring.ID
	creator.ContextTargetID = "channel-1"
	if _, err := task.SetJobEnabled(creator, false); !errors.Is(err, ErrCronMutationForbidden) {
		t.Fatalf("ordinary recurring mutation error = %v", err)
	}
	creator.CanManageChannel = true
	creator.ContextTargetID = "thread-1"
	if _, err := task.SetJobEnabled(creator, false); !errors.Is(err, ErrCronMutationWrongTarget) {
		t.Fatalf("thread recurring mutation error = %v, want ErrCronMutationWrongTarget", err)
	}
	creator.ContextTargetID = "channel-1"
	if _, err := task.SetJobEnabled(creator, false); err != nil {
		t.Fatalf("manager paused recurring job: %v", err)
	}
}

func TestCronTaskMCPSharedUpdateTransfersAccountabilityWithoutChangingCreator(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		Schedule: "0 9 * * *", Prompt: "old", Enabled: true, CreatedByID: "creator-1",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	task := NewCronTask(store, &fakeCronDeps{}, dir, "UTC", "guild-1", 5)
	prompt := "new"
	updated, err := task.UpdateCronJob(CronJobUpdateRequest{
		JobMutationRequest: JobMutationRequest{
			JobID: job.ID, ContextOwnerChannelID: "channel-1", ContextTargetID: "channel-1",
			ActorID: "member-2", AllowChannelMember: true, TransferAccountability: true,
		},
		Update: CronUpdate{Prompt: &prompt},
	})
	if err != nil {
		t.Fatalf("shared cron update: %v", err)
	}
	if updated.CreatedByID != "creator-1" || updated.AccountableByID != "member-2" ||
		updated.LastModifiedByID != "member-2" || updated.LastModifiedAt == "" {
		t.Fatalf("shared update provenance/accountability = %+v", updated)
	}

	reminder := &CronJob{
		ID: "reminder-1", Name: "Reminder", OwnerChannelID: "channel-1", TargetChannelID: "thread-1",
		Prompt: "old", Enabled: true, OneShot: true, CreatedByID: "creator-1",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	if err := store.Add(reminder); err != nil {
		t.Fatal(err)
	}
	content := "new reminder"
	updatedReminder, err := task.UpdateReminder(ReminderUpdateRequest{
		JobID: reminder.ID, ContextChannelID: "thread-1", ActorID: "member-3",
		AllowChannelMember: true, TransferAccountability: true,
		Update: ReminderUpdate{Prompt: &content},
	})
	if err != nil {
		t.Fatalf("shared reminder update: %v", err)
	}
	if updatedReminder.CreatedByID != "creator-1" || updatedReminder.AccountableByID != "member-3" ||
		updatedReminder.LastModifiedByID != "member-3" {
		t.Fatalf("shared reminder provenance/accountability = %+v", updatedReminder)
	}
}

func TestCronTaskDeleteStillRequiresCreatorOrManagerWhenMCPSharedUpdatesEnabled(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		Schedule: "0 9 * * *", Prompt: "run", Enabled: true, CreatedByID: "creator-1",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	task := NewCronTask(store, &fakeCronDeps{}, dir, "UTC", "guild-1", 5)
	base := JobMutationRequest{
		JobID: job.ID, ContextOwnerChannelID: "channel-1", ContextTargetID: "channel-1",
		ActorID: "member-2", AllowCreator: true,
	}
	if _, err := task.DeleteJob(base); !errors.Is(err, ErrCronMutationForbidden) {
		t.Fatalf("non-creator delete error = %v, want forbidden", err)
	}
	base.ActorID = "creator-1"
	if _, err := task.DeleteJob(base); err != nil {
		t.Fatalf("creator delete: %v", err)
	}
}

func TestCronStorePendingAuditReportsAppliedActorAndChangedFields(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		Schedule: "0 9 * * *", Prompt: "old", Enabled: true, CreatedByID: "creator-1",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	prompt := "new"
	writePendingAction(t, filepath.Join(pendingDir, "update.json"), PendingAction{
		Action: "update", ActionID: "action-1", GuildID: "guild-1", JobID: job.ID,
		ContextChannelID: "channel-1", ActorID: "member-2", ActorName: "alice", Source: "bot_tools_mcp",
		AllowChannelMember: true, TransferAccountability: true, Update: &CronUpdate{Prompt: &prompt},
	})
	task := NewCronTask(store, &fakeCronDeps{}, dir, "UTC", "guild-1", 5)
	var events []ScheduleMutationAuditEvent
	store.IngestPending(&PendingMutationHandlers{
		UpdateCron: func(req JobMutationRequest, update CronUpdate) (*CronJob, error) {
			return task.UpdateCronJob(CronJobUpdateRequest{JobMutationRequest: req, Update: update})
		},
		Audit: func(event ScheduleMutationAuditEvent) error {
			events = append(events, event)
			return nil
		},
	})
	if len(events) != 1 || events[0].Status != "applied" || events[0].ActionID != "action-1" ||
		events[0].ActorID != "member-2" || len(events[0].ChangedFields) != 1 || events[0].ChangedFields[0] != "prompt" {
		t.Fatalf("applied audit events = %+v", events)
	}
}

func TestCronTaskPendingMutationsReauthorizeActor(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		Schedule: "0 9 * * *", ScheduleHuman: "0 9 * * *", Prompt: "run", Enabled: true,
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	disabled := false
	writePendingAction(t, filepath.Join(pendingDir, "unauthorized.json"), PendingAction{
		Action: "update", JobID: job.ID, ContextChannelID: "channel-1",
		ActorID: "user-1", Update: &CronUpdate{Enabled: &disabled},
	})
	task := NewCronTask(store, &fakeCronDeps{}, dir, "UTC", "guild-1", 5)
	if err := task.Run(); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Get(job.ID); !got.Enabled {
		t.Fatalf("unauthorized queued update changed job: %+v", got)
	}

	writePendingAction(t, filepath.Join(pendingDir, "manager.json"), PendingAction{
		Action: "update", JobID: job.ID, ContextChannelID: "channel-1",
		ActorID: "manager-1", CanManageChannel: true, Update: &CronUpdate{Enabled: &disabled},
	})
	if err := task.Run(); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Get(job.ID); got.Enabled {
		t.Fatalf("manager queued update did not change job: %+v", got)
	}
}

func TestCronTaskRunIngestsReminderUpdateBeforeDueScan(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "reminder-1", Name: "Reminder", TargetChannelID: "thread-1", GuildID: "guild-1",
		Prompt: "old", Enabled: true, OneShot: true, CreatedByID: "user-1",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	content := "updated"
	nextRun := time.Now().Add(2 * time.Hour).Format(time.RFC3339)
	human := "+2h"
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	writePendingAction(t, filepath.Join(pendingDir, "update-reminder.json"), PendingAction{
		Action: "update_reminder", JobID: job.ID, ContextChannelID: "thread-1", ActorID: "user-1",
		ReminderUpdate: &ReminderUpdate{Prompt: &content, ScheduleHuman: &human, NextRun: &nextRun},
	})
	task := NewCronTask(store, &fakeCronDeps{}, dir, "Asia/Taipei", "guild-1", 5)
	if err := task.Run(); err != nil {
		t.Fatal(err)
	}
	got, ok := store.Get(job.ID)
	if !ok || got.Prompt != content || got.NextRun != nextRun || got.ScheduleHuman != human {
		t.Fatalf("pending reminder update not applied: %+v ok=%v", got, ok)
	}
}

func TestCronStoreIngestPendingRetainsReminderUpdateAfterPersistenceFailure(t *testing.T) {
	dir := t.TempDir()
	store, err := NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &CronJob{
		ID: "reminder-1", Name: "Reminder", TargetChannelID: "thread-1", GuildID: "guild-1",
		Prompt: "old", Enabled: true, OneShot: true, CreatedByID: "user-1",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	pendingDir := filepath.Join(dir, "cron", "pending")
	if err := os.MkdirAll(pendingDir, 0755); err != nil {
		t.Fatal(err)
	}
	content := "updated"
	pendingPath := filepath.Join(pendingDir, "update-reminder.json")
	writePendingAction(t, pendingPath, PendingAction{
		Action: "update_reminder", JobID: job.ID, ContextChannelID: "thread-1", ActorID: "user-1",
		ReminderUpdate: &ReminderUpdate{Prompt: &content},
	})
	if err := os.Mkdir(filepath.Join(dir, "cron", "cron.json.tmp"), 0755); err != nil {
		t.Fatal(err)
	}
	task := NewCronTask(store, &fakeCronDeps{}, dir, "Asia/Taipei", "guild-1", 5)

	store.IngestPending(&PendingMutationHandlers{UpdateReminder: task.UpdateReminder})

	if _, err := os.Stat(pendingPath); err != nil {
		t.Fatalf("transiently failed reminder update should remain queued: %v", err)
	}
	if got, ok := store.Get(job.ID); !ok || got.Prompt != "old" {
		t.Fatalf("failed reminder update was not rolled back: %+v ok=%v", got, ok)
	}
}

func TestApplyCronUpdateRejectsOneShotReminder(t *testing.T) {
	job := &CronJob{OneShot: true, Name: "Reminder", Prompt: "Drink", Enabled: true}
	disabled := false
	if _, err := ApplyCronUpdate(job, CronUpdate{Enabled: &disabled}); err == nil {
		t.Fatal("expected one-shot update rejection")
	}
}

func writePendingAction(t *testing.T, path string, action PendingAction) {
	t.Helper()
	raw, err := json.Marshal(action)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}
}
