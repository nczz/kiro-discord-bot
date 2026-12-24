package bot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/channel"
	"github.com/nczz/kiro-discord-bot/internal/discordperm"
	"github.com/nczz/kiro-discord-bot/internal/secrets"
	"github.com/nczz/kiro-discord-bot/internal/textutil"
	L "github.com/nczz/kiro-discord-bot/locale"
)

// cmdCtx holds the execution context for a command, abstracting away
// the differences between bang commands, slash commands, channel, and thread.
type cmdCtx struct {
	channelID           string                                                     // parent channel (session/memory key)
	targetID            string                                                     // where the command was issued (channelID or threadID)
	inThread            bool                                                       // true if issued inside a thread
	reply               func(string)                                               // unified reply function
	replyWithMetadata   func(string, map[string]any)                               // reply with audit metadata
	replyWithComponents func(string, []discordgo.MessageComponent, map[string]any) // reply with Discord components
	args                string                                                     // optional arguments after the command name
	guildID             string
	userID              string
	username            string
	messageID           string
	interactionID       string
}

func (ctx cmdCtx) sendReply(msg string) {
	if ctx.reply != nil {
		ctx.reply(secrets.RedactEnv(msg))
	}
}

func (ctx cmdCtx) sendReplyWithMetadata(msg string, metadata map[string]any) {
	msg = secrets.RedactEnv(msg)
	if ctx.replyWithMetadata != nil {
		ctx.replyWithMetadata(msg, metadata)
		return
	}
	ctx.sendReply(msg)
}

func (ctx cmdCtx) sendReplyWithComponents(msg string, components []discordgo.MessageComponent, metadata map[string]any) {
	msg = secrets.RedactEnv(msg)
	if ctx.replyWithComponents != nil {
		ctx.replyWithComponents(msg, components, metadata)
		return
	}
	ctx.sendReplyWithMetadata(msg, metadata)
}

// --- Scope-aware commands ---

func (b *Bot) cmdStatus(ctx cmdCtx) {
	if ctx.inThread {
		ctx.reply(b.statusWithRuntime(b.manager.ThreadStatus(ctx.targetID)))
		return
	}
	ctx.reply(b.statusWithRuntime(b.manager.Status(ctx.channelID)))
}

func channelOnly(ctx cmdCtx) bool {
	if !ctx.inThread {
		return false
	}
	ctx.reply(L.Get("error.channel_only"))
	return true
}

func isChannelOnlySlashCommand(name string) bool {
	switch name {
	case "start", "cwd", "steering", "agent", "webhook", "cron", "cron-list", "cron-run", "cron-prompt", "monitor-list", "monitor-run", "monitor-prompt", "remind", "restart":
		return true
	default:
		return false
	}
}

func (b *Bot) cmdMCP(ctx cmdCtx) {
	args := strings.Fields(ctx.args)
	action := "status"
	if len(args) > 0 {
		action = strings.ToLower(args[0])
	}
	targetChannel := ctx.channelID
	switch action {
	case "manage":
		ctx.reply(L.Get("mcp.manage.slash_only"))
	case "catalog":
		ctx.reply(b.manager.MCPStatusChecklist(targetChannel))
	case "status":
		server := mcpOptionalServer(args)
		if server == "" {
			ctx.reply(b.manager.MCPStatusChecklist(targetChannel))
			return
		}
		ctx.reply(b.manager.MCPStatus(targetChannel, server))
	case "enable":
		if !b.userCanManageAuditTarget(b.discord, ctx.userID, ctx.targetID) {
			ctx.reply(L.Get("mcp.forbidden"))
			return
		}
		server := mcpRequiredServer(args)
		if server == "" {
			ctx.reply(L.Get("mcp.usage"))
			return
		}
		if err := b.manager.SetMCPPolicy(targetChannel, ctx.userID, server, true, "full"); err != nil {
			ctx.reply(commandError(err))
			return
		}
		ctx.reply(L.Getf("mcp.enabled", server))
	case "disable":
		if !b.userCanManageAuditTarget(b.discord, ctx.userID, ctx.targetID) {
			ctx.reply(L.Get("mcp.forbidden"))
			return
		}
		server := mcpRequiredServer(args)
		if server == "" {
			ctx.reply(L.Get("mcp.usage"))
			return
		}
		if err := b.manager.SetMCPPolicy(targetChannel, ctx.userID, server, false, ""); err != nil {
			ctx.reply(commandError(err))
			return
		}
		ctx.reply(L.Getf("mcp.disabled", server))
	default:
		ctx.reply(L.Get("mcp.usage"))
	}
}

func mcpOptionalServer(args []string) string {
	if len(args) > 1 {
		return args[1]
	}
	return ""
}

func mcpRequiredServer(args []string) string {
	if len(args) > 1 {
		return args[1]
	}
	return ""
}

func localeBool(v bool) string {
	if v {
		return L.Get("bool.true")
	}
	return L.Get("bool.false")
}

func (b *Bot) cmdAudit(ctx cmdCtx) {
	if b.auditRecorder == nil {
		ctx.reply(L.Get("audit.disabled"))
		return
	}
	if !b.userCanManageAuditTarget(b.discord, ctx.userID, ctx.targetID) {
		ctx.reply(L.Get("audit.forbidden"))
		return
	}
	if ctx.interactionID == "" {
		ctx.reply(L.Get("audit.slash_only"))
		return
	}

	// Determine if args is a prompt or a numeric limit
	args := strings.TrimSpace(ctx.args)
	if args != "" {
		if _, err := strconv.Atoi(args); err != nil {
			// Non-numeric args = natural language prompt → agent task
			b.cmdAuditPrompt(ctx, args)
			return
		}
	}

	limit := 20
	if args != "" {
		if n, err := strconv.Atoi(args); err == nil && n > 0 {
			limit = n
		}
	}
	events, err := b.auditRecorder.RecentTimeline(context.Background(), ctx.targetID, limit)
	if err != nil {
		ctx.reply(commandError(err))
		return
	}
	if len(events) == 0 {
		ctx.reply(L.Get("audit.no_records"))
		return
	}
	ctx.reply(formatAuditTimeline(events))
}

func (b *Bot) cmdAuditPrompt(ctx cmdCtx, prompt string) {
	if !b.manager.ChannelInitialized(ctx.channelID) {
		ctx.reply(L.Get("audit.prompt_requires_init"))
		return
	}
	// Build augmented prompt with audit context
	augmented := fmt.Sprintf("[Audit investigation request]\n"+
		"The user asks you to investigate the Discord audit database and provide a report.\n"+
		"Use the bot_query_audit tool to inspect scoped audit timeline rows for this Discord target. Do not generate SQL; use the tool filters such as target_id, limit, contains, and event_type.\n"+
		"For message and webhook investigations, use include_content=true only when the question requires retained message text or embed details; complete stored embeds include descriptions and fields. For message_delete rows, user_id is the original message author when available, not the deletion actor. Discord gateway delete events do not identify who deleted the message. Use original_author_id/original_author_username and content_snippet to describe the deleted message when available. If no separate deletion actor is available, say the deleter is unknown and do not claim self-delete as proven.\n"+
		"Do not use Discord or file egress tools such as bot_send_message or bot_send_file for this audit report. Return the final report normally; the bot will deliver it privately to the requesting manager.\n"+
		"Target channel/thread ID for this query context: %s\n\n"+
		"User question: %s", ctx.targetID, prompt)

	ctx.reply(L.Get("audit.prompt_submitted"))
	go b.runAuditPrompt(ctx, augmented)
}

func (b *Bot) runAuditPrompt(ctx cmdCtx, prompt string) {
	if msg, rejected := b.manager.UsageLimitRejection(ctx.guildID, ctx.userID); rejected {
		b.recordAuditPromptAgentEvent(ctx, "agent_job_rejected", "policy_denied", msg, "", map[string]any{"reason": "usage_limit"})
		replyLongWithMetadata(ctx, msg, map[string]any{"audit_prompt_result": true, "status": "rejected", "reason": "usage_limit"})
		return
	}

	agentName := "audit-" + auditPromptInvocationID(ctx)
	startedAt := time.Now()
	b.recordAuditPromptAgentEvent(ctx, "agent_job_started", "", "", "", map[string]any{"delivery_mode": channel.DeliveryInline.String()})
	agent, model, err := b.manager.StartAuditPromptAgent(agentName, ctx.channelID, ctx.targetID)
	if err != nil {
		b.recordAuditPromptAgentEvent(ctx, "agent_job_failed", "error", err.Error(), "", map[string]any{"elapsed_ms": time.Since(startedAt).Milliseconds(), "stage": "start_agent"})
		replyLongWithMetadata(ctx, commandError(err), map[string]any{"audit_prompt_result": true, "status": "error"})
		return
	}
	defer b.manager.StopTempAgent(agent)
	if currentModel := strings.TrimSpace(agent.CurrentModelID()); currentModel != "" {
		model = currentModel
	}

	var runCtx context.Context
	var cancel context.CancelFunc
	if timeout := b.manager.AskTimeout(); timeout > 0 {
		runCtx, cancel = context.WithTimeout(context.Background(), timeout)
	} else {
		runCtx, cancel = context.WithCancel(context.Background())
	}
	defer cancel()
	response, askErr := agent.Ask(runCtx, prompt, nil)
	status := "success"
	if askErr != nil {
		status = "error"
		response = commandError(askErr)
	} else if strings.TrimSpace(response) == "" {
		response = L.Get("worker.empty_response")
	}
	metrics := channel.MetricsWithElapsed(agent.TurnMetrics(), startedAt)
	if err := b.manager.RecordUsage(channel.UsageRecord{
		GuildID:       ctx.guildID,
		ChannelID:     ctx.channelID,
		ThreadID:      auditPromptThreadID(ctx),
		UserID:        ctx.userID,
		Username:      ctx.username,
		MessageID:     ctx.messageID,
		InteractionID: ctx.interactionID,
		InvocationID:  auditPromptInvocationID(ctx),
		Model:         model,
		Engine:        agent.Dialect().String(),
		Source:        "audit_prompt",
		Status:        status,
		MeteringUsage: metrics.MeteringUsage,
		DurationMs:    metrics.TurnDurationMs,
		ContextUsage:  metrics.ContextUsage,
	}); err != nil {
		log.Printf("[usage] append audit prompt failed | user=%s interaction=%s err=%v", ctx.userID, ctx.interactionID, err)
	}
	metadata := channel.MetricsMetadata(metrics)
	metadata["elapsed_ms"] = time.Since(startedAt).Milliseconds()
	metadata["response_len"] = len(response)
	if askErr != nil {
		metadata["error"] = askErr.Error()
		b.recordAuditPromptAgentEvent(ctx, "agent_job_failed", status, response, model, metadata)
	} else {
		b.recordAuditPromptAgentEvent(ctx, "agent_job_completed", status, "", model, metadata)
	}
	content := channel.AppendMetricsFooter(response, metrics)
	b.recordAuditPromptAgentEvent(ctx, "agent_response_sent", status, response, model, map[string]any{"content_len": len(content), "delivery_mode": channel.DeliveryInline.String()})
	replyLongWithMetadata(ctx, content, map[string]any{"audit_prompt_result": true, "status": status})
}

func (b *Bot) recordAuditPromptAgentEvent(ctx cmdCtx, eventType, status, content string, model string, metadata map[string]any) {
	if b == nil || b.auditRecorder == nil {
		return
	}
	threadID := auditPromptThreadID(ctx)
	parentChannelID := ""
	if threadID != "" {
		parentChannelID = ctx.channelID
	}
	b.auditRecorder.RecordBotEvent(audit.BotEvent{
		Type:            eventType,
		GuildID:         ctx.guildID,
		ChannelID:       ctx.channelID,
		TargetID:        ctx.targetID,
		ThreadID:        threadID,
		ParentChannelID: parentChannelID,
		MessageID:       ctx.messageID,
		InteractionID:   ctx.interactionID,
		JobID:           auditPromptInvocationID(ctx),
		UserID:          ctx.userID,
		Username:        ctx.username,
		Source:          "audit_prompt",
		Status:          status,
		Content:         content,
		Model:           model,
		Metadata:        metadata,
	})
}

func auditPromptInvocationID(ctx cmdCtx) string {
	if strings.TrimSpace(ctx.interactionID) != "" {
		return ctx.interactionID
	}
	if strings.TrimSpace(ctx.messageID) != "" {
		return ctx.messageID
	}
	return ctx.targetID
}

func auditPromptThreadID(ctx cmdCtx) string {
	if ctx.inThread {
		return ctx.targetID
	}
	return ""
}

func formatAuditTimeline(events []audit.TimelineEvent) string {
	var sb strings.Builder
	sb.WriteString(L.Get("audit.recent_header"))
	for _, evt := range events {
		label := evt.Type
		if evt.Command != "" {
			label += " /" + evt.Command
		}
		if evt.Status != "" {
			label += " [" + evt.Status + "]"
		}
		user := evt.UserID
		if user != "" {
			user = " <@" + user + ">"
		}
		if evt.Type == "message_delete" {
			user = ""
			if evt.OriginalAuthorID != "" {
				user = " original author:<@" + evt.OriginalAuthorID + ">"
			}
		}
		content := strings.TrimSpace(evt.Content)
		if evt.ContentSnippet != "" {
			content = evt.ContentSnippet
		}
		if len([]rune(content)) > 120 {
			content = string([]rune(content)[:120]) + "..."
		}
		sb.WriteString(fmt.Sprintf("\n- `%s` `%s`%s", evt.Kind, label, user))
		if evt.MessageID != "" {
			sb.WriteString(" msg:`" + evt.MessageID + "`")
		}
		if evt.Type == "message_delete_bulk" && evt.DeletedMessageCount > 0 {
			sb.WriteString(fmt.Sprintf(" deleted:%d", evt.DeletedMessageCount))
		}
		if content != "" {
			sb.WriteString(" — " + channel.EscapeDiscordMarkdown(content))
		}
	}
	return sb.String()
}

func (b *Bot) cmdPause(ctx cmdCtx) {
	b.manager.Pause(ctx.targetID)
	if !ctx.inThread {
		b.manager.SetThreadMode(ctx.channelID, false)
	}
	ctx.reply(L.Get("pause.on"))
}

func (b *Bot) cmdBack(ctx cmdCtx) {
	b.manager.Back(ctx.targetID)
	if !ctx.inThread {
		b.manager.SetThreadMode(ctx.channelID, true)
	}
	ctx.reply(L.Get("pause.off"))
}

func (b *Bot) cmdSilent(ctx cmdCtx) {
	arg := strings.ToLower(strings.TrimSpace(ctx.args))
	switch arg {
	case "on", "compact":
		b.manager.SetOutputMode(ctx.targetID, channel.OutputModeCompact)
		ctx.reply(L.Get("silent.compact"))
	case "off", "full":
		b.manager.SetOutputMode(ctx.targetID, channel.OutputModeFull)
		ctx.reply(L.Get("silent.full"))
	case "folded":
		b.manager.SetOutputMode(ctx.targetID, channel.OutputModeFolded)
		ctx.reply(L.Get("silent.folded"))
	case "":
		ctx.reply(L.Getf("silent.status", b.manager.OutputMode(ctx.targetID)))
	default:
		ctx.reply(L.Get("silent.usage"))
	}
}

func (b *Bot) cmdThreadMode(ctx cmdCtx) {
	target := ctx.channelID
	switch ctx.args {
	case "on":
		b.manager.SetThreadMode(target, true)
		ctx.reply(L.Get("thread_mode.on"))
	case "off":
		b.manager.SetThreadMode(target, false)
		ctx.reply(L.Get("thread_mode.off"))
	default:
		if b.manager.ThreadModeEnabled(target) {
			ctx.reply(L.Get("thread_mode.status.on"))
		} else {
			ctx.reply(L.Get("thread_mode.status.off"))
		}
	}
}

func (b *Bot) cmdWebhook(ctx cmdCtx) {
	mention := b.botMentionSyntax()
	switch strings.ToLower(strings.TrimSpace(ctx.args)) {
	case "on":
		if !b.userCanManageAuditTarget(b.discord, ctx.userID, ctx.targetID) {
			ctx.reply(L.Get("webhook.forbidden"))
			return
		}
		b.manager.SetWebhookListen(ctx.channelID, true)
		ctx.reply(L.Getf("webhook.on", mention, mention))
	case "off":
		if !b.userCanManageAuditTarget(b.discord, ctx.userID, ctx.targetID) {
			ctx.reply(L.Get("webhook.forbidden"))
			return
		}
		b.manager.SetWebhookListen(ctx.channelID, false)
		ctx.reply(L.Getf("webhook.off", mention))
	case "", "status":
		if b.manager.WebhookListenEnabled(ctx.channelID) {
			ctx.reply(L.Getf("webhook.status.on", mention, mention))
		} else {
			ctx.reply(L.Getf("webhook.status.off", mention))
		}
	default:
		ctx.reply(L.Get("webhook.usage"))
	}
}

func (b *Bot) botMentionSyntax() string {
	if b != nil && b.discord != nil && b.discord.State != nil && b.discord.State.User != nil && b.discord.State.User.ID != "" {
		return "<@" + b.discord.State.User.ID + ">"
	}
	return "<@BOT_ID>"
}

func (b *Bot) cmdModels(ctx cmdCtx) {
	var (
		msg string
		err error
	)
	if ctx.inThread {
		msg, err = b.manager.ListThreadModels(ctx.targetID, ctx.channelID)
	} else {
		msg, err = b.manager.ListModels(ctx.channelID)
	}
	if err != nil {
		ctx.reply(commandError(err))
		return
	}
	replyLongWithMetadata(ctx, msg, map[string]any{"model_count_response": true})
}

func (b *Bot) cmdUsage(ctx cmdCtx) {
	userID := usageUserIDFromArgs(ctx.args, ctx.userID)
	report, err := b.manager.UsageReport(ctx.guildID, ctx.channelID, userID, 0)
	if err != nil {
		ctx.reply(commandError(err))
		return
	}
	replyLongWithMetadata(ctx, formatUsageReport(report, userID), map[string]any{"usage_users": len(report.Rows)})
}

func (b *Bot) usageReportArgsForRequester(ds *discordgo.Session, requesterID, targetID, requestedUserID string) (string, bool) {
	requesterID = strings.TrimSpace(requesterID)
	requestedUserID = strings.TrimSpace(requestedUserID)
	if requesterID == "" {
		return "", false
	}
	if requestedUserID == "" {
		if b.userCanManageUsageGuild(ds, requesterID, targetID) {
			return "", true
		}
		return requesterID, true
	}
	if requestedUserID == requesterID || b.userCanManageUsageGuild(ds, requesterID, targetID) {
		return requestedUserID, true
	}
	return "", false
}

func usageUserIDFromArgs(args, selfID string) string {
	args = strings.TrimSpace(args)
	if args == "" || strings.EqualFold(args, "top") || strings.EqualFold(args, "all") {
		return ""
	}
	if strings.EqualFold(args, "me") || strings.EqualFold(args, "self") {
		return selfID
	}
	if strings.HasPrefix(args, "<@") && strings.HasSuffix(args, ">") {
		id := strings.TrimSuffix(strings.TrimPrefix(args, "<@"), ">")
		id = strings.TrimPrefix(id, "!")
		if _, err := strconv.ParseUint(id, 10, 64); err == nil {
			return id
		}
	}
	if _, err := strconv.ParseUint(args, 10, 64); err == nil {
		return args
	}
	return ""
}

func formatUsageReport(report channel.UsageReport, userID string) string {
	var sb strings.Builder
	sb.WriteString(L.Get("usage.report.title") + "\n")
	sb.WriteString(L.Getf("usage.report.through", report.GeneratedAt.Format("2006-01-02 15:04"), report.Location.String()) + "\n")
	sb.WriteString(L.Getf("usage.report.range",
		report.DayStart.Format("01-02 15:04"), report.WeekStart.Format("01-02 15:04"), report.MonthStart.Format("01-02 15:04")))
	if len(report.Rows) == 0 {
		if userID != "" {
			sb.WriteString("\n" + L.Get("usage.report.no_user_records"))
		} else {
			sb.WriteString("\n" + L.Get("usage.report.no_records"))
		}
		return sb.String()
	}
	sb.WriteString("\n")
	sb.WriteString(L.Getf("usage.report.bot_totals",
		report.Totals.DayCredits, report.Totals.DayCostUSD, report.Totals.DayTurns,
		report.Totals.WeekCredits, report.Totals.WeekCostUSD, report.Totals.WeekTurns,
		report.Totals.MonthCredits, report.Totals.MonthCostUSD, report.Totals.MonthTurns))
	sb.WriteString("\n")
	for i, row := range report.Rows {
		name := row.Username
		if name == "" {
			name = row.UserID
		}
		if name == "" {
			name = L.Get("usage.report.unattributed_user")
		}
		if userID == "" {
			if row.UserID == "" {
				sb.WriteString(fmt.Sprintf("`%d.` %s\n", i+1, name))
			} else {
				sb.WriteString(fmt.Sprintf("`%d.` <@%s> %s\n", i+1, row.UserID, name))
			}
		} else if row.UserID == "" {
			sb.WriteString(name + "\n")
		} else {
			sb.WriteString(fmt.Sprintf("<@%s> %s\n", row.UserID, name))
		}
		sb.WriteString(L.Getf("usage.report.row",
			row.DayCredits, row.DayTurns, row.WeekCredits, row.WeekTurns, row.MonthCredits, row.MonthTurns))
		sb.WriteString("\n")
		if row.DayCostUSD > 0 || row.WeekCostUSD > 0 || row.MonthCostUSD > 0 {
			sb.WriteString(L.Getf("usage.report.cost_usd", row.DayCostUSD, row.WeekCostUSD, row.MonthCostUSD) + "\n")
		}
		if row.MonthTurns > row.MeteredMonthTurns {
			sb.WriteString(L.Getf("usage.report.unmetered", row.MonthTurns-row.MeteredMonthTurns) + "\n")
		}
	}
	if userID == "" {
		sb.WriteString(L.Getf("usage.report.count", len(report.Rows), report.Totals.MonthTurns) + "\n")
	}
	return sb.String()
}

func (b *Bot) cmdResume(ctx cmdCtx) {
	var (
		result channel.SessionResumeResult
		err    error
	)
	if ctx.inThread {
		result, err = b.manager.ResumeThreadAgent(ctx.targetID, ctx.channelID)
	} else {
		result, err = b.manager.Resume(ctx.channelID)
	}
	if err != nil {
		ctx.reply(sessionCommandError(err))
		return
	}
	ctx.reply(formatSessionResumeResult(result))
}

func (b *Bot) cmdSession(ctx cmdCtx) {
	action := strings.TrimSpace(ctx.args)
	if action == "" {
		action = "list"
	}
	fields := strings.Fields(action)
	switch fields[0] {
	case "list":
		replyLongWithMetadata(ctx, formatSessionList(b.manager.ListStoredSessions()), map[string]any{"session_list": true})
	case "resume":
		if len(fields) > 1 {
			ctx.reply(L.Get("session.resume_id_unsupported"))
			return
		}
		b.cmdResume(ctx)
	default:
		ctx.reply(L.Get("session.usage"))
	}
}

func sessionCommandError(err error) string {
	switch {
	case errors.Is(err, channel.ErrNoSavedSession):
		return L.Get("session.no_saved")
	case errors.Is(err, channel.ErrSessionBusy):
		return L.Get("session.busy")
	default:
		return commandError(err)
	}
}

func formatSessionResumeResult(result channel.SessionResumeResult) string {
	statusKey := "session.resumed"
	if result.AlreadyLive {
		statusKey = "session.already_live"
	} else if result.ReuseMethod == "new" || result.ReuseMethod == "" {
		statusKey = "session.resumed_new"
	}
	scope := L.Get("session.scope_channel")
	if result.Thread {
		scope = L.Get("session.scope_thread")
	}
	return L.Getf(statusKey, scope, shortSessionID(result.SessionID), result.Engine, displayOrDefault(result.Model), result.CWD)
}

func formatSessionList(sessions []channel.SessionView) string {
	if len(sessions) == 0 {
		return L.Get("session.list_empty")
	}
	var sb strings.Builder
	sb.WriteString(L.Getf("session.list_header", len(sessions)))
	for i, sess := range sessions {
		active := L.Get("session.inactive")
		if sess.Active {
			active = L.Get("session.active")
		}
		target := formatSessionTarget(sess)
		sb.WriteString(L.Getf("session.list_row", i+1, active, sess.TargetType, target, shortSessionID(sess.SessionID), sess.Engine, displayOrDefault(sess.Model), sess.CWD))
	}
	return sb.String()
}

func formatSessionTarget(sess channel.SessionView) string {
	target := formatDiscordTargetMention(sess.TargetID)
	if sess.TargetType == "thread" && strings.TrimSpace(sess.ParentChannelID) != "" {
		return target + " ← " + formatDiscordTargetMention(sess.ParentChannelID)
	}
	return target
}

func formatDiscordTargetMention(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return L.Get("session.target_unknown")
	}
	return "<#" + id + "> (`" + shortSessionID(id) + "`)"
}

func shortSessionID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) <= 8 {
		return id
	}
	return id[:8] + "…"
}

func displayOrDefault(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "default"
	}
	return value
}

func (b *Bot) cmdDoctor(ctx cmdCtx) {
	runCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	replyLong(ctx.reply, b.doctor(runCtx, ctx.channelID, ctx.targetID))
}

func (b *Bot) doctor(ctx context.Context, channelID, targetID string) string {
	var sb strings.Builder
	sb.WriteString(b.manager.Doctor(ctx))

	sb.WriteString("\n" + L.Get("doctor.discord.header"))
	if b.discord == nil {
		sb.WriteString(L.Get("doctor.discord.session_not_initialized"))
	} else {
		if b.discord.State != nil && b.discord.State.User != nil {
			sb.WriteString(L.Getf("doctor.discord.bot_user.ok", b.discord.State.User.String()))
		} else if u, err := b.discord.User("@me"); err != nil {
			sb.WriteString(L.Getf("doctor.discord.bot_user.error", err.Error()))
		} else {
			sb.WriteString(L.Getf("doctor.discord.bot_user.ok", u.String()))
		}

		if b.guildID == "" {
			sb.WriteString(L.Get("doctor.discord.guild_restriction.empty"))
		} else if b.discord.State != nil {
			if g, err := b.discord.State.Guild(b.guildID); err == nil && g != nil {
				sb.WriteString(L.Getf("doctor.discord.guild.ok", g.Name, b.guildID))
			} else if g, err := b.discord.Guild(b.guildID); err != nil {
				sb.WriteString(L.Getf("doctor.discord.guild.error", err.Error()))
			} else {
				sb.WriteString(L.Getf("doctor.discord.guild.ok", g.Name, b.guildID))
			}
		} else if g, err := b.discord.Guild(b.guildID); err != nil {
			sb.WriteString(L.Getf("doctor.discord.guild.error", err.Error()))
		} else {
			sb.WriteString(L.Getf("doctor.discord.guild.ok", g.Name, b.guildID))
		}
	}
	sb.WriteString(b.gatewayDoctorSummary())
	sb.WriteString(b.opsReportDoctorSummary())

	sb.WriteString(b.doctorDiscordPermissions(channelID, targetID))
	sb.WriteString(b.doctorBotPeers(targetID))
	sb.WriteString(b.doctorThreadListenSnapshot(targetID))
	sb.WriteString(b.doctorConversationLease(targetID))
	sb.WriteString(b.manager.A2APeerTrustSummary(ctx))

	sb.WriteString("\n")
	sb.WriteString(b.manager.MCPStatusChecklist(channelID))

	return sb.String()
}

func (b *Bot) doctorDiscordPermissions(channelID, targetID string) string {
	var sb strings.Builder
	if b.discord == nil || b.discord.State == nil || b.discord.State.User == nil {
		return ""
	}
	selfID := b.discord.State.User.ID
	if targetID == "" {
		targetID = channelID
	}
	if targetID != "" {
		sb.WriteString("\n**" + L.Get("doctor.discord.permissions.title") + "**\n")
		sb.WriteString(b.doctorCurrentTargetPermissionSet(L.Get("doctor.discord.permissions.current_target"), selfID, targetID))
	}
	if channelID != "" && channelID != targetID {
		sb.WriteString(b.doctorPermissionSet(L.Get("doctor.discord.permissions.parent_channel"), selfID, channelID, []permissionCheck{
			{name: L.Get("doctor.discord.permissions.view_channel"), bit: discordgo.PermissionViewChannel},
			{name: L.Get("doctor.discord.permissions.send_messages"), bit: discordgo.PermissionSendMessages},
			{name: L.Get("doctor.discord.permissions.read_history"), bit: discordgo.PermissionReadMessageHistory},
			{name: L.Get("doctor.discord.permissions.create_public_threads"), bit: discordgo.PermissionCreatePublicThreads},
		}))
	} else if channelID != "" {
		sb.WriteString(b.doctorPermissionSet(L.Get("doctor.discord.permissions.thread_creation"), selfID, channelID, []permissionCheck{
			{name: L.Get("doctor.discord.permissions.create_public_threads"), bit: discordgo.PermissionCreatePublicThreads},
		}))
	}
	return sb.String()
}

func (b *Bot) doctorCurrentTargetPermissionSet(label, userID, targetID string) string {
	result, err := discordperm.Resolve(b.discord, userID, targetID)
	if err != nil {
		return L.Getf("doctor.discord.permissions.error", label, targetID, localizedDiscordPermissionError(err)) + "\n"
	}
	checks := []permissionCheck{
		{name: L.Get("doctor.discord.permissions.view_channel"), bit: discordgo.PermissionViewChannel},
	}
	if result.Kind == discordperm.TargetPublicThread || result.Kind == discordperm.TargetPrivateThread {
		checks = append(checks, permissionCheck{name: L.Get("doctor.discord.permissions.send_in_threads"), bit: discordgo.PermissionSendMessagesInThreads})
	} else {
		checks = append(checks, permissionCheck{name: L.Get("doctor.discord.permissions.send_messages"), bit: discordgo.PermissionSendMessages})
	}
	checks = append(checks, permissionCheck{name: L.Get("doctor.discord.permissions.read_history"), bit: discordgo.PermissionReadMessageHistory})
	return doctorPermissionResult(label, targetID, result, checks)
}

type permissionCheck struct {
	name string
	bit  int64
}

func (b *Bot) doctorPermissionSet(label, userID, channelID string, checks []permissionCheck) string {
	result, err := discordperm.Resolve(b.discord, userID, channelID)
	if err != nil {
		return L.Getf("doctor.discord.permissions.error", label, channelID, localizedDiscordPermissionError(err)) + "\n"
	}
	return doctorPermissionResult(label, channelID, result, checks)
}

func doctorPermissionResult(label, channelID string, result discordperm.Result, checks []permissionCheck) string {
	var missing []string
	for _, check := range checks {
		if result.Missing(check.bit) != 0 {
			missing = append(missing, check.name)
		}
	}
	if len(missing) > 0 {
		return L.Getf("doctor.discord.permissions.missing", label, channelID, strings.Join(missing, ", ")) + "\n"
	}
	return L.Getf("doctor.discord.permissions.ok", label, channelID) + "\n"
}

func localizedDiscordPermissionError(err error) string {
	if err == nil {
		return L.Get("doctor.discord.permissions.reason.unknown")
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "discord session unavailable"):
		return L.Get("doctor.discord.permissions.reason.session_unavailable")
	case strings.Contains(message, "discord user and target are required"),
		strings.Contains(message, "target is not a guild channel"):
		return L.Get("doctor.discord.permissions.reason.invalid_target")
	case strings.Contains(message, "thread parent is unavailable"),
		strings.Contains(message, "resolve thread parent"):
		return L.Get("doctor.discord.permissions.reason.parent_unavailable")
	case strings.Contains(message, "resolve private thread membership"):
		return L.Get("doctor.discord.permissions.reason.membership_unavailable")
	case strings.Contains(message, "resolve target channel"):
		return L.Get("doctor.discord.permissions.reason.target_unavailable")
	case strings.Contains(message, "resolve effective permissions"):
		return L.Get("doctor.discord.permissions.reason.permissions_unavailable")
	default:
		return L.Get("doctor.discord.permissions.reason.unknown")
	}
}

func (b *Bot) doctorThreadListenSnapshot(targetID string) string {
	if b.manager == nil {
		return ""
	}
	metadata, ok := b.manager.ThreadListenMetadataFor(targetID)
	if !ok {
		return ""
	}
	template := "doctor.thread_listen.snapshot"
	if metadata.Source == channel.ThreadListenSourceLegacyUnknown {
		template = "doctor.thread_listen.snapshot_legacy"
	}
	return L.Getf(
		template,
		localizedThreadListenMode(metadata.Mode),
		localizedThreadListenSource(metadata.Source),
		localizedThreadListenReason(metadata.Reason),
		metadata.PolicyVersion,
	) + "\n"
}

func localizedThreadListenMode(mode string) string {
	switch mode {
	case "mention":
		return L.Get("doctor.thread_listen.mode.mention")
	case "full":
		return L.Get("doctor.thread_listen.mode.full")
	default:
		return L.Get("doctor.thread_listen.unknown")
	}
}

func localizedThreadListenSource(source channel.ThreadListenSource) string {
	switch source {
	case channel.ThreadListenSourceGatewayEvent:
		return L.Get("doctor.thread_listen.source.gateway_event")
	case channel.ThreadListenSourceBotJob:
		return L.Get("doctor.thread_listen.source.bot_job")
	case channel.ThreadListenSourceExplicit:
		return L.Get("doctor.thread_listen.source.explicit")
	case channel.ThreadListenSourceLegacyUnknown:
		return L.Get("doctor.thread_listen.source.legacy_unknown")
	default:
		return L.Get("doctor.thread_listen.unknown")
	}
}

func localizedThreadListenReason(reason string) string {
	switch reason {
	case "", "open":
		return L.Get("doctor.thread_listen.reason.open")
	case "paused":
		return L.Get("doctor.thread_listen.reason.paused")
	case "thread_mode_off":
		return L.Get("doctor.thread_listen.reason.thread_mode_off")
	case "multi_bot":
		return L.Get("doctor.thread_listen.reason.multi_bot")
	case "thread_inherit":
		return L.Get("doctor.thread_listen.reason.thread_inherit")
	case "multi_bot_parent_paused":
		return L.Get("doctor.thread_listen.reason.multi_bot_parent_paused")
	case "thread_snapshot_mention":
		return L.Get("doctor.thread_listen.reason.thread_snapshot_mention")
	case "explicit":
		return L.Get("doctor.thread_listen.reason.explicit")
	case "legacy_unknown":
		return L.Get("doctor.thread_listen.reason.legacy_unknown")
	default:
		return L.Get("doctor.thread_listen.unknown")
	}
}

func (b *Bot) doctorBotPeers(targetID string) string {
	var sb strings.Builder
	sb.WriteString("\n**" + L.Get("doctor.bot_peers.title") + "**\n")
	peers := b.peerSnapshot()
	if len(peers) == 0 {
		sb.WriteString(L.Get("doctor.bot_peers.not_configured") + "\n")
		sb.WriteString(L.Get("doctor.bot_peers.channel_mode_open") + "\n")
		return sb.String()
	}
	selfID := ""
	if b.discord != nil && b.discord.State != nil && b.discord.State.User != nil {
		selfID = b.discord.State.User.ID
	}
	for _, p := range peers {
		mention := p.Mention()
		if roleMention := p.RoleMention(); roleMention != "" {
			if mention == "" {
				mention = roleMention
			} else {
				mention += " role " + roleMention
			}
		}
		sb.WriteString(L.Getf("doctor.bot_peers.peer", p.Name, mention, p.ID) + "\n")
	}
	if diag, multiBot := b.channelMultiBotTrigger(b.discord, targetID, selfID); multiBot {
		if b.manager != nil && b.manager.HasFullListenOverride(targetID) {
			sb.WriteString(L.Get("doctor.bot_peers.mode_open_override") + "\n")
			return sb.String()
		}
		peerID := diag.Peer.ID
		if peerID == "" {
			peerID = "role-only"
		}
		sb.WriteString(L.Getf("doctor.bot_peers.trigger", diag.Peer.Name, peerID, diag.Presence) + "\n")
		sb.WriteString(L.Get("doctor.bot_peers.mode_multi_bot_mention") + "\n")
	} else {
		if b.multiBotMode(selfID) {
			sb.WriteString(L.Get("doctor.bot_peers.no_channel_trigger") + "\n")
		}
		sb.WriteString(L.Get("doctor.bot_peers.mode_open") + "\n")
	}
	return sb.String()
}

func (b *Bot) doctorConversationLease(targetID string) string {
	if b.manager == nil || strings.TrimSpace(targetID) == "" {
		return ""
	}
	status := b.manager.ConversationLeaseStatus(targetID, time.Now())
	if !status.RoomActive && status.Participants == 0 && status.ReplyAnchors == 0 {
		return L.Get("doctor.conversation_lease.inactive") + "\n"
	}
	roomState := L.Get("doctor.conversation_lease.room.inactive")
	if status.RoomActive {
		roomState = L.Get("doctor.conversation_lease.room.active")
	}
	return L.Getf(
		"doctor.conversation_lease.active",
		roomState,
		status.Participants,
		status.ReplyAnchors,
		textutil.FormatUptime(status.Remaining),
	) + "\n"
}

func doctorEnvLine(label, key, unset string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return "⚠️ " + label + ": " + unset + "\n"
	}
	return "✅ " + label + ": `" + value + "`\n"
}

// --- Commands with different channel/thread behavior ---

func (b *Bot) cmdHelp(ctx cmdCtx) {
	ctx.reply(usageMessage())
}

func (b *Bot) cmdRestart(ctx cmdCtx) {
	if channelOnly(ctx) {
		return
	}
	stopped := b.manager.RestartChannelRuntimes(ctx.channelID)
	ctx.reply(L.Getf("restart.success", stopped))
}

func (b *Bot) cmdReset(ctx cmdCtx) {
	if ctx.inThread {
		if err := b.manager.ResetThreadAgent(ctx.targetID); err != nil {
			ctx.reply(L.Getf("error.reset_failed", commandErrorString(err)))
		} else {
			ctx.reply(L.Get("reset.success"))
		}
		return
	}
	ctx.reply(L.Get("reset.resetting"))
	if err := b.manager.Reset(ctx.channelID); err != nil {
		ctx.reply(L.Getf("error.reset_failed", commandErrorString(err)))
	} else {
		ctx.reply(L.Get("reset.success"))
	}
}

func (b *Bot) cmdCancel(ctx cmdCtx) {
	if ctx.inThread {
		if err := b.manager.CancelThreadAgent(ctx.targetID); err != nil {
			ctx.reply(L.Getf("error.cancel_failed", commandErrorString(err)))
		} else {
			ctx.reply(L.Get("cancel.success"))
		}
		return
	}
	if err := b.manager.Cancel(ctx.channelID); err != nil {
		ctx.reply(L.Getf("error.cancel_failed", commandErrorString(err)))
	} else {
		ctx.reply(L.Get("cancel.success"))
	}
}

func (b *Bot) cmdInterrupt(ctx cmdCtx) {
	if ctx.inThread {
		if err := b.manager.InterruptThreadAgent(ctx.targetID); err != nil {
			ctx.reply(L.Getf("error.interrupt_failed", commandErrorString(err)))
		} else {
			ctx.reply(L.Get("interrupt.success"))
		}
		return
	}
	if err := b.manager.Interrupt(ctx.channelID); err != nil {
		ctx.reply(L.Getf("error.interrupt_failed", commandErrorString(err)))
	} else {
		ctx.reply(L.Get("interrupt.success"))
	}
}

func (b *Bot) cmdCompact(ctx cmdCtx) {
	var result channel.AgentCommandResult
	var err error
	if ctx.inThread {
		result, err = b.manager.SendCommandThreadResultForUser(ctx.targetID, "/compact", ctx.guildID, ctx.userID)
	} else {
		result, err = b.manager.SendCommandResultForUser(ctx.channelID, "/compact", ctx.guildID, ctx.userID)
	}
	if err != nil {
		b.recordAgentCommandUsage(ctx, "/compact", result, "error")
		if result.Executed {
			replyLongWithMetadata(ctx, agentCommandError(err, result), agentCommandMetadata(result, "error"))
		} else if strings.TrimSpace(result.Response) != "" {
			ctx.reply(result.Response)
		} else {
			ctx.reply(commandError(err))
		}
	} else {
		resp := result.Response
		if resp == "" {
			resp = L.Get("compact.success")
		}
		replyLongWithMetadata(ctx, "✅ "+channel.AppendMetricsFooter(resp, result.Metrics), agentCommandMetadata(result, "success"))
		b.recordAgentCommandUsage(ctx, "/compact", result, "success")
	}
}

func (b *Bot) cmdClear(ctx cmdCtx) {
	var result channel.AgentCommandResult
	var err error
	localThreadOnly := false
	if ctx.inThread {
		result, err = b.manager.SendCommandThreadResultForUser(ctx.targetID, "/clear", ctx.guildID, ctx.userID)
		if err == nil || errors.Is(err, channel.ErrNoThreadAgent) {
			if clearErr := b.manager.ClearThreadHistory(ctx.targetID, ctx.channelID); clearErr != nil {
				log.Printf("[clear] thread history clear failed thread=%s parent=%s: %v", ctx.targetID, ctx.channelID, clearErr)
				if err == nil {
					err = clearErr
				}
			} else if errors.Is(err, channel.ErrNoThreadAgent) {
				err = nil
				localThreadOnly = true
			}
		}
	} else {
		result, err = b.manager.SendCommandResultForUser(ctx.channelID, "/clear", ctx.guildID, ctx.userID)
		if err == nil {
			b.manager.ClearHistory(ctx.channelID)
		}
	}
	if err != nil {
		b.recordAgentCommandUsage(ctx, "/clear", result, "error")
		if result.Executed {
			replyLongWithMetadata(ctx, agentCommandError(err, result), agentCommandMetadata(result, "error"))
		} else if strings.TrimSpace(result.Response) != "" {
			ctx.reply(result.Response)
		} else {
			ctx.reply(commandError(err))
		}
	} else {
		resp := result.Response
		if resp == "" {
			if localThreadOnly {
				resp = L.Get("clear.thread_local_success")
			} else if ctx.inThread {
				resp = L.Get("clear.thread_success")
			} else {
				resp = L.Get("clear.success")
			}
		} else if ctx.inThread {
			resp += "\n\n" + L.Get("clear.thread_scope_note")
		}
		replyLongWithMetadata(ctx, "✅ "+channel.AppendMetricsFooter(resp, result.Metrics), agentCommandMetadata(result, "success"))
		b.recordAgentCommandUsage(ctx, "/clear", result, "success")
	}
}

func (b *Bot) recordAgentCommandUsage(ctx cmdCtx, command string, result channel.AgentCommandResult, status string) {
	if !result.Executed {
		return
	}
	targetChannelID := ctx.channelID
	threadID := ""
	if ctx.inThread {
		threadID = ctx.targetID
	}
	engine := result.Engine
	if strings.TrimSpace(engine) == "" {
		if ctx.inThread {
			engine = b.manager.ThreadEngine(ctx.targetID, ctx.channelID)
		} else {
			engine = b.manager.ChannelEngine(ctx.channelID)
		}
	}
	if err := b.manager.RecordUsage(channel.UsageRecord{
		GuildID:       ctx.guildID,
		ChannelID:     targetChannelID,
		ThreadID:      threadID,
		UserID:        ctx.userID,
		Username:      ctx.username,
		MessageID:     ctx.messageID,
		InteractionID: ctx.interactionID,
		InvocationID:  agentCommandUsageID(ctx),
		Model:         result.Model,
		Engine:        engine,
		Source:        "command:" + strings.TrimPrefix(command, "/"),
		Status:        status,
		MeteringUsage: result.Metrics.MeteringUsage,
		DurationMs:    result.Metrics.TurnDurationMs,
		ContextUsage:  result.Metrics.ContextUsage,
	}); err != nil {
		log.Printf("[usage] append command failed | command=%s user=%s msg=%s interaction=%s status=%s err=%v",
			command, ctx.userID, ctx.messageID, ctx.interactionID, status, err)
		return
	}
}

func agentCommandMetadata(result channel.AgentCommandResult, status string) map[string]any {
	metadata := channel.MetricsMetadata(result.Metrics)
	if result.Model != "" {
		metadata["model"] = result.Model
	}
	metadata["agent_executed"] = result.Executed
	if status != "" {
		metadata["agent_status"] = status
	}
	return metadata
}

func agentCommandError(err error, result channel.AgentCommandResult) string {
	return channel.AppendMetricsFooter(commandError(err), result.Metrics)
}

func agentCommandUsageID(ctx cmdCtx) string {
	if ctx.interactionID != "" {
		return ctx.interactionID
	}
	return ctx.messageID
}

func (b *Bot) cmdAgent(ctx cmdCtx) {
	if channelOnly(ctx) {
		return
	}
	if ctx.args == "" {
		// List available modes
		var current string
		var modes []acp.ModeEntry
		if ctx.inThread {
			current, modes = b.manager.ThreadAgentModes(ctx.targetID)
		} else {
			current, modes = b.manager.AgentModes(ctx.channelID)
		}
		if modes == nil {
			ctx.reply(L.Get("agent.no_session"))
			return
		}
		var sb strings.Builder
		sb.WriteString(L.Get("agent.modes.header"))
		for _, m := range modes {
			marker := " "
			if m.ID == current {
				marker = "▸"
			}
			sb.WriteString(fmt.Sprintf("%s `%s` — %s\n", marker, m.ID, m.Description))
		}
		sb.WriteString(L.Get("agent.modes.footer"))
		ctx.reply(sb.String())
		return
	}
	// Switch mode
	var err error
	if ctx.inThread {
		err = b.manager.SwitchThreadMode(ctx.targetID, ctx.args)
	} else {
		err = b.manager.SwitchMode(ctx.channelID, ctx.args)
	}
	if err != nil {
		ctx.reply(L.Getf("agent.mode_switch_failed", err.Error()))
	} else {
		ctx.reply(L.Getf("agent.mode_switched", ctx.args))
	}
}

func (b *Bot) cmdThinking(ctx cmdCtx) {
	var (
		current string
		levels  []acp.SessionConfigSelectOption
		err     error
	)
	if ctx.args == "" {
		if ctx.inThread {
			current, levels, err = b.manager.ThreadAgentThinkingLevels(ctx.targetID)
		} else {
			current, levels, err = b.manager.AgentThinkingLevels(ctx.channelID)
		}
		if err != nil {
			ctx.reply(thinkingCommandError(err))
			return
		}
		var sb strings.Builder
		sb.WriteString(L.Get("thinking.levels.header"))
		for _, level := range levels {
			marker := " "
			if level.Value == current {
				marker = "▸"
			}
			if level.Description == "" {
				sb.WriteString(fmt.Sprintf("%s `%s` — %s\n", marker, level.Value, level.Name))
			} else {
				sb.WriteString(fmt.Sprintf("%s `%s` — %s: %s\n", marker, level.Value, level.Name, level.Description))
			}
		}
		sb.WriteString(L.Get("thinking.levels.footer"))
		ctx.reply(sb.String())
		return
	}

	if ctx.inThread {
		err = b.manager.SwitchThreadThinkingLevel(ctx.targetID, ctx.args)
	} else {
		err = b.manager.SwitchThinkingLevel(ctx.channelID, ctx.args)
	}
	if err != nil {
		ctx.reply(thinkingCommandError(err))
		return
	}
	ctx.reply(L.Getf("thinking.level_switched", ctx.args))
}

func thinkingCommandError(err error) string {
	switch {
	case errors.Is(err, acp.ErrThinkingLevelUnavailable):
		return L.Get("thinking.unsupported")
	case errors.Is(err, channel.ErrNoActiveAgent), errors.Is(err, channel.ErrNoThreadAgent):
		return L.Get("agent.no_session")
	default:
		return L.Get("thinking.level_switch_failed")
	}
}

func (b *Bot) cmdModel(ctx cmdCtx) {
	if ctx.args == "" {
		// Show current model
		if ctx.inThread {
			ctx.reply(b.manager.ThreadModel(ctx.targetID))
		} else {
			ctx.reply(b.manager.Model(ctx.channelID))
		}
		return
	}
	// Switch model
	model := ctx.args
	if ctx.inThread {
		ctx.reply(L.Getf("model.switching", model))
		if err := b.manager.ResetThreadAgentWithModel(ctx.targetID, model); err != nil {
			ctx.reply(L.Getf("error.reset_failed", commandErrorString(err)))
		} else {
			ctx.reply(L.Getf("model.switched", model))
		}
		return
	}
	ctx.reply(L.Getf("model.switching", model))
	restarted, err := b.manager.SwitchModel(ctx.channelID, model)
	if err != nil {
		ctx.reply(L.Getf("error.reset_failed", commandErrorString(err)))
	} else if restarted {
		ctx.reply(L.Getf("model.switched", model))
	} else {
		ctx.reply(L.Getf("model.switched", model))
	}
}

// cmdEngine shows or switches the agent engine (kiro/omp) for the scope.
func (b *Bot) cmdEngine(ctx cmdCtx) {
	enabled := strings.Join(b.manager.EnabledEngines(), ", ")
	if ctx.args == "" {
		current := b.manager.ChannelEngine(ctx.channelID)
		if ctx.inThread {
			current = b.manager.ThreadEngine(ctx.targetID, ctx.channelID)
		}
		ctx.reply(L.Getf("engine.current", current, enabled))
		return
	}
	engine := strings.ToLower(strings.TrimSpace(ctx.args))
	if !channel.ValidEngineName(engine) {
		ctx.reply(L.Getf("engine.unknown", ctx.args))
		return
	}
	if !b.manager.EngineEnabled(engine) {
		ctx.reply(L.Getf("engine.not_enabled", engine, enabled))
		return
	}
	ctx.reply(L.Getf("engine.switching", engine))
	var err error
	if ctx.inThread {
		err = b.manager.SwitchThreadEngine(ctx.targetID, ctx.channelID, engine)
	} else {
		err = b.manager.SwitchEngine(ctx.channelID, engine)
	}
	if err != nil {
		ctx.reply(L.Getf("error.reset_failed", commandErrorString(err)))
		return
	}
	ctx.reply(L.Getf("engine.switched", engine))
}

// --- Thread-only commands ---

func (b *Bot) cmdClose(ctx cmdCtx) {
	if !ctx.inThread {
		ctx.reply(L.Get("error.thread_only"))
		return
	}
	if b.manager.StopThreadAgent(ctx.targetID) {
		ctx.reply(L.Get("thread_agent.closed"))
	} else {
		ctx.reply(L.Get("thread_agent.not_running"))
	}
}

func (b *Bot) cmdCloseThread(ctx cmdCtx) {
	threadID := parseThreadIDArg(ctx.args)
	if threadID == "" {
		ctx.reply(L.Get("thread_agent.close_thread_usage"))
		return
	}
	parentID, active, ok := b.manager.ThreadAgentDetails(threadID)
	if !ok {
		ctx.reply(L.Getf("thread_agent.not_running_thread", threadID))
		return
	}
	if parentID != ctx.channelID {
		ctx.reply(L.Get("thread_agent.close_thread_forbidden"))
		return
	}
	if active {
		ctx.reply(L.Get("thread_agent.close_thread_active"))
		return
	}
	if err := b.validateManagedThread(ctx, threadID, parentID); err != nil {
		ctx.reply(commandError(err))
		return
	}
	if b.manager.StopThreadAgent(threadID) {
		ctx.reply(L.Getf("thread_agent.closed_thread", threadID))
	} else {
		ctx.reply(L.Getf("thread_agent.not_running_thread", threadID))
	}
}

func (b *Bot) validateManagedThread(ctx cmdCtx, threadID, parentID string) error {
	ch, err := b.discordChannel(threadID)
	if err != nil {
		return fmt.Errorf("validate thread: %w", err)
	}
	if ch == nil || !ch.IsThread() {
		return fmt.Errorf("target is not a thread")
	}
	if ctx.guildID != "" && ch.GuildID != "" && ch.GuildID != ctx.guildID {
		return fmt.Errorf("thread belongs to another guild")
	}
	if ch.ParentID != parentID {
		return fmt.Errorf("thread belongs to another parent channel")
	}
	return nil
}

func (b *Bot) discordChannel(channelID string) (*discordgo.Channel, error) {
	if b.discord == nil {
		return nil, fmt.Errorf("discord session unavailable")
	}
	if b.discord.State != nil {
		if ch, err := b.discord.State.Channel(channelID); err == nil && ch != nil {
			return ch, nil
		}
	}
	return b.discord.Channel(channelID)
}

func parseThreadIDArg(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "<#")
	s = strings.TrimSuffix(s, ">")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return s
}

// --- Channel-only commands ---

func (b *Bot) cmdStart(ctx cmdCtx) {
	if channelOnly(ctx) {
		return
	}
	cwd := ctx.args
	if cwd == "" {
		ctx.reply(L.Get("start.usage"))
		return
	}
	ctx.reply(L.Getf("start.starting", cwd))
	if err := b.manager.StartAt(ctx.channelID, cwd); err != nil {
		ctx.reply(commandError(err))
	} else {
		ctx.reply(L.Getf("start.success", cwd))
	}
}

func (b *Bot) cmdCwd(ctx cmdCtx) {
	if channelOnly(ctx) {
		return
	}
	if !b.userCanManageAuditTarget(b.discord, ctx.userID, ctx.targetID) {
		ctx.reply(L.Get("cwd.forbidden"))
		return
	}
	if ctx.args == "" {
		ctx.reply(b.manager.CWD(ctx.channelID))
		return
	}
	if err := b.manager.SetCWD(ctx.channelID, ctx.args); err != nil {
		ctx.reply(commandError(err))
	} else {
		ctx.reply(L.Getf("cwd.set", ctx.args))
	}
}

// --- Memory commands (unified from handleMemoryCommand + handleMemorySlash) ---

func (b *Bot) cmdMemory(ctx cmdCtx) {
	if ctx.inThread {
		ctx.reply(L.Get("memory.parent_scope"))
	}
	action, value := parseActionValue(ctx.args)
	switch action {
	case "", "list":
		entries := b.manager.MemoryList(ctx.channelID)
		if len(entries) == 0 {
			ctx.reply(L.Get("memory.empty"))
			return
		}
		var sb strings.Builder
		sb.WriteString(L.Get("memory.list_header"))
		for i, e := range entries {
			sb.WriteString(fmt.Sprintf("`%d.` %s\n", i+1, e))
		}
		ctx.reply(sb.String())
	case "add":
		if value == "" {
			ctx.reply(L.Get("memory.usage"))
			return
		}
		if err := b.manager.MemoryAdd(ctx.channelID, value); err != nil {
			ctx.reply(L.Getf("error.save_failed", err.Error()))
			return
		}
		ctx.reply(L.Getf("memory.added", value))
	case "remove":
		idx, err := strconv.Atoi(value)
		if err != nil {
			ctx.reply(L.Get("memory.usage"))
			return
		}
		if err := b.manager.MemoryRemove(ctx.channelID, idx-1); err != nil {
			ctx.reply(commandError(err))
			return
		}
		ctx.reply(L.Getf("memory.removed", idx))
	case "clear":
		if err := b.manager.MemoryClear(ctx.channelID); err != nil {
			ctx.reply(commandError(err))
			return
		}
		ctx.reply(L.Get("memory.cleared"))
	default:
		ctx.reply(L.Get("memory.usage"))
	}
}

func (b *Bot) cmdFlashMemory(ctx cmdCtx) {
	if ctx.inThread {
		ctx.reply(L.Get("flashmemory.parent_scope"))
	}
	action, value := parseActionValue(ctx.args)
	switch action {
	case "", "list":
		entries := b.manager.FlashMemoryList(ctx.channelID)
		if len(entries) == 0 {
			ctx.reply(L.Get("flashmemory.empty"))
			return
		}
		var sb strings.Builder
		sb.WriteString(L.Get("flashmemory.list_header"))
		for i, e := range entries {
			sb.WriteString(fmt.Sprintf("`%d.` %s\n", i+1, e))
		}
		ctx.reply(sb.String())
	case "add":
		if value == "" {
			ctx.reply(L.Get("flashmemory.usage"))
			return
		}
		b.manager.FlashMemoryAdd(ctx.channelID, value)
		ctx.reply(L.Getf("flashmemory.added", value))
	case "remove":
		idx, err := strconv.Atoi(value)
		if err != nil {
			ctx.reply(L.Get("flashmemory.usage"))
			return
		}
		if err := b.manager.FlashMemoryRemove(ctx.channelID, idx-1); err != nil {
			ctx.reply(commandError(err))
			return
		}
		ctx.reply(L.Getf("flashmemory.removed", idx))
	case "clear":
		b.manager.FlashMemoryClear(ctx.channelID)
		ctx.reply(L.Get("flashmemory.cleared"))
	default:
		ctx.reply(L.Get("flashmemory.usage"))
	}
}

// parseActionValue splits "add some text" into ("add", "some text").
// For slash commands, pass "action value" directly.
func parseActionValue(args string) (action, value string) {
	args = strings.TrimSpace(args)
	if args == "" {
		return "", ""
	}
	parts := strings.SplitN(args, " ", 2)
	action = parts[0]
	if len(parts) > 1 {
		value = strings.TrimSpace(parts[1])
	}
	return
}
