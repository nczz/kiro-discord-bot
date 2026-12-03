package opsreport

import (
	"testing"
	"time"
)

func TestStateStorePersistsPendingDelivery(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStateStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	slot := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	state := State{Initialized: true, LastSlot: slot.AddDate(0, 0, -1), Pending: &PendingDelivery{Slot: slot, EventID: "event-1", Attempts: 2, NextAttemptAt: slot.Add(time.Minute)}}
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStateStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.Read()
	if !got.Initialized || got.Pending == nil || got.Pending.EventID != "event-1" || got.Pending.Attempts != 2 || !got.Pending.Slot.Equal(slot) {
		t.Fatalf("state = %+v", got)
	}
}
