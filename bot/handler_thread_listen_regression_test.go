package bot

import (
	"net/http"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/channel"
)

func TestHandleThreadCreateCapturesParentListenMode(t *testing.T) {
	dataDir := t.TempDir()
	manager := channel.NewManager(channel.ManagerConfig{DataDir: dataDir})
	b := &Bot{dataDir: dataDir, manager: manager}
	ds := testPeerPermissionSession(t, nil)
	thread := &discordgo.Channel{
		ID:       "manual-thread-listen-capture",
		GuildID:  "guild-1",
		ParentID: "channel-1",
		Type:     discordgo.ChannelTypeGuildPublicThread,
	}
	if err := ds.State.ChannelAdd(thread); err != nil {
		t.Fatalf("ChannelAdd: %v", err)
	}

	manager.Pause("channel-1")
	b.handleThreadCreate(ds, &discordgo.ThreadCreate{Channel: thread})

	mode, ok := manager.ThreadListenSnapshot(thread.ID)
	if !ok || mode != "mention" {
		t.Fatalf("manual thread snapshot = (%q, %v), want (mention, true)", mode, ok)
	}

	manager.Back("channel-1")
	if !manager.ThreadMentionOnly(thread.ID, thread.ParentID) {
		t.Fatal("captured mention-only mode should remain after parent /back")
	}
}

func TestHandleThreadCreateUsesParentPermissionsForMultiBotMode(t *testing.T) {
	manager := channel.NewManager(channel.ManagerConfig{DataDir: t.TempDir()})
	b := &Bot{
		manager: manager,
		peers:   parseBotPeers("SelfBot:bot-1,PeerBot:bot-2"),
	}
	ds := testPeerPermissionSession(t, []*discordgo.PermissionOverwrite{{
		ID:   "guild-1",
		Type: discordgo.PermissionOverwriteTypeRole,
		Deny: discordgo.PermissionViewChannel,
	}})
	thread := &discordgo.Channel{
		ID:       "parent-denied-peer-thread",
		GuildID:  "guild-1",
		ParentID: "channel-1",
		Type:     discordgo.ChannelTypeGuildPublicThread,
	}
	if err := ds.State.ChannelAdd(thread); err != nil {
		t.Fatalf("ChannelAdd: %v", err)
	}

	b.handleThreadCreate(ds, &discordgo.ThreadCreate{Channel: thread})

	mode, ok := manager.ThreadListenSnapshot(thread.ID)
	if !ok || mode != "full" {
		t.Fatalf("thread snapshot = (%q, %v), want (full, true)", mode, ok)
	}
}

func TestResolveThreadParentUsesDiscordStateBeforeREST(t *testing.T) {
	ds := testPeerPermissionSession(t, nil)
	threadID := "state-thread-parent-resolution"
	if err := ds.State.ChannelAdd(&discordgo.Channel{
		ID:       threadID,
		GuildID:  "guild-1",
		ParentID: "channel-1",
		Type:     discordgo.ChannelTypeGuildPublicThread,
	}); err != nil {
		t.Fatalf("ChannelAdd: %v", err)
	}
	ds.Client = nil

	registerThreadParent(threadID, "")
	parentID := resolveThreadParent(ds, threadID)
	if parentID != "channel-1" {
		t.Fatalf("resolveThreadParent() = %q, want channel-1", parentID)
	}
}

func TestPausedParentIgnoresUnmentionedManualThreadMessage(t *testing.T) {
	dataDir := t.TempDir()
	manager := channel.NewManager(channel.ManagerConfig{DataDir: dataDir})
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{dataDir: dataDir, manager: manager, seen: newSeenMessages()}
	defer b.seen.Stop()
	thread := &discordgo.Channel{
		ID:       "manual-thread-paused-routing",
		GuildID:  "guild-1",
		ParentID: "channel-1",
		Type:     discordgo.ChannelTypeGuildPublicThread,
	}
	if err := ds.State.ChannelAdd(thread); err != nil {
		t.Fatalf("ChannelAdd: %v", err)
	}

	manager.Pause("channel-1")
	b.handleThreadCreate(ds, &discordgo.ThreadCreate{Channel: thread})
	b.handleMessage(ds, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "manual-thread-paused-message",
		ChannelID: thread.ID,
		GuildID:   "guild-1",
		Content:   "please answer without a mention",
		Author:    &discordgo.User{ID: "viewer", Username: "Viewer"},
	}})

	paths, _ := rt.Snapshot()
	if len(paths) != 0 {
		t.Fatalf("paused manual thread caused Discord requests: %v", paths)
	}
}

func TestActiveRoomLeaseAllowsParticipantInMentionOnlyThread(t *testing.T) {
	dataDir := t.TempDir()
	manager := channel.NewManager(channel.ManagerConfig{DataDir: dataDir})
	rt := &recordingDiscordTransport{}
	ds := testPeerPermissionSession(t, nil)
	ds.Client = &http.Client{Transport: rt}
	b := &Bot{dataDir: dataDir, manager: manager, seen: newSeenMessages(), setupPromptCooldown: newSetupPromptCooldown(nil)}
	defer b.seen.Stop()
	thread := &discordgo.Channel{
		ID:       "leased-thread",
		GuildID:  "guild-1",
		ParentID: "channel-1",
		Type:     discordgo.ChannelTypeGuildPublicThread,
	}
	if err := ds.State.ChannelAdd(thread); err != nil {
		t.Fatalf("ChannelAdd: %v", err)
	}

	manager.Pause("channel-1")
	b.handleThreadCreate(ds, &discordgo.ThreadCreate{Channel: thread})
	manager.OpenConversationRoom(thread.ID, time.Now())
	b.handleMessage(ds, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "leased-thread-message",
		ChannelID: thread.ID,
		GuildID:   "guild-1",
		Content:   "joining the active agent discussion",
		Author:    &discordgo.User{ID: "participant-b", Username: "Participant B"},
	}})

	paths, _ := rt.Snapshot()
	if len(paths) == 0 {
		t.Fatal("active room lease did not reach normal thread routing")
	}
}

func TestThreadArchiveAndDeleteClearConversationLease(t *testing.T) {
	manager := channel.NewManager(channel.ManagerConfig{})
	b := &Bot{manager: manager}
	ds := testPeerPermissionSession(t, nil)
	thread := &discordgo.Channel{
		ID:       "leased-lifecycle-thread",
		GuildID:  "guild-1",
		ParentID: "channel-1",
		Type:     discordgo.ChannelTypeGuildPublicThread,
		ThreadMetadata: &discordgo.ThreadMetadata{
			Archived: true,
		},
	}

	manager.OpenConversationRoom(thread.ID, time.Now())
	b.handleThreadUpdate(ds, &discordgo.ThreadUpdate{Channel: thread})
	if status := manager.ConversationLeaseStatus(thread.ID, time.Now()); status != (channel.ConversationLeaseStatus{}) {
		t.Fatalf("archived thread lease status = %+v", status)
	}

	manager.OpenConversationRoom(thread.ID, time.Now())
	b.handleThreadDelete(ds, &discordgo.ThreadDelete{Channel: thread})
	if status := manager.ConversationLeaseStatus(thread.ID, time.Now()); status != (channel.ConversationLeaseStatus{}) {
		t.Fatalf("deleted thread lease status = %+v", status)
	}
}
