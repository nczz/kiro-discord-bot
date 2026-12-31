package channel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/internal/channelmeta"
)

func TestBotToolsRequesterPermissionsUsesThreadParentFallback(t *testing.T) {
	ds := &discordgo.Session{State: discordgo.NewState(), Ratelimiter: discordgo.NewRatelimiter()}
	ds.State.User = &discordgo.User{ID: "bot-1", Bot: true}
	if err := ds.State.GuildAdd(&discordgo.Guild{ID: "guild-1", Roles: []*discordgo.Role{{ID: "guild-1", Name: "@everyone", Permissions: int64(discordgo.PermissionViewChannel)}}}); err != nil {
		t.Fatalf("GuildAdd: %v", err)
	}
	if err := ds.State.MemberAdd(&discordgo.Member{GuildID: "guild-1", User: &discordgo.User{ID: "manager"}}); err != nil {
		t.Fatalf("MemberAdd: %v", err)
	}
	if err := ds.State.MemberAdd(&discordgo.Member{GuildID: "guild-1", User: &discordgo.User{ID: "moderator"}}); err != nil {
		t.Fatalf("MemberAdd moderator: %v", err)
	}
	if err := ds.State.ChannelAdd(&discordgo.Channel{ID: "channel-1", GuildID: "guild-1", Type: discordgo.ChannelTypeGuildText, PermissionOverwrites: []*discordgo.PermissionOverwrite{{ID: "manager", Type: discordgo.PermissionOverwriteTypeMember, Allow: int64(discordgo.PermissionManageChannels)}, {ID: "moderator", Type: discordgo.PermissionOverwriteTypeMember, Allow: int64(discordgo.PermissionManageMessages | discordgo.PermissionManageThreads)}}}); err != nil {
		t.Fatalf("ChannelAdd parent: %v", err)
	}
	if err := ds.State.ChannelAdd(&discordgo.Channel{ID: "thread-1", GuildID: "guild-1", ParentID: "channel-1", Type: discordgo.ChannelTypeGuildPublicThread}); err != nil {
		t.Fatalf("ChannelAdd thread: %v", err)
	}
	canManageChannel, _ := botToolsRequesterPermissions(ds, "manager", "thread-1", "", nil)
	if !canManageChannel {
		t.Fatal("thread manager permission did not fall back to parent channel")
	}
	canManageChannel, _ = botToolsRequesterPermissions(ds, "manager", "fresh-thread", "channel-1", nil)
	if !canManageChannel {
		t.Fatal("fresh thread permission did not use explicit parent channel fallback")
	}
	canManageChannel, _ = botToolsRequesterPermissions(ds, "moderator", "thread-1", "", nil)
	if canManageChannel {
		t.Fatal("message/thread moderator should not receive channel-management bot-tools authority")
	}
	canManageChannel, canManageGuild := botToolsRequesterPermissions(ds, "gm-1", "thread-1", "", parseDiscordUserIDSet("gm-1"))
	if !canManageChannel || !canManageGuild {
		t.Fatal("GM should receive channel and guild bot-tools authority")
	}
}

func TestBotToolsVisibleScheduleTargetsExcludesPrivateThreadNonMembers(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "bot-tools-targets", "channel-1.json")
	if err := os.MkdirAll(filepath.Join(dir, "cron"), 0755); err != nil {
		t.Fatal(err)
	}
	rawJobs := `{
		"public":{"owner_channel_id":"channel-1","channel_id":"public-1","one_shot":true},
		"legacy-public":{"channel_id":"legacy-public","one_shot":true},
		"private-member":{"owner_channel_id":"channel-1","channel_id":"private-member","one_shot":true},
		"private-hidden":{"owner_channel_id":"channel-1","channel_id":"private-hidden","one_shot":true}
	}`
	if err := os.WriteFile(filepath.Join(dir, "cron", "cron.json"), []byte(rawJobs), 0644); err != nil {
		t.Fatal(err)
	}
	if err := channelmeta.Upsert(dir, channelmeta.Entry{
		ID: "legacy-public", GuildID: "guild-1", Type: "thread", ParentChannelID: "channel-1",
	}); err != nil {
		t.Fatal(err)
	}

	ds := &discordgo.Session{State: discordgo.NewState(), Ratelimiter: discordgo.NewRatelimiter()}
	ds.State.User = &discordgo.User{ID: "bot-1", Bot: true}
	base := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionSendMessagesInThreads)
	if err := ds.State.GuildAdd(&discordgo.Guild{
		ID: "guild-1", Roles: []*discordgo.Role{{ID: "guild-1", Name: "@everyone", Permissions: base}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := ds.State.MemberAdd(&discordgo.Member{GuildID: "guild-1", User: &discordgo.User{ID: "user-1"}}); err != nil {
		t.Fatal(err)
	}
	for _, channel := range []*discordgo.Channel{
		{ID: "channel-1", GuildID: "guild-1", Type: discordgo.ChannelTypeGuildText},
		{ID: "public-1", GuildID: "guild-1", ParentID: "channel-1", Type: discordgo.ChannelTypeGuildPublicThread},
		{ID: "legacy-public", GuildID: "guild-1", ParentID: "channel-1", Type: discordgo.ChannelTypeGuildPublicThread},
		{ID: "private-member", GuildID: "guild-1", ParentID: "channel-1", Type: discordgo.ChannelTypeGuildPrivateThread, Members: []*discordgo.ThreadMember{{ID: "private-member", UserID: "user-1"}}},
		{ID: "private-hidden", GuildID: "guild-1", ParentID: "channel-1", Type: discordgo.ChannelTypeGuildPrivateThread, Members: []*discordgo.ThreadMember{}},
	} {
		if err := ds.State.ChannelAdd(channel); err != nil {
			t.Fatal(err)
		}
	}

	visible := botToolsVisibleScheduleTargets(ds, "user-1", "channel-1", "public-1", statePath)
	got := make(map[string]bool, len(visible))
	for _, targetID := range visible {
		got[targetID] = true
	}
	for _, want := range []string{"channel-1", "public-1", "legacy-public", "private-member"} {
		if !got[want] {
			t.Fatalf("visible targets %v missing %s", visible, want)
		}
	}
	if got["private-hidden"] {
		t.Fatalf("private non-member target leaked into visibility set: %v", visible)
	}
}

func TestRemoteA2ATargetStateNeverGrantsDiscordManagePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "target.json")
	if err := writeBotToolsTargetStateWithRequesterSource(path, "thread-1", false, nil, true, false, "manager", "alice", 1, true, true, "a2a", "guild-1"); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read target state: %v", err)
	}
	var state botToolsTargetState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("parse target state: %v", err)
	}
	if state.GuildID != "guild-1" {
		t.Fatalf("target state guild = %q, want guild-1", state.GuildID)
	}
	if !state.RemoteA2A {
		t.Fatal("remote A2A flag not persisted")
	}
	if state.CanManageChannel || state.CanManageGuild {
		t.Fatalf("remote A2A target state granted Discord manager authority: %+v", state)
	}
}
