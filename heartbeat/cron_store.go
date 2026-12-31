package heartbeat

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nczz/kiro-discord-bot/internal/channelmeta"
)

// CronJob defines a scheduled task. OwnerChannelID is the parent-channel
// administration scope. TargetChannelID is the Discord delivery target and
// retains the legacy channel_id JSON key for rollback-safe persistence.
type CronJob struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	OwnerChannelID   string `json:"owner_channel_id,omitempty"`
	TargetChannelID  string `json:"channel_id"`
	GuildID          string `json:"guild_id"`
	Schedule         string `json:"schedule"`       // cron expression (empty for one-shot)
	ScheduleHuman    string `json:"schedule_human"` // original user input
	Prompt           string `json:"prompt"`
	CWD              string `json:"cwd,omitempty"`
	Model            string `json:"model,omitempty"`
	HistoryLimit     int    `json:"history_limit"`
	Enabled          bool   `json:"enabled"`
	OneShot          bool   `json:"one_shot,omitempty"`
	MentionID        string `json:"mention_id,omitempty"`
	CreatedBy        string `json:"created_by"`
	CreatedByID      string `json:"created_by_id,omitempty"`
	AccountableBy    string `json:"accountable_by,omitempty"`
	AccountableByID  string `json:"accountable_by_id,omitempty"`
	LastModifiedBy   string `json:"last_modified_by,omitempty"`
	LastModifiedByID string `json:"last_modified_by_id,omitempty"`
	LastModifiedAt   string `json:"last_modified_at,omitempty"`
	CreatedAt        string `json:"created_at"`
	LastRun          string `json:"last_run,omitempty"`
	ThreadID         string `json:"thread_id,omitempty"`
	NextRun          string `json:"next_run,omitempty"`
	UseAgent         bool   `json:"use_agent,omitempty"`
	RunOnce          bool   `json:"run_once,omitempty"`
}

func (j *CronJob) AccountableUserID() string {
	if j == nil {
		return ""
	}
	if id := strings.TrimSpace(j.AccountableByID); id != "" {
		return id
	}
	return strings.TrimSpace(j.CreatedByID)
}

func (j *CronJob) AccountableUsername() string {
	if j == nil {
		return ""
	}
	if name := strings.TrimSpace(j.AccountableBy); name != "" {
		return name
	}
	return strings.TrimSpace(j.CreatedBy)
}

// CronUpdate is a validated partial update for a recurring cron job.
// Pointer fields distinguish an omitted field from an explicit value.
type CronUpdate struct {
	Name     *string `json:"name,omitempty"`
	Schedule *string `json:"schedule,omitempty"`
	Prompt   *string `json:"prompt,omitempty"`
	Enabled  *bool   `json:"enabled,omitempty"`
}

// ReminderUpdate is a validated partial update for a one-time reminder.
// ScheduleHuman and NextRun must either both be set or both be omitted.
type ReminderUpdate struct {
	Name          *string `json:"name,omitempty"`
	ScheduleHuman *string `json:"schedule_human,omitempty"`
	NextRun       *string `json:"next_run,omitempty"`
	Prompt        *string `json:"prompt,omitempty"`
	Enabled       *bool   `json:"enabled,omitempty"`
	MentionID     *string `json:"mention_id,omitempty"`
}

// ReminderUpdateRequest carries authenticated ownership and target context.
type ReminderUpdateRequest struct {
	JobID                  string         `json:"job_id"`
	ContextChannelID       string         `json:"channel_id"`
	ActorID                string         `json:"actor_id"`
	ActorName              string         `json:"actor_name,omitempty"`
	CanManageChannel       bool           `json:"can_manage_channel,omitempty"`
	AllowChannelMember     bool           `json:"allow_channel_member,omitempty"`
	AllowCreator           bool           `json:"allow_creator,omitempty"`
	TransferAccountability bool           `json:"transfer_accountability,omitempty"`
	Update                 ReminderUpdate `json:"update"`
}

var (
	ErrReminderNotFound        = errors.New("reminder not found")
	ErrReminderNotOneShot      = errors.New("job is not a one-time reminder")
	ErrReminderWrongTarget     = errors.New("reminder belongs to a different Discord target")
	ErrReminderUnauthenticated = errors.New("reminder update requires authenticated Discord context")
	ErrReminderForbidden       = errors.New("reminder can only be updated by its creator or a channel manager")
	ErrReminderRunning         = errors.New("reminder is already running")
	ErrReminderTimePast        = errors.New("enabled reminder time must be in the future")
	ErrReminderInvalid         = errors.New("invalid reminder update")
	ErrCronMutationNotFound    = errors.New("scheduled job not found")
	ErrCronMutationWrongTarget = errors.New("scheduled job belongs to a different channel scope")
	ErrCronMutationForbidden   = errors.New("scheduled job mutation requires its creator or a channel manager")
	ErrCronMutationRunning     = errors.New("scheduled job is already running")
	ErrCronMutationOneShot     = errors.New("operation is not supported for one-time reminders")
	ErrCronLookupNotFound      = errors.New("recurring scheduled job not found")
	ErrCronLookupAmbiguous     = errors.New("multiple recurring scheduled jobs use the same name")
)

// ValidateCronUpdate validates the shape and values of a partial cron update.
func ValidateCronUpdate(update CronUpdate) error {
	if update.Name == nil && update.Schedule == nil && update.Prompt == nil && update.Enabled == nil {
		return fmt.Errorf("at least one of name, schedule, prompt, or enabled is required")
	}
	if update.Name != nil {
		if strings.TrimSpace(*update.Name) == "" {
			return fmt.Errorf("name cannot be empty")
		}
	}
	if update.Schedule != nil {
		scheduleHuman := strings.TrimSpace(*update.Schedule)
		if scheduleHuman == "" {
			return fmt.Errorf("schedule cannot be empty")
		}
		if _, err := ParseSchedule(scheduleHuman); err != nil {
			return fmt.Errorf("invalid schedule: %w", err)
		}
	}
	if update.Prompt != nil {
		if strings.TrimSpace(*update.Prompt) == "" {
			return fmt.Errorf("prompt cannot be empty")
		}
	}
	return nil
}

// ApplyCronUpdate applies a partial update to an existing recurring job.
// It validates every supplied field before mutating job and reports whether
// next_run must be recalculated by CronTask.
func ApplyCronUpdate(job *CronJob, update CronUpdate) (bool, error) {
	if job == nil {
		return false, fmt.Errorf("cron job is required")
	}
	if job.OneShot {
		return false, fmt.Errorf("one-time reminders cannot be updated; delete and recreate the reminder")
	}
	if err := ValidateCronUpdate(update); err != nil {
		return false, err
	}

	wasEnabled := job.Enabled
	scheduleChanged := false
	if update.Name != nil {
		job.Name = strings.TrimSpace(*update.Name)
	}
	if update.Schedule != nil {
		scheduleHuman := strings.TrimSpace(*update.Schedule)
		cronExpr, _ := ParseSchedule(scheduleHuman)
		scheduleChanged = cronExpr != job.Schedule
		job.ScheduleHuman = scheduleHuman
		job.Schedule = cronExpr
	}
	if update.Prompt != nil {
		job.Prompt = strings.TrimSpace(*update.Prompt)
	}
	if update.Enabled != nil {
		job.Enabled = *update.Enabled
	}
	return scheduleChanged || (!wasEnabled && job.Enabled), nil
}

// ValidateReminderUpdate validates the shape and values of a partial reminder update.
func ValidateReminderUpdate(update ReminderUpdate) error {
	if update.Name == nil && update.ScheduleHuman == nil && update.NextRun == nil && update.Prompt == nil && update.Enabled == nil && update.MentionID == nil {
		return fmt.Errorf("at least one of name, time, content, enabled, or mention_user_id is required")
	}
	if update.Name != nil && strings.TrimSpace(*update.Name) == "" {
		return fmt.Errorf("name cannot be empty")
	}
	if (update.ScheduleHuman == nil) != (update.NextRun == nil) {
		return fmt.Errorf("reminder time requires both schedule_human and next_run")
	}
	if update.ScheduleHuman != nil {
		if strings.TrimSpace(*update.ScheduleHuman) == "" {
			return fmt.Errorf("time cannot be empty")
		}
		if _, err := time.Parse(time.RFC3339, strings.TrimSpace(*update.NextRun)); err != nil {
			return fmt.Errorf("invalid reminder next_run: %w", err)
		}
	}
	if update.Prompt != nil && strings.TrimSpace(*update.Prompt) == "" {
		return fmt.Errorf("content cannot be empty")
	}
	return nil
}

// ApplyReminderUpdate applies a partial update to an existing one-time reminder.
func ApplyReminderUpdate(job *CronJob, update ReminderUpdate, now time.Time) error {
	if job == nil {
		return ErrReminderNotFound
	}
	if !job.OneShot {
		return ErrReminderNotOneShot
	}
	if err := ValidateReminderUpdate(update); err != nil {
		return fmt.Errorf("%w: %v", ErrReminderInvalid, err)
	}

	next := *job
	if update.Name != nil {
		next.Name = strings.TrimSpace(*update.Name)
	}
	if update.ScheduleHuman != nil {
		next.ScheduleHuman = strings.TrimSpace(*update.ScheduleHuman)
		next.NextRun = strings.TrimSpace(*update.NextRun)
	}
	if update.Prompt != nil {
		next.Prompt = strings.TrimSpace(*update.Prompt)
	}
	if update.Enabled != nil {
		next.Enabled = *update.Enabled
	}
	if update.MentionID != nil {
		next.MentionID = strings.TrimSpace(*update.MentionID)
	}
	if next.Enabled {
		target, err := time.Parse(time.RFC3339, next.NextRun)
		if err != nil || !target.After(now) {
			return ErrReminderTimePast
		}
	}
	*job = next
	return nil
}

// CronStore persists cron jobs to a JSON file.
type CronStore struct {
	mu        sync.RWMutex
	pendingMu sync.Mutex
	dataDir   string
	path      string
	jobs      map[string]*CronJob // key: job ID
}

func NewCronStore(dataDir string) (*CronStore, error) {
	dir := filepath.Join(dataDir, "cron")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	s := &CronStore{
		dataDir: dataDir,
		path:    filepath.Join(dir, "cron.json"),
		jobs:    make(map[string]*CronJob),
	}
	if err := s.load(); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return s, nil
}

func (s *CronStore) Add(job *CronJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	normalizeCronJob(job, nil)
	if job.ID == "" {
		job.ID = randomID()
	}
	if job.HistoryLimit == 0 {
		job.HistoryLimit = 10
	}
	if job.CreatedAt == "" {
		job.CreatedAt = time.Now().Format(time.RFC3339)
	}
	s.jobs[job.ID] = job
	return s.save()
}

func (s *CronStore) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jobs, id)
	return s.save()
}

func (s *CronStore) Get(id string) (*CronJob, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	j, ok := s.jobs[id]
	if !ok {
		return nil, false
	}
	cp := *j
	return &cp, true
}

func (s *CronStore) Update(job *CronJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	normalizeCronJob(job, nil)
	s.jobs[job.ID] = job
	return s.save()
}

// DisableByTarget atomically disables scheduled actions owned by or delivered
// to a Discord target. RunOnce is cleared so queued manual runs cannot revive
// work after either the owner channel or delivery target disappears.
func (s *CronStore) DisableByTarget(targetID string) ([]string, error) {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	previous := make(map[string]CronJob)
	var disabled []string
	for id, job := range s.jobs {
		if job == nil {
			continue
		}
		ownerOrTarget := strings.TrimSpace(job.OwnerChannelID) == targetID ||
			strings.TrimSpace(job.TargetChannelID) == targetID
		executionThread := strings.TrimSpace(job.ThreadID) == targetID
		if !ownerOrTarget && !executionThread {
			continue
		}
		previous[id] = *job
		if ownerOrTarget && (job.Enabled || job.RunOnce) {
			job.Enabled = false
			job.RunOnce = false
			disabled = append(disabled, id)
		}
		if executionThread {
			job.ThreadID = ""
		}
	}
	if len(previous) == 0 {
		return nil, nil
	}
	if err := s.save(); err != nil {
		for id, job := range previous {
			restored := job
			s.jobs[id] = &restored
		}
		return disabled, err
	}
	return disabled, nil
}

// DeactivateTarget serializes pending-action ingestion with persisted job
// disablement so a queued create/update cannot race target lifecycle events.
func (s *CronStore) DeactivateTarget(targetID string) ([]string, int, error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	disabled, err := s.DisableByTarget(targetID)
	pending, pendingErr := s.discardPendingByChannelLocked(targetID)
	return disabled, pending, errors.Join(err, pendingErr)
}

func (s *CronStore) updateReminder(req ReminderUpdateRequest, now time.Time) (*CronJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	jobID := strings.TrimSpace(req.JobID)
	existing, ok := s.jobs[jobID]
	if !ok {
		return nil, ErrReminderNotFound
	}
	if !existing.OneShot {
		return nil, ErrReminderNotOneShot
	}
	contextID := strings.TrimSpace(req.ContextChannelID)
	if contextID != strings.TrimSpace(existing.OwnerChannelID) &&
		contextID != strings.TrimSpace(existing.TargetChannelID) {
		return nil, ErrReminderWrongTarget
	}
	actorID := strings.TrimSpace(req.ActorID)
	if actorID == "" {
		return nil, ErrReminderUnauthenticated
	}
	creatorID := strings.TrimSpace(existing.CreatedByID)
	if !req.CanManageChannel && !req.AllowChannelMember && (creatorID == "" || creatorID != actorID) {
		return nil, ErrReminderForbidden
	}

	updated := *existing
	wasEnabled := updated.Enabled
	if err := ApplyReminderUpdate(&updated, req.Update, now); err != nil {
		return nil, err
	}
	if req.TransferAccountability && reminderUpdateTransfersAccountability(req.Update, wasEnabled) {
		actorName := strings.TrimSpace(req.ActorName)
		if actorName == "" {
			actorName = actorID
		}
		updated.AccountableBy = actorName
		updated.AccountableByID = actorID
		updated.LastModifiedBy = actorName
		updated.LastModifiedByID = actorID
		updated.LastModifiedAt = now.Format(time.RFC3339)
	}
	s.jobs[jobID] = &updated
	if err := s.save(); err != nil {
		s.jobs[jobID] = existing
		return nil, err
	}
	result := updated
	return &result, nil
}

func reminderUpdateTransfersAccountability(update ReminderUpdate, wasEnabled bool) bool {
	if update.ScheduleHuman != nil || update.NextRun != nil || update.Prompt != nil || update.MentionID != nil {
		return true
	}
	return update.Enabled != nil && !wasEnabled && *update.Enabled
}

// ListByOwner returns every schedule administered by one parent channel.
func (s *CronStore) ListByOwner(ownerChannelID string) []*CronJob {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*CronJob
	for _, job := range s.jobs {
		if job.OwnerChannelID == ownerChannelID {
			cp := *job
			out = append(out, &cp)
		}
	}
	sortCronJobs(out)
	return out
}

// ListForTarget returns the parent-channel schedules relevant to one Discord
// context. Parent-channel context receives the complete owner inventory;
// thread context receives recurring schedules plus reminders delivered there.
func (s *CronStore) ListForTarget(ownerChannelID, targetChannelID string) []*CronJob {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*CronJob
	for _, job := range s.jobs {
		if job.OwnerChannelID != ownerChannelID {
			continue
		}
		if ownerChannelID != targetChannelID && job.OneShot && job.TargetChannelID != targetChannelID {
			continue
		}
		cp := *job
		out = append(out, &cp)
	}
	sortCronJobs(out)
	return out
}

func sortCronJobs(jobs []*CronJob) {
	sort.SliceStable(jobs, func(a, b int) bool {
		left, leftOK := cronJobNextRun(jobs[a])
		right, rightOK := cronJobNextRun(jobs[b])
		if leftOK != rightOK {
			return leftOK
		}
		if leftOK && !left.Equal(right) {
			return left.Before(right)
		}
		leftName := strings.ToLower(strings.TrimSpace(jobs[a].Name))
		rightName := strings.ToLower(strings.TrimSpace(jobs[b].Name))
		if leftName != rightName {
			return leftName < rightName
		}
		return jobs[a].ID < jobs[b].ID
	})
}

func cronJobNextRun(job *CronJob) (time.Time, bool) {
	if job == nil {
		return time.Time{}, false
	}
	nextRun, err := time.Parse(time.RFC3339, strings.TrimSpace(job.NextRun))
	return nextRun, err == nil
}

// ListAffectedByTarget returns jobs owned by, delivered to, or currently
// executing in a target.
func (s *CronStore) ListAffectedByTarget(targetID string) []*CronJob {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*CronJob
	for _, job := range s.jobs {
		if job.OwnerChannelID != targetID && job.TargetChannelID != targetID && job.ThreadID != targetID {
			continue
		}
		cp := *job
		out = append(out, &cp)
	}
	return out
}

func (s *CronStore) All() []*CronJob {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*CronJob, 0, len(s.jobs))
	for _, j := range s.jobs {
		cp := *j
		out = append(out, &cp)
	}
	return out
}

// ResolveRecurringByOwner resolves a recurring job by stable ID or, for typed
// command compatibility, by an unambiguous exact name within one owner.
func (s *CronStore) ResolveRecurringByOwner(ownerChannelID, selector string) (*CronJob, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	ownerChannelID = strings.TrimSpace(ownerChannelID)
	selector = strings.TrimSpace(selector)
	if ownerChannelID == "" || selector == "" {
		return nil, ErrCronLookupNotFound
	}
	if job, ok := s.jobs[selector]; ok && !job.OneShot && job.OwnerChannelID == ownerChannelID {
		cp := *job
		return &cp, nil
	}

	var match *CronJob
	for _, job := range s.jobs {
		if job.OneShot || job.OwnerChannelID != ownerChannelID || job.Name != selector {
			continue
		}
		if match != nil {
			return nil, ErrCronLookupAmbiguous
		}
		cp := *job
		match = &cp
	}
	if match == nil {
		return nil, ErrCronLookupNotFound
	}
	return match, nil
}

func (s *CronStore) load() error {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &s.jobs); err != nil {
		return err
	}
	metadata, err := channelmeta.Read(s.dataDir)
	if err != nil {
		return err
	}
	changed := false
	for _, job := range s.jobs {
		if normalizeCronJob(job, metadata) {
			changed = true
		}
	}
	if changed {
		return s.save()
	}
	return nil
}

// ReconcileOwnerChannels repairs legacy one-shot reminders after Discord state
// is available. New jobs already persist owner and target independently.
func (s *CronStore) ReconcileOwnerChannels(parentForTarget func(string) string) error {
	if parentForTarget == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, job := range s.jobs {
		if job == nil || !job.OneShot || job.OwnerChannelID != job.TargetChannelID {
			continue
		}
		if parent := strings.TrimSpace(parentForTarget(job.TargetChannelID)); parent != "" && parent != job.TargetChannelID {
			job.OwnerChannelID = parent
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.save()
}

func normalizeCronJob(job *CronJob, metadata map[string]channelmeta.Entry) bool {
	if job == nil {
		return false
	}
	originalOwner := job.OwnerChannelID
	originalTarget := job.TargetChannelID
	job.OwnerChannelID = strings.TrimSpace(job.OwnerChannelID)
	job.TargetChannelID = strings.TrimSpace(job.TargetChannelID)
	if job.TargetChannelID == "" {
		job.TargetChannelID = job.OwnerChannelID
	}
	if job.OwnerChannelID == "" {
		job.OwnerChannelID = job.TargetChannelID
		if job.OneShot && metadata != nil {
			if entry, ok := metadata[job.TargetChannelID]; ok {
				if parent := strings.TrimSpace(entry.ParentChannelID); parent != "" {
					job.OwnerChannelID = parent
				}
			}
		}
	}
	return originalOwner != job.OwnerChannelID || originalTarget != job.TargetChannelID
}

func (s *CronStore) save() error {
	data, err := json.MarshalIndent(s.jobs, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func randomID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// PendingAction represents a cron action written by the MCP bot-tools server.
type PendingAction struct {
	Action                 string          `json:"action"` // "create", "create_reminder", "update", "update_reminder", or "delete"
	ActionID               string          `json:"action_id,omitempty"`
	GuildID                string          `json:"guild_id,omitempty"`
	Job                    *PendingJob     `json:"job,omitempty"`
	JobID                  string          `json:"job_id,omitempty"`
	ContextChannelID       string          `json:"channel_id,omitempty"`
	Update                 *CronUpdate     `json:"update,omitempty"`
	ReminderUpdate         *ReminderUpdate `json:"reminder_update,omitempty"`
	ActorID                string          `json:"actor_id,omitempty"`
	ActorName              string          `json:"actor_name,omitempty"`
	Source                 string          `json:"source,omitempty"`
	CanManageChannel       bool            `json:"can_manage_channel,omitempty"`
	AllowChannelMember     bool            `json:"allow_channel_member,omitempty"`
	AllowCreator           bool            `json:"allow_creator,omitempty"`
	TransferAccountability bool            `json:"transfer_accountability,omitempty"`
}

// PendingJob holds fields for creating a new cron job via pending.
type PendingJob struct {
	Name            string `json:"name"`
	Schedule        string `json:"schedule"`
	ScheduleHuman   string `json:"schedule_human,omitempty"`
	Prompt          string `json:"prompt"`
	OwnerChannelID  string `json:"owner_channel_id,omitempty"`
	TargetChannelID string `json:"channel_id"`
	GuildID         string `json:"guild_id"`
	CreatedBy       string `json:"created_by,omitempty"`
	CreatedByID     string `json:"created_by_id,omitempty"`
	NextRun         string `json:"next_run,omitempty"`
	MentionID       string `json:"mention_id,omitempty"`
	OneShot         bool   `json:"one_shot,omitempty"`
	UseAgent        bool   `json:"use_agent,omitempty"`
}

type ScheduleMutationAuditEvent struct {
	ActionID        string
	Resource        string
	Action          string
	Status          string
	GuildID         string
	OwnerChannelID  string
	TargetChannelID string
	JobID           string
	ActorID         string
	ActorName       string
	Source          string
	ChangedFields   []string
	Content         string
	Error           string
}

// DiscardPendingByChannel removes control-plane actions that could create or
// re-enable work after a Discord target disappears.
func (s *CronStore) DiscardPendingByChannel(channelID string) (int, error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.discardPendingByChannelLocked(channelID)
}

func (s *CronStore) discardPendingByChannelLocked(channelID string) (int, error) {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return 0, nil
	}
	dir := filepath.Join(filepath.Dir(s.path), "pending")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return removed, err
		}
		var action PendingAction
		if err := json.Unmarshal(data, &action); err != nil {
			continue
		}
		matches := false
		for _, targetID := range pendingActionTargetIDs(action) {
			if targetID == channelID {
				matches = true
				break
			}
		}
		if !matches {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// PendingTargetIDs returns Discord targets referenced by queued control-plane
// actions. The lifecycle coordinator uses this before ingestion can create work.
func (s *CronStore) PendingTargetIDs() ([]string, error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	dir := filepath.Join(filepath.Dir(s.path), "pending")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var action PendingAction
		if err := json.Unmarshal(data, &action); err != nil {
			continue
		}
		for _, targetID := range pendingActionTargetIDs(action) {
			seen[targetID] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for targetID := range seen {
		out = append(out, targetID)
	}
	return out, nil
}

func pendingActionTargetIDs(action PendingAction) []string {
	seen := make(map[string]struct{}, 3)
	add := func(value string) {
		if value = strings.TrimSpace(value); value != "" {
			seen[value] = struct{}{}
		}
	}
	add(action.ContextChannelID)
	if action.Job != nil {
		normalizePendingJob(action.Job)
		add(action.Job.OwnerChannelID)
		add(action.Job.TargetChannelID)
	}
	out := make([]string, 0, len(seen))
	for targetID := range seen {
		out = append(out, targetID)
	}
	return out
}

func normalizePendingJob(job *PendingJob) {
	if job == nil {
		return
	}
	job.OwnerChannelID = strings.TrimSpace(job.OwnerChannelID)
	job.TargetChannelID = strings.TrimSpace(job.TargetChannelID)
	if job.TargetChannelID == "" {
		job.TargetChannelID = job.OwnerChannelID
	}
	if job.OwnerChannelID == "" {
		job.OwnerChannelID = job.TargetChannelID
	}
}

// PendingMutationHandlers route authenticated queued mutations through CronTask.
type PendingMutationHandlers struct {
	UpdateReminder func(ReminderUpdateRequest) (*CronJob, error)
	UpdateCron     func(JobMutationRequest, CronUpdate) (*CronJob, error)
	DeleteJob      func(JobMutationRequest) (*CronJob, error)
	Audit          func(ScheduleMutationAuditEvent) error
}

func pendingAuditEvent(action PendingAction, status, jobID string, err error) ScheduleMutationAuditEvent {
	event := ScheduleMutationAuditEvent{
		ActionID:  action.ActionID,
		Resource:  "cron",
		Action:    action.Action,
		Status:    status,
		GuildID:   strings.TrimSpace(action.GuildID),
		JobID:     strings.TrimSpace(jobID),
		ActorID:   strings.TrimSpace(action.ActorID),
		ActorName: strings.TrimSpace(action.ActorName),
		Source:    strings.TrimSpace(action.Source),
	}
	if action.Job != nil {
		event.GuildID = strings.TrimSpace(action.Job.GuildID)
		event.OwnerChannelID = strings.TrimSpace(action.Job.OwnerChannelID)
		event.TargetChannelID = strings.TrimSpace(action.Job.TargetChannelID)
		if action.Job.OneShot || action.Action == "create_reminder" {
			event.Resource = "reminder"
		}
	}
	if event.OwnerChannelID == "" {
		event.OwnerChannelID = strings.TrimSpace(action.ContextChannelID)
	}
	if event.TargetChannelID == "" {
		event.TargetChannelID = strings.TrimSpace(action.ContextChannelID)
	}
	if action.Action == "update_reminder" {
		event.Resource = "reminder"
	}
	if action.Update != nil {
		event.ChangedFields = cronUpdateFields(*action.Update)
	}
	if action.ReminderUpdate != nil {
		event.ChangedFields = reminderUpdateFields(*action.ReminderUpdate)
	}
	if err != nil {
		event.Error = err.Error()
	}
	return event
}

func emitPendingAudit(handlers *PendingMutationHandlers, action PendingAction, status, jobID string, err error) {
	if handlers == nil || handlers.Audit == nil || strings.TrimSpace(action.ActionID) == "" {
		return
	}
	if auditErr := handlers.Audit(pendingAuditEvent(action, status, jobID, err)); auditErr != nil {
		log.Printf("[cron-ingest] audit action=%s status=%s: %v", action.ActionID, status, auditErr)
	}
}

func cronUpdateFields(update CronUpdate) []string {
	var fields []string
	if update.Name != nil {
		fields = append(fields, "name")
	}
	if update.Schedule != nil {
		fields = append(fields, "schedule")
	}
	if update.Prompt != nil {
		fields = append(fields, "prompt")
	}
	if update.Enabled != nil {
		fields = append(fields, "enabled")
	}
	return fields
}

func reminderUpdateFields(update ReminderUpdate) []string {
	var fields []string
	if update.Name != nil {
		fields = append(fields, "name")
	}
	if update.ScheduleHuman != nil || update.NextRun != nil {
		fields = append(fields, "time")
	}
	if update.Prompt != nil {
		fields = append(fields, "content")
	}
	if update.Enabled != nil {
		fields = append(fields, "enabled")
	}
	if update.MentionID != nil {
		fields = append(fields, "mention_user_id")
	}
	return fields
}

// IngestPending scans the pending directory, processes actions, and removes files.
// Returns job IDs whose next_run must be recalculated by CronTask.
func (s *CronStore) IngestPending(handlers *PendingMutationHandlers) []string {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	dir := filepath.Join(filepath.Dir(s.path), "pending")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var recalcIDs []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			log.Printf("[cron-ingest] read %s: %v", entry.Name(), err)
			continue
		}
		var action PendingAction
		if err := json.Unmarshal(data, &action); err != nil {
			log.Printf("[cron-ingest] parse %s: %v", entry.Name(), err)
			os.Remove(path)
			continue
		}
		switch action.Action {
		case "create":
			if action.Job == nil {
				log.Printf("[cron-ingest] %s: create action missing job", entry.Name())
				os.Remove(path)
				continue
			}
			action.Job.Name = strings.TrimSpace(action.Job.Name)
			action.Job.Schedule = strings.TrimSpace(action.Job.Schedule)
			action.Job.Prompt = strings.TrimSpace(action.Job.Prompt)
			normalizePendingJob(action.Job)
			action.Job.GuildID = strings.TrimSpace(action.Job.GuildID)
			action.Job.CreatedBy = strings.TrimSpace(action.Job.CreatedBy)
			action.Job.CreatedByID = strings.TrimSpace(action.Job.CreatedByID)
			if action.Job.Name == "" || action.Job.Schedule == "" || action.Job.Prompt == "" || action.Job.OwnerChannelID == "" || action.Job.TargetChannelID == "" || action.Job.GuildID == "" {
				log.Printf("[cron-ingest] %s: create action missing required fields", entry.Name())
				os.Remove(path)
				continue
			}
			cronExpr, err := ParseSchedule(action.Job.Schedule)
			if err != nil {
				log.Printf("[cron-ingest] %s: invalid schedule %q: %v", entry.Name(), action.Job.Schedule, err)
				os.Remove(path)
				continue
			}
			job := &CronJob{
				Name:            action.Job.Name,
				OwnerChannelID:  action.Job.OwnerChannelID,
				TargetChannelID: action.Job.TargetChannelID,
				GuildID:         action.Job.GuildID,
				Schedule:        cronExpr,
				ScheduleHuman:   cronExpr,
				Prompt:          action.Job.Prompt,
				HistoryLimit:    10,
				Enabled:         true,
				CreatedBy:       action.Job.CreatedBy,
				CreatedByID:     action.Job.CreatedByID,
				AccountableBy:   action.Job.CreatedBy,
				AccountableByID: action.Job.CreatedByID,
			}
			if err := s.Add(job); err != nil {
				log.Printf("[cron-ingest] add job: %v", err)
				emitPendingAudit(handlers, action, "rejected", "", err)
				continue
			}
			recalcIDs = append(recalcIDs, job.ID)
			emitPendingAudit(handlers, action, "applied", job.ID, nil)
			log.Printf("[cron-ingest] created job %s (%s)", job.ID, job.Name)
		case "create_reminder":
			if action.Job == nil {
				log.Printf("[cron-ingest] %s: create_reminder action missing job", entry.Name())
				os.Remove(path)
				continue
			}
			action.Job.Name = strings.TrimSpace(action.Job.Name)
			action.Job.ScheduleHuman = strings.TrimSpace(action.Job.ScheduleHuman)
			action.Job.Prompt = strings.TrimSpace(action.Job.Prompt)
			normalizePendingJob(action.Job)
			action.Job.GuildID = strings.TrimSpace(action.Job.GuildID)
			action.Job.CreatedBy = strings.TrimSpace(action.Job.CreatedBy)
			action.Job.CreatedByID = strings.TrimSpace(action.Job.CreatedByID)
			action.Job.NextRun = strings.TrimSpace(action.Job.NextRun)
			action.Job.MentionID = strings.TrimSpace(action.Job.MentionID)
			if action.Job.Name == "" || action.Job.Prompt == "" || action.Job.OwnerChannelID == "" || action.Job.TargetChannelID == "" || action.Job.GuildID == "" || action.Job.NextRun == "" {
				log.Printf("[cron-ingest] %s: create_reminder action missing required fields", entry.Name())
				os.Remove(path)
				continue
			}
			if _, err := time.Parse(time.RFC3339, action.Job.NextRun); err != nil {
				log.Printf("[cron-ingest] %s: invalid reminder next_run %q: %v", entry.Name(), action.Job.NextRun, err)
				os.Remove(path)
				continue
			}
			job := &CronJob{
				Name:            action.Job.Name,
				OwnerChannelID:  action.Job.OwnerChannelID,
				TargetChannelID: action.Job.TargetChannelID,
				GuildID:         action.Job.GuildID,
				ScheduleHuman:   action.Job.ScheduleHuman,
				Prompt:          action.Job.Prompt,
				HistoryLimit:    0,
				Enabled:         true,
				OneShot:         true,
				UseAgent:        action.Job.UseAgent,
				MentionID:       action.Job.MentionID,
				CreatedBy:       action.Job.CreatedBy,
				CreatedByID:     action.Job.CreatedByID,
				AccountableBy:   action.Job.CreatedBy,
				AccountableByID: action.Job.CreatedByID,
				NextRun:         action.Job.NextRun,
			}
			if err := s.Add(job); err != nil {
				log.Printf("[cron-ingest] add reminder: %v", err)
				emitPendingAudit(handlers, action, "rejected", "", err)
				continue
			}
			recalcIDs = append(recalcIDs, job.ID)
			emitPendingAudit(handlers, action, "applied", job.ID, nil)
			log.Printf("[cron-ingest] created reminder %s (%s)", job.ID, job.Name)
		case "delete":
			action.JobID = strings.TrimSpace(action.JobID)
			action.ContextChannelID = strings.TrimSpace(action.ContextChannelID)
			if action.JobID == "" || action.ContextChannelID == "" {
				log.Printf("[cron-ingest] %s: delete action missing job_id or channel_id", entry.Name())
				os.Remove(path)
				continue
			}
			// Verify channel ownership before deleting.
			existing, ok := s.Get(action.JobID)
			if !ok {
				err := ErrCronMutationNotFound
				log.Printf("[cron-ingest] %s: delete skipped — job %s not found", entry.Name(), action.JobID)
				emitPendingAudit(handlers, action, "rejected", action.JobID, err)
				os.Remove(path)
				continue
			}
			if existing.OwnerChannelID != action.ContextChannelID && existing.TargetChannelID != action.ContextChannelID {
				err := ErrCronMutationWrongTarget
				log.Printf("[cron-ingest] %s: delete blocked — job %s is outside the request context", entry.Name(), action.JobID)
				emitPendingAudit(handlers, action, "rejected", action.JobID, err)
				os.Remove(path)
				continue
			}
			if handlers != nil && handlers.DeleteJob != nil {
				contextOwnerID := action.ContextChannelID
				if existing.OneShot && action.ContextChannelID == existing.TargetChannelID {
					contextOwnerID = existing.OwnerChannelID
				}
				_, err := handlers.DeleteJob(JobMutationRequest{
					JobID:                 action.JobID,
					ContextOwnerChannelID: contextOwnerID,
					ContextTargetID:       action.ContextChannelID,
					ActorID:               action.ActorID,
					ActorName:             action.ActorName,
					CanManageChannel:      action.CanManageChannel,
					AllowChannelMember:    action.AllowChannelMember,
					AllowCreator:          action.AllowCreator,
				})
				if err != nil {
					log.Printf("[cron-ingest] delete job %s: %v", action.JobID, err)
					emitPendingAudit(handlers, action, "rejected", action.JobID, err)
					if permanentCronMutationError(err) {
						os.Remove(path)
					}
					continue
				}
			} else if err := s.Remove(action.JobID); err != nil {
				log.Printf("[cron-ingest] remove job %s: %v", action.JobID, err)
				continue
			}
			emitPendingAudit(handlers, action, "applied", action.JobID, nil)
			log.Printf("[cron-ingest] deleted job %s", action.JobID)
		case "update":
			action.JobID = strings.TrimSpace(action.JobID)
			action.ContextChannelID = strings.TrimSpace(action.ContextChannelID)
			if action.JobID == "" || action.ContextChannelID == "" || action.Update == nil {
				log.Printf("[cron-ingest] %s: update action missing job_id, channel_id, or update", entry.Name())
				os.Remove(path)
				continue
			}
			existing, ok := s.Get(action.JobID)
			if !ok {
				err := ErrCronMutationNotFound
				log.Printf("[cron-ingest] %s: update skipped — job %s not found", entry.Name(), action.JobID)
				emitPendingAudit(handlers, action, "rejected", action.JobID, err)
				os.Remove(path)
				continue
			}
			if existing.OwnerChannelID != action.ContextChannelID {
				err := ErrCronMutationWrongTarget
				log.Printf("[cron-ingest] %s: update blocked — job %s belongs to a different owner channel", entry.Name(), action.JobID)
				emitPendingAudit(handlers, action, "rejected", action.JobID, err)
				os.Remove(path)
				continue
			}
			if handlers != nil && handlers.UpdateCron != nil {
				updated, err := handlers.UpdateCron(JobMutationRequest{
					JobID:                  action.JobID,
					ContextOwnerChannelID:  action.ContextChannelID,
					ContextTargetID:        action.ContextChannelID,
					ActorID:                action.ActorID,
					ActorName:              action.ActorName,
					CanManageChannel:       action.CanManageChannel,
					AllowChannelMember:     action.AllowChannelMember,
					AllowCreator:           action.AllowCreator,
					TransferAccountability: action.TransferAccountability,
				}, *action.Update)
				if err != nil {
					log.Printf("[cron-ingest] %s: update job %s: %v", entry.Name(), action.JobID, err)
					emitPendingAudit(handlers, action, "rejected", action.JobID, err)
					if permanentCronMutationError(err) {
						os.Remove(path)
					}
					continue
				}
				existing = updated
			} else {
				recalc, err := ApplyCronUpdate(existing, *action.Update)
				if err != nil {
					log.Printf("[cron-ingest] %s: update job %s: %v", entry.Name(), action.JobID, err)
					os.Remove(path)
					continue
				}
				if err := s.Update(existing); err != nil {
					log.Printf("[cron-ingest] update job %s: %v", action.JobID, err)
					continue
				}
				if recalc {
					recalcIDs = append(recalcIDs, existing.ID)
				}
			}
			emitPendingAudit(handlers, action, "applied", existing.ID, nil)
			log.Printf("[cron-ingest] updated job %s", existing.ID)
		case "update_reminder":
			action.JobID = strings.TrimSpace(action.JobID)
			action.ContextChannelID = strings.TrimSpace(action.ContextChannelID)
			action.ActorID = strings.TrimSpace(action.ActorID)
			if action.JobID == "" || action.ContextChannelID == "" || action.ActorID == "" || action.ReminderUpdate == nil {
				log.Printf("[cron-ingest] %s: update_reminder action missing job_id, channel_id, actor_id, or reminder_update", entry.Name())
				os.Remove(path)
				continue
			}
			if handlers == nil || handlers.UpdateReminder == nil {
				err := errors.New("reminder update handler is unavailable")
				log.Printf("[cron-ingest] %s: update_reminder handler is unavailable", entry.Name())
				emitPendingAudit(handlers, action, "rejected", action.JobID, err)
				os.Remove(path)
				continue
			}
			_, err := handlers.UpdateReminder(ReminderUpdateRequest{
				JobID:                  action.JobID,
				ContextChannelID:       action.ContextChannelID,
				ActorID:                action.ActorID,
				ActorName:              action.ActorName,
				CanManageChannel:       action.CanManageChannel,
				AllowChannelMember:     action.AllowChannelMember,
				AllowCreator:           action.AllowCreator,
				TransferAccountability: action.TransferAccountability,
				Update:                 *action.ReminderUpdate,
			})
			if err != nil {
				log.Printf("[cron-ingest] %s: update reminder %s: %v", entry.Name(), action.JobID, err)
				emitPendingAudit(handlers, action, "rejected", action.JobID, err)
				if permanentReminderUpdateError(err) {
					os.Remove(path)
				}
				continue
			}
			emitPendingAudit(handlers, action, "applied", action.JobID, nil)
			log.Printf("[cron-ingest] updated reminder %s", action.JobID)
		default:
			log.Printf("[cron-ingest] %s: unknown action %q", entry.Name(), action.Action)
		}
		os.Remove(path)
	}
	return recalcIDs
}

func permanentCronMutationError(err error) bool {
	return errors.Is(err, ErrCronMutationNotFound) ||
		errors.Is(err, ErrCronMutationWrongTarget) ||
		errors.Is(err, ErrCronMutationForbidden) ||
		errors.Is(err, ErrCronMutationOneShot)
}

func permanentReminderUpdateError(err error) bool {
	return errors.Is(err, ErrReminderNotFound) ||
		errors.Is(err, ErrReminderNotOneShot) ||
		errors.Is(err, ErrReminderWrongTarget) ||
		errors.Is(err, ErrReminderUnauthenticated) ||
		errors.Is(err, ErrReminderForbidden) ||
		errors.Is(err, ErrReminderRunning) ||
		errors.Is(err, ErrReminderTimePast) ||
		errors.Is(err, ErrReminderInvalid)
}
