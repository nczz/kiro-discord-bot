package bot

import (
	"strings"

	"github.com/bwmarrin/discordgo"
)

type commandVisibility int

const (
	commandVisibilityPublic commandVisibility = iota
	commandVisibilityPrivate
)

var guildInteractionContexts = []discordgo.InteractionContextType{discordgo.InteractionContextGuild}

func commandDefaultMemberPermissions(name string) *int64 {
	switch name {
	case "audit", "mcp", "steering", "cwd", "start", "agent", "thinking", "webhook", "webshare", "cron", "cron-run", "cron-prompt", "monitor-list", "monitor-run", "monitor-prompt", "memory", "flashmemory", "clear":
		perms := int64(discordgo.PermissionManageChannels)
		return &perms
	default:
		return nil
	}
}

func applySlashCommandPolicy(cmd *discordgo.ApplicationCommand, useDefaultMemberPermissions bool) *discordgo.ApplicationCommand {
	if cmd == nil {
		return nil
	}
	cmd.Contexts = &guildInteractionContexts
	if useDefaultMemberPermissions {
		cmd.DefaultMemberPermissions = commandDefaultMemberPermissions(cmd.Name)
	}
	return cmd
}

func slashCommandRequiresBotManager(name string) bool {
	return commandDefaultMemberPermissions(name) != nil
}

func (b *Bot) slashCommandManagerAllowed(ds *discordgo.Session, userID, targetID, name string) bool {
	if !slashCommandRequiresBotManager(name) {
		return true
	}
	return b.userCanManageChannelTarget(ds, userID, targetID)
}

func commandResponseVisibility(name string, args string) commandVisibility {
	if name == "model" && strings.TrimSpace(args) == "" {
		return commandVisibilityPrivate
	}
	switch name {
	case "help", "status", "usage", "usage-history", "doctor", "audit", "mcp", "steering", "cwd", "models", "agent", "thinking",
		"webhook", "webshare", "session", "memory", "flashmemory", "a2a", "cron-list", "cron-run", "cron-prompt", "monitor-list", "monitor-run", "monitor-prompt", "remind":
		return commandVisibilityPrivate
	default:
		return commandVisibilityPublic
	}
}

func commandInteractionFlags(visibility commandVisibility) discordgo.MessageFlags {
	if visibility == commandVisibilityPrivate {
		return discordgo.MessageFlagsEphemeral
	}
	return 0
}

func commandVisibilityMetadata(visibility commandVisibility) map[string]any {
	if visibility == commandVisibilityPrivate {
		return map[string]any{"ephemeral": true}
	}
	return nil
}

func mergeMetadata(base map[string]any, extra map[string]any) map[string]any {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	merged := make(map[string]any, len(base)+len(extra))
	for k, v := range base {
		merged[k] = v
	}
	for k, v := range extra {
		merged[k] = v
	}
	return merged
}
