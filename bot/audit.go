package bot

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/heartbeat"
	"github.com/nczz/kiro-discord-bot/internal/discordperm"
)

func (b *Bot) recordBotAuditEvent(evt audit.BotEvent) {
	if b == nil || b.auditRecorder == nil || evt.Type == "" {
		return
	}
	b.auditRecorder.RecordBotEvent(evt)
}

func (b *Bot) recordScheduleMutationAudit(evt heartbeat.ScheduleMutationAuditEvent) error {
	if b == nil || b.auditRecorder == nil {
		return fmt.Errorf("audit recorder is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return b.auditRecorder.RecordBotEventSync(ctx, scheduleMutationBotEvent(evt))
}

func scheduleMutationBotEvent(evt heartbeat.ScheduleMutationAuditEvent) audit.BotEvent {
	eventType := "bot_schedule_change_" + strings.TrimSpace(evt.Status)
	metadata := map[string]any{
		"action_id":      evt.ActionID,
		"resource":       evt.Resource,
		"action":         evt.Action,
		"changed_fields": evt.ChangedFields,
	}
	return audit.BotEvent{
		Type:            eventType,
		GuildID:         evt.GuildID,
		ChannelID:       evt.OwnerChannelID,
		TargetID:        evt.TargetChannelID,
		ParentChannelID: evt.OwnerChannelID,
		JobID:           evt.JobID,
		UserID:          evt.ActorID,
		Username:        evt.ActorName,
		Command:         evt.Action,
		Source:          evt.Source,
		Status:          evt.Status,
		Content:         evt.Content,
		Error:           evt.Error,
		Metadata:        metadata,
	}
}

func (b *Bot) recordCommandInvoked(ctx cmdCtx, command, source, messageID, interactionID string) {
	b.recordBotAuditEvent(audit.BotEvent{
		Type:          "bot_command_invoked",
		GuildID:       ctx.guildID,
		ChannelID:     ctx.channelID,
		TargetID:      ctx.targetID,
		ThreadID:      threadIDFromCtx(ctx),
		MessageID:     messageID,
		InteractionID: interactionID,
		UserID:        ctx.userID,
		Username:      ctx.username,
		Command:       command,
		Source:        source,
		Status:        "started",
		Content:       ctx.args,
	})
}

func (b *Bot) recordCommandResponse(ctx cmdCtx, command, source, status, content string) {
	b.recordCommandResponseWithMetadata(ctx, command, source, status, content, nil)
}

func (b *Bot) recordCommandResponseWithMetadata(ctx cmdCtx, command, source, status, content string, metadata map[string]any) {
	b.recordCommandResponseDelivery(ctx, command, source, status, content, metadata, nil, nil)
}

func (b *Bot) recordCommandResponseDelivery(ctx cmdCtx, command, source, status, content string, metadata map[string]any, msg *discordgo.Message, sendErr error) {
	copied := make(map[string]any, len(metadata)+1)
	for k, v := range metadata {
		copied[k] = v
	}
	auditContent := content
	if metadataBool(copied, "redact_audit_content") {
		auditContent = ""
		copied["content_redacted"] = true
	}
	copied["content_len"] = len(content)
	if msg != nil && msg.ID != "" {
		copied["response_message_id"] = msg.ID
		if msg.ChannelID != "" {
			copied["response_channel_id"] = msg.ChannelID
		}
	}
	errText := ""
	eventType := "bot_command_response_sent"
	if sendErr != nil {
		eventType = "bot_command_response_failed"
		status = "error"
		errText = sendErr.Error()
		copied["send_error"] = errText
	}
	b.recordBotAuditEvent(audit.BotEvent{
		Type:          eventType,
		GuildID:       ctx.guildID,
		ChannelID:     ctx.channelID,
		TargetID:      ctx.targetID,
		ThreadID:      threadIDFromCtx(ctx),
		MessageID:     ctx.messageID,
		InteractionID: ctx.interactionID,
		UserID:        ctx.userID,
		Username:      ctx.username,
		Command:       command,
		Source:        source,
		Status:        status,
		Content:       auditContent,
		Error:         errText,
		Metadata:      copied,
	})
}

func metadataBool(metadata map[string]any, key string) bool {
	value, ok := metadata[key]
	if !ok {
		return false
	}
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}

func (b *Bot) recordInteractionResponseDelivery(ctx cmdCtx, command, status, content string, responseType discordgo.InteractionResponseType, metadata map[string]any, sendErr error) {
	copied := make(map[string]any, len(metadata)+1)
	for k, v := range metadata {
		copied[k] = v
	}
	copied["interaction_response_type"] = fmt.Sprintf("%d", responseType)
	b.recordCommandResponseDelivery(ctx, command, "slash", status, content, copied, nil, sendErr)
}

func (b *Bot) recordCommandCompleted(ctx cmdCtx, command, source, status, errText string) {
	b.recordBotAuditEvent(audit.BotEvent{
		Type:          "bot_command_completed",
		GuildID:       ctx.guildID,
		ChannelID:     ctx.channelID,
		TargetID:      ctx.targetID,
		ThreadID:      threadIDFromCtx(ctx),
		MessageID:     ctx.messageID,
		InteractionID: ctx.interactionID,
		UserID:        ctx.userID,
		Username:      ctx.username,
		Command:       command,
		Source:        source,
		Status:        status,
		Error:         errText,
	})
}

func threadIDFromCtx(ctx cmdCtx) string {
	if ctx.inThread {
		return ctx.targetID
	}
	return ""
}

func commandNameFromBang(content string) string {
	content = strings.TrimSpace(content)
	if !strings.HasPrefix(content, "!") {
		return ""
	}
	name := strings.Fields(content)
	if len(name) == 0 {
		return ""
	}
	return strings.TrimPrefix(name[0], "!")
}

func parseDiscordUserIDSet(raw string) map[string]bool {
	out := map[string]bool{}
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\t' || r == ' '
	}) {
		item = strings.TrimSpace(item)
		if item != "" {
			out[item] = true
		}
	}
	return out
}

func (b *Bot) userIsGM(userID string) bool {
	userID = strings.TrimSpace(userID)
	return userID != "" && b != nil && b.gmUserIDs[userID]
}

func (b *Bot) userCanManageAuditTarget(ds *discordgo.Session, userID, targetID string) bool {
	if userID == "" || targetID == "" {
		return false
	}
	if b.userIsGM(userID) {
		return true
	}
	if ds == nil {
		return false
	}
	return b.userCanManageTarget(ds, userID, targetID)
}

func (b *Bot) userCanManageUsageGuild(ds *discordgo.Session, userID, targetID string) bool {
	if userID == "" || targetID == "" {
		return false
	}
	if b.userIsGM(userID) {
		return true
	}
	if ds == nil {
		return false
	}
	result, err := discordperm.Resolve(ds, userID, targetID)
	if err != nil {
		return false
	}
	allowed := int64(discordgo.PermissionAdministrator | discordgo.PermissionManageGuild)
	return result.HasAny(allowed)
}

func (b *Bot) userCanManageTarget(ds *discordgo.Session, userID, targetID string) bool {
	if userID == "" || targetID == "" {
		return false
	}
	if b.userIsGM(userID) {
		return true
	}
	if ds == nil {
		return false
	}
	result, err := discordperm.Resolve(ds, userID, targetID)
	if err != nil {
		return false
	}
	allowed := int64(discordgo.PermissionAdministrator |
		discordgo.PermissionManageChannels |
		discordgo.PermissionManageMessages |
		discordgo.PermissionManageThreads)
	return result.HasAny(allowed)
}

func (b *Bot) userCanManageChannelTarget(ds *discordgo.Session, userID, targetID string) bool {
	if userID == "" || targetID == "" {
		return false
	}
	if b.userIsGM(userID) {
		return true
	}
	if ds == nil {
		return false
	}
	return userHasChannelManagementPermission(ds, userID, targetID)
}

func userHasChannelManagementPermission(ds *discordgo.Session, userID, targetID string) bool {
	result, err := discordperm.Resolve(ds, userID, targetID)
	if err != nil {
		return false
	}
	allowed := int64(discordgo.PermissionAdministrator | discordgo.PermissionManageChannels)
	return result.HasAny(allowed)
}
