package heartbeat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/robfig/cron/v3"

	L "github.com/nczz/kiro-discord-bot/locale"
)

// CronHistory is a single execution record.
type CronHistory struct {
	Timestamp   string `json:"ts"`
	Prompt      string `json:"prompt"`
	Response    string `json:"response"`
	FullLog     string `json:"full_log,omitempty"`
	Status      string `json:"status"` // "ok" or "error"
	DurationSec int    `json:"duration_sec"`
}

// CronDeps abstracts dependencies for the cron task.
type CronDeps interface {
	StartTempAgent(name, cwd, model, channelID string) (*acp.Agent, error)
	StopTempAgent(agent *acp.Agent)
	ChannelInitialized(channelID string) bool
	TargetAvailable(channelID string) bool
	UsageLimitRejection(guildID, userID string) (message string, rejected bool)
	ChannelCWD(channelID string) string
	AskAgentInThread(ctx context.Context, agent *acp.Agent, job *CronJob, threadName, prompt string) (response string, usedThreadID string, responseSent bool, err error)
	RecordAgentUsage(agent *acp.Agent, job *CronJob, threadID, status string)
	RecordAgentResponse(agent *acp.Agent, job *CronJob, threadID, status, content string, responseSent bool)
	Notify(channelID, msg string)
	NotifyMention(channelID, msg, userID string)
}

// CronTask checks and executes due cron jobs.
type CronTask struct {
	store      *CronStore
	deps       CronDeps
	dataDir    string
	location   *time.Location
	parser     cron.Parser
	running    sync.Map // job ID → bool
	cancels    sync.Map // job ID → context.CancelFunc
	mutationMu sync.Mutex
	guildID    string
	timeout    time.Duration
}

func NewCronTask(store *CronStore, deps CronDeps, dataDir string, tz string, guildID string, timeoutMin int) *CronTask {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.Now().Location()
	}
	if timeoutMin <= 0 {
		timeoutMin = 5
	}
	return &CronTask{
		store:    store,
		deps:     deps,
		dataDir:  dataDir,
		location: loc,
		parser:   cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow),
		guildID:  guildID,
		timeout:  time.Duration(timeoutMin) * time.Minute,
	}
}

func (c *CronTask) Name() string { return "cron" }

func (c *CronTask) ShouldRun(_ time.Time) bool {
	// Pending MCP cron actions must be ingested even before any jobs exist.
	return true
}

func (c *CronTask) Run() error {
	// Keep lifecycle deactivation and pending ingestion on the same lock order:
	// mutationMu, then the store's pendingMu.
	c.mutationMu.Lock()
	handlers := &PendingMutationHandlers{
		UpdateReminder: c.updateReminderLocked,
		UpdateCron: func(req JobMutationRequest, update CronUpdate) (*CronJob, error) {
			return c.updateCronJobLocked(CronJobUpdateRequest{JobMutationRequest: req, Update: update})
		},
		DeleteJob: c.deleteJobLocked,
	}
	if auditor, ok := c.deps.(interface {
		RecordScheduleMutationAudit(ScheduleMutationAuditEvent) error
	}); ok {
		handlers.Audit = auditor.RecordScheduleMutationAudit
	}
	created := c.store.IngestPending(handlers)
	c.mutationMu.Unlock()
	for _, id := range created {
		if job, ok := c.store.Get(id); ok {
			c.RecalcNextRun(job)
		}
	}

	now := time.Now().In(c.location)
	for _, candidate := range c.store.All() {
		c.mutationMu.Lock()
		job, ok := c.store.Get(candidate.ID)
		if !ok || (!job.Enabled && !job.RunOnce) || (c.guildID != "" && job.GuildID != c.guildID) {
			c.mutationMu.Unlock()
			continue
		}
		if _, loaded := c.running.LoadOrStore(job.ID, true); loaded {
			c.mutationMu.Unlock()
			continue
		}
		if !c.isDue(job, now) {
			c.running.Delete(job.ID)
			c.mutationMu.Unlock()
			continue
		}
		c.mutationMu.Unlock()
		go c.execute(job, now)
	}
	return nil
}

// RunNow triggers immediate execution of a job by ID. Safe to call concurrently.
func (c *CronTask) RunNow(jobID string) {
	c.mutationMu.Lock()
	job, ok := c.store.Get(jobID)
	if !ok {
		c.mutationMu.Unlock()
		return
	}
	if _, loaded := c.running.LoadOrStore(job.ID, true); loaded {
		c.mutationMu.Unlock()
		log.Printf("[cron] run-now ignored job %s (%s): already running", job.ID, job.Name)
		return
	}
	c.mutationMu.Unlock()
	go c.execute(job, time.Now().In(c.location))
}

// DisableTarget disables future work for a Discord target and cancels any
// execution that has already started.
func (c *CronTask) DisableTarget(channelID string) (int, error) {
	if c == nil || c.store == nil {
		return 0, nil
	}
	c.mutationMu.Lock()
	defer c.mutationMu.Unlock()
	jobs := c.store.ListAffectedByTarget(channelID)
	disabled, pending, err := c.store.DeactivateTarget(channelID)
	for _, job := range jobs {
		if cancel, ok := c.cancels.Load(job.ID); ok {
			cancel.(context.CancelFunc)()
		}
	}
	return len(disabled) + pending, err
}

// UpdateReminder updates a pending one-time reminder without racing execution.
func (c *CronTask) UpdateReminder(req ReminderUpdateRequest) (*CronJob, error) {
	c.mutationMu.Lock()
	defer c.mutationMu.Unlock()
	return c.updateReminderLocked(req)
}

func (c *CronTask) updateReminderLocked(req ReminderUpdateRequest) (*CronJob, error) {
	if _, running := c.running.Load(strings.TrimSpace(req.JobID)); running {
		return nil, ErrReminderRunning
	}
	return c.store.updateReminder(req, time.Now().In(c.location))
}

// JobMutationRequest carries authenticated Discord scope for schedule controls.
type JobMutationRequest struct {
	JobID                  string
	ContextOwnerChannelID  string
	ContextTargetID        string
	ActorID                string
	ActorName              string
	CanManageChannel       bool
	AllowChannelMember     bool
	AllowCreator           bool
	TransferAccountability bool
}

// CronJobUpdateRequest carries a recurring-job update after authorization.
type CronJobUpdateRequest struct {
	JobMutationRequest
	Update CronUpdate
	Model  *string
}

// AuthorizeJobMutation revalidates a schedule control against current state.
func (c *CronTask) AuthorizeJobMutation(req JobMutationRequest) (*CronJob, error) {
	c.mutationMu.Lock()
	defer c.mutationMu.Unlock()
	return c.authorizeJobMutationLocked(req)
}

func (c *CronTask) authorizeJobMutationLocked(req JobMutationRequest) (*CronJob, error) {
	job, ok := c.store.Get(strings.TrimSpace(req.JobID))
	if !ok {
		return nil, ErrCronMutationNotFound
	}
	ownerID := strings.TrimSpace(req.ContextOwnerChannelID)
	targetID := strings.TrimSpace(req.ContextTargetID)
	if ownerID == "" || ownerID != strings.TrimSpace(job.OwnerChannelID) {
		return nil, ErrCronMutationWrongTarget
	}
	if job.OneShot {
		if targetID != ownerID && targetID != strings.TrimSpace(job.TargetChannelID) {
			return nil, ErrCronMutationWrongTarget
		}
	} else if targetID != ownerID {
		return nil, ErrCronMutationWrongTarget
	}
	actorID := strings.TrimSpace(req.ActorID)
	if actorID == "" {
		return nil, ErrCronMutationForbidden
	}
	creatorID := strings.TrimSpace(job.CreatedByID)
	creatorAuthorized := creatorID != "" && creatorID == actorID && (job.OneShot || req.AllowCreator)
	if !req.CanManageChannel && !req.AllowChannelMember && !creatorAuthorized {
		return nil, ErrCronMutationForbidden
	}
	return job, nil
}

// SetJobEnabled pauses or resumes an authorized schedule.
func (c *CronTask) SetJobEnabled(req JobMutationRequest, enabled bool) (*CronJob, error) {
	c.mutationMu.Lock()
	defer c.mutationMu.Unlock()
	if _, running := c.running.Load(strings.TrimSpace(req.JobID)); running {
		return nil, ErrCronMutationRunning
	}
	job, err := c.authorizeJobMutationLocked(req)
	if err != nil {
		return nil, err
	}
	if job.OneShot {
		if err := ApplyReminderUpdate(job, ReminderUpdate{Enabled: &enabled}, time.Now().In(c.location)); err != nil {
			return nil, err
		}
	} else {
		job.Enabled = enabled
	}
	if err := c.store.Update(job); err != nil {
		return nil, err
	}
	return job, nil
}

// UpdateCronJob applies an authorized recurring schedule edit.
func (c *CronTask) UpdateCronJob(req CronJobUpdateRequest) (*CronJob, error) {
	c.mutationMu.Lock()
	defer c.mutationMu.Unlock()
	return c.updateCronJobLocked(req)
}

func (c *CronTask) updateCronJobLocked(req CronJobUpdateRequest) (*CronJob, error) {
	if _, running := c.running.Load(strings.TrimSpace(req.JobID)); running {
		return nil, ErrCronMutationRunning
	}
	job, err := c.authorizeJobMutationLocked(req.JobMutationRequest)
	if err != nil {
		return nil, err
	}
	if job.OneShot {
		return nil, ErrCronMutationOneShot
	}
	wasEnabled := job.Enabled
	recalc, err := ApplyCronUpdate(job, req.Update)
	if err != nil {
		return nil, err
	}
	if req.TransferAccountability && cronUpdateTransfersAccountability(req.Update, wasEnabled) {
		actorName := strings.TrimSpace(req.ActorName)
		if actorName == "" {
			actorName = strings.TrimSpace(req.ActorID)
		}
		job.AccountableBy = actorName
		job.AccountableByID = strings.TrimSpace(req.ActorID)
		job.LastModifiedBy = actorName
		job.LastModifiedByID = strings.TrimSpace(req.ActorID)
		job.LastModifiedAt = time.Now().In(c.location).Format(time.RFC3339)
	}
	if req.Model != nil {
		job.Model = strings.TrimSpace(*req.Model)
	}
	job.CWD = ""
	if err := c.store.Update(job); err != nil {
		return nil, err
	}
	if recalc {
		c.recalcNextRunAfter(job, time.Now().In(c.location))
	}
	return job, nil
}

func cronUpdateTransfersAccountability(update CronUpdate, wasEnabled bool) bool {
	if update.Schedule != nil || update.Prompt != nil {
		return true
	}
	return update.Enabled != nil && !wasEnabled && *update.Enabled
}

// DeleteJob removes an authorized schedule that is not currently executing.
func (c *CronTask) DeleteJob(req JobMutationRequest) (*CronJob, error) {
	c.mutationMu.Lock()
	defer c.mutationMu.Unlock()
	return c.deleteJobLocked(req)
}

func (c *CronTask) deleteJobLocked(req JobMutationRequest) (*CronJob, error) {
	if _, running := c.running.Load(strings.TrimSpace(req.JobID)); running {
		return nil, ErrCronMutationRunning
	}
	job, err := c.authorizeJobMutationLocked(req)
	if err != nil {
		return nil, err
	}
	if err := c.store.Remove(job.ID); err != nil {
		return nil, err
	}
	return job, nil
}

// RunJobNow queues and starts an authorized recurring schedule.
func (c *CronTask) RunJobNow(req JobMutationRequest) (*CronJob, error) {
	c.mutationMu.Lock()
	job, err := c.authorizeJobMutationLocked(req)
	if err != nil {
		c.mutationMu.Unlock()
		return nil, err
	}
	if job.OneShot {
		c.mutationMu.Unlock()
		return nil, ErrCronMutationOneShot
	}
	if _, running := c.running.Load(job.ID); running {
		c.mutationMu.Unlock()
		return nil, ErrCronMutationRunning
	}
	job.RunOnce = true
	if err := c.store.Update(job); err != nil {
		c.mutationMu.Unlock()
		return nil, err
	}
	c.mutationMu.Unlock()
	c.RunNow(job.ID)
	return job, nil
}

func (c *CronTask) isDue(job *CronJob, now time.Time) bool {
	if job.NextRun == "" && !job.OneShot {
		// First run — compute next from schedule
		next, err := c.computeNext(job.Schedule, job.CreatedAt)
		if err != nil {
			return false
		}
		job.NextRun = next.Format(time.RFC3339)
		if err := c.store.Update(job); err != nil {
			log.Printf("[cron] save next run for %s: %v", job.ID, err)
		}
	}
	if job.NextRun == "" {
		return false
	}
	nextRun, err := time.ParseInLocation(time.RFC3339, job.NextRun, c.location)
	if err != nil {
		return false
	}
	return !now.Before(nextRun)
}

func (c *CronTask) computeNext(schedule string, afterStr string) (time.Time, error) {
	sched, err := c.parser.Parse(schedule)
	if err != nil {
		return time.Time{}, err
	}
	after := time.Now().In(c.location)
	if afterStr != "" {
		if t, err := time.ParseInLocation(time.RFC3339, afterStr, c.location); err == nil {
			after = t
		}
	}
	return sched.Next(after), nil
}

func (c *CronTask) execute(job *CronJob, now time.Time) {
	defer c.running.Delete(job.ID)
	normalizeCronJob(job, nil)
	c.mutationMu.Lock()
	if current, ok := c.store.Get(job.ID); ok {
		if !current.Enabled && !current.RunOnce {
			c.mutationMu.Unlock()
			return
		}
		job = current
	}
	runCtx, cancelRun := context.WithCancel(context.Background())
	c.cancels.Store(job.ID, cancelRun)
	c.mutationMu.Unlock()
	defer func() {
		cancelRun()
		c.cancels.Delete(job.ID)
	}()
	if !c.deps.TargetAvailable(job.TargetChannelID) {
		return
	}

	// Simple notify mode (no agent)
	if job.OneShot && !job.UseAgent {
		if runCtx.Err() != nil {
			return
		}
		mention := ""
		if job.MentionID != "" {
			mention = fmt.Sprintf("<@%s> ", job.MentionID)
		}
		c.deps.NotifyMention(job.TargetChannelID, fmt.Sprintf("🔔 %s%s", mention, job.Prompt), job.MentionID)
		c.finishJob(job, now)
		return
	}

	agentName := "cron-" + job.ID
	start := time.Now()

	label := L.Get("cron.label.cron")
	if job.OneShot {
		label = L.Get("cron.label.reminder")
	}
	log.Printf("[cron] executing job %s (%s)", job.ID, job.Name)

	if !c.deps.ChannelInitialized(job.OwnerChannelID) {
		msg := L.Getf("setup.required.command", "cron")
		log.Printf("[cron] blocked job %s (%s): owner channel %s is not initialized", job.ID, job.Name, job.OwnerChannelID)
		c.deps.Notify(job.TargetChannelID, msg)
		if !job.OneShot {
			c.saveHistory(job.ID, CronHistory{
				Timestamp: now.Format(time.RFC3339), Prompt: job.Prompt, Response: msg, Status: "error",
				DurationSec: int(time.Since(start).Seconds()),
			})
		}
		if job.RunOnce {
			job.RunOnce = false
		}
		c.finishJob(job, now)
		return
	}
	if runCtx.Err() != nil {
		return
	}

	// Load history (skip for one-shot)
	var history []CronHistory
	if !job.OneShot {
		history = c.loadHistory(job.ID, job.HistoryLimit)
	}
	prompt := c.buildPrompt(job, history)

	userID := job.AccountableUserID()
	if userID == "" {
		userID = job.MentionID
	}
	guildID := job.GuildID
	if guildID == "" {
		guildID = c.guildID
	}
	if msg, rejected := c.deps.UsageLimitRejection(guildID, userID); rejected {
		log.Printf("[cron] blocked job %s (%s): usage limit exceeded for user %s", job.ID, job.Name, userID)
		c.deps.Notify(job.TargetChannelID, L.Getf("cron.exec.failed", label, job.Name, msg))
		c.saveHistory(job.ID, CronHistory{
			Timestamp: now.Format(time.RFC3339), Prompt: job.Prompt, Response: msg, Status: "error",
			DurationSec: int(time.Since(start).Seconds()),
		})
		c.finishJob(job, now)
		return
	}

	// Start temp agent with the current channel CWD. CronJob.CWD is kept only for
	// backward-compatible JSON loading and is intentionally ignored.
	cwd := c.deps.ChannelCWD(job.OwnerChannelID)
	agent, err := c.deps.StartTempAgent(agentName, cwd, job.Model, job.OwnerChannelID)
	if err != nil {
		log.Printf("[cron] start agent for %s failed: %v", job.ID, err)
		c.deps.Notify(job.TargetChannelID, L.Getf("cron.exec.start_failed", label, job.Name, err.Error()))
		c.saveHistory(job.ID, CronHistory{
			Timestamp: now.Format(time.RFC3339), Prompt: job.Prompt, Response: err.Error(), Status: "error",
			DurationSec: int(time.Since(start).Seconds()),
		})
		c.finishJob(job, now)
		return
	}
	defer c.deps.StopTempAgent(agent)

	ctx, cancel := context.WithTimeout(runCtx, c.timeout)
	defer cancel()

	threadName := "⏰ " + job.Name
	response, usedThreadID, responseSent, err := c.deps.AskAgentInThread(ctx, agent, job, threadName, prompt)
	duration := int(time.Since(start).Seconds())
	status := "ok"

	// Carry the thread ID into the serialized finish step. Persisting here can
	// race target deactivation and revive a disabled job.
	if usedThreadID != "" && usedThreadID != job.ThreadID {
		job.ThreadID = usedThreadID
	}

	if errors.Is(err, context.Canceled) && runCtx.Err() != nil {
		return
	}

	if err != nil {
		response = c.userFacingError(err)
		status = "error"
		c.deps.Notify(job.TargetChannelID, L.Getf("cron.exec.failed", label, job.Name, response))
	}
	c.deps.RecordAgentUsage(agent, job, usedThreadID, status)
	c.deps.RecordAgentResponse(agent, job, usedThreadID, status, response, responseSent)

	c.saveHistory(job.ID, CronHistory{
		Timestamp: now.Format(time.RFC3339), Prompt: job.Prompt, Response: response, Status: status, DurationSec: duration,
	})
	c.finishJob(job, now)
}

func (c *CronTask) userFacingError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return L.Getf("cron.exec.timeout_reason", c.timeoutMinutes())
	}
	return err.Error()
}

func (c *CronTask) timeoutMinutes() int {
	minutes := int(c.timeout / time.Minute)
	if minutes <= 0 {
		return 5
	}
	return minutes
}

func (c *CronTask) buildPrompt(job *CronJob, history []CronHistory) string {
	var sb strings.Builder
	// Inject owner and delivery context for MCP tools.
	if job.TargetChannelID != job.OwnerChannelID {
		sb.WriteString(fmt.Sprintf("[Discord context] channel_id=%s thread_id=%s guild_id=%s\n\n", job.OwnerChannelID, job.TargetChannelID, job.GuildID))
	} else {
		sb.WriteString(fmt.Sprintf("[Discord context] channel_id=%s guild_id=%s\n\n", job.OwnerChannelID, job.GuildID))
	}

	if job.OneShot {
		sb.WriteString(L.Get("cron.prompt.reminder_header"))
		sb.WriteString(job.Prompt)
		return sb.String()
	}

	sb.WriteString(L.Getf("cron.prompt.task_header", job.Name))
	if len(history) > 0 {
		sb.WriteString(L.Get("cron.prompt.history_header"))
		for _, h := range history {
			ts, _ := time.Parse(time.RFC3339, h.Timestamp)
			sb.WriteString(fmt.Sprintf("[%s] (%s) %s\n", ts.In(c.location).Format("01/02 15:04"), h.Status, h.Response))
		}
		sb.WriteString("---\n\n")
	}
	sb.WriteString(L.Get("cron.prompt.execute"))
	sb.WriteString(job.Prompt)
	return sb.String()
}

func (c *CronTask) finishJob(job *CronJob, after time.Time) {
	c.mutationMu.Lock()
	defer c.mutationMu.Unlock()
	current, ok := c.store.Get(job.ID)
	if !ok {
		return
	}
	if !current.Enabled && !current.RunOnce {
		return
	}
	if current.OneShot {
		if err := c.store.Remove(current.ID); err != nil {
			log.Printf("[cron] remove one-shot %s: %v", current.ID, err)
			return
		}
		log.Printf("[cron] one-shot job %s (%s) completed and removed", current.ID, current.Name)
		return
	}
	if job.ThreadID != "" {
		current.ThreadID = job.ThreadID
	}
	if job.RunOnce && current.RunOnce {
		current.RunOnce = false
	}
	c.advanceNextRun(current, after)
}

func (c *CronTask) advanceNextRun(job *CronJob, after time.Time) {
	sched, err := c.parser.Parse(job.Schedule)
	if err != nil {
		return
	}
	job.LastRun = after.Format(time.RFC3339)
	job.NextRun = sched.Next(after).Format(time.RFC3339)
	if err := c.store.Update(job); err != nil {
		log.Printf("[cron] advance next run for %s: %v", job.ID, err)
	}
}

// RecalcNextRun recomputes next_run for a single job based on current time and timezone.
func (c *CronTask) RecalcNextRun(job *CronJob) {
	c.recalcNextRunAfter(job, time.Now().In(c.location))
}

func (c *CronTask) recalcNextRunAfter(job *CronJob, after time.Time) {
	sched, err := c.parser.Parse(job.Schedule)
	if err != nil {
		return
	}
	job.NextRun = sched.Next(after.In(c.location)).Format(time.RFC3339)
	if err := c.store.Update(job); err != nil {
		log.Printf("[cron] recalc next run for %s: %v", job.ID, err)
	}
}

// RecalcAll recomputes future next_run values for all enabled jobs. Overdue
// jobs keep their persisted next_run so the next scheduler tick can run them.
func (c *CronTask) RecalcAll() {
	c.recalcAllAt(time.Now().In(c.location))
}

func (c *CronTask) recalcAllAt(now time.Time) {
	for _, job := range c.store.All() {
		if !job.Enabled || job.OneShot {
			continue
		}
		if job.NextRun != "" {
			nextRun, err := time.ParseInLocation(time.RFC3339, job.NextRun, c.location)
			if err == nil && !now.Before(nextRun) {
				continue
			}
		}
		c.recalcNextRunAfter(job, now)
	}
	log.Printf("[cron] recalculated next_run for all enabled jobs")
}

func (c *CronTask) historyPath(jobID string) string {
	dir := filepath.Join(c.dataDir, "cron", jobID)
	_ = os.MkdirAll(dir, 0755)
	return filepath.Join(dir, "history.jsonl")
}

func (c *CronTask) loadHistory(jobID string, limit int) []CronHistory {
	f, err := os.Open(c.historyPath(jobID))
	if err != nil {
		return nil
	}
	defer f.Close()

	var all []CronHistory
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var h CronHistory
		if json.Unmarshal(scanner.Bytes(), &h) == nil {
			all = append(all, h)
		}
	}
	if len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all
}

func (c *CronTask) saveHistory(jobID string, entry CronHistory) {
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	data = append(data, '\n')
	f, err := os.OpenFile(c.historyPath(jobID), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(data)
}
