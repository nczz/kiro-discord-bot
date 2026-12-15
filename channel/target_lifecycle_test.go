package channel

import (
	"slices"
	"testing"
)

func TestDeleteDiscordTargetRemovesParentAndChildRuntimeState(t *testing.T) {
	dir := t.TempDir()
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1"})
	t.Cleanup(manager.StopAll)
	if err := manager.setChannelSession("parent", &Session{SessionID: "channel-session", CWD: dir}); err != nil {
		t.Fatal(err)
	}
	if err := manager.setThreadSession("child", "parent", &Session{SessionID: "thread-session", CWD: dir}); err != nil {
		t.Fatal(err)
	}
	manager.Pause("parent")
	manager.SetThreadMode("parent", false)
	manager.SetWebhookListen("parent", true)
	manager.SetThreadListenMode("child", true)
	manager.SetOutputMode("child", OutputModeFull)
	manager.FlashMemoryAdd("child", "temporary")

	targets := manager.DeleteDiscordTarget("parent", "")
	if !slices.Equal(targets, []string{"child", "parent"}) {
		t.Fatalf("deleted targets = %v, want child and parent", targets)
	}
	if _, ok := manager.getChannelSession("parent"); ok {
		t.Fatal("parent channel session survived deletion")
	}
	if _, ok := manager.getThreadSession("child"); ok {
		t.Fatal("child thread session survived parent deletion")
	}
	if _, ok := manager.ThreadListenSnapshot("child"); ok {
		t.Fatal("child listen snapshot survived deletion")
	}
	if manager.IsPaused("parent") || !manager.ThreadModeEnabled("parent") || manager.WebhookListenEnabled("parent") {
		t.Fatal("parent mode state survived deletion")
	}
	if got := manager.OutputMode("child"); got != DefaultOutputMode {
		t.Fatalf("child output mode = %q, want default", got)
	}
	if got := manager.FlashMemoryList("child"); len(got) != 0 {
		t.Fatalf("child flash memory survived deletion: %v", got)
	}
}

func TestStopDiscordTargetPreservesPersistentState(t *testing.T) {
	dir := t.TempDir()
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1"})
	t.Cleanup(manager.StopAll)
	if err := manager.setChannelSession("channel", &Session{SessionID: "session", CWD: dir}); err != nil {
		t.Fatal(err)
	}
	manager.Pause("channel")
	manager.SetWebhookListen("channel", true)

	targets := manager.StopDiscordTarget("channel", "")
	if !slices.Equal(targets, []string{"channel"}) {
		t.Fatalf("stopped targets = %v, want channel", targets)
	}
	if _, ok := manager.getChannelSession("channel"); !ok {
		t.Fatal("temporary Discord access loss deleted the channel session")
	}
	if !manager.IsPaused("channel") || !manager.WebhookListenEnabled("channel") {
		t.Fatal("temporary Discord access loss deleted persistent channel modes")
	}
}
