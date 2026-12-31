package discordperm

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// TargetKind identifies the Discord permission semantics for a target.
type TargetKind string

const (
	TargetGuildChannel  TargetKind = "guild_channel"
	TargetPublicThread  TargetKind = "public_thread"
	TargetPrivateThread TargetKind = "private_thread"
)

// Result contains effective guild permissions and the target context used to
// interpret them. Threads inherit permission overwrites from their parent.
type Result struct {
	TargetID          string
	ParentID          string
	PermissionScopeID string
	Kind              TargetKind
	Permissions       int64
	PrivateMember     bool
	Archived          bool
	Locked            bool
}

// Resolve calculates effective permissions for a guild channel or thread.
// DiscordGo does not apply parent overwrites when UserChannelPermissions is
// called with a thread ID, so threads are deliberately resolved through their
// parent channel.
func Resolve(ds *discordgo.Session, userID, targetID string) (Result, error) {
	if ds == nil {
		return Result{}, errors.New("discord session unavailable")
	}
	userID = strings.TrimSpace(userID)
	targetID = strings.TrimSpace(targetID)
	if userID == "" || targetID == "" {
		return Result{}, errors.New("discord user and target are required")
	}

	target, err := channel(ds, targetID)
	if err != nil {
		return Result{}, fmt.Errorf("resolve target channel: %w", err)
	}
	if target.GuildID == "" {
		return Result{}, errors.New("target is not a guild channel")
	}

	result := Result{
		TargetID:          target.ID,
		PermissionScopeID: target.ID,
		Kind:              TargetGuildChannel,
	}
	if target.IsThread() {
		result.ParentID = strings.TrimSpace(target.ParentID)
		if result.ParentID == "" {
			return Result{}, errors.New("thread parent is unavailable")
		}
		result.PermissionScopeID = result.ParentID
		switch target.Type {
		case discordgo.ChannelTypeGuildPrivateThread:
			result.Kind = TargetPrivateThread
		default:
			result.Kind = TargetPublicThread
		}
		if target.ThreadMetadata != nil {
			result.Archived = target.ThreadMetadata.Archived
			result.Locked = target.ThreadMetadata.Locked
		}
		if _, err := channel(ds, result.ParentID); err != nil {
			return Result{}, fmt.Errorf("resolve thread parent: %w", err)
		}
	}

	result.Permissions, err = ds.UserChannelPermissions(userID, result.PermissionScopeID)
	if err != nil {
		return Result{}, fmt.Errorf("resolve effective permissions: %w", err)
	}
	if result.Kind == TargetPrivateThread && result.Permissions&discordgo.PermissionManageThreads == 0 {
		result.PrivateMember, err = privateThreadMember(ds, target, userID)
		if err != nil {
			return Result{}, fmt.Errorf("resolve private thread membership: %w", err)
		}
	}
	return result, nil
}

// CanView reports whether the user may see the target, including private-thread
// membership semantics that are not represented by parent overwrites alone.
func (r Result) CanView() bool {
	if r.Permissions&discordgo.PermissionViewChannel == 0 {
		return false
	}
	return r.Kind != TargetPrivateThread || r.PrivateMember || r.Permissions&discordgo.PermissionManageThreads != 0
}

// CanRespond reports whether the user can visibly respond in the target.
func (r Result) CanRespond() bool {
	if r.Archived && r.Locked && r.Permissions&discordgo.PermissionManageThreads == 0 {
		return false
	}
	if r.Kind == TargetPrivateThread && !r.PrivateMember && r.Permissions&discordgo.PermissionManageThreads == 0 {
		return false
	}
	if r.Kind == TargetPublicThread || r.Kind == TargetPrivateThread {
		required := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessagesInThreads)
		return r.Permissions&required == required
	}
	direct := int64(discordgo.PermissionViewChannel | discordgo.PermissionSendMessages)
	if r.Permissions&direct == direct {
		return true
	}
	threadReply := int64(discordgo.PermissionViewChannel | discordgo.PermissionCreatePublicThreads | discordgo.PermissionSendMessagesInThreads)
	return r.Permissions&threadReply == threadReply
}

// HasAny reports whether any requested permission is effective in the target's
// permission scope.
func (r Result) HasAny(bits int64) bool {
	return r.Permissions&bits != 0
}

// Missing returns the requested permission bits that are not effective.
func (r Result) Missing(bits int64) int64 {
	return bits &^ r.Permissions
}

func channel(ds *discordgo.Session, channelID string) (*discordgo.Channel, error) {
	if ds.State != nil {
		if ch, err := ds.State.Channel(channelID); err == nil && ch != nil {
			return ch, nil
		}
	}
	ch, err := ds.Channel(channelID)
	if err != nil {
		return nil, err
	}
	if ch == nil {
		return nil, errors.New("empty Discord channel response")
	}
	if ds.State != nil {
		_ = ds.State.ChannelAdd(ch)
	}
	return ch, nil
}

func privateThreadMember(ds *discordgo.Session, thread *discordgo.Channel, userID string) (bool, error) {
	if ds.State != nil && ds.State.User != nil && ds.State.User.ID == userID && thread.Member != nil {
		return true, nil
	}
	if thread.Members != nil {
		for _, member := range thread.Members {
			if member != nil && member.UserID == userID {
				return true, nil
			}
		}
		return false, nil
	}
	member, err := ds.ThreadMember(thread.ID, userID, false)
	if err == nil {
		return member != nil, nil
	}
	var restErr *discordgo.RESTError
	if errors.As(err, &restErr) && restErr.Response != nil && restErr.Response.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, err
}
