package channel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/a2a"
	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/internal/discordfmt"
	"github.com/nczz/kiro-discord-bot/internal/discordmention"
	"github.com/nczz/kiro-discord-bot/internal/secrets"
	"github.com/nczz/kiro-discord-bot/internal/textutil"
	L "github.com/nczz/kiro-discord-bot/locale"
)

var (
	reMention          = regexp.MustCompile(`<@!?\d+>`)
	discordUserIDRe    = regexp.MustCompile(`^\d{5,}$`)
	a2aLocalIDOutputRe = regexp.MustCompile(`"localId"\s*:\s*"([^"]+)"`)
)

const (
	autoCompactContextThreshold = 90.0
	autoCompactTimeout          = 5 * time.Minute
)

var errAutoCompactIneffective = errors.New("auto compact ineffective")

// Job represents a single user message to be processed.
type Job struct {
	ChannelID          string
	ParentChannelID    string
	GuildID            string
	MessageID          string
	Prompt             string
	Session            *discordgo.Session
	UserID             string
	Username           string
	Attachments        []string
	ThreadID           string // non-empty = follow-up in existing thread, skip thread creation
	Transcript         string // STT transcription result, shown in thread if non-empty
	SkipDiscordContext bool   // true when the prompt already includes bot-built Discord discussion context
	Source             string // message, thread, cron, etc.
	DeliveryMode       DeliveryMode
	// QueuedReactionAdded is true only after Discord accepted the initial ⏳.
	// The manager sets it before enqueue so the worker can reconcile that marker.
	QueuedReactionAdded       bool
	ThreadMentionOnly         bool   // listen snapshot for newly created agent threads
	ThreadListenReason        string // localized later; stored as internal diagnostic provenance
	BotToolsTargetID          string
	DisableBotEgress          bool
	RemoteA2A                 bool
	AllowRemoteMemoryWrite    bool
	A2ADelegationDepth        int
	A2AResult                 chan<- a2a.TaskExecutionResult
	A2AOriginLabel            string
	A2ATaskID                 a2a.TaskID
	A2ARevision               int64
	DisplayCWD                string // cwd prefix to remove from progress-only location displays
	FinalReply                func(string)
	MentionRefs               []discordmention.Ref
	RevokedMentionRefs        []discordmention.Ref
	RefreshRevokedMentionRefs func() []discordmention.Ref
	OnThreadReady             func(string)
}

func (job Job) botToolsRequestSource() string {
	return strings.TrimSpace(job.Source)
}

type DeliveryMode string

const (
	DeliveryThread DeliveryMode = "thread"
	DeliveryInline DeliveryMode = "inline"

	// cancelEscalationGrace is how long to wait after sending ACP cancel
	// before escalating to SIGINT when the agent does not respond.
	cancelEscalationGrace = 30 * time.Second

	// interruptStopGrace is how long to wait after SIGINT before stopping the
	// agent process group if the same job is still stuck.
	interruptStopGrace = 30 * time.Second
)

func (m DeliveryMode) String() string {
	if m == "" {
		return string(DeliveryThread)
	}
	return string(m)
}

type AuditSink interface {
	RecordBotEvent(audit.BotEvent)
}

// Worker manages a per-channel job queue and executes jobs sequentially.
type Worker struct {
	channelID                    string
	agent                        workerAgent
	queue                        chan *Job
	askTimeoutSec                int
	streamUpdateSec              int
	threadArchive                int // auto-archive duration in minutes
	escalationGrace              time.Duration
	stopGrace                    time.Duration
	stopCh                       chan struct{}
	idleCh                       chan struct{} // signaled when agent finishes a task
	runDone                      chan struct{}
	stopped                      sync.Once
	started                      sync.Once
	logger                       *ChatLogger
	usage                        *UsageStore
	usageLimits                  UsageLimitConfig
	audit                        AuditSink
	recovery                     *jobRecoveryStore
	model                        string
	engine                       string
	autoCompactPrimed            bool
	autoCompactIneffectiveStreak int

	cancelMu sync.Mutex
	cancelFn context.CancelFunc

	// Current job state (protected by cancelMu).
	currentThreadID     string
	currentJobID        string
	currentJobSeq       uint64
	currentJobActive    bool
	currentJobDequeued  bool
	currentDone         chan struct{}
	currentTerminal     func()
	queuedJobs          int
	pendingInterruptSeq uint64
	runStarted          bool
	stopping            bool

	onActivity      func()      // called during work to signal liveness (prevents idle cleanup)
	onIdle          func() bool // called when a job finishes; true means the worker was stopped
	onThreadCreated func(threadID string, mentionOnly bool, reason string)
	onBeforeFinal   func(targetChannelID string) int
	onMentionRefs   func([]discordmention.Ref)
	onResponseSent  func(targetID, messageID string)

	memoryPrefix func() string // returns memory+flash prefix to inject into prompts
	skillPrefix  func(targetID string) string

	outputMode func() OutputMode // returns current Discord progress output mode

	historyPrefix string // prepended to first job's prompt, then cleared

	botToolsTargetStatePath string
	gmUserIDs               map[string]bool

	mentionMu   sync.Mutex
	mentionRefs []discordmention.Ref
}

type workerAgent interface {
	Ask(context.Context, string, func(string)) (string, error)
	Compact(context.Context, func(string)) (string, error)
	AskAsync(string, acp.AsyncCallbacks)
	AskAsyncMulti([]acp.PromptContent, acp.AsyncCallbacks)
	CancelPrompt()
	Interrupt() error
	Stop()
	Abort()
	ContextUsage() float64
	TurnMetrics() acp.TurnMetrics
	CurrentModelID() string
	StopReason() string
	SessionReuseMethod() string
	RecentStderr() string
	SupportsImagePrompt() bool
}

func NewWorker(channelID string, agent *acp.Agent, bufSize, askTimeoutSec, streamUpdateSec, threadArchive int, logger *ChatLogger, model string) *Worker {
	return newWorkerWithEngine(channelID, agent, bufSize, askTimeoutSec, streamUpdateSec, threadArchive, logger, model, agent.Dialect().String())
}

func newWorker(channelID string, agent workerAgent, bufSize, askTimeoutSec, streamUpdateSec, threadArchive int, logger *ChatLogger, model string) *Worker {
	return newWorkerWithEngine(channelID, agent, bufSize, askTimeoutSec, streamUpdateSec, threadArchive, logger, model, acp.DialectKiro.String())
}

func newWorkerWithEngine(channelID string, agent workerAgent, bufSize, askTimeoutSec, streamUpdateSec, threadArchive int, logger *ChatLogger, model, engine string) *Worker {
	engine = strings.TrimSpace(engine)
	if engine == "" {
		engine = acp.DialectKiro.String()
	}
	return &Worker{
		channelID:       channelID,
		agent:           agent,
		queue:           make(chan *Job, bufSize),
		askTimeoutSec:   askTimeoutSec,
		streamUpdateSec: streamUpdateSec,
		threadArchive:   threadArchive,
		escalationGrace: cancelEscalationGrace,
		stopGrace:       interruptStopGrace,
		stopCh:          make(chan struct{}),
		idleCh:          make(chan struct{}, 1),
		runDone:         make(chan struct{}),
		logger:          logger,
		model:           model,
		engine:          engine,
	}
}

func agentRequestContext(timeoutSec int) (context.Context, context.CancelFunc) {
	if timeoutSec <= 0 {
		return context.WithCancel(context.Background())
	}
	return context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
}

func (w *Worker) currentModel() string {
	if w == nil {
		return ""
	}
	if w.agent != nil {
		if model := strings.TrimSpace(w.agent.CurrentModelID()); model != "" {
			return model
		}
	}
	return w.model
}

// OnActivityFunc sets a callback invoked during work to signal liveness.
func (w *Worker) OnActivityFunc(fn func()) { w.onActivity = fn }

// OnIdleFunc sets a callback invoked after a job finishes.
func (w *Worker) OnIdleFunc(fn func() bool) { w.onIdle = fn }

func (w *Worker) OnThreadCreatedFunc(fn func(threadID string, mentionOnly bool, reason string)) {
	w.onThreadCreated = fn
}

// OnBeforeFinalResponseFunc sets a callback invoked before the worker sends its final response.
func (w *Worker) OnBeforeFinalResponseFunc(fn func(targetChannelID string) int) { w.onBeforeFinal = fn }

// OnMentionRefsUpdatedFunc sets a callback invoked when verified mention refs change.
func (w *Worker) OnMentionRefsUpdatedFunc(fn func([]discordmention.Ref)) { w.onMentionRefs = fn }

// OnResponseSentFunc records Discord messages produced by agent final responses.
func (w *Worker) OnResponseSentFunc(fn func(targetID, messageID string)) { w.onResponseSent = fn }

// SetBotToolsTargetStatePath sets the dynamic target state used by bot-tools safe egress.
func (w *Worker) SetBotToolsTargetStatePath(path string) { w.botToolsTargetStatePath = path }

// SetGMUserIDs sets exact Discord user IDs that receive bot-manager target-state authority.
func (w *Worker) SetGMUserIDs(ids map[string]bool) { w.gmUserIDs = ids }

// OnMemoryPrefixFunc sets a callback that returns memory rules to prepend to prompts.
func (w *Worker) OnMemoryPrefixFunc(fn func() string) { w.memoryPrefix = fn }

// OnSkillPrefixFunc sets a callback that returns effective skill hints to prepend to prompts.
func (w *Worker) OnSkillPrefixFunc(fn func(targetID string) string) { w.skillPrefix = fn }

// SetUsageStore sets the append-only usage ledger used for report commands.
func (w *Worker) SetUsageStore(store *UsageStore) { w.usage = store }

// SetUsageLimits sets per-user USD usage ceilings enforced before agent execution.
func (w *Worker) SetUsageLimits(cfg UsageLimitConfig) { w.usageLimits = cfg }

func (w *Worker) SetAuditSink(sink AuditSink) { w.audit = sink }

func (w *Worker) setRecoveryStore(store *jobRecoveryStore) { w.recovery = store }

// OnSilentFunc sets a legacy callback that returns whether compact output is active.
func (w *Worker) OnSilentFunc(fn func() bool) {
	w.outputMode = func() OutputMode {
		if fn != nil && !fn() {
			return OutputModeFull
		}
		return OutputModeCompact
	}
}

// OnOutputModeFunc sets a callback that returns the current Discord progress output mode.
func (w *Worker) OnOutputModeFunc(fn func() OutputMode) { w.outputMode = fn }

func (w *Worker) currentOutputMode() OutputMode {
	if w == nil || w.outputMode == nil {
		return OutputModeFull
	}
	return NormalizeOutputMode(w.outputMode())
}

func (w *Worker) compactOutput() bool { return w.currentOutputMode() != OutputModeFull }

// SetHistoryPrefix sets conversation history to prepend to the first job's prompt.
func (w *Worker) SetHistoryPrefix(s string) { w.historyPrefix = s }

func (w *Worker) Enqueue(job *Job) error {
	w.cancelMu.Lock()
	defer w.cancelMu.Unlock()
	if w.stopping {
		return fmt.Errorf("worker stopped")
	}
	select {
	case w.queue <- job:
		w.queuedJobs++
		return nil
	default:
		return fmt.Errorf("queue full")
	}
}

func (w *Worker) drainBeforeFinal(targetChannelID string) int {
	if w.onBeforeFinal == nil {
		return 0
	}
	return w.onBeforeFinal(targetChannelID)
}

func suppressGenericKiroErrorAfterEgress(err error, ctxErr error, delivered int) bool {
	if err == nil || ctxErr != nil || delivered == 0 {
		return false
	}
	return strings.Contains(err.Error(), "Kiro failed to generate a response")
}

type a2aDelegateFinalGuard struct {
	delegated     bool
	statusChecked bool
	localID       string
}

func (g *a2aDelegateFinalGuard) observeToolResult(evt acp.ToolCallEvent) {
	title := strings.ToLower(evt.Title)
	switch {
	case strings.Contains(title, "bot_a2a_delegate"):
		g.delegated = true
		if localID := extractA2ADelegateLocalID(evt.RawOutput); localID != "" {
			g.localID = localID
		}
	case strings.Contains(title, "bot_a2a_task_status"):
		if g.delegated {
			g.statusChecked = true
		}
	}
}

func (g a2aDelegateFinalGuard) finalResponse(response string) string {
	if !g.delegated || g.statusChecked {
		return response
	}
	statusTarget := L.Get("a2a.delegate.guard.local_id_placeholder")
	if id := strings.TrimSpace(g.localID); id != "" {
		statusTarget = id
	}
	return L.Getf("a2a.delegate.guard.unconfirmed", statusTarget)
}
func extractA2ADelegateLocalID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var resp struct {
		Task struct {
			LocalID string `json:"localId"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err == nil {
		if localID := strings.TrimSpace(resp.Task.LocalID); localID != "" {
			return localID
		}
	}
	match := a2aLocalIDOutputRe.FindStringSubmatch(raw)
	if len(match) == 2 {
		return strings.TrimSpace(match[1])
	}
	return ""
}

func (w *Worker) QueueLen() int {
	return len(w.queue)
}

func (w *Worker) Start() {
	w.started.Do(func() {
		w.cancelMu.Lock()
		w.runStarted = true
		w.cancelMu.Unlock()
		// Pre-fill idle so first job doesn't wait.
		select {
		case w.idleCh <- struct{}{}:
		default:
		}
		go w.run()
	})
}

// Stop prevents new work and stops the queue loop. Manager shutdown uses
// Shutdown to also terminalize accepted work before stopping the agent.
func (w *Worker) Stop() {
	w.stopped.Do(func() {
		w.cancelMu.Lock()
		w.stopping = true
		close(w.stopCh)
		w.cancelMu.Unlock()
	})
}

func (w *Worker) isStopped() bool {
	select {
	case <-w.stopCh:
		return true
	default:
		return false
	}
}

// CancelCurrent cancels the currently running job, if any.
func (w *Worker) CancelCurrent() bool {
	w.cancelMu.Lock()
	fn := w.cancelFn
	w.cancelMu.Unlock()
	if fn != nil {
		fn()
		w.agent.CancelPrompt()
		return true
	}
	return false
}

// Shutdown cancels active work, terminalizes every accepted job, and waits for
// the queue loop to stop. It never stops the ACP process; Manager owns that
// ordering so Discord and audit terminal state is written first.
func (w *Worker) Shutdown(ctx context.Context) {
	if w == nil {
		return
	}
	w.Stop()
	w.rejectQueuedJobsForShutdown()

	w.cancelMu.Lock()
	done := w.currentDone
	terminal := w.currentTerminal
	w.cancelMu.Unlock()
	if terminal != nil {
		terminal()
	} else {
		w.CancelCurrent()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}

	w.rejectQueuedJobsForShutdown()
	w.cancelMu.Lock()
	runStarted := w.runStarted
	w.cancelMu.Unlock()
	if runStarted {
		select {
		case <-w.runDone:
		case <-ctx.Done():
		}
	}
}

func (w *Worker) rejectQueuedJobsForShutdown() {
	for {
		select {
		case job := <-w.queue:
			w.cancelMu.Lock()
			if w.queuedJobs > 0 {
				w.queuedJobs--
			}
			w.cancelMu.Unlock()
			w.rejectJobForShutdown(job)
		default:
			return
		}
	}
}

func (w *Worker) rejectJobForShutdown(job *Job) {
	if job == nil {
		return
	}
	content := "⚠️ " + L.Get("worker.shutdown_queued")
	job.emitA2AResult(a2a.TaskExecutionResult{
		State:   a2a.TaskStateCanceled,
		Content: content,
		Error:   a2a.TaskError{Code: a2a.ErrorCode("service_shutdown"), Message: L.Get("worker.shutdown_queued")},
	})
	sendErr := job.sendInlineFinalReply(job.Session, content)
	reactions := newJobReactionState(job.Session, job.ChannelID, job.MessageID, job.QueuedReactionAdded, !job.RemoteA2A)
	if sendErr != nil {
		log.Printf("[worker %s] queued shutdown reply failed | msg=%s err=%v", w.channelID, job.MessageID, sendErr)
		markDeliveryFailureReactions(reactions, sendErr)
	} else {
		reactions.Final("⚠️")
		w.clearJobRecovery(job)
	}
	w.auditJobEvent("agent_job_rejected", job, job.ThreadID, "canceled", map[string]any{
		"reason":         "service_shutdown",
		"previous_state": jobRecoveryQueued,
	})
	w.markJobDequeued(false)
}

func (w *Worker) markJobDequeued(dequeued bool) {
	if w == nil {
		return
	}
	w.cancelMu.Lock()
	w.currentJobDequeued = dequeued
	w.cancelMu.Unlock()
}

func (w *Worker) markJobDequeuedFromQueue() {
	if w == nil {
		return
	}
	w.cancelMu.Lock()
	if w.queuedJobs > 0 {
		w.queuedJobs--
	}
	w.currentJobDequeued = true
	w.cancelMu.Unlock()
}

// HasWork reports whether this worker has accepted work that must not be
// reclaimed, including jobs already dequeued but not yet marked active.
func (w *Worker) HasWork() bool {
	if w == nil {
		return false
	}
	w.cancelMu.Lock()
	busy := w.currentJobActive || w.currentJobDequeued || w.queuedJobs > 0
	w.cancelMu.Unlock()
	return busy
}

// IsActive reports whether this worker is currently executing a job.
func (w *Worker) IsActive() bool {
	w.cancelMu.Lock()
	defer w.cancelMu.Unlock()
	return w.currentJobActive
}

// InterruptCurrent first requests a normal ACP cancellation, then interrupts
// the agent process group if the same job is still active after grace.
func (w *Worker) InterruptCurrent(grace time.Duration) bool {
	w.cancelMu.Lock()
	fn := w.cancelFn
	jobID := w.currentJobID
	jobSeq := w.currentJobSeq
	w.cancelMu.Unlock()
	if fn == nil || jobSeq == 0 {
		return false
	}

	fn()
	w.agent.CancelPrompt()
	w.scheduleInterruptEscalation(jobSeq, grace, fmt.Sprintf("interrupt | job=%s", jobID))

	return true
}

func (w *Worker) scheduleInterruptEscalation(jobSeq uint64, grace time.Duration, reason string) bool {
	w.cancelMu.Lock()
	if w.cancelFn == nil || jobSeq == 0 || w.currentJobSeq != jobSeq || w.pendingInterruptSeq == jobSeq {
		w.cancelMu.Unlock()
		return false
	}
	w.pendingInterruptSeq = jobSeq
	w.cancelMu.Unlock()

	go func() {
		if grace > 0 {
			timer := time.NewTimer(grace)
			defer timer.Stop()
			<-timer.C
		}

		w.cancelMu.Lock()
		stillActive := w.cancelFn != nil && w.currentJobSeq == jobSeq
		if w.pendingInterruptSeq == jobSeq {
			w.pendingInterruptSeq = 0
		}
		w.cancelMu.Unlock()
		if !stillActive {
			return
		}
		log.Printf("[worker %s] %s: sending interrupt after %s", w.channelID, reason, grace)
		if err := w.agent.Interrupt(); err != nil {
			log.Printf("[worker %s] interrupt escalation failed | reason=%s err=%v", w.channelID, reason, err)
		}
		w.scheduleStopEscalation(jobSeq, w.stopGrace, reason)
	}()

	return true
}

func (w *Worker) scheduleStopEscalation(jobSeq uint64, grace time.Duration, reason string) {
	go func() {
		if grace > 0 {
			timer := time.NewTimer(grace)
			defer timer.Stop()
			<-timer.C
		}

		w.cancelMu.Lock()
		stillActive := w.cancelFn != nil && w.currentJobSeq == jobSeq
		w.cancelMu.Unlock()
		if !stillActive {
			return
		}
		log.Printf("[worker %s] %s: still active after interrupt, stopping agent after %s", w.channelID, reason, grace)
		w.agent.Abort()
	}()
}

// CurrentThreadID returns the thread ID of the currently running task.
func (w *Worker) CurrentThreadID() string {
	w.cancelMu.Lock()
	defer w.cancelMu.Unlock()
	return w.currentThreadID
}

func (w *Worker) signalIdle() {
	if w.isStopped() {
		return
	}
	if w.onIdle != nil && w.onIdle() {
		return
	}
	if w.isStopped() {
		return
	}
	select {
	case w.idleCh <- struct{}{}:
	default:
	}
}

func (w *Worker) waitIdle() bool {
	if w.isStopped() {
		return false
	}
	select {
	case <-w.idleCh:
		return !w.isStopped()
	case <-w.stopCh:
		return false
	}
}

func (w *Worker) run() {
	defer close(w.runDone)
	for {
		select {
		case <-w.stopCh:
			return
		case job := <-w.queue:
			w.markJobDequeuedFromQueue()
			if !w.waitIdle() || w.isStopped() {
				w.rejectJobForShutdown(job)
				return
			}
			w.execute(job)
		}
	}
}

func (w *Worker) startCurrentJob(job *Job) {
	w.cancelMu.Lock()
	w.currentJobID = job.MessageID
	w.currentJobSeq++
	w.currentJobActive = true
	w.currentDone = make(chan struct{})
	w.currentTerminal = nil
	w.cancelMu.Unlock()
}

func (w *Worker) setCurrentTerminal(fn func()) bool {
	w.cancelMu.Lock()
	if w.currentJobActive {
		w.currentTerminal = fn
	}
	stopping := w.stopping
	w.cancelMu.Unlock()
	return stopping
}

func (w *Worker) finishCurrentJob(job *Job) {
	w.finishCurrentJobState(job, true)
}

func (w *Worker) finishCurrentJobState(job *Job, clearRecovery bool) {
	clearBotToolsTargetState(w.botToolsTargetStatePath)
	if clearRecovery {
		w.clearJobRecovery(job)
	}
	w.cancelMu.Lock()
	done := w.currentDone
	w.cancelFn = nil
	w.currentThreadID = ""
	w.currentJobID = ""
	w.currentJobActive = false
	w.currentDone = nil
	w.currentTerminal = nil
	if w.pendingInterruptSeq == w.currentJobSeq {
		w.pendingInterruptSeq = 0
	}
	w.cancelMu.Unlock()
	if done != nil {
		close(done)
	}
	w.signalIdle()
}

func (w *Worker) markJobRecoveryActive(job *Job, threadID, progressMessageID string, startedAt time.Time) {
	if w == nil || w.recovery == nil || job == nil {
		return
	}
	if err := w.recovery.MarkActive(jobRecoveryID(job), threadID, progressMessageID, startedAt); err != nil {
		log.Printf("[recovery] mark active channel=%s message=%s: %v", job.ChannelID, job.MessageID, err)
	}
}

func (w *Worker) clearJobRecovery(job *Job) {
	if w == nil || w.recovery == nil || job == nil {
		return
	}
	if err := w.recovery.Delete(jobRecoveryID(job)); err != nil {
		log.Printf("[recovery] clear job channel=%s message=%s: %v", job.ChannelID, job.MessageID, err)
	}
}

func (w *Worker) rememberMentionRefs(refs, revoked []discordmention.Ref) []discordmention.Ref {
	if w == nil {
		return mergeMentionRefs(nil, refs, revoked)
	}
	w.mentionMu.Lock()
	merged := mergeMentionRefs(w.mentionRefs, refs, revoked)
	changed := !sameMentionRefs(w.mentionRefs, merged)
	w.mentionRefs = append([]discordmention.Ref(nil), merged...)
	out := append([]discordmention.Ref(nil), merged...)
	w.mentionMu.Unlock()
	if changed && w.onMentionRefs != nil {
		w.onMentionRefs(out)
	}
	return out
}

func mergeMentionRefs(existing, incoming, revoked []discordmention.Ref) []discordmention.Ref {
	var revokedKeys map[string]struct{}
	if len(revoked) > 0 {
		revokedKeys = make(map[string]struct{}, len(revoked))
		for _, ref := range revoked {
			if ref.Kind != "" && ref.ID != "" {
				revokedKeys[ref.Kind+":"+ref.ID] = struct{}{}
			}
		}
	}
	seen := make(map[string]struct{}, len(existing)+len(incoming))
	merged := make([]discordmention.Ref, 0, len(existing)+len(incoming))
	add := func(ref discordmention.Ref) {
		key := ref.Kind + ":" + ref.ID
		_, isRevoked := revokedKeys[key]
		if ref.Kind == "" || ref.ID == "" || isRevoked {
			return
		}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		merged = append(merged, ref)
	}
	for _, ref := range existing {
		add(ref)
	}
	for _, ref := range incoming {
		add(ref)
	}
	return merged
}

func (w *Worker) SetMentionRefs(refs []discordmention.Ref) {
	if w == nil {
		return
	}
	w.mentionMu.Lock()
	w.mentionRefs = append([]discordmention.Ref(nil), refs...)
	w.mentionMu.Unlock()
}

func (w *Worker) mentionRefsForDelivery(refs, revoked []discordmention.Ref) []discordmention.Ref {
	if w == nil {
		return mergeMentionRefs(nil, refs, revoked)
	}
	dynamic, err := readBotToolsTargetMentionRefs(w.botToolsTargetStatePath)
	if err != nil && !os.IsNotExist(err) {
		log.Printf("[mention] read dynamic refs channel=%s: %v", w.channelID, err)
	}
	persisted := w.rememberMentionRefs(refs, revoked)
	if len(dynamic) == 0 {
		return persisted
	}
	return mergeMentionRefs(persisted, dynamic, revoked)
}

func (job *Job) currentRevokedMentionRefs() []discordmention.Ref {
	if job == nil {
		return nil
	}
	if job.RefreshRevokedMentionRefs == nil {
		return job.RevokedMentionRefs
	}
	refreshed := job.RefreshRevokedMentionRefs()
	if len(job.RevokedMentionRefs) == 0 {
		return refreshed
	}
	combined := make([]discordmention.Ref, 0, len(job.RevokedMentionRefs)+len(refreshed))
	combined = append(combined, job.RevokedMentionRefs...)
	combined = append(combined, refreshed...)
	return combined
}

func sameMentionRefs(a, b []discordmention.Ref) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Kind != b[i].Kind || a[i].ID != b[i].ID || a[i].Placeholder != b[i].Placeholder || a[i].DisplayName != b[i].DisplayName {
			return false
		}
	}
	return true
}

func promptSummary(prompt string, maxLen int) string {
	prompt = promptVisibleBody(prompt)
	if len(prompt) > maxLen {
		return truncateUTF8(prompt, maxLen-3) + "..."
	}
	return prompt
}

func promptVisibleBody(prompt string) string {
	prompt = strings.TrimLeft(prompt, "\n")
	for strings.HasPrefix(prompt, "[") {
		idx := strings.Index(prompt, "\n\n")
		if idx < 0 {
			break
		}
		prompt = strings.TrimLeft(prompt[idx+2:], "\n")
	}
	if strings.HasPrefix(prompt, "- /") {
		if idx := strings.Index(prompt, "\n\n"); idx >= 0 {
			prompt = prompt[idx+2:]
		}
	}
	return strings.TrimSpace(prompt)
}

func (w *Worker) rejectForUsageLimit(job *Job) bool {
	if w == nil || job == nil || w.usage == nil || !w.usageLimits.Enabled() {
		return false
	}
	if discordUserIDSetContains(w.gmUserIDs, job.UserID) {
		return false
	}
	decision, err := w.usage.LimitDecision(job.GuildID, job.UserID, w.usageLimits, time.Now())
	if err != nil {
		log.Printf("[usage-limit] decision failed channel=%s user=%s: %v", job.ChannelID, job.UserID, err)
		return false
	}
	if decision.Allowed {
		return false
	}
	content := formatUsageLimitExceeded(decision)
	w.auditJobEvent("agent_job_rejected", job, "", "policy_denied", map[string]any{
		"reason":    "usage_limit",
		"window":    decision.Window,
		"used_usd":  decision.UsedUSD,
		"limit_usd": decision.LimitUSD,
	})
	if job.A2AResult != nil {
		job.emitA2AResult(a2a.TaskExecutionResult{
			State:   a2a.TaskStateRejected,
			Content: content,
			Error:   a2a.TaskError{Code: a2a.ErrorPolicyDenied, Message: content},
		})
		return true
	}
	sendErr := job.sendInlineFinalReply(job.Session, content)
	if sendErr != nil {
		log.Printf("[usage-limit] reply failed channel=%s user=%s: %v", job.ChannelID, job.UserID, sendErr)
	}
	if job.Session != nil && strings.TrimSpace(job.MessageID) != "" {
		reactions := newJobReactionState(job.Session, job.ChannelID, job.MessageID, job.QueuedReactionAdded, !job.RemoteA2A)
		if sendErr != nil {
			markDeliveryFailureReactions(reactions, sendErr)
		} else {
			reactions.Final("❌")
		}
	}
	return true
}

func formatUsageLimitExceeded(decision UsageLimitDecision) string {
	window := L.Get("usage.limit.window." + decision.Window)
	if strings.TrimSpace(window) == "" {
		window = decision.Window
	}
	reset := decision.ResetsAt.Format("2006-01-02 15:04 MST")
	return fmt.Sprintf(L.Get("usage.limit.exceeded"), window, decision.UsedUSD, decision.LimitUSD, reset)
}

func (w *Worker) execute(job *Job) {
	defer w.markJobDequeued(false)
	if job != nil {
		job.MentionRefs = w.rememberMentionRefs(job.MentionRefs, job.currentRevokedMentionRefs())
	}
	if w.rejectForUsageLimit(job) {
		w.clearJobRecovery(job)
		w.signalIdle()
		return
	}
	if job.DeliveryMode == DeliveryInline {
		w.executeInline(job)
		return
	}
	ds := job.Session
	startTime := time.Now()
	w.auditJobEvent("agent_job_started", job, "", "", nil)

	// Signal activity at task start
	if w.onActivity != nil {
		w.onActivity()
	}

	log.Printf("[worker %s] job start | user=%s(%s) msg=%s prompt=%q",
		w.channelID, job.Username, job.UserID, job.MessageID, promptSummary(job.Prompt, 80))

	w.startCurrentJob(job)
	var finishOnce sync.Once
	var terminalMu sync.Mutex
	terminalStarted := false
	beginFinish := func() bool {
		terminalMu.Lock()
		defer terminalMu.Unlock()
		if terminalStarted {
			return false
		}
		terminalStarted = true
		return true
	}
	isFinishing := func() bool {
		terminalMu.Lock()
		defer terminalMu.Unlock()
		return terminalStarted
	}
	preserveRecovery := false
	finishJob := func() {
		finishOnce.Do(func() {
			w.finishCurrentJobState(job, !preserveRecovery)
		})
	}

	if w.logger != nil {
		w.logger.Log(w.channelID, ChatEntry{
			Role:        "user",
			UserID:      job.UserID,
			Username:    job.Username,
			MessageID:   job.MessageID,
			Content:     job.Prompt,
			Attachments: job.Attachments,
		})
	}

	reactions := newJobReactionState(ds, job.ChannelID, job.MessageID, job.QueuedReactionAdded, !job.RemoteA2A)
	reactions.Set("🔄")

	// Determine thread ID: reuse existing or create new
	var threadID string
	if job.ThreadID != "" {
		// Thread follow-up: post directly to existing thread
		threadID = job.ThreadID
	} else {
		threadName := promptVisibleBody(job.Prompt)
		threadName = reMention.ReplaceAllString(threadName, "")
		threadName = strings.TrimSpace(threadName)
		if len(threadName) > 95 {
			threadName = truncateUTF8(threadName, 92) + "..."
		}
		if threadName == "" {
			threadName = L.Get("worker.thread_default")
		}

		thread, err := w.threadForMessage(ds, job, threadName)
		if err != nil {
			w.auditJobEvent("agent_thread_create_failed", job, "", "error", map[string]any{"error": err.Error()})
			if job.A2AResult != nil {
				job.emitA2AResult(a2a.TaskExecutionResult{
					State:   a2a.TaskStateFailed,
					Content: "❌ " + err.Error(),
					Error:   a2a.TaskError{Code: a2a.ErrorInternal, Message: err.Error()},
				})
				finishJob()
				return
			}
			log.Printf("[worker %s] get/create thread: %v, falling back to sync", w.channelID, err)
			w.executeFallback(job, reactions)
			return
		}
		threadID = thread.ID
		if w.onThreadCreated != nil {
			w.onThreadCreated(threadID, job.ThreadMentionOnly, job.ThreadListenReason)
		}
	}

	w.cancelMu.Lock()
	w.currentThreadID = threadID
	w.cancelMu.Unlock()
	if job.OnThreadReady != nil {
		job.OnThreadReady(threadID)
	}
	canManageChannel, canManageGuild := botToolsRequesterPermissions(job.Session, job.UserID, threadID, w.channelID, w.gmUserIDs)
	visibleScheduleTargets := botToolsVisibleScheduleTargets(job.Session, job.UserID, job.ChannelID, threadID, w.botToolsTargetStatePath)
	if err := writeBotToolsTargetStateWithRequesterSource(w.botToolsTargetStatePath, threadID, job.DisableBotEgress, job.MentionRefs, job.RemoteA2A, job.AllowRemoteMemoryWrite, job.UserID, job.Username, job.A2ADelegationDepth, canManageChannel, canManageGuild, job.botToolsRequestSource(), job.GuildID, visibleScheduleTargets); err != nil {
		log.Printf("[worker %s] write bot-tools target state: %v", w.channelID, err)
	}

	// Post initial status in thread
	if job.Transcript != "" {
		_, _ = SendLongThread(ds, threadID, L.Get("stt.prefix")+job.Transcript)
	}
	progress := newThreadProgressReporter(w.currentOutputMode(), ds, threadID, job.DisplayCWD)
	w.markJobRecoveryActive(job, threadID, "", startTime)
	progressMessageID := progress.Start()
	w.markJobRecoveryActive(job, threadID, progressMessageID, startTime)

	// A non-positive timeout keeps the request running until completion or explicit cancellation.
	ctx, cancel := agentRequestContext(w.askTimeoutSec)
	progress.refreshUntil(ctx, foldedProgressRefreshInterval)
	w.cancelMu.Lock()
	w.cancelFn = cancel
	currentJobSeq := w.currentJobSeq
	w.cancelMu.Unlock()

	shutdownTerminal := func() {
		if !beginFinish() {
			return
		}
		cancel()
		w.agent.CancelPrompt()
		reason := L.Get("worker.shutdown_interrupted")
		content := mentionRequesterInFinalResponse("⚠️ "+reason, job)
		progressUpdated := progress.CompleteInterrupted(reason)
		preserveRecovery = progressMessageID != "" && !progressUpdated
		sentCount, sendErr := SendLongThreadWithMentions(ds, threadID, content, job.MentionRefs)
		if sendErr != nil || sentCount == 0 {
			if sendErr == nil {
				sendErr = fmt.Errorf("no Discord messages delivered")
			}
			markDeliveryFailureReactions(reactions, sendErr)
			log.Printf("[worker %s] shutdown reply failed | msg=%s thread=%s err=%v", w.channelID, job.MessageID, threadID, sendErr)
		} else {
			reactions.Final("⚠️")
			w.auditResponseEvent(job, threadID, "error", content)
		}
		w.auditJobEvent("agent_job_failed", job, threadID, "error", map[string]any{
			"reason":           "service_shutdown",
			"previous_state":   jobRecoveryActive,
			"progress_updated": progressUpdated,
			"elapsed_ms":       time.Since(startTime).Milliseconds(),
		})
		w.recordUsage(job, threadID, "error", startTime)
		job.emitA2AResult(a2a.TaskExecutionResult{
			State:   a2a.TaskStateCanceled,
			Content: content,
			Error:   a2a.TaskError{Code: a2a.ErrorCode("service_shutdown"), Message: reason},
			Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
		})
		finishJob()
	}
	if w.setCurrentTerminal(shutdownTerminal) {
		shutdownTerminal()
		return
	}

	// Async callbacks — all post to thread
	lastPlanMessage := ""
	delegateGuard := a2aDelegateFinalGuard{}
	callbacks := acp.AsyncCallbacks{
		OnChunk: func(chunk string) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
		},
		OnToolCall: func(evt acp.ToolCallEvent) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			title := toolDisplayTitle(evt)
			icon := ToolKindIcon(evt.Kind)
			switch w.currentOutputMode() {
			case OutputModeFolded:
				progress.ToolCall(evt)
			case OutputModeCompact:
				// Compact: icon + title only
				SendProcessMessage(ds, threadID, CompactToolStartMessage(icon, evt, job.DisplayCWD))
			default:
				// Full: icon + title + affected files
				msg := icon + " " + EscapeDiscordMarkdown(title)
				if len(evt.Locations) > 0 {
					msg += "\n📁 " + FormatToolLocations(evt.Locations, true, job.DisplayCWD)
				}
				SendProcessMessage(ds, threadID, msg)
			}
			reactions.Set("⚙️")
			w.auditJobEvent("agent_tool_call", job, threadID, "", map[string]any{
				"kind":          evt.Kind,
				"title":         evt.Title,
				"display_title": title,
				"tool_call_id":  evt.ToolCallID,
			})
		},
		OnToolResult: func(evt acp.ToolCallEvent) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			delegateGuard.observeToolResult(evt)
			reactions.Set("🔄")
			title := toolDisplayTitle(evt)
			w.auditJobEvent("agent_tool_result", job, threadID, evt.Status, map[string]any{
				"kind":          evt.Kind,
				"title":         evt.Title,
				"display_title": title,
				"tool_call_id":  evt.ToolCallID,
			})
			switch w.currentOutputMode() {
			case OutputModeFolded:
				progress.ToolResult(evt)
				return
			case OutputModeCompact:
				// Compact: only show one-line failure
				if evt.Status == "failed" {
					SendProcessMessage(ds, threadID, FormatToolFailureMessage(title, evt.RawOutput, 500))
				}
				return
			}
			// Full: send tool output to thread if meaningful
			if evt.RawOutput != "" && evt.Status == "completed" {
				SendProcessMessage(ds, threadID, FormatToolOutputBlock(evt.RawOutput, 1900))
			} else if evt.Status == "failed" {
				SendProcessMessage(ds, threadID, FormatToolFailureMessage(title, evt.RawOutput, 500))
			}
		},
		OnThought: func(chunk acp.ThoughtChunk) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			if w.currentOutputMode() == OutputModeFolded {
				progress.Thought(chunk)
				return
			}
			if w.compactOutput() {
				return // Compact: skip thoughts
			}
			text := chunk.Text
			if len(text) > 1900 {
				text = truncateUTF8(text, 1900) + "…"
			}
			SendProcessMessage(ds, threadID, "💭 "+EscapeDiscordMarkdown(text))
		},
		OnSubagentUpdate: func(state acp.SubagentState) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			if w.currentOutputMode() == OutputModeFolded {
				progress.Subagent(state)
				return
			}
			if w.compactOutput() {
				return // Compact: skip subagent progress
			}
			if msg := FormatSubagentProgress(state); msg != "" {
				SendProcessMessage(ds, threadID, msg)
			}
		},
		OnPlan: func(state acp.PlanState) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			if w.currentOutputMode() == OutputModeFolded {
				progress.Plan(state)
				return
			}
			if w.compactOutput() {
				return // Compact: skip plan updates
			}
			if msg := FormatPlanUpdate(state); msg != "" {
				if msg == lastPlanMessage {
					return
				}
				lastPlanMessage = msg
				SendProcessMessage(ds, threadID, msg)
			}
		},
		OnComplete: func(response string, askErr error) {
			if w.onActivity != nil {
				w.onActivity()
			}
			// Capture ctx state BEFORE cancel() — cancel() sets ctx.Err() to Canceled
			ctxErr := ctx.Err()
			cancel() // release timeout context
			if !beginFinish() {
				return
			}

			job.MentionRefs = w.mentionRefsForDelivery(job.MentionRefs, job.currentRevokedMentionRefs())

			if askErr != nil {
				failure := w.classifyJobFailure(ctxErr, askErr)
				errMsg := failure.message
				if failure.reason == "agent_error" {
					if stderr := secrets.RedactEnv(w.agent.RecentStderr()); stderr != "" {
						errMsg += "\n```\n" + stderr + "\n```"
					}
				}
				log.Printf("[worker %s] job error | user=%s msg=%s elapsed=%s ctxErr=%v err=%v",
					w.channelID, job.Username, job.MessageID, time.Since(startTime).Round(time.Millisecond), ctxErr, askErr)
				errorContent := mentionRequesterInFinalResponse("❌ "+errMsg, job)
				delivered := w.drainBeforeFinal(threadID)
				if suppressGenericKiroErrorAfterEgress(askErr, ctxErr, delivered) {
					log.Printf("[worker %s] suppressing generic Kiro error after safe egress delivery | user=%s msg=%s delivered=%d",
						w.channelID, job.Username, job.MessageID, delivered)
					reactions.Final("✅")
					w.auditJobEvent("agent_job_completed", job, threadID, "success", map[string]any{
						"elapsed_ms":              time.Since(startTime).Milliseconds(),
						"safe_egress_deliveries":  delivered,
						"suppressed_agent_error":  secrets.RedactEnv(askErr.Error()),
						"suppressed_error_reason": "safe_egress_delivered",
					})
					progress.CompleteSuccess()
					w.recordUsage(job, threadID, "success", startTime)
					finishJob()
					return
				}
				errorWithMetrics := AppendMetricsFooter(prefixA2ADelegatedFrom(errorContent, job.A2AOriginLabel), MetricsWithElapsed(w.agent.TurnMetrics(), startTime))
				if _, sendErr := SendLongThreadWithMentions(ds, threadID, errorWithMetrics, job.MentionRefs); sendErr != nil {
					log.Printf("[worker %s] thread error reply failed | user=%s msg=%s thread=%s err=%v",
						w.channelID, job.Username, job.MessageID, threadID, sendErr)
					markDeliveryFailureReactions(reactions, sendErr)
				}
				if job.FinalReply != nil {
					job.FinalReply(errorWithMetrics)
				}
				job.emitA2AResult(a2a.TaskExecutionResult{
					State:   a2aStateForInlineError(ctxErr),
					Content: errorContent,
					Error:   a2aErrorForInline(ctxErr, errMsg),
					Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
				})
				reactions.Final(failure.emoji)
				if w.logger != nil {
					w.logger.Log(w.channelID, ChatEntry{Role: "assistant", Content: errorContent, Model: w.currentModel()})
				}
				w.auditJobEvent("agent_job_failed", job, threadID, "error", map[string]any{
					"error":      errMsg,
					"reason":     failure.reason,
					"cause":      failure.cause,
					"ctx_error":  fmt.Sprint(ctxErr),
					"elapsed_ms": time.Since(startTime).Milliseconds(),
				})
				w.auditResponseEvent(job, threadID, "error", errorContent)
				w.recordUsage(job, threadID, "error", startTime)
				progress.CompleteFailure(errMsg)
				finishJob()
				return
			}

			if response == "" {
				response = L.Get("worker.empty_response")
			}
			response = delegateGuard.finalResponse(response)
			response = mentionRequesterInFinalResponse(response, job)
			// Drain pending tool-egress messages before final text.
			w.drainBeforeFinal(threadID)
			stopReason := w.agent.StopReason()
			response = AppendStopReasonNotice(response, stopReason)
			responseWithMetrics := AppendMetricsFooter(prefixA2ADelegatedFrom(response, job.A2AOriginLabel), MetricsWithElapsed(w.agent.TurnMetrics(), startTime))
			if sentCount, sendErr := sendLongThreadWithMentionsTracked(ds, threadID, responseWithMetrics, job.MentionRefs, w.onResponseSent); sendErr != nil || sentCount == 0 {
				if sendErr == nil {
					sendErr = fmt.Errorf("no Discord messages delivered")
				}
				reaction := markDeliveryFailureReactions(reactions, sendErr)
				log.Printf("[worker %s] thread final reply failed | user=%s msg=%s thread=%s reaction=%s err=%v",
					w.channelID, job.Username, job.MessageID, threadID, reaction, sendErr)
				w.auditJobEvent("agent_job_failed", job, threadID, "error", map[string]any{
					"delivery_error":    sendErr.Error(),
					"delivery_reaction": reaction,
					"elapsed_ms":        time.Since(startTime).Milliseconds(),
					"response_len":      len(response),
				})
				w.auditResponseEvent(job, threadID, "error", response)
				w.recordUsage(job, threadID, "error", startTime)
				job.emitA2AResult(a2a.TaskExecutionResult{
					State:   a2a.TaskStateFailed,
					Content: response,
					Error:   a2a.TaskError{Code: a2a.ErrorInternal, Message: sendErr.Error()},
					Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
				})
				progress.CompleteFailure(sendErr.Error())
				finishJob()
				return
			}
			progress.CompleteSuccess()
			reactions.Final("✅")
			if job.FinalReply != nil {
				job.FinalReply(responseWithMetrics)
			}
			w.auditResponseEvent(job, threadID, "success", response)

			log.Printf("[worker %s] job done | user=%s msg=%s elapsed=%s len=%d",
				w.channelID, job.Username, job.MessageID, time.Since(startTime).Round(time.Millisecond), len(response))

			if w.logger != nil {
				w.logger.Log(w.channelID, ChatEntry{Role: "assistant", Content: response, Model: w.currentModel()})
			}

			w.recordUsage(job, threadID, "success", startTime)
			job.emitA2AResult(a2a.TaskExecutionResult{
				State:   a2aStateForStopReason(stopReason),
				Content: response,
				Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
			})
			completedMeta := map[string]any{
				"elapsed_ms":   time.Since(startTime).Milliseconds(),
				"response_len": len(response),
			}
			if stopReason != "" {
				completedMeta["stop_reason"] = stopReason
			}
			w.auditJobEvent("agent_job_completed", job, threadID, "success", completedMeta)

			// Warn if context usage is high
			if usage := w.agent.ContextUsage(); usage >= 90 {
				SendProcessMessage(ds, threadID, "⚠️ "+L.Getf("context.usage_warning", usage))
			}

			finishJob()
		},
	}

	// Watch for timeout — send cancel to agent, escalate to interrupt if ineffective
	go func() {
		<-ctx.Done()
		if ctx.Err() != context.DeadlineExceeded {
			return
		}
		log.Printf("[worker %s] timeout %ds, sending cancel", w.channelID, w.askTimeoutSec)
		w.agent.CancelPrompt()
		w.scheduleInterruptEscalation(currentJobSeq, w.escalationGrace, "timeout cancel ineffective")
	}()

	if _, err := w.autoCompactIfNeeded(ctx, job, threadID, func(msg string) {
		SendProcessMessage(ds, threadID, msg)
	}); err != nil {
		if !beginFinish() {
			return
		}
		cancel()
		w.failThreadJobBeforePrompt(ds, job, threadID, err, startTime, reactions)
		finishJob()
		return
	}
	if ctx.Err() != nil {
		callbacks.OnComplete("", ctx.Err())
		return
	}

	// Inject thread ID into prompt so agent can post directly to thread via MCP
	prompt := strings.Replace(job.Prompt, "channel_id="+job.ChannelID, "channel_id="+job.ChannelID+" thread_id="+threadID, 1)

	// Prepend conversation history to first prompt (avoids wasting a separate Ask round)
	if w.historyPrefix != "" {
		prompt = w.historyPrefix + prompt
		w.historyPrefix = ""
	}

	// Inject effective skill hints as data-only candidates before memory rules.
	if w.skillPrefix != nil {
		if sp := w.skillPrefix(threadID); sp != "" {
			prompt = sp + prompt
		}
	}
	// Inject memory rules (after thread title extraction, before sending to agent)
	if w.memoryPrefix != nil {
		if mp := w.memoryPrefix(); mp != "" {
			prompt = mp + prompt
		}
	}

	// Build multi-content prompt: split image attachments into image blocks
	promptContent := buildPromptContent(prompt, job.Attachments, w.agent.SupportsImagePrompt())
	w.agent.AskAsyncMulti(promptContent, callbacks)
	// Returns immediately — callbacks handle the rest
}

func (w *Worker) autoCompactAbortContent() string {
	return "❌ " + L.Get("context.auto_compact_aborted")
}

func (w *Worker) failThreadJobBeforePrompt(ds *discordgo.Session, job *Job, threadID string, err error, startTime time.Time, reactions *jobReactionState) {
	errorContent := w.autoCompactAbortContent()
	if _, sendErr := SendLongThreadWithMentions(ds, threadID, AppendMetricsFooter(prefixA2ADelegatedFrom(errorContent, job.A2AOriginLabel), MetricsWithElapsed(w.agent.TurnMetrics(), startTime)), job.MentionRefs); sendErr != nil {
		log.Printf("[worker %s] auto compact abort reply failed | user=%s msg=%s thread=%s err=%v",
			w.channelID, job.Username, job.MessageID, threadID, sendErr)
		markDeliveryFailureReactions(reactions, sendErr)
	}
	reactions.Final("⚠️")
	w.auditJobEvent("agent_job_failed", job, threadID, "error", map[string]any{
		"error":              L.Get("context.auto_compact_aborted"),
		"auto_compact_error": fmt.Sprint(err),
		"elapsed_ms":         time.Since(startTime).Milliseconds(),
	})
	w.auditResponseEvent(job, threadID, "error", errorContent)
	w.recordUsage(job, threadID, "error", startTime)
	job.emitA2AResult(a2a.TaskExecutionResult{
		State:   a2a.TaskStateFailed,
		Content: errorContent,
		Error:   a2a.TaskError{Code: a2a.ErrorInternal, Message: L.Get("context.auto_compact_aborted")},
		Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
	})
}

func (w *Worker) failInlineJobBeforePrompt(ds *discordgo.Session, job *Job, err error, startTime time.Time, reactions *jobReactionState) {
	errorContent := w.autoCompactAbortContent()
	job.emitA2AResult(a2a.TaskExecutionResult{
		State:   a2a.TaskStateFailed,
		Content: errorContent,
		Error:   a2a.TaskError{Code: a2a.ErrorInternal, Message: L.Get("context.auto_compact_aborted")},
		Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
	})
	if sendErr := job.sendInlineFinalReply(ds, AppendMetricsFooter(errorContent, MetricsWithElapsed(w.agent.TurnMetrics(), startTime))); sendErr != nil {
		log.Printf("[worker %s] inline auto compact abort reply failed | user=%s msg=%s err=%v",
			w.channelID, job.Username, job.MessageID, sendErr)
		markDeliveryFailureReactions(reactions, sendErr)
	}
	w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
		"delivery_mode":      DeliveryInline.String(),
		"error":              L.Get("context.auto_compact_aborted"),
		"auto_compact_error": fmt.Sprint(err),
		"elapsed_ms":         time.Since(startTime).Milliseconds(),
	})
	if !job.suppressInlineDiscordFinal() {
		w.auditResponseEvent(job, "", "error", errorContent)
	}
	w.recordUsage(job, "", "error", startTime)
}

var inlineWorkReactions = [...]string{"🔄", "💭", "✨", "🔁"}
var inlineToolReactions = [...]string{"🛠️", "⚙️", "🔧", "⚙️"}

type inlineReactionPulse struct {
	reactions *jobReactionState
	done      chan struct{}
	wg        sync.WaitGroup
	mu        sync.Mutex
	mode      string
	stopped   bool
}

func newInlineReactionPulse(reactions *jobReactionState) *inlineReactionPulse {
	return &inlineReactionPulse{reactions: reactions, done: make(chan struct{}), mode: "work"}
}

func (p *inlineReactionPulse) Start() {
	if p == nil || p.reactions == nil || !p.reactions.enabled {
		return
	}
	p.set("🔄")
	ticker := time.NewTicker(12 * time.Second)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer ticker.Stop()
		i := 0
		for {
			select {
			case <-p.done:
				return
			case <-ticker.C:
				p.mu.Lock()
				mode := p.mode
				p.mu.Unlock()
				seq := inlineWorkReactions[:]
				if mode == "tool" {
					seq = inlineToolReactions[:]
				}
				p.set(seq[i%len(seq)])
				i++
			}
		}
	}()
}

func (p *inlineReactionPulse) Tool() {
	p.mu.Lock()
	p.mode = "tool"
	p.mu.Unlock()
	p.set("🛠️")
}

func (p *inlineReactionPulse) Work() {
	p.mu.Lock()
	p.mode = "work"
	p.mu.Unlock()
	p.set("🔄")
}

func (p *inlineReactionPulse) Finish(final string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.stopped = true
	p.mu.Unlock()
	close(p.done)
	p.wg.Wait()
	p.reactions.Final(final)
}

func (p *inlineReactionPulse) AddHint(emoji string) {
	if p == nil {
		return
	}
	p.reactions.AddHint(emoji)
}

func (p *inlineReactionPulse) set(next string) {
	if p == nil || p.reactions == nil || next == "" {
		return
	}
	p.mu.Lock()
	stopped := p.stopped
	p.mu.Unlock()
	if stopped {
		return
	}
	p.reactions.Set(next)
}

func (job *Job) inlineBotToolsTargetID() string {
	if job == nil {
		return ""
	}
	if targetID := strings.TrimSpace(job.BotToolsTargetID); targetID != "" {
		return targetID
	}
	return job.ChannelID
}

func (job *Job) suppressInlineDiscordFinal() bool {
	return job != nil && job.A2AResult != nil
}

func (job *Job) sendInlineFinalReply(ds *discordgo.Session, content string) error {
	return job.sendInlineFinalReplyTracked(ds, content, nil)
}

func (job *Job) sendInlineFinalReplyTracked(ds *discordgo.Session, content string, onSent func(targetID, messageID string)) error {
	if job == nil || job.suppressInlineDiscordFinal() {
		return nil
	}
	content = mentionRequesterInFinalResponse(content, job)
	if job.FinalReply != nil {
		job.FinalReply(content)
		return nil
	}
	if job.DisableBotEgress {
		return nil
	}
	return sendLongReplyWithMentionsTracked(ds, job.ChannelID, job.MessageID, content, job.MentionRefs, onSent)
}

func mentionRequesterInFinalResponse(content string, job *Job) string {
	if job == nil || strings.TrimSpace(content) == "" {
		return content
	}
	ref, ok := requesterMentionRef(job)
	if !ok || strings.Contains(content, ref.Placeholder) {
		return content
	}
	prefix := leadingWhitespace(content)
	body := strings.TrimLeftFunc(content, unicode.IsSpace)
	body = stripLeadingRequesterDisplayName(body, ref.DisplayName)
	if body == "" {
		return prefix + ref.Placeholder
	}
	return prefix + ref.Placeholder + " " + body
}

func requesterMentionRef(job *Job) (discordmention.Ref, bool) {
	if job == nil {
		return discordmention.Ref{}, false
	}
	userID := strings.TrimSpace(job.UserID)
	if !discordUserIDRe.MatchString(userID) {
		return discordmention.Ref{}, false
	}
	for _, ref := range job.MentionRefs {
		if ref.Kind == "user" && strings.TrimSpace(ref.ID) == userID && strings.TrimSpace(ref.Placeholder) != "" {
			return ref, true
		}
	}
	return discordmention.Ref{}, false
}

func leadingWhitespace(s string) string {
	i := 0
	for i < len(s) {
		r, size := rune(s[i]), 1
		if r >= utf8.RuneSelf {
			r, size = utf8.DecodeRuneInString(s[i:])
		}
		if !unicode.IsSpace(r) {
			break
		}
		i += size
	}
	return s[:i]
}

func stripLeadingRequesterDisplayName(body, displayName string) string {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		return body
	}
	for _, candidate := range []string{"@" + displayName, displayName} {
		if !strings.HasPrefix(body, candidate) {
			continue
		}
		rest := body[len(candidate):]
		if rest == "" {
			return ""
		}
		first, _ := utf8.DecodeRuneInString(rest)
		if unicode.IsSpace(first) || strings.ContainsRune(":：,，、-—–", first) {
			return strings.TrimLeftFunc(rest, func(r rune) bool {
				return unicode.IsSpace(r) || strings.ContainsRune(":：,，、-—–", r)
			})
		}
	}
	return body
}

func prefixA2ADelegatedFrom(content, label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return content
	}
	content = strings.TrimSpace(content)
	return "委託自：" + EscapeDiscordMarkdown(label) + "\n\n" + content
}

func (job *Job) emitA2AResult(result a2a.TaskExecutionResult) {
	if job == nil || job.A2AResult == nil {
		return
	}
	if result.TaskID == "" {
		result.TaskID = job.A2ATaskID
	}
	if result.Revision == 0 {
		result.Revision = job.A2ARevision
	}
	job.A2AResult <- result
}

func a2aMetrics(metrics acp.TurnMetrics, started time.Time) map[string]float64 {
	metrics = MetricsWithElapsed(metrics, started)
	out := map[string]float64{
		"elapsed_ms":     float64(time.Since(started).Milliseconds()),
		"context_usage":  metrics.ContextUsage,
		"turn_duration":  float64(metrics.TurnDurationMs),
		"metering_items": float64(len(metrics.MeteringUsage)),
	}
	if credits := CreditsFromMetrics(metrics); credits > 0 {
		out["credits"] = credits
	}
	if item := firstNonZeroMeteringItem(metrics.MeteringUsage); item.Value > 0 && strings.EqualFold(strings.TrimSpace(item.Unit), "USD") {
		out["usd"] = item.Value
	}
	return out
}

func a2aStateForStopReason(stopReason string) a2a.TaskState {
	switch strings.ToLower(strings.TrimSpace(stopReason)) {
	case "input_required", "input-required", string(a2a.TaskStateInputRequired):
		return a2a.TaskStateInputRequired
	case "auth_required", "auth-required", string(a2a.TaskStateAuthRequired):
		return a2a.TaskStateAuthRequired
	default:
		return a2a.TaskStateCompleted
	}
}

type workerFailure struct {
	message string
	reason  string
	emoji   string
	cause   string
}

func (w *Worker) classifyJobFailure(ctxErr, cause error) workerFailure {
	causeText := ""
	if cause != nil {
		causeText = secrets.RedactEnv(cause.Error())
	}
	switch {
	case errors.Is(ctxErr, context.DeadlineExceeded):
		return workerFailure{
			message: L.Getf("worker.timeout", w.askTimeoutSec),
			reason:  "timeout",
			emoji:   "⚠️",
			cause:   causeText,
		}
	case errors.Is(ctxErr, context.Canceled):
		return workerFailure{
			message: L.Get("worker.canceled"),
			reason:  "canceled",
			emoji:   "⚠️",
			cause:   causeText,
		}
	case errors.Is(cause, acp.ErrAgentProcessExited):
		return workerFailure{
			message: L.Get("worker.agent_exited"),
			reason:  "agent_process_exited",
			emoji:   "⚠️",
			cause:   causeText,
		}
	case errors.Is(cause, acp.ErrTransportClosed) || errors.Is(cause, os.ErrClosed):
		return workerFailure{
			message: L.Get("worker.communication_interrupted"),
			reason:  "agent_communication_interrupted",
			emoji:   "⚠️",
			cause:   causeText,
		}
	default:
		if causeText == "" {
			causeText = L.Get("worker.communication_interrupted")
		}
		return workerFailure{
			message: causeText,
			reason:  "agent_error",
			emoji:   "❌",
			cause:   causeText,
		}
	}
}

func a2aErrorForInline(ctxErr error, message string) a2a.TaskError {
	code := a2a.ErrorInternal
	switch {
	case errors.Is(ctxErr, context.DeadlineExceeded):
		code = a2a.ErrorTimeout
	case errors.Is(ctxErr, context.Canceled):
		code = a2a.ErrorCode("canceled")
	}
	return a2a.TaskError{Code: code, Message: message}
}

func a2aStateForInlineError(ctxErr error) a2a.TaskState {
	if errors.Is(ctxErr, context.Canceled) {
		return a2a.TaskStateCanceled
	}
	return a2a.TaskStateFailed
}

func (w *Worker) executeInline(job *Job) {
	ds := job.Session
	startTime := time.Now()
	w.auditJobEvent("agent_job_started", job, "", "", map[string]any{"delivery_mode": DeliveryInline.String()})
	if w.onActivity != nil {
		w.onActivity()
	}

	log.Printf("[worker %s] inline job start | user=%s(%s) msg=%s prompt=%q",
		w.channelID, job.Username, job.UserID, job.MessageID, promptSummary(job.Prompt, 80))

	w.startCurrentJob(job)

	reactions := newJobReactionState(ds, job.ChannelID, job.MessageID, job.QueuedReactionAdded, !job.RemoteA2A)
	pulse := newInlineReactionPulse(reactions)
	pulse.Start()

	var finishMu sync.Mutex
	finished := false
	beginFinish := func() bool {
		finishMu.Lock()
		defer finishMu.Unlock()
		if finished {
			return false
		}
		finished = true
		return true
	}
	isFinishing := func() bool {
		finishMu.Lock()
		defer finishMu.Unlock()
		return finished
	}
	preserveRecovery := false
	finishJob := func(finalEmoji string) {
		pulse.Finish(finalEmoji)
		w.finishCurrentJobState(job, !preserveRecovery)
	}

	if w.logger != nil {
		w.logger.Log(w.channelID, ChatEntry{
			Role:        "user",
			UserID:      job.UserID,
			Username:    job.Username,
			MessageID:   job.MessageID,
			Content:     job.Prompt,
			Attachments: job.Attachments,
		})
	}
	targetID := job.inlineBotToolsTargetID()
	canManageChannel, canManageGuild := botToolsRequesterPermissions(job.Session, job.UserID, targetID, job.ChannelID, w.gmUserIDs)
	visibleScheduleTargets := botToolsVisibleScheduleTargets(job.Session, job.UserID, job.ChannelID, targetID, w.botToolsTargetStatePath)
	if err := writeBotToolsTargetStateWithRequesterSource(w.botToolsTargetStatePath, targetID, job.DisableBotEgress, job.MentionRefs, job.RemoteA2A, job.AllowRemoteMemoryWrite, job.UserID, job.Username, job.A2ADelegationDepth, canManageChannel, canManageGuild, job.botToolsRequestSource(), job.GuildID, visibleScheduleTargets); err != nil {
		log.Printf("[worker %s] write inline bot-tools target state: %v", w.channelID, err)
	}

	w.markJobRecoveryActive(job, job.ThreadID, "", startTime)
	ctx, cancel := agentRequestContext(w.askTimeoutSec)
	w.cancelMu.Lock()
	w.cancelFn = cancel
	currentJobSeq := w.currentJobSeq
	w.cancelMu.Unlock()

	shutdownTerminal := func() {
		if !beginFinish() {
			return
		}
		cancel()
		w.agent.CancelPrompt()
		reason := L.Get("worker.shutdown_interrupted")
		content := mentionRequesterInFinalResponse("⚠️ "+reason, job)
		sendErr := job.sendInlineFinalReply(ds, content)
		finalEmoji := "⚠️"
		if sendErr != nil {
			log.Printf("[worker %s] inline shutdown reply failed | msg=%s err=%v", w.channelID, job.MessageID, sendErr)
			markDeliveryFailureReactions(reactions, sendErr)
			finalEmoji = "❌"
			preserveRecovery = true
		} else if !job.suppressInlineDiscordFinal() {
			w.auditResponseEvent(job, job.ThreadID, "error", content)
		}
		w.auditJobEvent("agent_job_failed", job, job.ThreadID, "error", map[string]any{
			"delivery_mode":  DeliveryInline.String(),
			"reason":         "service_shutdown",
			"previous_state": jobRecoveryActive,
			"elapsed_ms":     time.Since(startTime).Milliseconds(),
		})
		w.recordUsage(job, job.ThreadID, "error", startTime)
		job.emitA2AResult(a2a.TaskExecutionResult{
			State:   a2a.TaskStateCanceled,
			Content: content,
			Error:   a2a.TaskError{Code: a2a.ErrorCode("service_shutdown"), Message: reason},
			Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
		})
		finishJob(finalEmoji)
	}
	if w.setCurrentTerminal(shutdownTerminal) {
		shutdownTerminal()
		return
	}

	delegateGuard := a2aDelegateFinalGuard{}
	callbacks := acp.AsyncCallbacks{
		OnChunk: func(chunk string) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
		},
		OnToolCall: func(evt acp.ToolCallEvent) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			pulse.Tool()
			w.auditJobEvent("agent_tool_call", job, "", "", map[string]any{
				"kind":          evt.Kind,
				"title":         evt.Title,
				"display_title": toolDisplayTitle(evt),
				"tool_call_id":  evt.ToolCallID,
			})
		},
		OnToolResult: func(evt acp.ToolCallEvent) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			delegateGuard.observeToolResult(evt)
			w.auditJobEvent("agent_tool_result", job, "", evt.Status, map[string]any{
				"kind":          evt.Kind,
				"title":         evt.Title,
				"display_title": toolDisplayTitle(evt),
				"tool_call_id":  evt.ToolCallID,
			})
			if evt.Status == "failed" {
				pulse.set("⚠️")
				return
			}
			pulse.Work()
		},
		OnThought: func(acp.ThoughtChunk) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			pulse.set("💭")
		},
		OnPlan: func(state acp.PlanState) {
			if isFinishing() {
				return
			}
			if w.onActivity != nil {
				w.onActivity()
			}
			pulse.set("📋")
		},
		OnComplete: func(response string, askErr error) {
			if w.onActivity != nil {
				w.onActivity()
			}
			ctxErr := ctx.Err()
			cancel()
			if !beginFinish() {
				return
			}
			job.MentionRefs = w.mentionRefsForDelivery(job.MentionRefs, job.currentRevokedMentionRefs())

			if askErr != nil {
				failure := w.classifyJobFailure(ctxErr, askErr)
				errMsg := failure.message
				if failure.reason == "agent_error" {
					if stderr := secrets.RedactEnv(w.agent.RecentStderr()); stderr != "" {
						errMsg += "\n```\n" + stderr + "\n```"
					}
				}
				log.Printf("[worker %s] inline job error | user=%s msg=%s elapsed=%s ctxErr=%v err=%v",
					w.channelID, job.Username, job.MessageID, time.Since(startTime).Round(time.Millisecond), ctxErr, askErr)
				errorContent := mentionRequesterInFinalResponse("❌ "+errMsg, job)
				errorWithMetrics := AppendMetricsFooter(errorContent, MetricsWithElapsed(w.agent.TurnMetrics(), startTime))
				delivered := 0
				if !job.DisableBotEgress {
					delivered = w.drainBeforeFinal(targetID)
				}
				if suppressGenericKiroErrorAfterEgress(askErr, ctxErr, delivered) {
					log.Printf("[worker %s] suppressing inline generic Kiro error after safe egress delivery | user=%s msg=%s delivered=%d",
						w.channelID, job.Username, job.MessageID, delivered)
					w.auditJobEvent("agent_job_completed", job, "", "success", map[string]any{
						"delivery_mode":           DeliveryInline.String(),
						"elapsed_ms":              time.Since(startTime).Milliseconds(),
						"safe_egress_deliveries":  delivered,
						"suppressed_agent_error":  secrets.RedactEnv(askErr.Error()),
						"suppressed_error_reason": "safe_egress_delivered",
					})
					w.recordUsage(job, "", "success", startTime)
					finishJob("✅")
					return
				}
				job.emitA2AResult(a2a.TaskExecutionResult{
					State:   a2aStateForInlineError(ctxErr),
					Content: errorContent,
					Error:   a2aErrorForInline(ctxErr, errMsg),
					Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
				})
				if sendErr := job.sendInlineFinalReply(ds, errorWithMetrics); sendErr != nil {
					log.Printf("[worker %s] inline error reply failed | user=%s msg=%s err=%v",
						w.channelID, job.Username, job.MessageID, sendErr)
					markDeliveryFailureReactions(reactions, sendErr)
				}
				if w.logger != nil {
					w.logger.Log(w.channelID, ChatEntry{Role: "assistant", Content: errorContent, Model: w.currentModel()})
				}
				w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
					"delivery_mode": DeliveryInline.String(),
					"error":         errMsg,
					"reason":        failure.reason,
					"cause":         failure.cause,
					"ctx_error":     fmt.Sprint(ctxErr),
					"elapsed_ms":    time.Since(startTime).Milliseconds(),
				})
				if !job.suppressInlineDiscordFinal() {
					w.auditResponseEvent(job, "", "error", errorContent)
				}
				w.recordUsage(job, "", "error", startTime)
				finishJob(failure.emoji)
				return
			}

			if response == "" {
				response = L.Get("worker.empty_response")
			}
			response = delegateGuard.finalResponse(response)
			response = mentionRequesterInFinalResponse(response, job)
			stopReason := w.agent.StopReason()
			response = AppendStopReasonNotice(response, stopReason)
			responseWithMetrics := AppendMetricsFooter(response, MetricsWithElapsed(w.agent.TurnMetrics(), startTime))
			if !job.DisableBotEgress {
				w.drainBeforeFinal(targetID)
			}
			state := a2aStateForStopReason(stopReason)
			job.emitA2AResult(a2a.TaskExecutionResult{
				State:   state,
				Content: response,
				Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
			})
			if sendErr := job.sendInlineFinalReplyTracked(ds, responseWithMetrics, w.onResponseSent); sendErr != nil {
				reaction := deliveryFailureReaction(sendErr)
				log.Printf("[worker %s] inline final reply failed | user=%s msg=%s reaction=%s err=%v",
					w.channelID, job.Username, job.MessageID, reaction, sendErr)
				w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
					"delivery_mode":     DeliveryInline.String(),
					"delivery_error":    sendErr.Error(),
					"delivery_reaction": reaction,
					"elapsed_ms":        time.Since(startTime).Milliseconds(),
					"response_len":      len(response),
				})
				w.auditResponseEvent(job, "", "error", response)
				w.recordUsage(job, "", "error", startTime)
				finishJob("❌")
				pulse.AddHint(deliveryFailureHintReaction(sendErr))
				return
			}
			if !job.suppressInlineDiscordFinal() {
				w.auditResponseEvent(job, "", "success", response)
			}
			if w.logger != nil {
				w.logger.Log(w.channelID, ChatEntry{Role: "assistant", Content: response, Model: w.currentModel()})
			}
			w.recordUsage(job, "", "success", startTime)
			inlineCompletedMeta := map[string]any{
				"delivery_mode": DeliveryInline.String(),
				"elapsed_ms":    time.Since(startTime).Milliseconds(),
				"response_len":  len(response),
			}
			if stopReason != "" {
				inlineCompletedMeta["stop_reason"] = stopReason
			}
			if job.suppressInlineDiscordFinal() {
				inlineCompletedMeta["discord_final_suppressed"] = true
			}
			w.auditJobEvent("agent_job_completed", job, "", "success", inlineCompletedMeta)
			finishJob("✅")
		},
	}

	go func() {
		<-ctx.Done()
		if ctx.Err() != context.DeadlineExceeded {
			return
		}
		log.Printf("[worker %s] inline timeout %ds, sending cancel", w.channelID, w.askTimeoutSec)
		w.agent.CancelPrompt()
		w.scheduleInterruptEscalation(currentJobSeq, w.escalationGrace, "inline timeout cancel ineffective")
	}()

	if _, err := w.autoCompactIfNeeded(ctx, job, "", func(msg string) {
		if !job.DisableBotEgress {
			SendProcessMessage(ds, targetID, msg)
		}
	}); err != nil {
		if !beginFinish() {
			return
		}
		cancel()
		w.failInlineJobBeforePrompt(ds, job, err, startTime, reactions)
		finishJob("⚠️")
		return
	}
	if ctx.Err() != nil {
		callbacks.OnComplete("", ctx.Err())
		return
	}

	prompt := job.Prompt
	if w.historyPrefix != "" {
		prompt = w.historyPrefix + prompt
		w.historyPrefix = ""
	}
	if w.skillPrefix != nil {
		targetID := job.ChannelID
		if t := job.inlineBotToolsTargetID(); t != "" {
			targetID = t
		}
		if sp := w.skillPrefix(targetID); sp != "" {
			prompt = sp + prompt
		}
	}
	if w.memoryPrefix != nil {
		if mp := w.memoryPrefix(); mp != "" {
			prompt = mp + prompt
		}
	}
	promptContent := buildPromptContent(prompt, job.Attachments, w.agent.SupportsImagePrompt())
	w.agent.AskAsyncMulti(promptContent, callbacks)
}

func (w *Worker) autoCompactIfNeeded(parentCtx context.Context, job *Job, threadID string, notify func(string)) (bool, error) {
	if w == nil || w.agent == nil {
		return false, nil
	}
	usage := w.agent.ContextUsage()
	unknownLoadedSession := usage == 0 && !w.autoCompactPrimed && w.agent.SessionReuseMethod() != "" && w.agent.SessionReuseMethod() != "new"
	if usage < autoCompactContextThreshold && !unknownLoadedSession {
		w.autoCompactIneffectiveStreak = 0
		return false, nil
	}
	w.autoCompactPrimed = true
	if notify != nil {
		if unknownLoadedSession {
			notify("🧹 " + L.Get("context.auto_compact_start_unknown"))
		} else {
			notify("🧹 " + L.Getf("context.auto_compact_start", usage))
		}
	}
	msgID := ""
	if job != nil {
		msgID = job.MessageID
	}
	log.Printf("[worker %s] auto compact start | msg=%s ctx=%.0f%% unknown_loaded=%t", w.channelID, msgID, usage, unknownLoadedSession)
	timeout := autoCompactTimeout
	if w.askTimeoutSec > 0 {
		if configured := time.Duration(w.askTimeoutSec) * time.Second; configured < timeout {
			timeout = configured
		}
	}
	compactCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if parentCtx != nil {
		stop := context.AfterFunc(parentCtx, cancel)
		defer stop()
	}
	startedAt := time.Now()
	_, err := w.agent.Compact(compactCtx, nil)
	metrics := MetricsWithElapsed(w.agent.TurnMetrics(), startedAt)
	after := metrics.ContextUsage
	if after == 0 {
		after = w.agent.ContextUsage()
	}
	if err != nil {
		w.autoCompactIneffectiveStreak = 0
		log.Printf("[worker %s] auto compact failed | msg=%s ctx=%.0f%% err=%v", w.channelID, msgID, usage, err)
		w.recordUsageMetrics(job, threadID, "command:auto-compact", "error", metrics)
		if notify != nil {
			notify("⚠️ " + L.Getf("context.auto_compact_failed", usage, err))
		}
		metadata := MetricsMetadata(metrics)
		metadata["context_usage"] = usage
		metadata["error"] = err.Error()
		metadata["unknown_loaded_session"] = unknownLoadedSession
		w.auditJobEvent("agent_auto_compact_failed", job, threadID, "error", metadata)
		return true, err
	}
	if after >= autoCompactContextThreshold && (usage >= autoCompactContextThreshold || unknownLoadedSession) {
		w.autoCompactIneffectiveStreak++
		log.Printf("[worker %s] auto compact ineffective | msg=%s ctx_before=%.0f%% ctx_after=%.0f%% unknown_loaded=%t streak=%d", w.channelID, msgID, usage, after, unknownLoadedSession, w.autoCompactIneffectiveStreak)
		w.recordUsageMetrics(job, threadID, "command:auto-compact", "warning", metrics)
		if notify != nil {
			if w.autoCompactIneffectiveStreak >= 2 {
				notify("⚠️ " + L.Getf("context.auto_compact_ineffective_repeated", w.autoCompactIneffectiveStreak, after))
			} else if unknownLoadedSession {
				notify("⚠️ " + L.Getf("context.auto_compact_ineffective_unknown", after))
			} else {
				notify("⚠️ " + L.Getf("context.auto_compact_ineffective", usage, after))
			}
		}
		metadata := MetricsMetadata(metrics)
		metadata["context_usage_before"] = usage
		metadata["context_usage_after"] = after
		metadata["unknown_loaded_session"] = unknownLoadedSession
		w.auditJobEvent("agent_auto_compact_ineffective", job, threadID, "warning", metadata)
		return true, errAutoCompactIneffective
	}
	w.autoCompactIneffectiveStreak = 0
	log.Printf("[worker %s] auto compact done | msg=%s ctx_before=%.0f%% ctx_after=%.0f%%", w.channelID, msgID, usage, after)
	w.recordUsageMetrics(job, threadID, "command:auto-compact", "success", metrics)
	if notify != nil {
		if unknownLoadedSession {
			notify("✅ " + L.Getf("context.auto_compact_done_unknown", after))
		} else {
			notify("✅ " + L.Getf("context.auto_compact_done", usage, after))
		}
	}
	metadata := MetricsMetadata(metrics)
	metadata["context_usage_before"] = usage
	metadata["context_usage_after"] = after
	metadata["unknown_loaded_session"] = unknownLoadedSession
	w.auditJobEvent("agent_auto_compact_completed", job, threadID, "success", metadata)
	return true, nil
}

func (w *Worker) auditJobEvent(eventType string, job *Job, threadID, status string, metadata map[string]any) {
	if w == nil || w.audit == nil || job == nil {
		return
	}
	targetID := job.ChannelID
	parentChannelID := job.ParentChannelID
	if threadID != "" {
		targetID = threadID
		if parentChannelID == "" {
			parentChannelID = job.ChannelID
		}
	}
	w.audit.RecordBotEvent(audit.BotEvent{
		Type:            eventType,
		GuildID:         job.GuildID,
		ChannelID:       job.ChannelID,
		TargetID:        targetID,
		ThreadID:        threadID,
		ParentChannelID: parentChannelID,
		MessageID:       job.MessageID,
		JobID:           job.MessageID,
		UserID:          job.UserID,
		Username:        job.Username,
		Source:          job.Source,
		Status:          status,
		Model:           w.currentModel(),
		Metadata:        metadata,
	})
}

func (w *Worker) auditResponseEvent(job *Job, threadID, status, content string) {
	if w == nil || w.audit == nil || job == nil {
		return
	}
	targetID := threadID
	if targetID == "" {
		targetID = job.ChannelID
	}
	parentChannelID := job.ParentChannelID
	if threadID != "" && parentChannelID == "" {
		parentChannelID = job.ChannelID
	}
	metadata := map[string]any{
		"content_len":   len(content),
		"delivery_mode": job.DeliveryMode.String(),
	}
	for k, v := range MetricsMetadata(w.agent.TurnMetrics()) {
		metadata[k] = v
	}
	w.audit.RecordBotEvent(audit.BotEvent{
		Type:            "agent_response_sent",
		GuildID:         job.GuildID,
		ChannelID:       job.ChannelID,
		TargetID:        targetID,
		ThreadID:        threadID,
		ParentChannelID: parentChannelID,
		MessageID:       job.MessageID,
		JobID:           job.MessageID,
		UserID:          job.UserID,
		Username:        job.Username,
		Source:          job.Source,
		Status:          status,
		Content:         content,
		Model:           w.currentModel(),
		Metadata:        metadata,
	})
}

func (w *Worker) recordUsage(job *Job, threadID, status string, startTime time.Time) {
	w.recordUsageMetrics(job, threadID, "", status, MetricsWithElapsed(w.agent.TurnMetrics(), startTime))
}

func (w *Worker) recordUsageMetrics(job *Job, threadID, source, status string, metrics acp.TurnMetrics) {
	if w.usage == nil || job == nil {
		return
	}
	channelID := job.ChannelID
	if job.ParentChannelID != "" {
		channelID = job.ParentChannelID
	}
	if source == "" {
		source = job.Source
	}
	if source == "" {
		if job.ThreadID != "" {
			source = "thread"
		} else {
			source = "message"
		}
	}
	if err := w.usage.Append(UsageRecord{
		GuildID:       job.GuildID,
		ChannelID:     channelID,
		ThreadID:      threadID,
		UserID:        job.UserID,
		Username:      job.Username,
		MessageID:     job.MessageID,
		Model:         w.currentModel(),
		Engine:        w.engine,
		Source:        source,
		Status:        status,
		MeteringUsage: metrics.MeteringUsage,
		DurationMs:    metrics.TurnDurationMs,
		ContextUsage:  metrics.ContextUsage,
	}); err != nil {
		log.Printf("[usage] append failed | user=%s msg=%s source=%s err=%v", job.UserID, job.MessageID, source, err)
	}
}

// MetricsWithElapsed fills missing turn duration with local elapsed time.
func MetricsWithElapsed(metrics acp.TurnMetrics, startTime time.Time) acp.TurnMetrics {
	if metrics.TurnDurationMs > 0 || startTime.IsZero() {
		return metrics
	}
	if elapsed := time.Since(startTime).Milliseconds(); elapsed > 0 {
		metrics.TurnDurationMs = elapsed
	}
	return metrics
}

// isImageFile returns true if the path has an image extension supported by ACP.
func isImageFile(path string) bool {
	ext := strings.ToLower(path)
	for _, suffix := range []string{".png", ".jpg", ".jpeg", ".gif", ".webp"} {
		if strings.HasSuffix(ext, suffix) {
			return true
		}
	}
	return false
}

const (
	maxACPImagePromptFiles = 3
	maxACPImagePromptBytes = 1 * 1024 * 1024
)

func acpImagePromptAttachments(attachments []string) []string {
	var paths []string
	var total int64
	for _, path := range attachments {
		if !isImageFile(path) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			log.Printf("[worker] stat image attachment %s: %v", path, err)
			return nil
		}
		paths = append(paths, path)
		total += info.Size()
		if len(paths) > maxACPImagePromptFiles || total > maxACPImagePromptBytes {
			log.Printf("[worker] skip ACP image prompt blocks: images=%d bytes=%d limits=%d/%d", len(paths), total, maxACPImagePromptFiles, maxACPImagePromptBytes)
			return nil
		}
	}
	return paths
}

// buildPromptContent constructs []PromptContent from a text prompt and attachments.
// Small image batches are sent as image content blocks; larger batches remain
// path-only in the text prompt so agents can inspect/process files on demand.
func buildPromptContent(prompt string, attachments []string, imageSupport bool) []acp.PromptContent {
	var content []acp.PromptContent
	content = append(content, acp.PromptContent{Type: "text", Text: prompt})
	if !imageSupport {
		return content
	}
	for _, path := range acpImagePromptAttachments(attachments) {
		data, err := os.ReadFile(path)
		if err != nil {
			log.Printf("[worker] read image attachment %s: %v", path, err)
			continue
		}
		mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		content = append(content, acp.PromptContent{
			Type:     "image",
			Data:     base64.StdEncoding.EncodeToString(data),
			MimeType: mimeType,
		})
	}
	return content
}

func (w *Worker) threadForMessage(ds *discordgo.Session, job *Job, threadName string) (*discordgo.Channel, error) {
	if thread, err := ds.Channel(job.MessageID); err == nil && thread != nil && thread.IsThread() {
		log.Printf("[worker %s] reusing existing thread %s for msg=%s", w.channelID, thread.ID, job.MessageID)
		return thread, nil
	}

	archiveDur := w.threadArchive
	if archiveDur <= 0 {
		archiveDur = 1440
	}
	if job.RemoteA2A {
		thread, err := ds.ThreadStart(job.ChannelID, threadName, discordgo.ChannelTypeGuildPublicThread, archiveDur)
		if err == nil {
			return thread, nil
		}
		return nil, err
	}
	thread, err := ds.MessageThreadStart(job.ChannelID, job.MessageID, threadName, archiveDur)
	if err == nil {
		return thread, nil
	}
	if isThreadAlreadyCreated(err) {
		if thread, fetchErr := ds.Channel(job.MessageID); fetchErr == nil && thread != nil && thread.IsThread() {
			log.Printf("[worker %s] reusing raced thread %s for msg=%s", w.channelID, thread.ID, job.MessageID)
			return thread, nil
		}
	}
	return nil, err
}

func isThreadAlreadyCreated(err error) bool {
	restErr, ok := err.(*discordgo.RESTError)
	return ok && restErr.Message != nil && restErr.Message.Code == discordgo.ErrCodeThreadAlreadyCreatedForThisMessage
}

func deliveryFailureReaction(err error) string {
	hint := deliveryFailureHintReaction(err)
	if hint == "" {
		return "❌"
	}
	return "❌" + hint
}

func deliveryFailureHintReaction(err error) string {
	if err == nil {
		return ""
	}
	var restErr *discordgo.RESTError
	if errors.As(err, &restErr) {
		status := 0
		if restErr.Response != nil {
			status = restErr.Response.StatusCode
		}
		code := 0
		if restErr.Message != nil {
			code = restErr.Message.Code
		}
		switch {
		case status == http.StatusUnauthorized:
			return "🔑"
		case status == http.StatusForbidden:
			return "🔒"
		case status == http.StatusNotFound:
			return "❓"
		case status == http.StatusTooManyRequests:
			return "⏱️"
		case status == http.StatusBadRequest || code == discordgo.ErrCodeInvalidFormBody:
			return "📏"
		case status >= http.StatusInternalServerError:
			return "🌐"
		}
		return "⚠️"
	}
	return "🌐"
}

func markDeliveryFailureReactions(reactions *jobReactionState, err error) string {
	if reactions != nil {
		reactions.Final("❌")
		reactions.AddHint(deliveryFailureHintReaction(err))
	}
	return deliveryFailureReaction(err)
}

// executeFallback is the old synchronous path used when thread creation fails.
func (w *Worker) executeFallback(job *Job, reactions *jobReactionState) {
	ds := job.Session
	startTime := time.Now()
	if reactions == nil {
		reactions = newJobReactionState(ds, job.ChannelID, job.MessageID, job.QueuedReactionAdded, !job.RemoteA2A)
	}
	reactions.Set("🔄")
	var finishOnce sync.Once
	var terminalMu sync.Mutex
	terminalStarted := false
	beginFinish := func() bool {
		terminalMu.Lock()
		defer terminalMu.Unlock()
		if terminalStarted {
			return false
		}
		terminalStarted = true
		return true
	}
	preserveRecovery := false
	normalOwnsFinish := false
	finishJob := func() {
		finishOnce.Do(func() {
			w.finishCurrentJobState(job, !preserveRecovery)
		})
	}
	defer func() {
		terminalMu.Lock()
		terminalWasStarted := terminalStarted
		terminalMu.Unlock()
		if normalOwnsFinish || !terminalWasStarted {
			finishJob()
		}
	}()
	canManageChannel, canManageGuild := botToolsRequesterPermissions(job.Session, job.UserID, job.ChannelID, "", w.gmUserIDs)
	visibleScheduleTargets := botToolsVisibleScheduleTargets(job.Session, job.UserID, job.ChannelID, job.ChannelID, w.botToolsTargetStatePath)
	if err := writeBotToolsTargetStateWithRequester(w.botToolsTargetStatePath, job.ChannelID, false, job.MentionRefs, false, false, job.UserID, job.Username, 0, canManageChannel, canManageGuild, job.GuildID, visibleScheduleTargets); err != nil {
		log.Printf("[worker %s] write fallback bot-tools target state: %v", w.channelID, err)
	}

	replyMsg, err := sendDiscordText(ds, job.ChannelID, "🔄 "+L.Get("worker.processing"), &discordgo.MessageReference{
		MessageID: job.MessageID,
		ChannelID: job.ChannelID,
	})
	if err != nil {
		reaction := markDeliveryFailureReactions(reactions, err)
		w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
			"delivery_mode":     "fallback",
			"delivery_error":    secrets.RedactEnv(err.Error()),
			"delivery_reaction": reaction,
			"elapsed_ms":        time.Since(startTime).Milliseconds(),
		})
		return
	}

	w.markJobRecoveryActive(job, "", replyMsg.ID, startTime)
	ctx, cancel := agentRequestContext(w.askTimeoutSec)
	defer cancel()
	w.cancelMu.Lock()
	w.cancelFn = cancel
	currentJobSeq := w.currentJobSeq
	w.cancelMu.Unlock()

	shutdownTerminal := func() {
		if !beginFinish() {
			return
		}
		cancel()
		w.agent.CancelPrompt()
		reason := L.Get("worker.shutdown_interrupted")
		content := mentionRequesterInFinalResponse("⚠️ "+reason, job)
		sendErr := sendLongWithMentions(ds, job.ChannelID, replyMsg.ID, content, job.MentionRefs)
		if sendErr != nil {
			preserveRecovery = true
			log.Printf("[worker %s] fallback shutdown reply failed | msg=%s err=%v", w.channelID, job.MessageID, sendErr)
			markDeliveryFailureReactions(reactions, sendErr)
		} else {
			reactions.Final("⚠️")
			w.auditResponseEvent(job, "", "error", content)
		}
		w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
			"delivery_mode":  "fallback",
			"reason":         "service_shutdown",
			"previous_state": jobRecoveryActive,
			"elapsed_ms":     time.Since(startTime).Milliseconds(),
		})
		w.recordUsage(job, "", "error", startTime)
		job.emitA2AResult(a2a.TaskExecutionResult{
			State:   a2a.TaskStateCanceled,
			Content: content,
			Error:   a2a.TaskError{Code: a2a.ErrorCode("service_shutdown"), Message: reason},
			Metrics: a2aMetrics(w.agent.TurnMetrics(), startTime),
		})
		finishJob()
	}
	if w.setCurrentTerminal(shutdownTerminal) {
		shutdownTerminal()
		return
	}

	// Watch for timeout — escalate to interrupt if cancel is ineffective
	go func() {
		<-ctx.Done()
		if ctx.Err() != context.DeadlineExceeded {
			return
		}
		log.Printf("[worker %s] fallback timeout %ds, sending cancel", w.channelID, w.askTimeoutSec)
		w.agent.CancelPrompt()
		w.scheduleInterruptEscalation(currentJobSeq, w.escalationGrace, "fallback timeout cancel ineffective")
	}()

	if _, compactErr := w.autoCompactIfNeeded(ctx, job, "", func(msg string) {
		SendProcessMessage(ds, job.ChannelID, msg)
	}); compactErr != nil {
		if !beginFinish() {
			return
		}
		normalOwnsFinish = true
		errorContent := w.autoCompactAbortContent()
		_ = sendLongWithMentions(ds, job.ChannelID, replyMsg.ID, errorContent, job.MentionRefs)
		reactions.Final("⚠️")
		w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
			"delivery_mode":      "fallback",
			"reason":             "auto_compact_failed",
			"auto_compact_error": secrets.RedactEnv(compactErr.Error()),
			"elapsed_ms":         time.Since(startTime).Milliseconds(),
		})
		w.auditResponseEvent(job, "", "error", errorContent)
		w.recordUsage(job, "", "error", startTime)
		return
	}
	if ctx.Err() != nil {
		if !beginFinish() {
			return
		}
		normalOwnsFinish = true
		failure := w.classifyJobFailure(ctx.Err(), ctx.Err())
		errorContent := mentionRequesterInFinalResponse("❌ "+failure.message, job)
		_ = sendLongWithMentions(ds, job.ChannelID, replyMsg.ID, AppendMetricsFooter(errorContent, MetricsWithElapsed(w.agent.TurnMetrics(), startTime)), job.MentionRefs)
		reactions.Final(failure.emoji)
		w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
			"delivery_mode": "fallback",
			"error":         failure.message,
			"reason":        failure.reason,
			"cause":         failure.cause,
			"ctx_error":     fmt.Sprint(ctx.Err()),
			"elapsed_ms":    time.Since(startTime).Milliseconds(),
		})
		w.auditResponseEvent(job, "", "error", errorContent)
		w.recordUsage(job, "", "error", startTime)
		return
	}

	response, askErr := w.agent.Ask(ctx, job.Prompt, func(chunk string) {
		if w.onActivity != nil {
			w.onActivity()
		}
	})
	if !beginFinish() {
		return
	}
	normalOwnsFinish = true

	logContent := response
	job.MentionRefs = w.mentionRefsForDelivery(job.MentionRefs, job.currentRevokedMentionRefs())

	if askErr != nil {
		ctxErr := ctx.Err()
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			w.agent.Abort()
		}
		failure := w.classifyJobFailure(ctxErr, askErr)
		errMsg := failure.message
		if failure.reason == "agent_error" {
			if stderr := secrets.RedactEnv(w.agent.RecentStderr()); stderr != "" {
				errMsg += "\n```\n" + stderr + "\n```"
			}
		}
		logContent = mentionRequesterInFinalResponse("❌ "+errMsg, job)
		delivered := w.drainBeforeFinal(job.ChannelID)
		if suppressGenericKiroErrorAfterEgress(askErr, ctxErr, delivered) {
			log.Printf("[worker %s] suppressing fallback generic Kiro error after safe egress delivery | user=%s msg=%s delivered=%d",
				w.channelID, job.Username, job.MessageID, delivered)
			reactions.Final("✅")
			w.auditResponseEvent(job, "", "success", "")
			w.recordUsage(job, "", "success", startTime)
			w.auditJobEvent("agent_job_completed", job, "", "success", map[string]any{
				"delivery_mode":           "fallback",
				"elapsed_ms":              time.Since(startTime).Milliseconds(),
				"safe_egress_deliveries":  delivered,
				"suppressed_agent_error":  secrets.RedactEnv(askErr.Error()),
				"suppressed_error_reason": "safe_egress_delivered",
			})
			logContent = ""
		} else {
			if sendErr := sendLongWithMentions(ds, job.ChannelID, replyMsg.ID, AppendMetricsFooter(logContent, MetricsWithElapsed(w.agent.TurnMetrics(), startTime)), job.MentionRefs); sendErr != nil {
				log.Printf("[worker %s] fallback error reply failed | user=%s msg=%s err=%v",
					w.channelID, job.Username, job.MessageID, sendErr)
				markDeliveryFailureReactions(reactions, sendErr)
			}
			reactions.Final(failure.emoji)
			w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
				"delivery_mode": "fallback",
				"error":         errMsg,
				"reason":        failure.reason,
				"cause":         failure.cause,
				"ctx_error":     fmt.Sprint(ctxErr),
				"elapsed_ms":    time.Since(startTime).Milliseconds(),
			})
			w.auditResponseEvent(job, "", "error", logContent)
			w.recordUsage(job, "", "error", startTime)
		}
	} else {
		if response == "" {
			response = L.Get("worker.empty_response")
		}
		response = mentionRequesterInFinalResponse(response, job)
		response = AppendStopReasonNotice(response, w.agent.StopReason())
		logContent = response
		responseWithMetrics := AppendMetricsFooter(response, MetricsWithElapsed(w.agent.TurnMetrics(), startTime))
		w.drainBeforeFinal(job.ChannelID)
		if sendErr := sendLongWithMentions(ds, job.ChannelID, replyMsg.ID, responseWithMetrics, job.MentionRefs); sendErr != nil {
			reaction := markDeliveryFailureReactions(reactions, sendErr)
			log.Printf("[worker %s] fallback final reply failed | user=%s msg=%s reaction=%s err=%v",
				w.channelID, job.Username, job.MessageID, reaction, sendErr)
			w.auditResponseEvent(job, "", "error", response)
			w.recordUsage(job, "", "error", startTime)
			w.auditJobEvent("agent_job_failed", job, "", "error", map[string]any{
				"delivery_mode":     "fallback",
				"delivery_error":    secrets.RedactEnv(sendErr.Error()),
				"delivery_reaction": reaction,
				"elapsed_ms":        time.Since(startTime).Milliseconds(),
				"response_len":      len(response),
			})
			return
		}
		reactions.Final("✅")
		w.auditResponseEvent(job, "", "success", response)
		w.recordUsage(job, "", "success", startTime)
		completedMeta := map[string]any{
			"delivery_mode": "fallback",
			"elapsed_ms":    time.Since(startTime).Milliseconds(),
			"response_len":  len(response),
		}
		if stopReason := w.agent.StopReason(); stopReason != "" {
			completedMeta["stop_reason"] = stopReason
		}
		w.auditJobEvent("agent_job_completed", job, "", "success", completedMeta)
	}

	if w.logger != nil {
		w.logger.Log(w.channelID, ChatEntry{Role: "assistant", Content: logContent, Model: w.currentModel()})
	}
}

func editMessage(ds *discordgo.Session, channelID, msgID, content string) error {
	return editMessageWithMentions(ds, channelID, msgID, content, nil)
}

func editMessageWithMentions(ds *discordgo.Session, channelID, msgID, content string, refs []discordmention.Ref) error {
	content, allowedMentions := renderDiscordMentions(content, refs)
	if len(content) > 2000 {
		content = truncateUTF8(content, 1997) + "..."
		allowedMentions = &discordgo.MessageAllowedMentions{}
	}
	_, err := ds.ChannelMessageEditComplex(&discordgo.MessageEdit{
		ID:              msgID,
		Channel:         channelID,
		Content:         &content,
		AllowedMentions: allowedMentions,
		Flags:           discordgo.MessageFlagsSuppressEmbeds,
	})
	return err
}

func sendLong(ds *discordgo.Session, channelID, placeholderID, content string) error {
	return sendLongWithMentions(ds, channelID, placeholderID, content, nil)
}

func sendLongWithMentions(ds *discordgo.Session, channelID, placeholderID, content string, refs []discordmention.Ref) error {
	const limit = 1980
	content, _ = renderDiscordMentions(content, refs)
	parts := splitMessage(content, limit)
	if len(parts) == 0 {
		return editMessageWithMentions(ds, channelID, placeholderID, L.Get("worker.empty_response"), refs)
	}

	prefix := ""
	if len(parts) > 1 {
		prefix = fmt.Sprintf("(1/%d) ", len(parts))
	}
	if err := editRenderedMessageWithMentions(ds, channelID, placeholderID, prefix+parts[0], refs); err != nil {
		log.Printf("[send] edit channel %s message %s failed: %v (len=%d)", channelID, placeholderID, err, len(parts[0]))
		return err
	}

	var firstErr error
	for i := 1; i < len(parts); i++ {
		part := discordfmt.WithPartPrefix(parts[i], i, len(parts))
		if _, err := sendRenderedDiscordTextWithMentions(ds, channelID, part, nil, refs); err != nil {
			log.Printf("[send] channel %s failed: %v (len=%d)", channelID, err, len(part))
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// SendLongThread sends a long message to a thread, auto-splitting at Discord's limit.
func SendLongThread(ds *discordgo.Session, threadID, content string) (int, error) {
	return SendLongThreadWithMentions(ds, threadID, content, nil)
}

// SendLongThreadWithMentions sends a long message and renders only verified mention refs.
func SendLongThreadWithMentions(ds *discordgo.Session, threadID, content string, refs []discordmention.Ref) (int, error) {
	return sendLongThreadWithMentionsTracked(ds, threadID, content, refs, nil)
}

func sendLongThreadWithMentionsTracked(ds *discordgo.Session, threadID, content string, refs []discordmention.Ref, onSent func(targetID, messageID string)) (int, error) {
	const limit = 1980
	content, _ = renderDiscordMentions(content, refs)
	parts := splitMessage(content, limit)
	sentCount := 0
	var firstErr error
	for _, p := range parts {
		msg, err := sendRenderedDiscordTextWithMentions(ds, threadID, p, nil, refs)
		if err != nil {
			log.Printf("[send] thread %s failed: %v (len=%d)", threadID, err, len(p))
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sentCount++
		if onSent != nil && msg != nil && msg.ID != "" {
			onSent(threadID, msg.ID)
		}
	}
	return sentCount, firstErr
}

func SendLongReply(ds *discordgo.Session, channelID, messageID, content string) error {
	return SendLongReplyWithMentions(ds, channelID, messageID, content, nil)
}

// SendLongReplyWithMentions sends a reply and renders only verified mention refs.
func SendLongReplyWithMentions(ds *discordgo.Session, channelID, messageID, content string, refs []discordmention.Ref) error {
	return sendLongReplyWithMentionsTracked(ds, channelID, messageID, content, refs, nil)
}

func sendLongReplyWithMentionsTracked(ds *discordgo.Session, channelID, messageID, content string, refs []discordmention.Ref, onSent func(targetID, messageID string)) error {
	const limit = 1980
	content, _ = renderDiscordMentions(content, refs)
	parts := splitMessage(content, limit)
	if len(parts) == 0 {
		parts = []string{L.Get("worker.empty_response")}
	}
	var firstErr error
	for i, p := range parts {
		if len(parts) > 1 {
			p = discordfmt.WithPartPrefix(p, i, len(parts))
		}
		var ref *discordgo.MessageReference
		if messageID != "" {
			ref = &discordgo.MessageReference{MessageID: messageID, ChannelID: channelID}
		}
		msg, err := sendRenderedDiscordTextWithMentions(ds, channelID, p, ref, refs)
		if err != nil {
			log.Printf("[send] reply channel %s failed: %v (len=%d)", channelID, err, len(p))
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if onSent != nil && msg != nil && msg.ID != "" {
			onSent(channelID, msg.ID)
		}
	}
	return firstErr
}

func sendDiscordText(ds *discordgo.Session, channelID, content string, ref *discordgo.MessageReference) (*discordgo.Message, error) {
	return sendDiscordTextWithMentions(ds, channelID, content, ref, nil)
}

func sendDiscordTextWithMentions(ds *discordgo.Session, channelID, content string, ref *discordgo.MessageReference, refs []discordmention.Ref) (*discordgo.Message, error) {
	content, allowedMentions := renderDiscordMentions(content, refs)
	return sendDiscordRenderedText(ds, channelID, content, ref, allowedMentions)
}

func sendRenderedDiscordTextWithMentions(ds *discordgo.Session, channelID, content string, ref *discordgo.MessageReference, refs []discordmention.Ref) (*discordgo.Message, error) {
	allowedMentions := discordmention.AllowedMentionsForRendered(content, refs)
	return sendDiscordRenderedText(ds, channelID, content, ref, allowedMentions)
}

func sendDiscordRenderedText(ds *discordgo.Session, channelID, content string, ref *discordgo.MessageReference, allowedMentions *discordgo.MessageAllowedMentions) (*discordgo.Message, error) {
	return ds.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
		Content:         content,
		AllowedMentions: allowedMentions,
		Flags:           discordgo.MessageFlagsSuppressEmbeds,
		Reference:       ref,
	})
}

func renderDiscordMentions(content string, refs []discordmention.Ref) (string, *discordgo.MessageAllowedMentions) {
	content = secrets.RedactEnv(content)
	return discordmention.Render(content, refs)
}

func editRenderedMessageWithMentions(ds *discordgo.Session, channelID, msgID, content string, refs []discordmention.Ref) error {
	allowedMentions := discordmention.AllowedMentionsForRendered(content, refs)
	if len(content) > 2000 {
		content = truncateUTF8(content, 1997) + "..."
		allowedMentions = &discordgo.MessageAllowedMentions{}
	}
	_, err := ds.ChannelMessageEditComplex(&discordgo.MessageEdit{
		ID:              msgID,
		Channel:         channelID,
		Content:         &content,
		AllowedMentions: allowedMentions,
		Flags:           discordgo.MessageFlagsSuppressEmbeds,
	})
	return err
}

func splitMessage(s string, limit int) []string {
	return discordfmt.Split(s, limit)
}

func truncateUTF8(s string, maxBytes int) string {
	return textutil.TruncateUTF8Bytes(s, maxBytes)
}

// ToolKindIcon returns the emoji icon for a tool kind.
func ToolKindIcon(kind string) string {
	switch kind {
	case "read":
		return "📖"
	case "edit":
		return "✏️"
	case "delete":
		return "🗑️"
	case "execute":
		return "▶️"
	case "search":
		return "🔍"
	case "fetch":
		return "🌐"
	case "think":
		return "🧠"
	default:
		return "⚙️"
	}
}

func CompactToolStartMessage(icon string, evt acp.ToolCallEvent, displayCWD ...string) string {
	title := toolDisplayTitle(evt)
	var msg string
	if evt.Kind == "execute" {
		msg = icon + " " + compactExecuteTitle(title)
	} else {
		if len(title) > 80 {
			title = truncateUTF8(title, 77) + "..."
		}
		msg = icon + " " + EscapeDiscordMarkdown(title)
	}
	if len(evt.Locations) > 0 {
		msg += "\n  📁 " + FormatToolLocations(evt.Locations, false, displayCWD...)
	}
	return msg
}

// FormatToolLocations renders agent-provided location paths for Discord. ACP
// backends may report fetched URLs as cwd-prefixed pseudo paths, so normalize
// them before display and cap the list to keep progress messages bounded.
func FormatToolLocations(locations []acp.ToolCallLocation, inlineCode bool, displayCWD ...string) string {
	const maxLocations = 3
	locs := make([]string, 0, min(len(locations), maxLocations))
	cwd := ""
	if len(displayCWD) > 0 {
		cwd = displayCWD[0]
	}
	for i, loc := range locations {
		if i >= maxLocations {
			break
		}
		entry := displayToolLocationPath(loc.Path, cwd)
		if loc.Line != nil {
			entry += fmt.Sprintf(":%d", *loc.Line)
		}
		if inlineCode {
			entry = "`" + safeInlineCode(entry) + "`"
		} else {
			entry = EscapeDiscordMarkdown(entry)
		}
		locs = append(locs, entry)
	}
	if len(locations) > maxLocations {
		locs = append(locs, "...")
	}
	return strings.Join(locs, ", ")
}

func displayToolLocationPath(path, displayCWD string) string {
	path = strings.TrimSpace(path)
	for _, marker := range []string{"https:/", "http:/"} {
		idx := strings.Index(path, marker)
		if idx < 0 {
			continue
		}
		candidate := path[idx:]
		if strings.HasPrefix(candidate, "https:/") && !strings.HasPrefix(candidate, "https://") {
			candidate = "https://" + strings.TrimPrefix(candidate, "https:/")
		}
		if strings.HasPrefix(candidate, "http:/") && !strings.HasPrefix(candidate, "http://") {
			candidate = "http://" + strings.TrimPrefix(candidate, "http:/")
		}
		return truncateUTF8(candidate, 160)
	}
	if stripped := stripDisplayCWD(path, displayCWD); stripped != "" {
		path = stripped
	}
	return truncateUTF8(path, 160)
}

func stripDisplayCWD(path, cwd string) string {
	path = strings.TrimSpace(path)
	cwd = strings.TrimSpace(cwd)
	if path == "" || cwd == "" {
		return ""
	}
	cleanPath := filepath.Clean(path)
	cleanCWD := filepath.Clean(cwd)
	if cleanPath == cleanCWD {
		return "."
	}
	prefix := cleanCWD + string(filepath.Separator)
	if strings.HasPrefix(cleanPath, prefix) {
		return strings.TrimPrefix(cleanPath, prefix)
	}
	return ""
}

func safeInlineCode(s string) string {
	return strings.ReplaceAll(s, "`", "'")
}

// FormatToolFailureMessage builds a bounded, markdown-safe process message for
// tool failures. rawOutput is shown as context but cannot break the code fence.
func FormatToolFailureMessage(title, rawOutput string, outputLimit int) string {
	msg := "❌ " + EscapeDiscordMarkdown(title)
	if rawOutput != "" && outputLimit > 0 {
		msg += "\n" + FormatToolOutputBlock(rawOutput, outputLimit)
	}
	return msg
}

// FormatToolOutputBlock returns a bounded Discord code block for agent-provided
// tool output. It prevents raw output from closing the surrounding fence.
func FormatToolOutputBlock(raw string, maxBytes int) string {
	if raw == "" {
		return ""
	}
	out := strings.ReplaceAll(raw, "```", "` ` `")
	if maxBytes > 0 && len(out) > maxBytes {
		out = truncateUTF8(out, maxBytes) + "..."
	}
	return "```\n" + out + "\n```"
}

func toolDisplayTitle(evt acp.ToolCallEvent) string {
	title := strings.TrimSpace(evt.Title)
	if shouldDeriveToolTitle(title) {
		if derived := toolTitleFromRawInput(evt); derived != "" {
			title = derived
		}
	}
	if title == "" {
		title = L.Get("worker.tool_fallback")
	}
	return secrets.RedactEnv(title)
}

func shouldDeriveToolTitle(title string) bool {
	title = strings.TrimSpace(title)
	if title == "" {
		return true
	}
	switch strings.ToLower(title) {
	case "tool", "running tool", "execute", "executing", "command", "run command", "shell", "bash":
		return true
	default:
		return false
	}
}

func toolTitleFromRawInput(evt acp.ToolCallEvent) string {
	if len(evt.RawInput) == 0 {
		return ""
	}
	for _, key := range []string{"command", "cmd"} {
		raw, ok := evt.RawInput[key]
		if !ok {
			continue
		}
		cmd, ok := raw.(string)
		cmd = strings.TrimSpace(cmd)
		if !ok || cmd == "" {
			continue
		}
		if args := toolArgsFromRawInput(evt.RawInput); args != "" {
			cmd += " " + args
		}
		if evt.Kind == "execute" {
			return "Running: " + cmd
		}
		return cmd
	}
	return ""
}

func toolArgsFromRawInput(raw map[string]interface{}) string {
	for _, key := range []string{"args", "arguments"} {
		value, ok := raw[key]
		if !ok {
			continue
		}
		switch args := value.(type) {
		case []string:
			return strings.Join(args, " ")
		case []interface{}:
			parts := make([]string, 0, len(args))
			for _, arg := range args {
				switch v := arg.(type) {
				case string:
					parts = append(parts, v)
				case float64:
					parts = append(parts, fmt.Sprintf("%g", v))
				case bool:
					parts = append(parts, fmt.Sprintf("%t", v))
				default:
					return ""
				}
			}
			return strings.Join(parts, " ")
		}
	}
	return ""
}

func compactExecuteTitle(title string) string {
	title = strings.TrimSpace(title)
	lower := strings.ToLower(title)
	if strings.HasPrefix(lower, "running:") || strings.HasPrefix(lower, "running ") {
		return compactCommandTitle("Running", title)
	}
	if strings.HasPrefix(lower, "executing:") || strings.HasPrefix(lower, "executing ") {
		return compactCommandTitle("Executing", title)
	}
	if len(title) > 80 {
		return L.Get("worker.tool_running_command")
	}
	return EscapeDiscordMarkdown(title)
}

func compactCommandTitle(verb, title string) string {
	cmd := strings.TrimSpace(title)
	if before, after, ok := strings.Cut(cmd, ":"); ok && strings.EqualFold(strings.TrimSpace(before), verb) {
		cmd = strings.TrimSpace(after)
	}
	lower := strings.ToLower(cmd)
	prefix := strings.ToLower(verb)
	if strings.HasPrefix(lower, prefix+" ") {
		cmd = strings.TrimSpace(cmd[len(verb):])
	}
	cmd = strings.Join(strings.Fields(cmd), " ")
	if cmd == "" {
		return verb + " command"
	}
	if len(cmd) > 52 {
		cmd = truncateUTF8(cmd, 49) + "..."
	}
	return verb + ": " + EscapeDiscordMarkdown(cmd)
}

func EscapeDiscordMarkdown(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\\', '`', '*', '_', '~', '|', '>', '#':
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func SendProcessMessage(ds *discordgo.Session, channelID, content string) (*discordgo.Message, error) {
	if ds == nil || channelID == "" || content == "" {
		return nil, nil
	}
	content = secrets.RedactEnv(content)
	msg, err := ds.ChannelMessageSendComplex(channelID, &discordgo.MessageSend{
		Content:         content,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
		Flags:           discordgo.MessageFlagsSuppressEmbeds,
	})
	if err != nil {
		log.Printf("[send] process message %s failed: %v (len=%d)", channelID, err, len(content))
	}
	return msg, err
}

// StopReasonNotice returns a localized notice for an abnormal prompt stopReason.
// It returns empty for normal completion (end_turn / empty), so callers can
// unconditionally append the result without affecting the common case.
func StopReasonNotice(reason string) string {
	switch reason {
	case acp.StopMaxTokens:
		return L.Get("worker.stop_max_tokens")
	case acp.StopRefusal:
		return L.Get("worker.stop_refusal")
	case acp.StopCancelled:
		return L.Get("worker.stop_cancelled")
	default:
		return ""
	}
}

// AppendStopReasonNotice appends a stopReason notice to content when the reason
// is abnormal. Normal completion leaves content unchanged.
func AppendStopReasonNotice(content, reason string) string {
	notice := StopReasonNotice(reason)
	if notice == "" {
		return content
	}
	if content == "" {
		return notice
	}
	return content + "\n\n" + notice
}

// FormatSubagentProgress builds a one-line progress message from subagent state.
// Counts come from the verified top-level arrays; entry names are appended
// best-effort only when present. Returns empty when there is no activity.
func FormatSubagentProgress(state acp.SubagentState) string {
	if !state.HasActivity() {
		return ""
	}
	msg := L.Getf("worker.subagent_progress", len(state.Subagents), len(state.PendingStages))
	names := make([]string, 0, len(state.Subagents))
	for _, s := range state.Subagents {
		if s.Name != "" {
			label := s.Name
			if s.Status != "" {
				label += " (" + s.Status + ")"
			}
			if s.Description != "" {
				label += " — " + s.Description
			}
			names = append(names, EscapeDiscordMarkdown(label))
		}
	}
	if len(names) > 0 {
		msg += "\n" + strings.Join(names, ", ")
	}
	return msg
}

// FormatPlanUpdate builds a checklist message from agent plan/todo state.
// Returns empty when there are no entries.
func FormatPlanUpdate(state acp.PlanState) string {
	if !state.HasEntries() {
		return ""
	}
	const maxPlanUpdateBytes = 1900
	lines := make([]string, 0, len(state.Entries)+1)
	lines = append(lines, L.Get("worker.plan_update"))
	for _, e := range state.Entries {
		prefix := "⬜"
		if e.Done {
			prefix = "✅"
		} else if e.Active {
			prefix = "▶️"
		}
		line := prefix + " " + EscapeDiscordMarkdown(truncateUTF8(e.Text, 240))
		next := strings.Join(append(lines, line), "\n")
		if len(next) > maxPlanUpdateBytes {
			lines = append(lines, "...")
			break
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// AppendMetricsFooter appends the turn metrics footer to a final user-visible response.
func AppendMetricsFooter(content string, m acp.TurnMetrics) string {
	if footer := FormatMetricsFooter(m); footer != "" {
		if content == "" {
			return footer
		}
		return content + "\n\n" + footer
	}
	return content
}

// FormatMetricsFooter builds a one-line metrics summary from turn metrics.
// Returns empty string if no meaningful metrics are available.
func FormatMetricsFooter(m acp.TurnMetrics) string {
	if m.TurnDurationMs == 0 && len(m.MeteringUsage) == 0 && m.ContextUsage == 0 {
		return ""
	}
	var parts []string
	if credits := CreditsFromMetrics(m); credits > 0 {
		parts = append(parts, fmt.Sprintf("%.2f credit", credits))
	} else if len(m.MeteringUsage) > 0 {
		item := firstNonZeroMeteringItem(m.MeteringUsage)
		if item.Value > 0 && strings.TrimSpace(item.Unit) != "" {
			if strings.EqualFold(strings.TrimSpace(item.Unit), "USD") {
				parts = append(parts, fmt.Sprintf("$%.4f", item.Value))
			} else {
				parts = append(parts, fmt.Sprintf("%.2f %s", item.Value, item.Unit))
			}
		}
	}
	if m.TurnDurationMs > 0 {
		parts = append(parts, fmt.Sprintf("%.1fs", float64(m.TurnDurationMs)/1000))
	}
	if m.ContextUsage > 0 {
		parts = append(parts, fmt.Sprintf("ctx %.0f%%", m.ContextUsage))
	}
	if len(parts) == 0 {
		return ""
	}
	return L.Getf("metrics.footer", strings.Join(parts, " · "))
}

// MetricsMetadata returns structured turn metrics for audit metadata.
func MetricsMetadata(m acp.TurnMetrics) map[string]any {
	out := make(map[string]any)
	if m.TurnDurationMs > 0 {
		out["duration_ms"] = m.TurnDurationMs
	}
	if m.ContextUsage > 0 {
		out["context_usage"] = m.ContextUsage
	}
	if len(m.MeteringUsage) > 0 {
		out["metering_usage"] = m.MeteringUsage
		if credits := CreditsFromMetrics(m); credits > 0 {
			out["credits"] = credits
		}
	}
	return out
}

// CreditsFromMetrics sums all credit-denominated metering entries.
func CreditsFromMetrics(m acp.TurnMetrics) float64 {
	var credits float64
	for _, item := range m.MeteringUsage {
		unit := strings.ToLower(strings.TrimSpace(item.Unit))
		if unit == "credit" || unit == "credits" {
			credits += item.Value
		}
	}
	return credits
}

func firstNonZeroMeteringItem(items []acp.MeteringItem) acp.MeteringItem {
	for _, item := range items {
		if item.Value > 0 && strings.TrimSpace(item.Unit) != "" {
			return item
		}
	}
	return acp.MeteringItem{}
}
