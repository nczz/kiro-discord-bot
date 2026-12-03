package heartbeat

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nczz/kiro-discord-bot/internal/opsreport"
)

type opsReportDepsStub struct {
	builds      []string
	deliveries  []string
	deliveryErr error
	records     []string
}

func (s *opsReportDepsStub) BuildOpsReport(eventID string, _, generatedAt time.Time) (opsreport.Report, error) {
	s.builds = append(s.builds, eventID)
	return opsreport.Report{SchemaVersion: opsreport.SchemaVersion, EventID: eventID, GeneratedAt: generatedAt}, nil
}

func (s *opsReportDepsStub) DeliverOpsReport(_ context.Context, report opsreport.Report) (opsreport.DeliveryResult, error) {
	s.deliveries = append(s.deliveries, report.EventID)
	if s.deliveryErr != nil {
		return opsreport.DeliveryResult{StatusCode: 503}, s.deliveryErr
	}
	return opsreport.DeliveryResult{StatusCode: 200}, nil
}

func (s *opsReportDepsStub) RecordOpsReportDelivery(eventID, status, _ string, _, _ int) {
	s.records = append(s.records, eventID+":"+status)
}

func newOpsReportTaskForTest(t *testing.T, deps OpsReportDeps) (*OpsReportTask, *opsreport.StateStore) {
	t.Helper()
	store, err := opsreport.OpenStateStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task, err := NewOpsReportTask(opsreport.Config{Transport: opsreport.TransportHTTPWebhook, Endpoint: "https://collector.example/reports", DisplayName: "deployment", DailyCron: "0 9 * * *", Timezone: "UTC"}, store, deps)
	if err != nil {
		t.Fatal(err)
	}
	return task, store
}

func TestOpsReportTaskInitializesWithoutSendingHistoricalSlot(t *testing.T) {
	deps := &opsReportDepsStub{}
	task, store := newOpsReportTaskForTest(t, deps)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	if err := task.runOnce(now); err != nil {
		t.Fatal(err)
	}
	state := store.Read()
	if !state.Initialized || !state.LastSlot.Equal(time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("state = %+v", state)
	}
	if len(deps.deliveries) != 0 {
		t.Fatalf("deliveries = %v, want none", deps.deliveries)
	}
}

func TestOpsReportTaskSendsNextDailySlotOnce(t *testing.T) {
	deps := &opsReportDepsStub{}
	task, store := newOpsReportTaskForTest(t, deps)
	if err := task.runOnce(time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	next := time.Date(2026, 12, 4, 9, 1, 0, 0, time.UTC)
	if err := task.runOnce(next); err != nil {
		t.Fatal(err)
	}
	if err := task.runOnce(next.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(deps.deliveries) != 1 || deps.deliveries[0] == "" {
		t.Fatalf("deliveries = %v", deps.deliveries)
	}
	state := store.Read()
	if state.Pending != nil || !state.LastSlot.Equal(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("state = %+v", state)
	}
}

func TestOpsReportTaskRetriesSameEventID(t *testing.T) {
	deps := &opsReportDepsStub{deliveryErr: &opsreport.DeliveryError{Code: "http_retryable", StatusCode: 503, Retryable: true}}
	task, store := newOpsReportTaskForTest(t, deps)
	if err := task.runOnce(time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 12, 4, 9, 1, 0, 0, time.UTC)
	if err := task.runOnce(first); err != nil {
		t.Fatal(err)
	}
	pending := store.Read().Pending
	if pending == nil || pending.Attempts != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	eventID := pending.EventID
	deps.deliveryErr = nil
	if err := task.runOnce(pending.NextAttemptAt); err != nil {
		t.Fatal(err)
	}
	if len(deps.deliveries) != 2 || deps.deliveries[0] != eventID || deps.deliveries[1] != eventID {
		t.Fatalf("deliveries = %v, want repeated %q", deps.deliveries, eventID)
	}
}

func TestOpsReportTaskStopsRetryingPermanentFailure(t *testing.T) {
	deps := &opsReportDepsStub{deliveryErr: &opsreport.DeliveryError{Code: "http_rejected", StatusCode: 401, Retryable: false}}
	task, store := newOpsReportTaskForTest(t, deps)
	if err := task.runOnce(time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := task.runOnce(time.Date(2026, 12, 4, 9, 1, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	state := store.Read()
	if state.Pending != nil || state.LastErrorCode != "http_rejected" {
		t.Fatalf("state = %+v", state)
	}
	if len(deps.records) != 1 || !strings.HasSuffix(deps.records[0], ":failed") {
		t.Fatalf("records = %v", deps.records)
	}
}

func TestOpsReportTaskRejectsNonDailySchedule(t *testing.T) {
	store, err := opsreport.OpenStateStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, expression := range []string{
		"0 9 1 * *",
		"0 9 * * 1-5",
		"0 9 1,2,3 * *",
		"0 9 * 1 *",
	} {
		t.Run(expression, func(t *testing.T) {
			_, err := NewOpsReportTask(opsreport.Config{Transport: opsreport.TransportHTTPWebhook, Endpoint: "https://collector.example/reports", DisplayName: "deployment", DailyCron: expression, Timezone: "UTC"}, store, &opsReportDepsStub{})
			if err == nil || !strings.Contains(err.Error(), "every calendar day") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}
