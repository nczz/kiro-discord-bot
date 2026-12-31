package discordperm

import (
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestResolvePublicThreadUsesParentOverwrites(t *testing.T) {
	ds := permissionSession(t, []*discordgo.PermissionOverwrite{{
		ID:   "guild-1",
		Type: discordgo.PermissionOverwriteTypeRole,
		Deny: discordgo.PermissionViewChannel,
	}})

	legacy, err := ds.UserChannelPermissions("peer-bot", "thread-1")
	if err != nil {
		t.Fatalf("legacy thread permissions: %v", err)
	}
	if legacy&discordgo.PermissionViewChannel == 0 {
		t.Fatal("test fixture no longer reproduces DiscordGo thread inheritance gap")
	}

	result, err := Resolve(ds, "peer-bot", "thread-1")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result.PermissionScopeID != "channel-1" || result.ParentID != "channel-1" || result.Kind != TargetPublicThread {
		t.Fatalf("result target context = %+v", result)
	}
	if result.Permissions&discordgo.PermissionViewChannel != 0 {
		t.Fatal("parent ViewChannel deny was not inherited")
	}
	if result.CanRespond() {
		t.Fatal("peer denied parent visibility can respond in public thread")
	}
}

func TestResolvePublicThreadHonorsMemberAllowAfterEveryoneDeny(t *testing.T) {
	ds := permissionSession(t, []*discordgo.PermissionOverwrite{
		{ID: "guild-1", Type: discordgo.PermissionOverwriteTypeRole, Deny: discordgo.PermissionViewChannel},
		{ID: "peer-bot", Type: discordgo.PermissionOverwriteTypeMember, Allow: discordgo.PermissionViewChannel},
	})

	result, err := Resolve(ds, "peer-bot", "thread-1")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !result.CanRespond() {
		t.Fatalf("member allow did not restore public thread response: %+v", result)
	}
}

func TestResolvePrivateThreadRequiresMembershipOrManageThreads(t *testing.T) {
	ds := permissionSession(t, nil)
	privateThread := &discordgo.Channel{
		ID:       "private-1",
		GuildID:  "guild-1",
		ParentID: "channel-1",
		Type:     discordgo.ChannelTypeGuildPrivateThread,
		Members:  []*discordgo.ThreadMember{},
	}
	if err := ds.State.ChannelAdd(privateThread); err != nil {
		t.Fatalf("ChannelAdd: %v", err)
	}

	result, err := Resolve(ds, "peer-bot", privateThread.ID)
	if err != nil {
		t.Fatalf("Resolve non-member: %v", err)
	}
	if result.CanView() {
		t.Fatal("private thread non-member can view")
	}
	if result.CanRespond() {
		t.Fatal("private thread non-member can respond")
	}

	privateThread.Members = []*discordgo.ThreadMember{{ID: privateThread.ID, UserID: "peer-bot"}}
	result, err = Resolve(ds, "peer-bot", privateThread.ID)
	if err != nil {
		t.Fatalf("Resolve member: %v", err)
	}
	if !result.CanView() {
		t.Fatal("private thread member with inherited permissions cannot view")
	}
	if !result.CanRespond() {
		t.Fatal("private thread member with inherited permissions cannot respond")
	}
}

func TestResolveChannelPreservesThreadCreationCapability(t *testing.T) {
	ds := permissionSession(t, []*discordgo.PermissionOverwrite{{
		ID:    "peer-bot",
		Type:  discordgo.PermissionOverwriteTypeMember,
		Allow: discordgo.PermissionViewChannel | discordgo.PermissionCreatePublicThreads | discordgo.PermissionSendMessagesInThreads,
		Deny:  discordgo.PermissionSendMessages,
	}})

	result, err := Resolve(ds, "peer-bot", "channel-1")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !result.CanRespond() {
		t.Fatal("thread-capable peer should count as able to respond")
	}
}

func TestResolveLockedArchivedThreadRequiresManageThreads(t *testing.T) {
	ds := permissionSession(t, nil)
	thread, err := ds.State.Channel("thread-1")
	if err != nil {
		t.Fatal(err)
	}
	thread.ThreadMetadata = &discordgo.ThreadMetadata{Archived: true, Locked: true}

	result, err := Resolve(ds, "peer-bot", thread.ID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result.CanRespond() {
		t.Fatal("peer without ManageThreads can respond in a locked archived thread")
	}

	parent, err := ds.State.Channel("channel-1")
	if err != nil {
		t.Fatal(err)
	}
	parent.PermissionOverwrites = append(parent.PermissionOverwrites, &discordgo.PermissionOverwrite{
		ID:    "peer-bot",
		Type:  discordgo.PermissionOverwriteTypeMember,
		Allow: discordgo.PermissionManageThreads,
	})
	result, err = Resolve(ds, "peer-bot", thread.ID)
	if err != nil {
		t.Fatalf("Resolve manager: %v", err)
	}
	if !result.CanRespond() {
		t.Fatal("peer with ManageThreads cannot respond in a locked archived thread")
	}
}

func permissionSession(t *testing.T, parentOverwrites []*discordgo.PermissionOverwrite) *discordgo.Session {
	t.Helper()
	ds := &discordgo.Session{State: discordgo.NewState(), Ratelimiter: discordgo.NewRatelimiter()}
	ds.State.User = &discordgo.User{ID: "self-bot", Bot: true}
	base := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionSendMessagesInThreads)
	if err := ds.State.GuildAdd(&discordgo.Guild{
		ID:    "guild-1",
		Roles: []*discordgo.Role{{ID: "guild-1", Name: "@everyone", Permissions: base}},
	}); err != nil {
		t.Fatalf("GuildAdd: %v", err)
	}
	for _, user := range []*discordgo.User{{ID: "self-bot", Bot: true}, {ID: "peer-bot", Bot: true}} {
		if err := ds.State.MemberAdd(&discordgo.Member{GuildID: "guild-1", User: user}); err != nil {
			t.Fatalf("MemberAdd: %v", err)
		}
	}
	for _, channel := range []*discordgo.Channel{
		{ID: "channel-1", GuildID: "guild-1", Type: discordgo.ChannelTypeGuildText, PermissionOverwrites: parentOverwrites},
		{ID: "thread-1", GuildID: "guild-1", ParentID: "channel-1", Type: discordgo.ChannelTypeGuildPublicThread},
	} {
		if err := ds.State.ChannelAdd(channel); err != nil {
			t.Fatalf("ChannelAdd: %v", err)
		}
	}
	return ds
}
