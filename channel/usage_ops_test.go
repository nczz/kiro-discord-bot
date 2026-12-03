package channel

import (
	"testing"
	"time"
)

func TestUsageOpsSnapshotAggregatesDeploymentWindowsWithoutIdentifiers(t *testing.T) {
	store := NewUsageStore(t.TempDir(), "Asia/Taipei", 0)
	defer store.Close()
	records := []UsageRecord{
		{Timestamp: "2026-11-30T23:00:00+08:00", GuildID: "g1", ChannelID: "c1", UserID: "u1", Engine: "kiro", Source: "message", Status: "success", Credits: 1, DurationMs: 100},
		{Timestamp: "2026-12-01T10:00:00+08:00", GuildID: "g2", ChannelID: "c2", ThreadID: "t2", UserID: "u2", Engine: "omp", Source: "cron", Status: "error", CostUSD: 0.25, DurationMs: 200},
		{Timestamp: "2026-12-03T08:00:00+08:00", GuildID: "g1", ChannelID: "c1", UserID: "u1", Engine: "kiro", Source: "message", Status: "canceled", Credits: 2, DurationMs: 300},
	}
	for _, record := range records {
		if err := store.Append(record); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, store.Location())
	snapshot, err := store.OpsSnapshot(now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.DayToDate.Turns != 1 || snapshot.DayToDate.OtherTurns != 1 || snapshot.DayToDate.Users != 1 || snapshot.DayToDate.Targets != 1 {
		t.Fatalf("day = %+v", snapshot.DayToDate)
	}
	if snapshot.WeekToDate.Turns != 3 || snapshot.WeekToDate.SuccessTurns != 1 || snapshot.WeekToDate.ErrorTurns != 1 || snapshot.WeekToDate.OtherTurns != 1 {
		t.Fatalf("week = %+v", snapshot.WeekToDate)
	}
	if snapshot.MonthToDate.Turns != 2 || snapshot.MonthToDate.Credits != 2 || snapshot.MonthToDate.CostUSD != 0.25 || snapshot.MonthToDate.DurationMs != 500 {
		t.Fatalf("month = %+v", snapshot.MonthToDate)
	}
	if len(snapshot.MonthEngines) != 2 || len(snapshot.MonthSources) != 2 {
		t.Fatalf("buckets = engines %+v sources %+v", snapshot.MonthEngines, snapshot.MonthSources)
	}
}

func TestUsageOpsSnapshotUsesMondayWeekBoundary(t *testing.T) {
	store := NewUsageStore(t.TempDir(), "UTC", 0)
	defer store.Close()
	if err := store.Append(UsageRecord{Timestamp: "2026-12-06T23:59:00Z", ChannelID: "sunday", Status: "success"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(UsageRecord{Timestamp: "2026-12-07T00:01:00Z", ChannelID: "monday", Status: "success"}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.OpsSnapshot(time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.WeekToDate.Turns != 1 || !snapshot.WeekToDate.Start.Equal(time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("week = %+v", snapshot.WeekToDate)
	}
}
