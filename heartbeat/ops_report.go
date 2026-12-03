package heartbeat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nczz/kiro-discord-bot/internal/opsreport"
	"github.com/robfig/cron/v3"
)

const (
	opsReportMaxAttempts = 5
	opsReportLookback    = 48 * time.Hour
)

var opsReportRetryBackoff = [...]time.Duration{
	time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
}

type OpsReportDeps interface {
	BuildOpsReport(eventID string, scheduledFor, generatedAt time.Time) (opsreport.Report, error)
	DeliverOpsReport(context.Context, opsreport.Report) (opsreport.DeliveryResult, error)
	RecordOpsReportDelivery(eventID, status, code string, attempts, statusCode int)
}

type OpsReportTask struct {
	config   opsreport.Config
	store    *opsreport.StateStore
	deps     OpsReportDeps
	location *time.Location
	schedule cron.Schedule
	now      func() time.Time

	mu      sync.Mutex
	running bool
}

func NewOpsReportTask(config opsreport.Config, store *opsreport.StateStore, deps OpsReportDeps) (*OpsReportTask, error) {
	config = config.Normalized()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if !config.Enabled() {
		return nil, errors.New("ops reporting is disabled")
	}
	if store == nil || deps == nil {
		return nil, errors.New("ops report state store and dependencies are required")
	}
	loc := time.Local
	var err error
	if config.Timezone != "" {
		loc, err = time.LoadLocation(config.Timezone)
		if err != nil {
			return nil, fmt.Errorf("load OPS_REPORT_TIMEZONE: %w", err)
		}
	}
	if err := validateDailyOpsReportCron(config.DailyCron); err != nil {
		return nil, err
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	schedule, err := parser.Parse(config.DailyCron)
	if err != nil {
		return nil, fmt.Errorf("parse OPS_REPORT_DAILY_CRON: %w", err)
	}
	return &OpsReportTask{config: config, store: store, deps: deps, location: loc, schedule: schedule, now: time.Now}, nil
}

func validateDailyOpsReportCron(expression string) error {
	fields := strings.Fields(expression)
	if len(fields) != 5 {
		return fmt.Errorf("parse OPS_REPORT_DAILY_CRON: expected exactly 5 fields")
	}
	if fields[2] != "*" || fields[3] != "*" || fields[4] != "*" {
		return errors.New("OPS_REPORT_DAILY_CRON must run every calendar day")
	}
	return nil
}

func (t *OpsReportTask) Name() string               { return "ops_report" }
func (t *OpsReportTask) ShouldRun(_ time.Time) bool { return true }

func (t *OpsReportTask) Run() error {
	t.mu.Lock()
	if t.running {
		t.mu.Unlock()
		return nil
	}
	t.running = true
	t.mu.Unlock()
	go func() {
		defer func() {
			t.mu.Lock()
			t.running = false
			t.mu.Unlock()
		}()
		if err := t.runOnce(t.now()); err != nil {
			log.Printf("[ops-report] task failed: %v", err)
		}
	}()
	return nil
}

func (t *OpsReportTask) runOnce(now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	now = now.In(t.location)
	state := t.store.Read()
	latestSlot, hasSlot := t.latestScheduledSlot(now)
	if !state.Initialized {
		state.Initialized = true
		if hasSlot {
			state.LastSlot = latestSlot
		}
		return t.store.Save(state)
	}

	if state.Pending == nil {
		if !hasSlot || !latestSlot.After(state.LastSlot) {
			return nil
		}
		state.Pending = &opsreport.PendingDelivery{
			Slot:          latestSlot,
			EventID:       uuid.NewString(),
			NextAttemptAt: now,
		}
		if err := t.store.Save(state); err != nil {
			return err
		}
	}
	if now.Before(state.Pending.NextAttemptAt) {
		return nil
	}
	return t.attemptDelivery(state, now)
}

func (t *OpsReportTask) latestScheduledSlot(now time.Time) (time.Time, bool) {
	cursor := now.Add(-opsReportLookback)
	var latest time.Time
	for range 3000 {
		next := t.schedule.Next(cursor)
		if next.After(now) {
			break
		}
		latest = next
		cursor = next
	}
	return latest, !latest.IsZero()
}

func (t *OpsReportTask) attemptDelivery(state opsreport.State, now time.Time) error {
	pending := state.Pending
	if pending == nil {
		return nil
	}
	pending.Attempts++
	state.LastAttemptAt = now
	if err := t.store.Save(state); err != nil {
		return err
	}

	report, err := t.deps.BuildOpsReport(pending.EventID, pending.Slot, now)
	if err != nil {
		return t.handleFailure(state, now, "snapshot", 0, true, 0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), t.config.Timeout)
	result, deliverErr := t.deps.DeliverOpsReport(ctx, report)
	cancel()
	if deliverErr == nil {
		state.LastSlot = pending.Slot
		state.LastSuccessAt = now
		state.LastErrorCode = ""
		state.Pending = nil
		if err := t.store.Save(state); err != nil {
			return err
		}
		t.deps.RecordOpsReportDelivery(pending.EventID, "success", "", pending.Attempts, result.StatusCode)
		return nil
	}

	code := "delivery"
	retryable := true
	retryAfter := time.Duration(0)
	statusCode := result.StatusCode
	var deliveryErr *opsreport.DeliveryError
	if errors.As(deliverErr, &deliveryErr) {
		code = deliveryErr.Code
		retryable = deliveryErr.Retryable
		retryAfter = deliveryErr.RetryAfter
		if deliveryErr.StatusCode != 0 {
			statusCode = deliveryErr.StatusCode
		}
	}
	return t.handleFailure(state, now, code, statusCode, retryable, retryAfter)
}

func (t *OpsReportTask) handleFailure(state opsreport.State, now time.Time, code string, statusCode int, retryable bool, retryAfter time.Duration) error {
	pending := state.Pending
	if pending == nil {
		return nil
	}
	state.LastErrorCode = code
	if !retryable || pending.Attempts >= opsReportMaxAttempts {
		state.LastSlot = pending.Slot
		state.Pending = nil
		if err := t.store.Save(state); err != nil {
			return err
		}
		t.deps.RecordOpsReportDelivery(pending.EventID, "failed", code, pending.Attempts, statusCode)
		return nil
	}
	backoffIndex := pending.Attempts - 1
	if backoffIndex >= len(opsReportRetryBackoff) {
		backoffIndex = len(opsReportRetryBackoff) - 1
	}
	backoff := opsReportRetryBackoff[backoffIndex]
	if retryAfter > backoff {
		backoff = retryAfter
	}
	pending.NextAttemptAt = now.Add(backoff)
	if err := t.store.Save(state); err != nil {
		return err
	}
	t.deps.RecordOpsReportDelivery(pending.EventID, "retrying", code, pending.Attempts, statusCode)
	return nil
}
