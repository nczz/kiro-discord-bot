package channel

import "testing"

func TestGatewayThreadListenCaptureIsImmutable(t *testing.T) {
	m := NewManager(ManagerConfig{})

	m.CaptureGatewayThreadListenMode("thread-1", "channel-1", true, "paused")
	m.CaptureGatewayThreadListenMode("thread-1", "channel-1", false, "open")

	mode, ok := m.ThreadListenSnapshot("thread-1")
	if !ok || mode != "mention" {
		t.Fatalf("thread snapshot = (%q, %v), want (mention, true)", mode, ok)
	}
}

func TestCapturedFullThreadIgnoresLaterParentPause(t *testing.T) {
	m := NewManager(ManagerConfig{})
	m.CaptureGatewayThreadListenMode("thread-1", "channel-1", false, "open")
	m.Pause("channel-1")

	if m.ThreadMentionOnly("thread-1", "channel-1") {
		t.Fatal("full-listen thread snapshot should survive a later parent /pause")
	}
}

func TestBotJobCaptureWinsGatewayRaceInEitherOrder(t *testing.T) {
	for _, gatewayFirst := range []bool{true, false} {
		m := NewManager(ManagerConfig{})
		if gatewayFirst {
			m.CaptureGatewayThreadListenMode("thread-1", "channel-1", true, "multi_bot")
			m.CaptureBotThreadListenMode("thread-1", "channel-1", false, "open")
		} else {
			m.CaptureBotThreadListenMode("thread-1", "channel-1", false, "open")
			m.CaptureGatewayThreadListenMode("thread-1", "channel-1", true, "multi_bot")
		}
		mode, ok := m.ThreadListenSnapshot("thread-1")
		if !ok || mode != "full" {
			t.Fatalf("gatewayFirst=%t snapshot = (%q, %v), want (full, true)", gatewayFirst, mode, ok)
		}
		metadata, ok := m.ThreadListenMetadataFor("thread-1")
		if !ok || metadata.Source != ThreadListenSourceBotJob {
			t.Fatalf("gatewayFirst=%t metadata = %+v, ok=%t", gatewayFirst, metadata, ok)
		}
	}
}

func TestExplicitThreadListenModeOutranksCapturedSources(t *testing.T) {
	m := NewManager(ManagerConfig{})
	m.SetThreadListenMode("thread-1", true)
	m.CaptureBotThreadListenMode("thread-1", "channel-1", false, "open")
	m.CaptureGatewayThreadListenMode("thread-1", "channel-1", false, "open")

	mode, ok := m.ThreadListenSnapshot("thread-1")
	if !ok || mode != "mention" {
		t.Fatalf("explicit snapshot = (%q, %v), want (mention, true)", mode, ok)
	}
	metadata, ok := m.ThreadListenMetadataFor("thread-1")
	if !ok || metadata.Source != ThreadListenSourceExplicit {
		t.Fatalf("explicit metadata = %+v, ok=%t", metadata, ok)
	}
}

func TestThreadMentionOnlyChecksPausedParentDirectly(t *testing.T) {
	m := NewManager(ManagerConfig{})
	m.Pause("channel-1")
	m.SetThreadMode("channel-1", true)

	if !m.ThreadMentionOnly("thread-1", "channel-1") {
		t.Fatal("paused parent should force mention-only even when thread mode is enabled")
	}
}
