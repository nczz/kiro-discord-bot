package bot

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/internal/channelmeta"
	"github.com/nczz/kiro-discord-bot/webshare"
)

func (b *Bot) handleChannelDelete(_ *discordgo.Session, event *discordgo.ChannelDelete) {
	if event == nil || event.Channel == nil || !b.isMyGuild(event.GuildID) {
		return
	}
	b.deactivateDiscordTarget(context.Background(), event.ID, "", true)
}

func (b *Bot) reconcileDynamicDiscordTargets(ds *discordgo.Session, guildID string) {
	if b == nil || ds == nil || strings.TrimSpace(guildID) == "" {
		return
	}
	for _, targetID := range b.dynamicDiscordTargetIDs(context.Background(), guildID) {
		channel, err := ds.Channel(targetID)
		if err == nil && channel != nil {
			continue
		}
		if !discordTargetUnavailable(err) {
			log.Printf("[target-lifecycle] verify target=%s: %v", targetID, err)
			continue
		}
		b.deactivateDiscordTarget(context.Background(), targetID, "", false)
	}
}
func (b *Bot) dynamicDiscordTargetAvailable(targetID string) bool {
	if b == nil || b.discord == nil || strings.TrimSpace(targetID) == "" {
		return true
	}
	if b.discord.State != nil {
		if channel, err := b.discord.State.Channel(targetID); err == nil && channel != nil {
			return true
		}
	}
	channel, err := b.discord.Channel(targetID)
	if err == nil && channel != nil {
		return true
	}
	if !discordTargetUnavailable(err) {
		log.Printf("[target-lifecycle] preflight target=%s: %v", targetID, err)
		return true
	}
	b.deactivateDiscordTarget(context.Background(), targetID, "", false)
	return false
}

func (b *Bot) dynamicDiscordTargetIDs(ctx context.Context, guildID string) []string {
	seen := make(map[string]struct{})
	add := func(targetID string) {
		if targetID = strings.TrimSpace(targetID); targetID != "" {
			seen[targetID] = struct{}{}
		}
	}
	if b.cronStore != nil {
		for _, job := range b.cronStore.All() {
			if (job.Enabled || job.RunOnce) && (job.GuildID == "" || job.GuildID == guildID) {
				add(job.ChannelID)
			}
		}
		if pendingTargets, err := b.cronStore.PendingTargetIDs(); err != nil {
			log.Printf("[target-lifecycle] list pending cron targets: %v", err)
		} else {
			for _, targetID := range pendingTargets {
				add(targetID)
			}
		}
	}
	if b.monitorStore != nil {
		for _, job := range b.monitorStore.All() {
			if (job.Enabled || job.RunOnce) && (job.GuildID == "" || job.GuildID == guildID) {
				add(job.ChannelID)
			}
		}
		if pendingTargets, err := b.monitorStore.PendingTargetIDs(); err != nil {
			log.Printf("[target-lifecycle] list pending monitor targets: %v", err)
		} else {
			for _, targetID := range pendingTargets {
				add(targetID)
			}
		}
	}
	if b.safeEgress != nil {
		for _, targetID := range b.safeEgress.PendingTargetIDs() {
			add(targetID)
		}
	}
	if b.webshareStore != nil {
		shares, err := b.webshareStore.ListActive(ctx)
		if err != nil {
			log.Printf("[target-lifecycle] list active WebShare targets: %v", err)
		} else {
			for _, share := range shares {
				if share.GuildID == "" || share.GuildID == guildID {
					add(share.TargetID)
				}
			}
		}
	}
	if b.manager != nil {
		policies, err := b.manager.A2AEnabledPolicies(ctx)
		if err != nil {
			log.Printf("[target-lifecycle] list enabled A2A targets: %v", err)
		} else {
			for _, policy := range policies {
				if policy.GuildID == "" || policy.GuildID == guildID {
					add(policy.ChannelID)
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for targetID := range seen {
		out = append(out, targetID)
	}
	sort.Strings(out)
	return out
}

func (b *Bot) deactivateDiscordTarget(ctx context.Context, targetID, parentChannelID string, confirmedDeleted bool) {
	if b == nil || strings.TrimSpace(targetID) == "" {
		return
	}
	targetID = strings.TrimSpace(targetID)
	parentChannelID = b.deletedTargetParent(targetID, parentChannelID)
	targets := map[string]struct{}{targetID: {}}
	if parentChannelID == "" {
		if entries, err := channelmeta.Read(b.dataDir); err != nil {
			log.Printf("[target-lifecycle] read metadata target=%s: %v", targetID, err)
		} else {
			for id, entry := range entries {
				if strings.TrimSpace(entry.Type) == "thread" &&
					strings.TrimSpace(entry.ParentChannelID) == targetID {
					targets[id] = struct{}{}
				}
			}
		}
	}
	if b.manager != nil {
		cleaned := make(map[string]struct{})
		var managerTargets []string
		if confirmedDeleted {
			managerTargets = b.manager.DeleteDiscordTarget(targetID, parentChannelID)
		} else {
			managerTargets = b.manager.StopDiscordTarget(targetID, parentChannelID)
		}
		for _, id := range managerTargets {
			targets[id] = struct{}{}
			cleaned[id] = struct{}{}
		}
		if parentChannelID == "" {
			for id := range targets {
				if id == targetID {
					continue
				}
				if _, ok := cleaned[id]; ok {
					continue
				}
				if confirmedDeleted {
					b.manager.DeleteDiscordTarget(id, targetID)
				} else {
					b.manager.StopDiscordTarget(id, targetID)
				}
			}
		}
	}

	ids := make([]string, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	cronDisabled := 0
	monitorDisabled := 0
	a2aDisabled := 0
	for _, id := range ids {
		if b.cronTask != nil {
			count, err := b.cronTask.DisableTarget(id)
			cronDisabled += count
			if err != nil {
				log.Printf("[target-lifecycle] disable cron target=%s: %v", id, err)
			}
		}
		if b.monitorTask != nil {
			count, err := b.monitorTask.DisableTarget(id)
			monitorDisabled += count
			if err != nil {
				log.Printf("[target-lifecycle] disable monitor target=%s: %v", id, err)
			}
		}
		if b.manager != nil {
			disabled, err := b.manager.DisableA2ATarget(ctx, id)
			if err != nil {
				log.Printf("[target-lifecycle] disable A2A target=%s: %v", id, err)
			} else if disabled {
				a2aDisabled++
			}
		}
	}
	egressDiscarded := 0
	if b.safeEgress != nil {
		egressDiscarded = b.safeEgress.DiscardTargets(ids)
	}
	sharesRevoked := b.revokeWebSharesForTargets(ctx, targets)
	if confirmedDeleted {
		if err := channelmeta.RemoveTargets(b.dataDir, ids); err != nil {
			log.Printf("[target-lifecycle] remove metadata target=%s: %v", targetID, err)
		}
	}
	b.clearDeletedTargetCaches(ids)
	log.Printf("[target-lifecycle] deactivated target=%s related=%d cron=%d monitor=%d a2a=%d egress=%d webshare=%d deleted=%t", targetID, len(ids), cronDisabled, monitorDisabled, a2aDisabled, egressDiscarded, sharesRevoked, confirmedDeleted)
}

func (b *Bot) deletedTargetParent(targetID, parentChannelID string) string {
	if parentChannelID = strings.TrimSpace(parentChannelID); parentChannelID != "" || b == nil {
		return parentChannelID
	}
	if b.manager != nil {
		for _, session := range b.manager.ListStoredSessions() {
			if session.TargetID == targetID && session.TargetType == "thread" {
				return strings.TrimSpace(session.ParentChannelID)
			}
		}
	}
	entries, err := channelmeta.Read(b.dataDir)
	if err == nil {
		if entry, ok := entries[targetID]; ok && strings.TrimSpace(entry.Type) == "thread" {
			return strings.TrimSpace(entry.ParentChannelID)
		}
	}
	return ""
}

func (b *Bot) revokeWebSharesForTargets(ctx context.Context, targets map[string]struct{}) int {
	if b == nil || b.webshareStore == nil || len(targets) == 0 {
		return 0
	}
	shares, err := b.webshareStore.ListActive(ctx)
	if err != nil {
		log.Printf("[target-lifecycle] list WebShare sessions: %v", err)
		return 0
	}
	revoked := 0
	for _, share := range shares {
		_, targetMatch := targets[strings.TrimSpace(share.TargetID)]
		_, parentMatch := targets[strings.TrimSpace(share.ParentChannelID)]
		if !targetMatch && !parentMatch {
			continue
		}
		if err := b.webshareStore.Revoke(ctx, share.ShareID, "system", "discord_target_unavailable"); err != nil {
			log.Printf("[target-lifecycle] revoke WebShare share=%s: %v", share.ShareID, err)
		} else {
			revoked++
		}
		b.stopWebShareHost(share.ShareID)
		b.clearWebShareUploads(share.ShareID)
		b.recordWebShareAudit(share, webshare.EventActionRejected, "", "system", share.TargetID, false, "discord_target_unavailable", nil)
	}
	return revoked
}

func (b *Bot) clearWebShareUploads(shareID string) {
	b.webshareUploadMu.Lock()
	var stale []*webshareUploadSession
	for key, session := range b.webshareUploads {
		if session != nil && session.shareID == shareID {
			stale = append(stale, session)
			delete(b.webshareUploads, key)
		}
	}
	b.webshareUploadMu.Unlock()
	for _, session := range stale {
		_ = os.Remove(session.path)
	}
}

func (b *Bot) clearDeletedTargetCaches(targetIDs []string) {
	if b == nil {
		return
	}
	threadParentMu.Lock()
	for _, id := range targetIDs {
		delete(threadParentCache, id)
	}
	threadParentMu.Unlock()
	if b.discussionContext != nil {
		b.discussionContext.mu.Lock()
		for _, id := range targetIDs {
			delete(b.discussionContext.targets, id)
		}
		b.discussionContext.mu.Unlock()
	}
	b.peerPermMu.Lock()
	b.peerPermCache = make(map[string]peerPermissionCacheEntry)
	b.peerPermMu.Unlock()
	b.webshareWebhookMu.Lock()
	for _, id := range targetIDs {
		if credential, ok := b.webshareWebhookByChannel[id]; ok {
			delete(b.webshareWebhookIDs, credential.ID)
			delete(b.webshareWebhookByChannel, id)
		}
	}
	b.webshareWebhookMu.Unlock()
}

func discordTargetUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var restErr *discordgo.RESTError
	if !errors.As(err, &restErr) {
		return false
	}
	if restErr.Message != nil {
		switch restErr.Message.Code {
		case discordgo.ErrCodeUnknownChannel, 50001, 50013:
			return true
		}
	}
	return restErr.Response != nil && (restErr.Response.StatusCode == http.StatusNotFound || restErr.Response.StatusCode == http.StatusForbidden)
}
