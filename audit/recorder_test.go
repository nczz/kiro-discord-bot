package audit

import (
	"context"
	"testing"
)

func TestRecorderTypingDefaultDisabled(t *testing.T) {
	r := NewRecorder(nil, 1, nil, false)
	defer r.Close()
	if r.recordTyping {
		t.Fatal("typing audit should be disabled by default")
	}
}

func TestRecorderTypingCanBeEnabled(t *testing.T) {
	r := NewRecorder(nil, 1, nil, true)
	defer r.Close()
	if !r.recordTyping {
		t.Fatal("typing audit should be enabled when requested")
	}
}

func TestRecorderRecordBotEventSyncPersistsBeforeReturn(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	recorder := NewRecorder(store, 1, nil, false)
	if err := recorder.RecordBotEventSync(context.Background(), BotEvent{
		Type: "bot_schedule_change_applied", GuildID: "guild-1", ChannelID: "channel-1",
		TargetID: "channel-1", UserID: "user-1", Status: "applied",
	}); err != nil {
		t.Fatalf("RecordBotEventSync: %v", err)
	}
	events, err := QueryTimelineReadOnly(AuditDBPath(dir), TimelineQueryOptions{
		GuildID: "guild-1", TargetID: "channel-1", EventType: "bot_schedule_change_applied", Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].UserID != "user-1" {
		t.Fatalf("sync audit events = %+v", events)
	}
	recorder.Close()
}

func TestRecorderCloseIsIdempotent(t *testing.T) {
	r := NewRecorder(nil, 1, nil, false)
	r.Close()
	r.Close()
}
