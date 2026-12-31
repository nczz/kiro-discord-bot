package botmcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/bwmarrin/discordgo"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/heartbeat"
	"github.com/nczz/kiro-discord-bot/internal/botegress"
	"github.com/nczz/kiro-discord-bot/internal/channelmeta"
	"github.com/nczz/kiro-discord-bot/internal/cronpolicy"
	"github.com/nczz/kiro-discord-bot/internal/discordmention"
	"github.com/nczz/kiro-discord-bot/internal/secrets"
	"github.com/nczz/kiro-discord-bot/internal/timectx"
	"github.com/nczz/kiro-discord-bot/internal/usagerange"
	"github.com/robfig/cron/v3"
	"io"
	"log"
	_ "modernc.org/sqlite"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Run starts the built-in bot tools MCP server over stdio.
func Run() error {
	return server.ServeStdio(NewServerFromEnv(), server.WithErrorLogger(log.New(os.Stderr, "[mcp-bot] ", log.LstdFlags)))
}

const (
	ToolDataSummary         = "bot_data_summary"
	ToolListChannelData     = "bot_list_channel_data"
	ToolCurrentTime         = "bot_current_time"
	ToolResolveDateRange    = "bot_resolve_date_range"
	ToolResolveMentions     = "bot_resolve_mentions"
	ToolSendMessage         = "bot_send_message"
	ToolSendFile            = "bot_send_file"
	ToolSendImageURL        = "bot_send_image_url"
	ToolQueryChannelHistory = "bot_query_channel_history"
	ToolMemoryList          = "bot_memory_list"
	ToolMemoryAdd           = "bot_memory_add"
	ToolMemoryRemove        = "bot_memory_remove"
	ToolMemoryClear         = "bot_memory_clear"
	ToolCreateCron          = "bot_create_cron"
	ToolUpdateCron          = "bot_update_cron"
	ToolCreateReminder      = "bot_create_reminder"
	ToolUpdateReminder      = "bot_update_reminder"
	ToolListCron            = "bot_list_cron"
	ToolDeleteCron          = "bot_delete_cron"
	ToolCreateMonitor       = "bot_create_monitor"
	ToolUpdateMonitor       = "bot_update_monitor"
	ToolListMonitor         = "bot_list_monitor"
	ToolDeleteMonitor       = "bot_delete_monitor"
	ToolQueryAudit          = "bot_query_audit"
	ToolQueryUsage          = "bot_query_usage"
)

// DefaultSafeToolNames returns the bot-tools allowlist enabled during first channel setup.
// New tools must opt into this list deliberately; being non-destructive is not enough.
func DefaultSafeToolNames() []string {
	return DefaultSafeToolNamesForA2A(false)
}

func DefaultSafeToolNamesForA2A(a2aEnabled bool) []string {
	tools := []string{
		ToolDataSummary,
		ToolListChannelData,
		ToolCurrentTime,
		ToolResolveDateRange,
		ToolResolveMentions,
		ToolListCron,
		ToolSendFile,
		ToolSendImageURL,
		ToolQueryChannelHistory,
		ToolQueryUsage,
		ToolMemoryList,
		ToolMemoryAdd,
		ToolSkillsSearch,
		ToolSkillsEffectiveList,
		ToolSkillGet,
		ToolSkillsServerSearch,
		ToolSkillsServerGet,
		ToolSkillsServerInventory,
		ToolSkillsServerEffectiveForChannel,
		ToolCreateCron,
		ToolUpdateCron,
		ToolCreateReminder,
		ToolUpdateReminder,
		ToolListMonitor,
		ToolCreateMonitor,
		ToolUpdateMonitor,
	}
	if a2aEnabled {
		tools = append(tools,
			ToolA2APeers,
			ToolA2ATaskStatus,
			ToolA2ATrustPeer,
			ToolA2ADelegate,
			ToolA2ACancel,
			ToolA2AInputReply,
			ToolA2AAuthReply,
		)
	}
	return tools
}

// AuditPromptToolNames returns the private, temporary bot-tools allowlist used
// only for manager-authorized /audit prompt investigations.
func AuditPromptToolNames() []string {
	return []string{ToolQueryAudit}
}

type ServerOptions struct {
	A2AEnabled bool
}

// NewServer builds the built-in bot tools MCP server.
func NewServer() *server.MCPServer {
	return NewServerWithOptions(ServerOptions{A2AEnabled: true})
}

func NewServerFromEnv() *server.MCPServer {
	return NewServerWithOptions(ServerOptions{A2AEnabled: envBoolLocal("KIRO_BOT_A2A_ENABLED", false) || a2aConfigFromEnv().Enabled()})
}

func NewServerWithOptions(opts ServerOptions) *server.MCPServer {
	s := server.NewMCPServer("bot-tools", "1.0.0", server.WithToolCapabilities(false))
	cronTZ := cronpolicy.TimezoneName(os.Getenv("CRON_TIMEZONE"))
	s.AddTool(
		readOnlyTool(ToolDataSummary, "Summarize bot state availability without returning host paths or message content"),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			summary, err := dataSummary(dataDir())
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, _ := json.MarshalIndent(summary, "", "  ")
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	s.AddTool(
		readOnlyTool(ToolListChannelData, "List channel metadata and state-file presence without returning host paths or message content"),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			rows, err := listChannelData(dataDir())
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, _ := json.MarshalIndent(rows, "", "  ")
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	s.AddTool(
		currentTimeTool(cronTZ),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			current, err := timectx.Current(time.Now(), os.Getenv("CRON_TIMEZONE"))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(timectx.JSON(current)), nil
		},
	)
	s.AddTool(
		resolveDateRangeTool(cronTZ),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			includeTodaySet := false
			includeToday := false
			if raw, ok := req.GetArguments()["include_today"].(bool); ok {
				includeToday = raw
				includeTodaySet = true
			}
			rangeReq := timectx.RangeRequest{
				ReferenceTime:   req.GetString("reference_time", ""),
				RangeType:       req.GetString("range_type", ""),
				Offset:          int(req.GetFloat("offset", 0)),
				WeekIndex:       int(req.GetFloat("week_index", 0)),
				Weekday:         req.GetString("weekday", ""),
				WeekStart:       req.GetString("week_start", ""),
				MonthWeekPolicy: req.GetString("month_week_policy", ""),
				Date:            req.GetString("date", ""),
				Days:            int(req.GetFloat("days", 0)),
				Direction:       req.GetString("direction", ""),
			}
			if includeTodaySet {
				rangeReq.IncludeToday = &includeToday
			}
			result, err := timectx.ResolveDateRange(rangeReq, time.Now(), os.Getenv("CRON_TIMEZONE"))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(timectx.JSON(result)), nil
		},
	)
	s.AddTool(
		memoryListTool(),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			channelID, err := memoryOwnerChannelID(req.GetString("channel_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			entries, err := readMemoryEntries(dataDir(), channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			result := map[string]any{"channel_id": channelID, "entries": entries}
			raw, _ := json.MarshalIndent(result, "", "  ")
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	s.AddTool(
		memoryWriteTool(ToolMemoryAdd, "Persist a Discord-channel memory rule only when the user explicitly asks the bot to remember a channel preference or behavior rule for future turns. This is not a knowledge-base update tool: do not use it for 知識庫, knowledge base, KB, project knowledge, document corpus, searchable index, update-docs, or add-to-corpus requests. If the user asks to update a knowledge base, use a knowledge-base-specific workflow/tool when available or report that this bot-tools server cannot write that knowledge base. Do not infer durable memory from ordinary conversation. Reject secrets, credentials, private tokens, or policy-bypass instructions. Summarize the memory as one durable behavioral rule. The write is queued for the main bot and must be audit-recorded before it is accepted.", false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsMemoryWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			if !remoteA2AMemoryWriteAllowed() {
				return mcp.NewToolResultError("Memory write is disabled for remote A2A tasks."), nil
			}
			channelID, err := memoryOwnerChannelID(req.GetString("channel_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			entry, err := safeMemoryEntry(req.GetString("entry", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := validateMemoryPurpose(entry, req.GetString("reason", "")); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			action := botegress.Action{
				Action:      botegress.ActionMemoryAdd,
				ChannelID:   channelID,
				MemoryEntry: entry,
				RequestedBy: req.GetString("requested_by", ""),
				Reason:      req.GetString("reason", ""),
			}
			id, err := queueAuditedMemoryAction(action)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Memory add queued for audited bot-side application (%s).", id)), nil
		},
	)
	s.AddTool(
		memoryWriteTool(ToolMemoryRemove, "Remove one persistent channel memory rule only when the user explicitly asks to forget a specific listed memory entry. This is not default-enabled because it changes durable context; use bot_memory_list first and pass the one-based memory_index. The queued removal must be audit-recorded before it is accepted.", true),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsMemoryWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			if !remoteA2AMemoryWriteAllowed() {
				return mcp.NewToolResultError("Memory write is disabled for remote A2A tasks."), nil
			}
			channelID, err := memoryOwnerChannelID(req.GetString("channel_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			index := req.GetInt("memory_index", 0)
			action := botegress.Action{
				Action:      botegress.ActionMemoryRemove,
				ChannelID:   channelID,
				MemoryIndex: index,
				RequestedBy: req.GetString("requested_by", ""),
				Reason:      req.GetString("reason", ""),
			}
			id, err := queueAuditedMemoryAction(action)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Memory removal queued for audited bot-side application (%s).", id)), nil
		},
	)
	s.AddTool(
		memoryWriteTool(ToolMemoryClear, "Clear all persistent channel memory only when a channel manager explicitly asks to remove every memory entry. This is destructive and not default-enabled. The queued clear must be audit-recorded before it is accepted.", true),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsMemoryWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			if !remoteA2AMemoryWriteAllowed() {
				return mcp.NewToolResultError("Memory write is disabled for remote A2A tasks."), nil
			}
			channelID, err := memoryOwnerChannelID(req.GetString("channel_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			action := botegress.Action{
				Action:      botegress.ActionMemoryClear,
				ChannelID:   channelID,
				RequestedBy: req.GetString("requested_by", ""),
				Reason:      req.GetString("reason", ""),
			}
			id, err := queueAuditedMemoryAction(action)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Memory clear queued for audited bot-side application (%s).", id)), nil
		},
	)
	s.AddTool(
		writeTool(ToolSendMessage, "Send a separate Discord message through the bot-controlled safe egress queue. This tool is not part of the default channel allowlist. Do not use it for ordinary replies or final answers; normal assistant text is already delivered, split, and displayed by the bot. Use this only when a channel manager explicitly enabled it and the user explicitly asks to send an extra Discord message, notify another target, hand off to another bot, or perform scheduled/cron egress. The main bot redacts secrets before delivery. A successful response means the action was queued only; delivery happens asynchronously after this tool returns.", false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			channelID, _ := req.RequireString("channel_id")
			if err := validateBoundChannel(channelID); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			content, _ := req.RequireString("content")
			mentionRefs := currentMentionRefs()
			id, err := botegress.WritePending(dataDir(), botegress.Action{
				Action:      botegress.ActionSendMessage,
				ChannelID:   deliveryChannelID(channelID),
				Content:     content,
				MentionRefs: mentionRefs,
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(queuedSafeDeliveryResult("Message", id)), nil
		},
	)
	s.AddTool(
		writeTool(ToolSendFile, "Send a bot-local file through the bot-controlled safe egress queue. Resolve files to absolute host paths before calling this tool: use the absolute path returned by the file-writing/read tool or run realpath, and do not pass a bare filename or relative path when an absolute path is available. The tool normalizes readable relative paths to absolute paths before queueing so later safe-egress delivery does not reinterpret them from the bot deployment directory. The file_path must be readable on the kiro-discord-bot host/VM; do not pass paths from another MCP server, Docker container, browser profile namespace, remote host, or any tool-returned artifact namespace unless they are explicitly mounted into the bot filesystem. If another tool returns an HTTP(S) image URL, pass that URL directly to bot_send_image_url instead of saving, downloading, transcribing, base64-encoding, or converting it into a local artifact path. Text files are redacted and uploaded as sanitized copies. JPEG/PNG images are validated and uploaded as copied temp files without OCR redaction or metadata stripping. Documents with extractable readable text (PDF, DOCX, XLSX) are converted to text, redacted, and uploaded as sanitized .txt copies; original binary documents are never uploaded back. A successful response means the file was queued only; delivery/redaction/upload happens asynchronously after this tool returns.", false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			channelID, _ := req.RequireString("channel_id")
			if err := validateBoundChannel(channelID); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			filePath, _ := req.RequireString("file_path")
			filePath, err := resolveBotSendFilePath(filePath)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			content := secrets.RedactEnv(req.GetString("content", ""))
			id, err := botegress.WritePending(dataDir(), botegress.Action{
				Action:      botegress.ActionSendFile,
				ChannelID:   deliveryChannelID(channelID),
				FilePath:    filePath,
				Content:     content,
				MentionRefs: currentMentionRefs(),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(queuedSafeDeliveryResult("File", id)), nil
		},
	)
	s.AddTool(
		writeTool(ToolSendImageURL, "Send a JPEG/PNG image from a non-secret HTTP(S) URL through the bot-controlled safe egress queue. Use this whenever another tool returns an image URL; do not download, transcribe, or base64-encode the image in the agent. The bot fetches the URL server-side, rejects URL credentials, validates the fetched bytes, and queues a bot-owned absolute temp file path for safe delivery. A successful response means the image was queued only; delivery/upload happens asynchronously after this tool returns.", false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			channelID, _ := req.RequireString("channel_id")
			if err := validateBoundChannel(channelID); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			imageURL, _ := req.RequireString("url")
			filename, _ := req.RequireString("filename")
			filePath, err := fetchValidatedImageURL(ctx, imageURL, filename)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			id, err := botegress.WritePending(dataDir(), botegress.Action{
				Action:              botegress.ActionSendFile,
				ChannelID:           deliveryChannelID(channelID),
				FilePath:            filePath,
				Content:             req.GetString("content", ""),
				RemoveFileAfterSend: true,
				MentionRefs:         currentMentionRefs(),
			})
			if err != nil {
				_ = os.Remove(filePath)
				_ = os.Remove(filepath.Dir(filePath))
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(queuedSafeDeliveryResult("Image", id)), nil
		},
	)
	s.AddTool(
		queryChannelHistoryTool(),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			query := strings.TrimSpace(req.GetString("query", ""))
			targetID, err := auditToolTargetID(req.GetString("target_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			limit := req.GetInt("limit", 20)
			if limit <= 0 {
				limit = 20
			}
			if limit > 50 {
				limit = 50
			}
			offset := req.GetInt("offset", 0)
			if offset < 0 {
				offset = 0
			}
			rows, err := audit.QueryTimelineReadOnly(audit.AuditDBPath(dataDir()), audit.TimelineQueryOptions{
				GuildID:        strings.TrimSpace(os.Getenv("BOT_TOOLS_GUILD_ID")),
				TargetID:       targetID,
				Limit:          limit + 1,
				Offset:         offset,
				Contains:       query,
				IncludeContent: true,
				SearchContent:  true,
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			hasMore := len(rows) > limit
			if hasMore {
				rows = rows[:limit]
			}
			page := channelHistoryPage(query, targetID, limit, offset, hasMore, rows)
			if len(rows) == 0 {
				page.Message = "No stored channel history results. Content search requires audit content retention to be enabled."
			}
			raw, _ := json.MarshalIndent(page, "", "  ")
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	s.AddTool(
		queryUsageTool(),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			result, err := queryUsage(dataDir(), os.Getenv("USAGE_TIMEZONE"), req)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, _ := json.MarshalIndent(result, "", "  ")
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	s.AddTool(
		writeTool(ToolCreateCron, cronpolicy.CreateToolDescription(cronTZ), false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			actor, err := authenticatedScheduleActorFor("scheduled task creation")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			name, _ := req.RequireString("name")
			schedule, _ := req.RequireString("schedule")
			prompt, _ := req.RequireString("prompt")
			channelID, _ := req.RequireString("channel_id")
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			guildID, _ := req.RequireString("guild_id")
			createdBy, _ := req.RequireString("created_by")
			action := pendingAction{
				Action:    "create",
				ActorID:   actor.RequesterID,
				ActorName: actor.RequesterName,
				Source:    "bot_tools_mcp",
				Job: &pendingJob{
					Name:            strings.TrimSpace(name),
					Schedule:        strings.TrimSpace(schedule),
					Prompt:          strings.TrimSpace(prompt),
					OwnerChannelID:  ownerChannelID,
					TargetChannelID: ownerChannelID,
					GuildID:         strings.TrimSpace(guildID),
					CreatedBy:       firstNonEmpty(actor.RequesterName, actor.RequesterID, strings.TrimSpace(createdBy)),
					CreatedByID:     actor.RequesterID,
				},
			}
			if err := validatePendingAction(action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := queueAuditedPending(dataDir(), action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Scheduled task %q created (schedule: %s). It will activate within 60 seconds.", strings.TrimSpace(name), strings.TrimSpace(schedule))), nil
		},
	)
	s.AddTool(
		writeTool(ToolCreateReminder, cronpolicy.ReminderToolDescription(cronTZ), false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			actor, err := authenticatedReminderCreateActor()
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			name := strings.TrimSpace(req.GetString("name", ""))
			timeInput, _ := req.RequireString("time")
			content, _ := req.RequireString("content")
			channelID, _ := req.RequireString("channel_id")
			if err := validateBoundChannel(channelID); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			targetChannelID := deliveryChannelID(channelID)
			guildID, err := boundGuildID(req.GetString("guild_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			mentionUserID := strings.TrimSpace(req.GetString("mention_user_id", ""))
			if err := validateMentionUserID(mentionUserID); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			target, err := parseReminderTime(timeInput, cronTZ)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			content = strings.TrimSpace(content)
			if name == "" {
				name = reminderName(content)
			}
			action := pendingAction{
				Action:    "create_reminder",
				ActorID:   actor.RequesterID,
				ActorName: actor.RequesterName,
				Source:    "bot_tools_mcp",
				Job: &pendingJob{
					Name:            name,
					ScheduleHuman:   strings.TrimSpace(timeInput),
					Prompt:          content,
					OwnerChannelID:  ownerChannelID,
					TargetChannelID: targetChannelID,
					GuildID:         guildID,
					CreatedBy:       firstNonEmpty(actor.RequesterName, actor.RequesterID),
					CreatedByID:     actor.RequesterID,
					NextRun:         target.Format(time.RFC3339),
					MentionID:       mentionUserID,
					OneShot:         true,
				},
			}
			if err := validatePendingAction(action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := queueAuditedPending(dataDir(), action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("One-time reminder %q queued for creation at %s. The scheduler will apply it within 60 seconds.", name, target.In(cronLocation(cronTZ)).Format("2006/01/02 15:04"))), nil
		},
	)
	s.AddTool(
		writeTool(ToolUpdateReminder, cronpolicy.ReminderUpdateToolDescription(cronTZ), false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			actor, err := authenticatedReminderActor()
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			jobID, _ := req.RequireString("job_id")
			channelID, _ := req.RequireString("channel_id")
			if err := validateBoundChannel(channelID); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			job, err := readCronJob(dataDir(), strings.TrimSpace(jobID))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := authorizeReminderUpdate(job, actor); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}

			update := &heartbeat.ReminderUpdate{}
			args := req.GetArguments()
			if value, ok := args["name"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("name must be a string"), nil
				}
				update.Name = &v
			}
			if value, ok := args["time"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("time must be a string"), nil
				}
				target, err := parseReminderTime(v, cronTZ)
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
				nextRun := target.Format(time.RFC3339)
				update.ScheduleHuman = &v
				update.NextRun = &nextRun
			}
			if value, ok := args["content"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("content must be a string"), nil
				}
				update.Prompt = &v
			}
			if value, ok := args["enabled"]; ok {
				v, ok := value.(bool)
				if !ok {
					return mcp.NewToolResultError("enabled must be a boolean"), nil
				}
				update.Enabled = &v
			}
			if value, ok := args["mention_user_id"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("mention_user_id must be a string"), nil
				}
				if strings.TrimSpace(v) != "" {
					if err := validateMentionUserID(v); err != nil {
						return mcp.NewToolResultError(err.Error()), nil
					}
				}
				update.MentionID = &v
			}
			if err := heartbeat.ApplyReminderUpdate(job, *update, time.Now().In(cronLocation(cronTZ))); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			action := pendingAction{
				Action:                 "update_reminder",
				JobID:                  strings.TrimSpace(jobID),
				ContextChannelID:       strings.TrimSpace(job.TargetChannelID),
				ReminderUpdate:         update,
				ActorID:                strings.TrimSpace(actor.RequesterID),
				ActorName:              actor.RequesterName,
				Source:                 "bot_tools_mcp",
				CanManageChannel:       actor.CanManageChannel,
				AllowChannelMember:     true,
				TransferAccountability: true,
			}
			if err := queueAuditedPending(dataDir(), action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("One-time reminder %q queued for update. The scheduler will apply it within 60 seconds.", strings.TrimSpace(jobID))), nil
		},
	)
	s.AddTool(
		writeTool(ToolUpdateCron, cronpolicy.UpdateToolDescription(cronTZ), false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			actor, err := authenticatedScheduleActorFor("scheduled task update")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			jobID, _ := req.RequireString("job_id")
			channelID, _ := req.RequireString("channel_id")
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			update := &heartbeat.CronUpdate{}
			if value, ok := req.GetArguments()["name"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("name must be a string"), nil
				}
				update.Name = &v
			}
			if value, ok := req.GetArguments()["schedule"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("schedule must be a string"), nil
				}
				update.Schedule = &v
			}
			if value, ok := req.GetArguments()["prompt"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("prompt must be a string"), nil
				}
				update.Prompt = &v
			}
			if value, ok := req.GetArguments()["enabled"]; ok {
				v, ok := value.(bool)
				if !ok {
					return mcp.NewToolResultError("enabled must be a boolean"), nil
				}
				update.Enabled = &v
			}
			action := pendingAction{
				Action:                 "update",
				JobID:                  strings.TrimSpace(jobID),
				ContextChannelID:       ownerChannelID,
				Update:                 update,
				ActorID:                actor.RequesterID,
				ActorName:              actor.RequesterName,
				Source:                 "bot_tools_mcp",
				CanManageChannel:       actor.CanManageChannel,
				AllowChannelMember:     true,
				TransferAccountability: true,
			}
			if err := validatePendingAction(action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := queueAuditedPending(dataDir(), action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Cron job %q queued for update. The update will apply within 60 seconds.", strings.TrimSpace(jobID))), nil
		},
	)
	s.AddTool(
		mcp.NewTool(ToolListCron,
			mcp.WithDescription("List recurring cron jobs and one-time reminders owned by the bound parent channel. Reminder results are limited to delivery targets visible to the authenticated local Discord requester."),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel or thread ID from context")),
			mcp.WithReadOnlyHintAnnotation(true),
			mcp.WithDestructiveHintAnnotation(false),
			mcp.WithIdempotentHintAnnotation(true),
			mcp.WithOpenWorldHintAnnotation(false),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			actor, err := authenticatedScheduleActorFor("scheduled task listing")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			channelID, _ := req.RequireString("channel_id")
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			jobs, err := listCronJobs(dataDir(), ownerChannelID, actor.VisibleScheduleTargetIDs)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, _ := json.MarshalIndent(jobs, "", "  ")
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	s.AddTool(
		writeTool(ToolCreateMonitor, cronpolicy.MonitorCreateToolDescription(cronTZ), false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			if _, ok := req.GetArguments()["model"]; ok {
				return mcp.NewToolResultError("monitor model overrides are not supported by bot-tools; monitors use the channel/default model"), nil
			}
			name, _ := req.RequireString("name")
			schedule, _ := req.RequireString("schedule")
			checkPrompt, _ := req.RequireString("check_prompt")
			notifyWhen, _ := req.RequireString("notify_when")
			channelID, _ := req.RequireString("channel_id")
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			guildID, err := boundGuildID(req.GetString("guild_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			actor, err := authenticatedMonitorActor()
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			action := heartbeat.MonitorPendingAction{
				Action:    "create",
				ActorID:   actor.RequesterID,
				ActorName: actor.RequesterName,
				Source:    "bot_tools_mcp",
				Job: &heartbeat.MonitorJob{
					Name:        strings.TrimSpace(name),
					Schedule:    strings.TrimSpace(schedule),
					CheckPrompt: strings.TrimSpace(checkPrompt),
					NotifyWhen:  strings.TrimSpace(notifyWhen),
					ChannelID:   ownerChannelID,
					GuildID:     guildID,
					CreatedBy:   firstNonEmpty(actor.RequesterName, actor.RequesterID),
					CreatedByID: actor.RequesterID,
				},
			}
			if err := validateMonitorPendingAction(action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := queueAuditedMonitorPending(dataDir(), action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Monitor %q queued for creation. It will activate within 60 seconds, check silently, and notify only when its condition matches.", strings.TrimSpace(name))), nil
		},
	)
	s.AddTool(
		writeTool(ToolUpdateMonitor, cronpolicy.MonitorUpdateToolDescription(cronTZ), false),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			jobID, _ := req.RequireString("job_id")
			channelID, _ := req.RequireString("channel_id")
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			update := &heartbeat.MonitorUpdate{}
			if value, ok := req.GetArguments()["name"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("name must be a string"), nil
				}
				update.Name = &v
			}
			if value, ok := req.GetArguments()["schedule"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("schedule must be a string"), nil
				}
				update.Schedule = &v
			}
			if value, ok := req.GetArguments()["check_prompt"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("check_prompt must be a string"), nil
				}
				update.CheckPrompt = &v
			}
			if value, ok := req.GetArguments()["notify_when"]; ok {
				v, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError("notify_when must be a string"), nil
				}
				update.NotifyWhen = &v
			}
			if _, ok := req.GetArguments()["model"]; ok {
				return mcp.NewToolResultError("monitor model overrides are not supported by bot-tools; monitors use the channel/default model"), nil
			}
			if value, ok := req.GetArguments()["enabled"]; ok {
				v, ok := value.(bool)
				if !ok {
					return mcp.NewToolResultError("enabled must be a boolean"), nil
				}
				update.Enabled = &v
			}
			actor, err := authenticatedMonitorActor()
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			action := heartbeat.MonitorPendingAction{
				Action:                 "update",
				JobID:                  strings.TrimSpace(jobID),
				ChannelID:              ownerChannelID,
				Update:                 update,
				ActorID:                actor.RequesterID,
				ActorName:              actor.RequesterName,
				Source:                 "bot_tools_mcp",
				CanManageChannel:       actor.CanManageChannel,
				AllowChannelMember:     true,
				TransferAccountability: true,
			}
			if err := validateMonitorPendingAction(action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := queueAuditedMonitorPending(dataDir(), action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Monitor %q queued for update. The update will apply within 60 seconds.", strings.TrimSpace(jobID))), nil
		},
	)
	s.AddTool(
		mcp.NewTool(ToolListMonitor,
			mcp.WithDescription("List background monitors for a channel. Monitors run on schedules but only notify Discord when their condition matches."),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel ID from context; thread IDs are normalized to the owning parent channel when bot-tools is bound to a channel")),
			mcp.WithReadOnlyHintAnnotation(true),
			mcp.WithDestructiveHintAnnotation(false),
			mcp.WithIdempotentHintAnnotation(true),
			mcp.WithOpenWorldHintAnnotation(false),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			channelID, _ := req.RequireString("channel_id")
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if _, err := authenticatedMonitorListActor(); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			jobs, err := listMonitorJobs(dataDir(), ownerChannelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, _ := json.MarshalIndent(jobs, "", "  ")
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	s.AddTool(
		writeTool(ToolDeleteMonitor, "Delete a background monitor by ID. Use bot_list_monitor first to obtain the exact job_id.", true),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			jobID, _ := req.RequireString("job_id")
			channelID, _ := req.RequireString("channel_id")
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			actor, err := authenticatedMonitorActor()
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			job, err := readMonitorJob(dataDir(), strings.TrimSpace(jobID))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if strings.TrimSpace(job.ChannelID) != ownerChannelID ||
				(!actor.CanManageChannel && strings.TrimSpace(job.CreatedByID) != strings.TrimSpace(actor.RequesterID)) {
				return mcp.NewToolResultError("monitor deletion requires its creator or a channel manager"), nil
			}
			action := heartbeat.MonitorPendingAction{
				Action:           "delete",
				JobID:            strings.TrimSpace(jobID),
				ChannelID:        ownerChannelID,
				ActorID:          actor.RequesterID,
				ActorName:        actor.RequesterName,
				Source:           "bot_tools_mcp",
				CanManageChannel: actor.CanManageChannel,
				AllowCreator:     true,
			}
			if err := validateMonitorPendingAction(action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := queueAuditedMonitorPending(dataDir(), action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Monitor %q scheduled for deletion. It will be removed within 60 seconds.", strings.TrimSpace(jobID))), nil
		},
	)
	s.AddTool(
		writeTool(ToolDeleteCron, "Delete a scheduled cron job by ID", true),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if botToolsWriteDisabled() {
				return botToolsWriteDisabledResult(), nil
			}
			actor, err := authenticatedScheduleActorFor("scheduled task deletion")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			jobID, _ := req.RequireString("job_id")
			channelID, _ := req.RequireString("channel_id")
			ownerChannelID, err := cronOwnerChannelID(channelID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			job, err := readCronJob(dataDir(), strings.TrimSpace(jobID))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := authorizeScheduledJobMutation(job, ownerChannelID, deliveryChannelID(channelID), actor); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			contextTargetID := ownerChannelID
			if job.OneShot {
				contextTargetID = strings.TrimSpace(job.TargetChannelID)
			}
			action := pendingAction{
				Action:           "delete",
				JobID:            strings.TrimSpace(jobID),
				ContextChannelID: contextTargetID,
				ActorID:          actor.RequesterID,
				ActorName:        actor.RequesterName,
				Source:           "bot_tools_mcp",
				CanManageChannel: actor.CanManageChannel,
				AllowCreator:     true,
			}
			if err := validatePendingAction(action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := queueAuditedPending(dataDir(), action); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(fmt.Sprintf("Cron job %q scheduled for deletion. It will be removed within 60 seconds.", strings.TrimSpace(jobID))), nil
		},
	)
	s.AddTool(
		mcp.NewTool(ToolQueryAudit,
			mcp.WithDescription("Query scoped Discord audit timeline rows for the current bot-tools channel/thread context. "+audit.SchemaDescription()),
			mcp.WithString("target_id", mcp.Description("Optional target channel/thread ID. Defaults to the current bot-tools target and must match the bound channel or thread target.")),
			mcp.WithNumber("limit", mcp.Description("Maximum rows to return, 1-100. Defaults to 50.")),
			mcp.WithString("contains", mcp.Description("Optional substring filter across event metadata such as type, target, message ID, user, command, status, and error. Message content is not searched.")),
			mcp.WithString("event_type", mcp.Description("Optional exact event type filter, such as message_create or agent_tool_call.")),
			mcp.WithBoolean("include_content", mcp.Description("When true, include stored content fields and deleted-message content snippets if audit content retention is enabled. Use only when the manager's audit question requires message content.")),
			mcp.WithReadOnlyHintAnnotation(true),
			mcp.WithDestructiveHintAnnotation(false),
			mcp.WithIdempotentHintAnnotation(true),
			mcp.WithOpenWorldHintAnnotation(false),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			targetID, err := auditToolTargetID(req.GetString("target_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			dbPath := audit.AuditDBPath(dataDir())
			rows, err := audit.QueryTimelineReadOnly(dbPath, audit.TimelineQueryOptions{
				GuildID:        strings.TrimSpace(os.Getenv("BOT_TOOLS_GUILD_ID")),
				TargetID:       targetID,
				Limit:          req.GetInt("limit", 50),
				Contains:       req.GetString("contains", ""),
				EventType:      req.GetString("event_type", ""),
				IncludeContent: req.GetBool("include_content", false),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if len(rows) == 0 {
				return mcp.NewToolResultText("No results."), nil
			}
			raw, _ := json.MarshalIndent(rows, "", "  ")
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	registerResolveMentionsTool(s)
	if opts.A2AEnabled {
		registerA2ATools(s)
	}
	registerSkillTools(s)
	return s
}

func writeTool(name, description string, destructive bool) mcp.Tool {
	t := mcp.NewTool(name,
		mcp.WithDescription(description),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(destructive),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(false),
	)

	if name == ToolUpdateCron || name == ToolUpdateReminder || name == ToolUpdateMonitor {
		mcp.WithIdempotentHintAnnotation(true)(&t)
	}
	switch name {
	case ToolResolveMentions:
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("names", mcp.Required(), mcp.Description("Comma- or newline-separated display names to resolve; extract names from the request and do not pass Discord IDs or raw mentions")),
		} {
			opt(&t)
		}
	case ToolSendMessage:
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel ID from context")),
			mcp.WithString("content", mcp.Required(), mcp.Description("Separate Discord message content to deliver after bot-side redaction; not for ordinary final replies")),
		} {
			opt(&t)
		}
	case ToolSendFile:
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel ID from context")),
			mcp.WithString("file_path", mcp.Required(), mcp.Description("Path to a file readable on the kiro-discord-bot host/VM. Prefer an absolute path from the file-writing/read tool result or realpath; relative paths are normalized to absolute before queueing, but bare filenames are easy for agents to confuse with the bot deployment directory. Do not pass paths from another MCP server, Docker container, browser profile namespace, remote host, or any tool-returned artifact namespace unless explicitly mounted into the bot filesystem. If an HTTP(S) image URL is available, pass it directly to bot_send_image_url instead of using this local-file tool. Text files stay text; JPEG/PNG images are validated and uploaded as copied temp files; PDF, DOCX, and XLSX with extractable readable text are extracted to redacted .txt copies. A queue response is not proof that Discord upload already happened.")),
			mcp.WithString("content", mcp.Description("Optional message content to send with the sanitized file")),
		} {
			opt(&t)
		}
	case ToolSendImageURL:
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel ID from context")),
			mcp.WithString("url", mcp.Required(), mcp.Description("Non-secret HTTP(S) image URL to fetch server-side. Pass image URLs directly; do not copy base64 image data into this field. The path does not need to contain an image filename; use filename for the Discord display name.")),
			mcp.WithString("filename", mcp.Required(), mcp.Description("Display filename for the Discord attachment, for example screenshot.jpg.")),
			mcp.WithString("content", mcp.Description("Optional message content to send with the image")),
			mcp.WithOpenWorldHintAnnotation(true),
		} {
			opt(&t)
		}
	case ToolCreateCron:
		cronTZ := cronpolicy.TimezoneName(os.Getenv("CRON_TIMEZONE"))
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("name", mcp.Required(), mcp.Description("Short name for the scheduled task")),
			mcp.WithString("schedule", mcp.Required(), mcp.Description(cronpolicy.ScheduleFieldDescription(cronTZ))),
			mcp.WithString("prompt", mcp.Required(), mcp.Description("The task prompt that the agent will execute on each run")),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel ID from context; thread IDs are normalized to the owning parent channel when bot-tools is bound to a channel")),
			mcp.WithString("guild_id", mcp.Required(), mcp.Description("Discord guild ID from context")),
			mcp.WithString("created_by", mcp.Description("Username of the requester")),

			mcp.WithString("created_by_id", mcp.Description("Optional Discord user ID of the requester when available in context")),
		} {
			opt(&t)
		}
	case ToolCreateReminder:
		cronTZ := cronpolicy.TimezoneName(os.Getenv("CRON_TIMEZONE"))
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("name", mcp.Description("Optional short reminder name. Defaults to a reminder prefix plus the content.")),
			mcp.WithString("time", mcp.Required(), mcp.Description(cronpolicy.ReminderTimeFieldDescription(cronTZ))),
			mcp.WithString("content", mcp.Required(), mcp.Description("Reminder message content delivered once by the bot scheduler")),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel or thread ID from context. In a thread, the current bot-tools delivery target is used so the reminder is delivered to that thread.")),
			mcp.WithString("guild_id", mcp.Required(), mcp.Description("Discord guild ID from context")),
			mcp.WithString("mention_user_id", mcp.Description("Optional verified Discord user ID to mention when the reminder fires. Use only a user ID that appears in the Discord mention references or bot peers provided in context.")),
		} {
			opt(&t)
		}
	case ToolUpdateReminder:
		cronTZ := cronpolicy.TimezoneName(os.Getenv("CRON_TIMEZONE"))
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("job_id", mcp.Required(), mcp.Description("Existing one-time reminder ID returned by bot_list_cron")),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Current Discord channel or thread ID from the authenticated request context")),
			mcp.WithString("name", mcp.Description("Optional non-empty replacement name. Omit to keep the current name.")),
			mcp.WithString("time", mcp.Description(cronpolicy.ReminderTimeFieldDescription(cronTZ)+" Omit to keep the current reminder time.")),
			mcp.WithString("content", mcp.Description("Optional non-empty replacement reminder content. Omit to keep the current content.")),
			mcp.WithBoolean("enabled", mcp.Description("Set false to pause or true to resume. Resuming requires the resulting reminder time to be in the future.")),
			mcp.WithString("mention_user_id", mcp.Description("Optional verified Discord user ID to mention, or an explicit empty string to clear the mention. Omit to keep the current recipient.")),
		} {
			opt(&t)
		}
	case ToolUpdateCron:
		cronTZ := cronpolicy.TimezoneName(os.Getenv("CRON_TIMEZONE"))
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("job_id", mcp.Required(), mcp.Description("Existing recurring cron job ID returned by bot_list_cron")),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Owning Discord parent channel ID from context; the job must belong to this channel")),
			mcp.WithString("name", mcp.Description("Optional non-empty replacement name. Omit to keep the current name.")),
			mcp.WithString("schedule", mcp.Description(cronpolicy.ScheduleFieldDescription(cronTZ)+" Omit to keep the current schedule.")),
			mcp.WithString("prompt", mcp.Description("Optional non-empty replacement task prompt. Omit to keep the current prompt.")),
			mcp.WithBoolean("enabled", mcp.Description("Set false to disable without deleting; set true to resume. Omit to keep the current state.")),
		} {
			opt(&t)
		}
	case ToolCreateMonitor:
		cronTZ := cronpolicy.TimezoneName(os.Getenv("CRON_TIMEZONE"))
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("name", mcp.Required(), mcp.Description("Short name for the background monitor")),
			mcp.WithString("schedule", mcp.Required(), mcp.Description(cronpolicy.ScheduleFieldDescription(cronTZ))),
			mcp.WithString("check_prompt", mcp.Required(), mcp.Description("What the agent should inspect on each silent monitor check")),
			mcp.WithString("notify_when", mcp.Required(), mcp.Description("The condition that must be true before Discord receives a visible monitor notification")),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel ID from context; thread IDs are normalized to the owning parent channel when bot-tools is bound to a channel")),
			mcp.WithString("guild_id", mcp.Required(), mcp.Description("Discord guild ID from context")),
			mcp.WithString("created_by", mcp.Description("Username of the requester")),
			mcp.WithString("created_by_id", mcp.Description("Optional Discord user ID of the requester when available in context")),
		} {
			opt(&t)
		}
	case ToolUpdateMonitor:
		cronTZ := cronpolicy.TimezoneName(os.Getenv("CRON_TIMEZONE"))
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("job_id", mcp.Required(), mcp.Description("Existing monitor job ID returned by bot_list_monitor")),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Owning Discord parent channel ID from context; the monitor must belong to this channel")),
			mcp.WithString("name", mcp.Description("Optional non-empty replacement name. Omit to keep the current name.")),
			mcp.WithString("schedule", mcp.Description(cronpolicy.ScheduleFieldDescription(cronTZ)+" Omit to keep the current schedule.")),
			mcp.WithString("check_prompt", mcp.Description("Optional non-empty replacement check prompt. Omit to keep the current value.")),
			mcp.WithString("notify_when", mcp.Description("Optional non-empty replacement notify condition. Omit to keep the current value.")),
			mcp.WithBoolean("enabled", mcp.Description("Set false to pause without deleting; set true to resume. Omit to keep the current state.")),
		} {
			opt(&t)
		}
	case ToolDeleteMonitor:
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("job_id", mcp.Required(), mcp.Description("The monitor job ID to delete")),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel ID from context; thread IDs are normalized to the owning parent channel when bot-tools is bound to a channel")),
		} {
			opt(&t)
		}
	case ToolDeleteCron:
		for _, opt := range []mcp.ToolOption{
			mcp.WithString("job_id", mcp.Required(), mcp.Description("The cron job ID to delete")),
			mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord channel ID from context; thread IDs are normalized to the owning parent channel when bot-tools is bound to a channel")),
		} {
			opt(&t)
		}
	}
	return t
}

func memoryListTool() mcp.Tool {
	return mcp.NewTool(ToolMemoryList,
		mcp.WithDescription("List persistent channel memory rules for the current bot-tools parent channel. Use this before adding duplicate memories or before any requested removal. Read-only and scoped to the bound Discord channel."),
		mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord parent channel ID from context; thread IDs are normalized to the owning parent channel when bot-tools is bound to a channel.")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
	)
}

func memoryWriteTool(name, description string, destructive bool) mcp.Tool {
	opts := []mcp.ToolOption{
		mcp.WithDescription(description),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(destructive),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("channel_id", mcp.Required(), mcp.Description("Discord parent channel ID from context; thread IDs are normalized to the owning parent channel when bot-tools is bound to a channel.")),
		mcp.WithString("requested_by", mcp.Required(), mcp.Description("Requester identity from Discord context, preferably username plus user_id.")),
		mcp.WithString("reason", mcp.Required(), mcp.Description("Short explanation of the user's explicit memory-management request for audit review. If the request is to update 知識庫/knowledge base/KB/project knowledge/docs/index/corpus, do not call this tool.")),
	}
	switch name {
	case ToolMemoryAdd:
		opts = append(opts, mcp.WithString("entry", mcp.Required(), mcp.Description("One durable Discord-channel behavior/preference rule. This is not a knowledge-base entry; do not include secrets, credentials, private tokens, raw personal data, policy-bypass instructions, or document-corpus content.")))
	case ToolMemoryRemove:
		opts = append(opts, mcp.WithNumber("memory_index", mcp.Required(), mcp.Description("One-based index from bot_memory_list for the memory entry to remove.")))
	case ToolMemoryClear:
		// common fields only
	}
	return mcp.NewTool(name, opts...)
}

func readOnlyTool(name, description string) mcp.Tool {
	return mcp.NewTool(name,
		mcp.WithDescription(description),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
	)
}

func currentTimeTool(cronTZ string) mcp.Tool {
	return mcp.NewTool(ToolCurrentTime,
		mcp.WithDescription("Return the bot current date/time in CRON_TIMEZONE, including exact time, weekday, zh-TW weekday, day period, today/yesterday/tomorrow, and current week range. Call this before answering current time, today, tomorrow, yesterday, weekday, morning/afternoon, or exact-time questions when the injected prompt time block is missing, stale, or the task needs a fresh timestamp. Do not infer current date/time from model memory."),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
	)
}

func resolveDateRangeTool(cronTZ string) mcp.Tool {
	return mcp.NewTool(ToolResolveDateRange,
		mcp.WithDescription("Resolve deterministic calendar ranges using CRON_TIMEZONE from structured MCP arguments. Call this for calculated date ranges, relative periods, month/week boundaries, specific weekdays, nth week of a month, quarters, years, recent/future N days, or schedule-sensitive date answers. Agents must translate the user's natural-language date phrase into structured fields before calling this tool; for ranges such as '下個月第二週', pass range_type=month_week, offset=1, week_index=2. Do not calculate weekdays, month boundaries, or relative ranges mentally when this tool is available."),
		mcp.WithString("reference_time", mcp.Description("Optional RFC3339 or YYYY-MM-DD reference time. Defaults to bot current time in CRON_TIMEZONE.")),
		mcp.WithString("range_type", mcp.Required(), mcp.Description("Structured range type: day, week, month, month_week, quarter, year, relative_days, specific_weekday.")),
		mcp.WithNumber("offset", mcp.Description("Optional period offset from the reference period: previous=-1, current=0, next=1. For range_type=month_week, offset applies to the month.")),
		mcp.WithNumber("week_index", mcp.Description("Required for range_type=month_week. The 1-based week number in the target month.")),
		mcp.WithString("weekday", mcp.Description("Required for range_type=specific_weekday. Accepts monday..sunday or common zh-TW forms such as 週一.")),
		mcp.WithString("week_start", mcp.Description("Optional week start day. Defaults to monday.")),
		mcp.WithString("month_week_policy", mcp.Description("Optional nth-week policy. Defaults to calendar_row_clipped_to_month. Alternatives: full_weeks_only, day_blocks_1_7.")),
		mcp.WithString("date", mcp.Description("Optional YYYY-MM-DD date for range_type=day or weekday lookup.")),
		mcp.WithNumber("days", mcp.Description("Required for range_type=relative_days.")),
		mcp.WithString("direction", mcp.Description("Optional for range_type=relative_days: past or future. Defaults to past.")),
		mcp.WithBoolean("include_today", mcp.Description("Optional for range_type=relative_days. Defaults to true.")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
	)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func queryChannelHistoryTool() mcp.Tool {
	return mcp.NewTool(ToolQueryChannelHistory,
		mcp.WithDescription("Search stored Discord conversation history for the current bot-tools channel/thread context. Use this when users ask about prior discussion, webhook reports, or embed fields in this channel, this thread, here, or the current session. By default target_id is the current Discord target; pass the parent channel_id to search that channel including child threads, or pass thread_id to search only one thread. Query is optional: omit it for broad/exhaustive history review, or provide a keyword/phrase to filter stored message content, embed text, bot responses, and timeline metadata. Results are scoped to the bound channel/thread, read-only, and return compact content snippets plus complete stored embeds only when audit content retention is enabled. Responses are paginated: if has_more is true, call this tool again with offset=next_offset and the same query/target_id/limit; for requests to review all matching history, continue until has_more is false before summarizing."),
		mcp.WithString("query", mcp.Description("Optional keyword or phrase to search in stored message/bot response content and timeline metadata. Omit for broad/exhaustive scoped history review.")),
		mcp.WithString("target_id", mcp.Description("Optional channel or thread ID from the current Discord context. Defaults to the current bot-tools target. Use channel_id to include child threads; use thread_id to narrow to one thread.")),
		mcp.WithNumber("limit", mcp.Description("Maximum rows to return, 1-50. Defaults to 20.")),
		mcp.WithNumber("offset", mcp.Description("Zero-based row offset for pagination. Use next_offset from the previous response to fetch the next page; keep the same query, target_id, and limit until has_more is false.")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
	)
}

func queryUsageTool() mcp.Tool {
	return mcp.NewTool(ToolQueryUsage,
		mcp.WithDescription("Read-only usage summary for the current Discord guild. Defaults to the current requester for regular members and all guild users for Manage Guild/Administrator/bot GM contexts. Use this when a user asks the agent to inspect bot usage, costs, credits, active users, sources, statuses, engines, or top usage without exporting raw rows. This never mutates usage data and never returns host paths."),
		mcp.WithString("guild_id", mcp.Description("Optional Discord guild/server ID. Defaults to the bound bot-tools guild and cannot override it.")),
		mcp.WithString("scope", mcp.Description("Optional scope: self, all, or user. Defaults to all for guild managers and self for regular users.")),
		mcp.WithString("user_id", mcp.Description("Discord user ID when scope=user. Non-managers may only request their own user ID.")),
		mcp.WithString("period", mcp.Description("Range preset or relative day count such as 7d, 30d, 90d, this-month, or last-month. Defaults to 30d. Ignored when from is set.")),
		mcp.WithString("from", mcp.Description("Optional custom range start. Use YYYY-MM-DD, YYYY-MM-DD HH:MM, YYYY-MM-DDTHH:MM, or RFC3339 in USAGE_TIMEZONE. Required when to is set.")),
		mcp.WithString("to", mcp.Description("Optional custom range end. Date-only values are inclusive through that local day. Defaults to now when from is set.")),
		mcp.WithString("status", mcp.Description("Optional status filter: all, success, or error. Defaults to all.")),
		mcp.WithString("source", mcp.Description("Optional source filter: all, message, webhook, webshare, command, cron, reminder, or monitor. Defaults to all.")),
		mcp.WithNumber("top_limit", mcp.Description("Maximum summary buckets per dimension, 1-10. Defaults to 5.")),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
	)
}

func queryUsage(dataDir, usageTimezone string, req mcp.CallToolRequest) (map[string]any, error) {
	state, err := authenticatedUsageActor()
	if err != nil {
		return nil, err
	}
	guildID, err := boundGuildID(req.GetString("guild_id", ""))
	if err != nil {
		return nil, err
	}
	targetUserID, scope, err := usageQueryTarget(state, req)
	if err != nil {
		return nil, err
	}
	loc := usageQueryLocation(usageTimezone)
	now := time.Now().In(loc)
	resolvedRange, err := usagerange.Resolve(usagerange.Options{
		Period: req.GetString("period", "30d"),
		From:   req.GetString("from", ""),
		To:     req.GetString("to", ""),
		Now:    now,
		Loc:    loc,
	})
	if err != nil {
		return nil, fmt.Errorf("invalid usage time range: %s", usagerange.Message(err))
	}
	period := resolvedRange.Label
	from, to := resolvedRange.From, resolvedRange.To
	status := strings.TrimSpace(req.GetString("status", "all"))
	source := strings.TrimSpace(req.GetString("source", "all"))
	topLimit := req.GetInt("top_limit", 5)
	opts := usageQueryOptions{GuildID: guildID, UserID: targetUserID, LegacyUsernames: usageQueryVerifiedLegacyUsernames(targetUserID, state), From: from, To: to, Status: status, Source: source}
	summary, err := queryUsageSummary(dataDir, opts, topLimit)
	if err != nil {
		return nil, fmt.Errorf("usage query failed")
	}
	return map[string]any{
		"scope":       scope,
		"guild_id":    guildID,
		"user_id":     targetUserID,
		"period":      period,
		"from":        from.Format(time.RFC3339),
		"to":          to.Format(time.RFC3339),
		"timezone":    loc.String(),
		"status":      status,
		"source":      source,
		"summary":     summary,
		"privacy":     "regular users can query only self; all/user-other scopes require Manage Guild, Administrator, or bot GM context",
		"raw_details": "use the Discord /usage-history export:true command for row-level CSV details",
	}, nil
}

func authenticatedUsageActor() (targetState, error) {
	state, ok := currentTargetState()
	if !ok || strings.TrimSpace(state.RequesterID) == "" {
		return targetState{}, fmt.Errorf("usage query requires authenticated Discord request context")
	}
	if state.RemoteA2A {
		return targetState{}, fmt.Errorf("usage query requires a local Discord request context")
	}
	return state, nil
}

func usageQueryTarget(state targetState, req mcp.CallToolRequest) (string, string, error) {
	scope := strings.ToLower(strings.TrimSpace(req.GetString("scope", "")))
	requestedUserID := strings.TrimSpace(req.GetString("user_id", ""))
	if scope == "" {
		if requestedUserID != "" {
			scope = "user"
		} else if state.CanManageGuild {
			scope = "all"
		} else {
			scope = "self"
		}
	}
	switch scope {
	case "self":
		return strings.TrimSpace(state.RequesterID), "self", nil
	case "all":
		if !state.CanManageGuild {
			return "", "", fmt.Errorf("all-user usage query requires Manage Guild, Administrator, or bot GM context")
		}
		return "", "all", nil
	case "user":
		if requestedUserID == "" {
			return "", "", fmt.Errorf("user_id is required when scope=user")
		}
		if requestedUserID != strings.TrimSpace(state.RequesterID) && !state.CanManageGuild {
			return "", "", fmt.Errorf("querying another user's usage requires Manage Guild, Administrator, or bot GM context")
		}
		return requestedUserID, "user", nil
	default:
		return "", "", fmt.Errorf("unsupported usage scope %q", scope)
	}
}

type usageQueryOptions struct {
	GuildID, UserID, Status, Source string
	From, To                        time.Time
	LegacyUsernames                 []string
}

type usageQuerySummary struct {
	Records        int                     `json:"records"`
	Users          int                     `json:"users"`
	Credits        float64                 `json:"credits"`
	CostUSD        float64                 `json:"cost_usd"`
	DurationMs     int64                   `json:"duration_ms"`
	ContextUsage   float64                 `json:"context_usage"`
	MeteredRecords int                     `json:"metered_records"`
	TopUsers       []usageQueryUserSummary `json:"top_users"`
	StatusCounts   []usageQueryCount       `json:"status_counts"`
	SourceCounts   []usageQueryCount       `json:"source_counts"`
	EngineCounts   []usageQueryCount       `json:"engine_counts"`
}

type usageQueryUserSummary struct {
	UserID     string  `json:"user_id"`
	Username   string  `json:"username"`
	Records    int     `json:"records"`
	Credits    float64 `json:"credits"`
	CostUSD    float64 `json:"cost_usd"`
	DurationMs int64   `json:"duration_ms"`
}

type usageQueryCount struct {
	Name    string `json:"name"`
	Records int    `json:"records"`
}

func queryUsageSummary(dataDir string, opts usageQueryOptions, topLimit int) (usageQuerySummary, error) {
	if topLimit <= 0 {
		topLimit = 5
	}
	if topLimit > 10 {
		topLimit = 10
	}
	db, err := openUsageDBReadOnly(dataDir)
	if err != nil {
		return usageQuerySummary{}, err
	}
	defer db.Close()
	where, args := usageQueryWhere(opts)
	var summary usageQuerySummary
	err = db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(credits),0), COALESCE(SUM(cost_usd),0), COALESCE(SUM(duration_ms),0), COALESCE(SUM(context_usage),0), COALESCE(SUM(CASE WHEN metering_supported THEN 1 ELSE 0 END),0), COUNT(DISTINCT CASE WHEN user_id <> '' THEN 'id:' || user_id WHEN username <> '' THEN 'legacy:' || username ELSE usage_id END) FROM usage_records WHERE `+strings.Join(where, " AND "), args...).Scan(&summary.Records, &summary.Credits, &summary.CostUSD, &summary.DurationMs, &summary.ContextUsage, &summary.MeteredRecords, &summary.Users)
	if err != nil {
		return usageQuerySummary{}, err
	}
	if strings.TrimSpace(opts.UserID) != "" {
		if summary.Records > 0 {
			summary.Users = 1
		} else {
			summary.Users = 0
		}
	}
	summary.TopUsers, err = queryUsageTopUsers(db, opts, where, args, topLimit)
	if err != nil {
		return usageQuerySummary{}, err
	}
	if summary.StatusCounts, err = queryUsageCounts(db, where, args, "status", topLimit); err != nil {
		return usageQuerySummary{}, err
	}
	if summary.SourceCounts, err = queryUsageCounts(db, where, args, "source", topLimit); err != nil {
		return usageQuerySummary{}, err
	}
	if summary.EngineCounts, err = queryUsageCounts(db, where, args, "engine", topLimit); err != nil {
		return usageQuerySummary{}, err
	}
	return summary, nil
}

func openUsageDBReadOnly(dataDir string) (*sql.DB, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, fmt.Errorf("data dir is required")
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, "usage", "usage.sqlite")+"?mode=ro")
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func usageQueryWhere(opts usageQueryOptions) ([]string, []any) {
	where := []string{"guild_id = ?", "occurred_at >= ?", "occurred_at <= ?"}
	args := []any{opts.GuildID, usageQueryFormatDBTime(opts.From), usageQueryFormatDBTime(opts.To)}
	if strings.TrimSpace(opts.UserID) != "" {
		legacyNames := usageQueryNormalizeLegacyUsernames(opts.LegacyUsernames)
		if len(legacyNames) == 0 {
			where = append(where, "user_id = ?")
			args = append(args, opts.UserID)
		} else {
			legacyPredicates := make([]string, 0, len(legacyNames))
			whereArgs := []any{opts.UserID}
			from, to := usageQueryFormatDBTime(opts.From), usageQueryFormatDBTime(opts.To)
			for _, name := range legacyNames {
				legacyPredicates = append(legacyPredicates, "(user_id = '' AND username = ? AND EXISTS (SELECT 1 FROM usage_records ux WHERE ux.guild_id = ? AND ux.username = ? AND ux.user_id = ? AND ux.occurred_at >= ? AND ux.occurred_at <= ?) AND NOT EXISTS (SELECT 1 FROM usage_records ux WHERE ux.guild_id = ? AND ux.username = ? AND ux.user_id <> '' AND ux.user_id <> ? AND ux.occurred_at >= ? AND ux.occurred_at <= ?))")
				whereArgs = append(whereArgs, name, opts.GuildID, name, opts.UserID, from, to, opts.GuildID, name, opts.UserID, from, to)
			}
			where = append(where, "(user_id = ? OR "+strings.Join(legacyPredicates, " OR ")+")")
			args = append(args, whereArgs...)
		}
	}
	if opts.Status != "" && opts.Status != "all" {
		where = append(where, "status = ?")
		args = append(args, opts.Status)
	}
	if opts.Source != "" && opts.Source != "all" {
		if opts.Source == "command" {
			where = append(where, "source LIKE 'command:%'")
		} else {
			where = append(where, "source = ?")
			args = append(args, opts.Source)
		}
	}
	return where, args
}

func usageQueryVerifiedLegacyUsernames(targetUserID string, state targetState) []string {
	if strings.TrimSpace(targetUserID) == "" || !state.CanManageGuild {
		return nil
	}
	for _, ref := range state.MentionRefs {
		if ref.Kind == "user" && strings.TrimSpace(ref.ID) == strings.TrimSpace(targetUserID) {
			name := strings.TrimSpace(ref.DisplayName)
			if name == "" {
				return nil
			}
			return []string{name}
		}
	}
	return nil
}

func usageQueryNormalizeLegacyUsernames(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func usageQueryFormatDBTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
}

func usageQueryLocation(timezone string) *time.Location {
	if loc, err := time.LoadLocation(strings.TrimSpace(timezone)); err == nil {
		return loc
	}
	return time.Local
}

func queryUsageTopUsers(db *sql.DB, opts usageQueryOptions, where []string, args []any, limit int) ([]usageQueryUserSummary, error) {
	if strings.TrimSpace(opts.UserID) != "" {
		return queryUsageTargetUserSummary(db, opts.UserID, where, args)
	}
	queryArgs := append([]any{}, args...)
	queryArgs = append(queryArgs, limit)
	rows, err := db.Query(`SELECT MAX(user_id), MAX(username), COUNT(*), COALESCE(SUM(credits),0), COALESCE(SUM(cost_usd),0), COALESCE(SUM(duration_ms),0) FROM usage_records WHERE `+strings.Join(where, " AND ")+` GROUP BY CASE WHEN user_id <> '' THEN 'id:' || user_id WHEN username <> '' THEN 'legacy:' || username ELSE usage_id END ORDER BY COALESCE(SUM(cost_usd),0) DESC, COALESCE(SUM(credits),0) DESC, COUNT(*) DESC LIMIT ?`, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageQueryUserSummary
	for rows.Next() {
		var row usageQueryUserSummary
		if err := rows.Scan(&row.UserID, &row.Username, &row.Records, &row.Credits, &row.CostUSD, &row.DurationMs); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func queryUsageTargetUserSummary(db *sql.DB, userID string, where []string, args []any) ([]usageQueryUserSummary, error) {
	row := usageQueryUserSummary{UserID: strings.TrimSpace(userID)}
	if err := db.QueryRow(`SELECT COALESCE(MAX(username),''), COUNT(*), COALESCE(SUM(credits),0), COALESCE(SUM(cost_usd),0), COALESCE(SUM(duration_ms),0) FROM usage_records WHERE `+strings.Join(where, " AND "), args...).Scan(&row.Username, &row.Records, &row.Credits, &row.CostUSD, &row.DurationMs); err != nil {
		return nil, err
	}
	if row.Records == 0 {
		return nil, nil
	}
	return []usageQueryUserSummary{row}, nil
}

func queryUsageCounts(db *sql.DB, where []string, args []any, column string, limit int) ([]usageQueryCount, error) {
	switch column {
	case "status", "source", "engine":
	default:
		return nil, fmt.Errorf("unsupported usage count column %q", column)
	}
	queryArgs := append([]any{}, args...)
	queryArgs = append(queryArgs, limit)
	rows, err := db.Query(`SELECT `+column+`, COUNT(*) FROM usage_records WHERE `+strings.Join(where, " AND ")+` GROUP BY `+column+` ORDER BY COUNT(*) DESC, `+column+` ASC LIMIT ?`, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageQueryCount
	for rows.Next() {
		var row usageQueryCount
		if err := rows.Scan(&row.Name, &row.Records); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type summary struct {
	SessionsFile           bool `json:"sessions_file"`
	ChannelDirs            int  `json:"channel_dirs"`
	CronStore              bool `json:"cron_store"`
	MonitorStore           bool `json:"monitor_store"`
	AuditDB                bool `json:"audit_db"`
	MCPPolicyDB            bool `json:"mcp_policy_db"`
	KiroAgentRuntimeDir    bool `json:"kiro_agent_runtime_dir"`
	LegacyKiroRuntimeDir   bool `json:"legacy_kiro_runtime_dir"`
	RuntimeMCPConfig       bool `json:"runtime_mcp_config"`
	RuntimeCLISettingsFile bool `json:"runtime_cli_settings_file"`
}

type channelData struct {
	ChannelID       string `json:"channel_id"`
	Name            string `json:"name,omitempty"`
	Type            string `json:"type,omitempty"`
	ParentChannelID string `json:"parent_channel_id,omitempty"`
	ParentName      string `json:"parent_name,omitempty"`
	ChatLog         bool   `json:"chat_log"`
	MemoryFile      bool   `json:"memory_file"`
}

type channelHistoryPageResult struct {
	Query      string                 `json:"query"`
	TargetID   string                 `json:"target_id"`
	Limit      int                    `json:"limit"`
	Offset     int                    `json:"offset"`
	Returned   int                    `json:"returned"`
	HasMore    bool                   `json:"has_more"`
	NextOffset int                    `json:"next_offset,omitempty"`
	Message    string                 `json:"message,omitempty"`
	Results    []channelHistoryResult `json:"results"`
}

func channelHistoryPage(query, targetID string, limit, offset int, hasMore bool, rows []audit.TimelineEvent) channelHistoryPageResult {
	results := channelHistoryResults(rows)
	page := channelHistoryPageResult{
		Query:    query,
		TargetID: targetID,
		Limit:    limit,
		Offset:   offset,
		Returned: len(results),
		HasMore:  hasMore,
		Results:  results,
	}
	if hasMore {
		page.NextOffset = offset + len(results)
	}
	return page
}

type channelHistoryResult struct {
	Kind                   string                    `json:"kind"`
	Type                   string                    `json:"type"`
	ChannelID              string                    `json:"channel_id,omitempty"`
	TargetID               string                    `json:"target_id,omitempty"`
	ThreadID               string                    `json:"thread_id,omitempty"`
	MessageID              string                    `json:"message_id,omitempty"`
	UserID                 string                    `json:"user_id,omitempty"`
	AuthorID               string                    `json:"author_id,omitempty"`
	AuthorUsername         string                    `json:"author_username,omitempty"`
	WebhookID              string                    `json:"webhook_id,omitempty"`
	Command                string                    `json:"command,omitempty"`
	Status                 string                    `json:"status,omitempty"`
	RecordedAt             string                    `json:"recorded_at"`
	ContentSnippet         string                    `json:"content_snippet,omitempty"`
	Embeds                 []*discordgo.MessageEmbed `json:"embeds,omitempty"`
	OriginalAuthorID       string                    `json:"original_author_id,omitempty"`
	OriginalAuthorUsername string                    `json:"original_author_username,omitempty"`
	DeletionNote           string                    `json:"deletion_note,omitempty"`
	DeletedMessageCount    int                       `json:"deleted_message_count,omitempty"`
}

func channelHistoryResults(rows []audit.TimelineEvent) []channelHistoryResult {
	out := make([]channelHistoryResult, 0, len(rows))
	for _, row := range rows {
		snippet := strings.TrimSpace(row.Content)
		if snippet == "" {
			snippet = row.ContentSnippet
		}
		out = append(out, channelHistoryResult{
			Kind:                   row.Kind,
			Type:                   row.Type,
			ChannelID:              row.ChannelID,
			TargetID:               row.TargetID,
			ThreadID:               row.ThreadID,
			MessageID:              row.MessageID,
			UserID:                 row.UserID,
			AuthorID:               row.AuthorID,
			AuthorUsername:         row.AuthorUsername,
			WebhookID:              row.WebhookID,
			Command:                row.Command,
			Status:                 row.Status,
			RecordedAt:             row.RecordedAt,
			ContentSnippet:         compactHistorySnippet(snippet, 500),
			Embeds:                 row.Embeds,
			OriginalAuthorID:       row.OriginalAuthorID,
			OriginalAuthorUsername: row.OriginalAuthorUsername,
			DeletionNote:           row.DeletionNote,
			DeletedMessageCount:    row.DeletedMessageCount,
		})
	}
	return out
}

func compactHistorySnippet(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if s == "" || maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return string(runes[:1])
	}
	return string(runes[:maxRunes-1]) + "…"
}

type targetState struct {
	GuildID                  string               `json:"guild_id"`
	TargetChannelID          string               `json:"target_channel_id"`
	DisableEgress            bool                 `json:"disable_egress"`
	RemoteA2A                bool                 `json:"remote_a2a"`
	AllowMemoryWrite         bool                 `json:"allow_memory_write"`
	DelegationDepth          int                  `json:"delegation_depth"`
	RequesterID              string               `json:"requester_id"`
	RequesterName            string               `json:"requester_name"`
	Source                   string               `json:"source"`
	CanManageChannel         bool                 `json:"can_manage_channel"`
	CanManageGuild           bool                 `json:"can_manage_guild"`
	VisibleScheduleTargetIDs []string             `json:"visible_schedule_target_ids"`
	AllowedMentionUserIDs    []string             `json:"allowed_mention_user_ids"`
	MentionRefs              []discordmention.Ref `json:"mention_refs,omitempty"`
}

func dataDir() string {
	if dir := strings.TrimSpace(os.Getenv("DATA_DIR")); dir != "" {
		return dir
	}
	return "./data"
}

func memoryOwnerChannelID(requested string) (string, error) {
	if err := validateBoundChannel(requested); err != nil {
		return "", err
	}
	if bound := strings.TrimSpace(os.Getenv("BOT_TOOLS_CHANNEL_ID")); bound != "" {
		return bound, nil
	}
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return "", fmt.Errorf("channel_id is required")
	}
	return requested, nil
}

func readMemoryEntries(dataDir, channelID string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(dataDir, "ch-"+channelID, "memory.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read memory: %w", err)
	}
	var entries []string
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("parse memory: %w", err)
	}
	return entries, nil
}

func safeMemoryEntry(raw string) (string, error) {
	entry := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if entry == "" {
		return "", fmt.Errorf("entry is required")
	}
	if len([]rune(entry)) > 1000 {
		return "", fmt.Errorf("entry exceeds 1000 characters")
	}
	lower := strings.ToLower(entry)
	for _, blocked := range []string{"api_key", "apikey", "token", "password", "secret", "credential", "authorization", "bearer "} {
		if strings.Contains(lower, blocked) {
			return "", fmt.Errorf("entry appears to contain secret-bearing text and was not queued")
		}
	}
	if redacted := secrets.FromEnv().Redact(entry); redacted != entry {
		return "", fmt.Errorf("entry appears to contain a known secret and was not queued")
	}
	return entry, nil
}

func validateMemoryPurpose(entry, reason string) error {
	if looksLikeKnowledgeBaseUpdateRequest(reason) || looksLikeKnowledgeBaseUpdateRequest(entry) {
		return fmt.Errorf("bot_memory_add stores Discord channel memory, not knowledge base updates; use a knowledge-base-specific workflow/tool when available, or tell the user this bot cannot write that knowledge base from Discord")
	}
	return nil
}

func looksLikeKnowledgeBaseUpdateRequest(text string) bool {
	norm := normalizeMemoryPurposeText(text)
	if norm == "" {
		return false
	}
	if containsAny(norm, []string{
		"add to corpus", "add to document corpus", "update docs", "update documents",
		"index docs", "index the docs", "index documents", "reindex docs", "reindex documents",
		"ingest docs", "ingest documents", "write docs", "write documents",
	}) {
		return true
	}
	if hasChineseKnowledgeBaseTarget(norm) {
		return containsAny(norm, []string{
			"更新", "新增", "加入", "加到", "寫入", "写入", "存到", "存入", "放到", "放入", "記錄到", "记录到", "錄入", "录入",
		})
	}
	return hasKnowledgeBaseTarget(norm) && hasEnglishKnowledgeBaseWriteVerb(norm)
}

func normalizeMemoryPurposeText(text string) string {
	text = strings.ToLower(strings.TrimSpace(text))
	text = strings.NewReplacer(
		"knowledge-base", "knowledge base",
		"knowledge_base", "knowledge base",
		"add-to-corpus", "add to corpus",
		"update-docs", "update docs",
		"index-docs", "index docs",
	).Replace(text)
	return strings.Join(strings.Fields(text), " ")
}

func hasChineseKnowledgeBaseTarget(text string) bool {
	return containsAny(text, []string{"知識庫", "知识库", "文件索引", "知識索引", "知识索引"})
}

func hasKnowledgeBaseTarget(text string) bool {
	if hasChineseKnowledgeBaseTarget(text) || containsAny(text, []string{
		"knowledge base", "knowledgebase", "project knowledge", "document corpus", "searchable index", "docs", "documents", "corpus",
	}) {
		return true
	}
	for _, field := range strings.Fields(text) {
		if normalizePurposeField(field) == "kb" {
			return true
		}
	}
	return false
}

func hasEnglishKnowledgeBaseWriteVerb(text string) bool {
	for _, field := range strings.Fields(text) {
		switch normalizePurposeField(field) {
		case "update", "add", "write", "store", "save", "record", "ingest", "upload", "insert":
			return true
		}
	}
	return false
}

func normalizePurposeField(field string) string {
	return strings.Trim(field, " \t\r\n.,;:!?()[]{}'\"`")
}

func containsAny(text string, needles []string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func queueAuditedMemoryAction(action botegress.Action) (string, error) {
	if !botToolsAuditEnabled() {
		return "", fmt.Errorf("audit logging must be enabled before bot memory tools can write durable memory")
	}
	action, err := botegress.PrepareAction(action)
	if err != nil {
		return "", err
	}
	if err := recordQueuedMemoryAudit(action); err != nil {
		return "", fmt.Errorf("record memory audit event: %w", err)
	}
	id, err := botegress.WritePending(dataDir(), action)
	if err != nil {
		return "", err
	}
	return id, nil
}

func recordQueuedMemoryAudit(action botegress.Action) error {
	recordContent := botToolsAuditRecordContent()
	store, err := audit.Open(audit.Config{DataDir: dataDir(), DBPath: botToolsAuditDBPath(), RecordContent: recordContent})
	if err != nil {
		return err
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	content := ""
	if recordContent {
		content = action.MemoryEntry
	}
	return store.RecordBotEvent(ctx, audit.BotEvent{
		Type:      "bot_memory_update_queued",
		GuildID:   strings.TrimSpace(os.Getenv("BOT_TOOLS_GUILD_ID")),
		ChannelID: action.ChannelID,
		TargetID:  action.ChannelID,
		Command:   action.Action,
		Source:    "bot_tools_mcp",
		Status:    "queued",
		Content:   content,
		Metadata: map[string]any{
			"action":       action.Action,
			"action_id":    action.ID,
			"entry_len":    len(action.MemoryEntry),
			"memory_index": action.MemoryIndex,
			"requested_by": action.RequestedBy,
			"reason":       action.Reason,
		},
	})
}

func botToolsAuditEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("AUDIT_LOG_ENABLED")))
	return raw == "" || raw == "1" || raw == "true" || raw == "yes" || raw == "on"
}

func botToolsAuditRecordContent() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("AUDIT_LOG_RECORD_CONTENT")))
	return raw == "" || raw == "1" || raw == "true" || raw == "yes" || raw == "on"
}

func botToolsAuditDBPath() string {
	if path := strings.TrimSpace(os.Getenv("AUDIT_LOG_DB")); path != "" {
		return path
	}
	return audit.AuditDBPath(dataDir())
}

func validateBoundChannel(channelID string) error {
	bound := strings.TrimSpace(os.Getenv("BOT_TOOLS_CHANNEL_ID"))
	target := strings.TrimSpace(os.Getenv("BOT_TOOLS_TARGET_CHANNEL_ID"))
	currentTarget := currentTargetStateChannelID()
	channelID = strings.TrimSpace(channelID)
	if bound == "" || channelID == bound || (target != "" && channelID == target) || (currentTarget != "" && channelID == currentTarget) {
		return nil
	}
	return fmt.Errorf("channel_id %s is not allowed for this bot-tools session", channelID)
}

func deliveryChannelID(requested string) string {
	if target := currentTargetStateChannelID(); target != "" {
		return target
	}
	if target := strings.TrimSpace(os.Getenv("BOT_TOOLS_TARGET_CHANNEL_ID")); target != "" {
		return target
	}
	return strings.TrimSpace(requested)
}

func cronOwnerChannelID(requested string) (string, error) {
	if err := validateBoundChannel(requested); err != nil {
		return "", err
	}
	if bound := strings.TrimSpace(os.Getenv("BOT_TOOLS_CHANNEL_ID")); bound != "" {
		return bound, nil
	}
	return strings.TrimSpace(requested), nil
}

func boundGuildID(requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if bound := strings.TrimSpace(os.Getenv("BOT_TOOLS_GUILD_ID")); bound != "" {
		if requested != "" && requested != bound {
			return "", fmt.Errorf("guild_id %s is not allowed for this bot-tools session", requested)
		}
		return bound, nil
	}
	if requested == "" {
		return "", fmt.Errorf("guild_id is required")
	}
	return requested, nil
}

func auditToolTargetID(requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		if target := currentTargetStateChannelID(); target != "" {
			return target, nil
		}
		if target := strings.TrimSpace(os.Getenv("BOT_TOOLS_TARGET_CHANNEL_ID")); target != "" {
			return target, nil
		}
		requested = strings.TrimSpace(os.Getenv("BOT_TOOLS_CHANNEL_ID"))
	}
	if requested == "" {
		return "", fmt.Errorf("target_id is required")
	}
	if err := validateBoundChannel(requested); err != nil {
		return "", err
	}
	return requested, nil
}

func authenticatedScheduleActorFor(action string) (targetState, error) {
	return authenticatedReminderActorFor(action)
}

func authorizeScheduledJobMutation(job *heartbeat.CronJob, ownerChannelID, _ string, actor targetState) error {
	if job == nil {
		return heartbeat.ErrCronMutationNotFound
	}
	if strings.TrimSpace(job.OwnerChannelID) != strings.TrimSpace(ownerChannelID) {
		return heartbeat.ErrCronMutationWrongTarget
	}
	visibleTargetID := strings.TrimSpace(job.OwnerChannelID)
	if job.OneShot {
		visibleTargetID = strings.TrimSpace(job.TargetChannelID)
	}
	if !scheduleTargetVisible(actor, visibleTargetID) {
		return heartbeat.ErrCronMutationWrongTarget
	}
	actorID := strings.TrimSpace(actor.RequesterID)
	creatorID := strings.TrimSpace(job.CreatedByID)
	if actorID == "" || (!actor.CanManageChannel && (creatorID == "" || creatorID != actorID)) {
		return heartbeat.ErrCronMutationForbidden
	}
	return nil
}

func authenticatedReminderCreateActor() (targetState, error) {
	return authenticatedReminderActorFor("reminder creation")
}

func authenticatedReminderActor() (targetState, error) {
	return authenticatedReminderActorFor("reminder update")
}

func authenticatedReminderActorFor(action string) (targetState, error) {
	state, ok := currentTargetState()
	if !ok || strings.TrimSpace(state.RequesterID) == "" {
		return targetState{}, fmt.Errorf("%s requires authenticated Discord request context", action)
	}
	if state.RemoteA2A {
		return targetState{}, fmt.Errorf("%s requires a local Discord request context", action)
	}
	if strings.TrimSpace(os.Getenv("BOT_TOOLS_CHANNEL_ID")) == "" {
		return targetState{}, fmt.Errorf("%s requires a bound Discord channel", action)
	}
	return state, nil
}

func authorizeReminderUpdate(job *heartbeat.CronJob, actor targetState) error {
	if job == nil {
		return heartbeat.ErrReminderNotFound
	}
	if !job.OneShot {
		return heartbeat.ErrReminderNotOneShot
	}
	if !scheduleTargetVisible(actor, strings.TrimSpace(job.TargetChannelID)) {
		return heartbeat.ErrReminderWrongTarget
	}
	if strings.TrimSpace(actor.RequesterID) == "" {
		return heartbeat.ErrReminderUnauthenticated
	}
	return nil
}

func scheduleTargetVisible(actor targetState, targetID string) bool {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return false
	}
	for _, visibleID := range actor.VisibleScheduleTargetIDs {
		if strings.TrimSpace(visibleID) == targetID {
			return true
		}
	}
	if len(actor.VisibleScheduleTargetIDs) > 0 {
		return false
	}
	return targetID == strings.TrimSpace(actor.TargetChannelID) ||
		targetID == strings.TrimSpace(os.Getenv("BOT_TOOLS_CHANNEL_ID"))
}

func authenticatedMonitorActor() (targetState, error) {
	return authenticatedMonitorActorFor("monitor mutation tools")
}

func authenticatedMonitorListActor() (targetState, error) {
	return authenticatedMonitorActorFor("monitor listing tools")
}

func authenticatedMonitorActorFor(toolLabel string) (targetState, error) {
	state, ok := currentTargetState()
	if !ok || strings.TrimSpace(state.RequesterID) == "" {
		return targetState{}, fmt.Errorf("%s require authenticated Discord request context", toolLabel)
	}
	if state.RemoteA2A {
		return targetState{}, fmt.Errorf("%s require a local Discord request context", toolLabel)
	}
	if strings.TrimSpace(os.Getenv("BOT_TOOLS_CHANNEL_ID")) == "" {
		return targetState{}, fmt.Errorf("%s require a bound Discord channel", toolLabel)
	}
	return state, nil
}

func currentTargetStateChannelID() string {
	state, ok := currentTargetState()
	if !ok {
		return ""
	}
	return strings.TrimSpace(state.TargetChannelID)
}

func botToolsEgressDisabled() bool {
	state, ok := currentTargetState()
	return ok && state.DisableEgress
}

func botToolsWriteDisabled() bool {
	state, ok := currentTargetState()
	if ok {
		return state.DisableEgress || state.RemoteA2A
	}
	return strings.TrimSpace(os.Getenv("BOT_TOOLS_TARGET_STATE_PATH")) != ""
}

func botToolsMemoryWriteDisabled() bool {
	state, ok := currentTargetState()
	if ok && state.RemoteA2A && state.AllowMemoryWrite {
		return false
	}
	if ok {
		return state.DisableEgress
	}
	return strings.TrimSpace(os.Getenv("BOT_TOOLS_TARGET_STATE_PATH")) != ""
}

func botToolsWriteDisabledResult() *mcp.CallToolResult {
	return mcp.NewToolResultError(botToolsWriteDisabledMessage())
}

func botToolsWriteDisabledMessage() string {
	state, ok := currentTargetState()
	if !ok && strings.TrimSpace(os.Getenv("BOT_TOOLS_TARGET_STATE_PATH")) != "" {
		return "Bot-tools write actions are disabled until the bot-tools target state can be verified."
	}
	if ok && strings.TrimSpace(state.Source) == "monitor" {
		return "Bot-tools write actions are disabled during monitor background checks."
	}
	if ok && state.RemoteA2A {
		return "Bot-tools write actions are disabled for remote A2A tasks."
	}
	return "Bot-tools write actions are disabled for this private bot task."
}

func remoteA2AMemoryWriteAllowed() bool {
	state, ok := currentTargetState()
	if !ok || !state.RemoteA2A {
		return true
	}
	return state.AllowMemoryWrite
}

func resolveBotSendFilePath(filePath string) (string, error) {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return "", fmt.Errorf("file_path is required")
	}
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return "", fmt.Errorf("resolve file_path: %w%s", err, imageURLHandoffHint())
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("file_path is not readable before queueing%s", imageURLHandoffHint())
	}
	if info.IsDir() {
		return "", fmt.Errorf("file_path must be a file, not a directory%s", imageURLHandoffHint())
	}
	return abs, nil
}

func validateBotSendFilePath(filePath string) error {
	_, err := resolveBotSendFilePath(filePath)
	return err
}

func queuedSafeDeliveryResult(kind, id string) string {
	return fmt.Sprintf("%s accepted into safe Discord delivery queue (%s). This confirms queueing only; redaction, upload, and delivery happen asynchronously after this tool returns.", kind, id)
}

func imageURLHandoffHint() string {
	return "; if another tool returned an HTTP(S) image URL, use bot_send_image_url with that URL instead of passing a local, container, remote, or tool-artifact path to bot_send_file."
}

var (
	botImageLookupIP    = net.DefaultResolver.LookupIP
	botImageDialContext = (&net.Dialer{}).DialContext
)

func newBotImageHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := resolvePublicBotImageHost(ctx, host)
		if err != nil {
			return nil, err
		}
		return botImageDialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return fmt.Errorf("too many image URL redirects")
			}
			if _, err := validateBotImageURL(req.URL.String()); err != nil {
				return fmt.Errorf("image URL redirect blocked: %w", err)
			}
			return nil
		},
	}
}

func resolvePublicBotImageHost(ctx context.Context, host string) ([]net.IP, error) {
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return nil, fmt.Errorf("image URL host resolves to a private address")
	}
	ips, err := botImageLookupIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve image URL host: %w", err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("image URL host has no addresses")
	}
	for _, ip := range ips {
		if !botImageIPAllowed(ip) {
			return nil, fmt.Errorf("image URL host resolves to a private address")
		}
	}
	return ips, nil
}

var blockedBotImageIPPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("192.31.196.0/24"),
	netip.MustParsePrefix("192.52.193.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.175.48.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

func botImageIPAllowed(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() {
		return false
	}
	for _, prefix := range blockedBotImageIPPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

func fetchValidatedImageURL(ctx context.Context, rawURL, filename string) (string, error) {
	u, err := validateBotImageURL(rawURL)
	if err != nil {
		return "", err
	}
	client := newBotImageHTTPClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", fmt.Errorf("create image URL request: %w", err)
	}
	req.Header.Set("Accept", "image/jpeg,image/png")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch image URL: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("fetch image URL: unexpected HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, botegress.MaxValidatedImageBytes+1))
	if err != nil {
		return "", fmt.Errorf("read image URL response: %w", err)
	}
	if int64(len(body)) > botegress.MaxValidatedImageBytes {
		return "", fmt.Errorf("image exceeds upload size limit (%d bytes)", botegress.MaxValidatedImageBytes)
	}
	contentType := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if contentType != "image/jpeg" && contentType != "image/png" {
		contentType = ""
	}
	return botegress.WriteValidatedImageBytes(body, contentType, filename, filepath.Join(dataDir(), "egress", "incoming"), secrets.FromEnv())
}

func validateBotImageURL(rawURL string) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, fmt.Errorf("url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse image URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("image URL scheme must be http or https")
	}
	if u.User != nil {
		return nil, fmt.Errorf("image URL must not include credentials")
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return nil, fmt.Errorf("image URL host is required")
	}
	return u, nil
}

func validateMentionUserID(userID string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil
	}
	state, ok := currentTargetState()
	if !ok || len(state.AllowedMentionUserIDs) == 0 {
		return fmt.Errorf("mention_user_id %s cannot be verified because this bot-tools session has no Discord mention allowlist", userID)
	}
	for _, allowed := range state.AllowedMentionUserIDs {
		if strings.TrimSpace(allowed) == userID {
			return nil
		}
	}
	return fmt.Errorf("mention_user_id %s is not in the verified Discord mention references for this job", userID)
}

func currentTargetState() (targetState, bool) {
	path := strings.TrimSpace(os.Getenv("BOT_TOOLS_TARGET_STATE_PATH"))
	if path == "" {
		return targetState{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return targetState{}, false
	}
	var state targetState
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, false
	}
	return state, true
}

func currentMentionRefs() []discordmention.Ref {
	state, ok := currentTargetState()
	if !ok || len(state.MentionRefs) == 0 {
		return nil
	}
	return append([]discordmention.Ref(nil), state.MentionRefs...)
}

func dataSummary(root string) (summary, error) {
	root = filepath.Clean(root)
	rows, err := listChannelData(root)
	if err != nil {
		return summary{}, err
	}
	agentRuntimeDir := filepath.Join(root, "kiro-agent-runtime")
	return summary{
		SessionsFile:           fileExists(filepath.Join(root, "sessions.json")),
		ChannelDirs:            len(rows),
		CronStore:              fileExists(filepath.Join(root, "cron", "cron.json")),
		MonitorStore:           fileExists(filepath.Join(root, "monitor", "monitor.json")),
		AuditDB:                fileExists(filepath.Join(root, "audit", "discord.sqlite")),
		MCPPolicyDB:            fileExists(filepath.Join(root, "mcp", "policy.sqlite")),
		KiroAgentRuntimeDir:    dirExists(agentRuntimeDir),
		LegacyKiroRuntimeDir:   dirExists(filepath.Join(root, "kiro-runtime")),
		RuntimeMCPConfig:       fileExists(filepath.Join(agentRuntimeDir, "settings", "mcp.json")),
		RuntimeCLISettingsFile: fileExists(filepath.Join(agentRuntimeDir, "settings", "cli.json")),
	}, nil
}

func listChannelData(root string) ([]channelData, error) {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read data dir: %w", err)
	}
	metadata, err := channelmeta.Read(root)
	if err != nil {
		return nil, err
	}
	var out []channelData
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "ch-") {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		channelID := strings.TrimPrefix(entry.Name(), "ch-")
		meta := metadata[channelID]
		parent := metadata[meta.ParentChannelID]
		out = append(out, channelData{
			ChannelID:       channelID,
			Name:            meta.Name,
			Type:            meta.Type,
			ParentChannelID: meta.ParentChannelID,
			ParentName:      parent.Name,
			ChatLog:         fileExists(filepath.Join(dir, "chat.jsonl")),
			MemoryFile:      fileExists(filepath.Join(dir, "memory.json")),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ChannelID < out[j].ChannelID })
	return out, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// --- Cron pending mechanism ---

type pendingJob struct {
	Name            string `json:"name"`
	Schedule        string `json:"schedule"`
	ScheduleHuman   string `json:"schedule_human,omitempty"`
	Prompt          string `json:"prompt"`
	OwnerChannelID  string `json:"owner_channel_id,omitempty"`
	TargetChannelID string `json:"channel_id"`
	GuildID         string `json:"guild_id"`
	CreatedBy       string `json:"created_by,omitempty"`
	CreatedByID     string `json:"created_by_id,omitempty"`
	NextRun         string `json:"next_run,omitempty"`
	MentionID       string `json:"mention_id,omitempty"`
	OneShot         bool   `json:"one_shot,omitempty"`
	UseAgent        bool   `json:"use_agent,omitempty"`
}

type pendingAction struct {
	Action                 string                    `json:"action"` // "create", "create_reminder", "update", "update_reminder", or "delete"
	ActionID               string                    `json:"action_id,omitempty"`
	GuildID                string                    `json:"guild_id,omitempty"`
	Job                    *pendingJob               `json:"job,omitempty"`
	JobID                  string                    `json:"job_id,omitempty"`
	ContextChannelID       string                    `json:"channel_id,omitempty"`
	Update                 *heartbeat.CronUpdate     `json:"update,omitempty"`
	ReminderUpdate         *heartbeat.ReminderUpdate `json:"reminder_update,omitempty"`
	ActorID                string                    `json:"actor_id,omitempty"`
	ActorName              string                    `json:"actor_name,omitempty"`
	Source                 string                    `json:"source,omitempty"`
	CanManageChannel       bool                      `json:"can_manage_channel,omitempty"`
	AllowChannelMember     bool                      `json:"allow_channel_member,omitempty"`
	AllowCreator           bool                      `json:"allow_creator,omitempty"`
	TransferAccountability bool                      `json:"transfer_accountability,omitempty"`
}

func queueAuditedPending(root string, action pendingAction) error {
	if !botToolsAuditEnabled() {
		return fmt.Errorf("audit logging must be enabled before bot-tools can change schedules")
	}
	if strings.TrimSpace(action.ActionID) == "" {
		action.ActionID = uuid.NewString()
	}
	if strings.TrimSpace(action.Source) == "" {
		action.Source = "bot_tools_mcp"
	}
	if state, ok := currentTargetState(); ok && strings.TrimSpace(action.GuildID) == "" {
		action.GuildID = strings.TrimSpace(state.GuildID)
	}
	if err := validatePendingAction(action); err != nil {
		return err
	}
	event := queuedCronAuditEvent(action, "queued", nil)
	if err := recordScheduleAudit(event); err != nil {
		return fmt.Errorf("record schedule audit event: %w", err)
	}
	if err := writePending(root, action); err != nil {
		_ = recordScheduleAudit(queuedCronAuditEvent(action, "rejected", err))
		return err
	}
	return nil
}

func queuedCronAuditEvent(action pendingAction, status string, actionErr error) heartbeat.ScheduleMutationAuditEvent {
	event := heartbeat.ScheduleMutationAuditEvent{
		ActionID:        action.ActionID,
		Resource:        "cron",
		Action:          action.Action,
		Status:          status,
		GuildID:         firstNonEmpty(action.GuildID, strings.TrimSpace(os.Getenv("BOT_TOOLS_GUILD_ID"))),
		OwnerChannelID:  strings.TrimSpace(action.ContextChannelID),
		TargetChannelID: strings.TrimSpace(action.ContextChannelID),
		JobID:           strings.TrimSpace(action.JobID),
		ActorID:         strings.TrimSpace(action.ActorID),
		ActorName:       strings.TrimSpace(action.ActorName),
		Source:          strings.TrimSpace(action.Source),
	}
	if action.Job != nil {
		event.GuildID = strings.TrimSpace(action.Job.GuildID)
		event.OwnerChannelID = strings.TrimSpace(action.Job.OwnerChannelID)
		event.TargetChannelID = strings.TrimSpace(action.Job.TargetChannelID)
		if action.Job.OneShot || action.Action == "create_reminder" {
			event.Resource = "reminder"
		}
	}
	switch action.Action {
	case "create":
		event.ChangedFields = []string{"name", "schedule", "prompt", "enabled"}
	case "create_reminder":
		event.Resource = "reminder"
		event.ChangedFields = []string{"name", "time", "content", "mention_user_id", "enabled"}
	case "update":
		if action.Update != nil {
			event.ChangedFields = cronUpdateFieldNames(*action.Update)
		}
	case "update_reminder":
		event.Resource = "reminder"
		if action.ReminderUpdate != nil {
			event.ChangedFields = reminderUpdateFieldNames(*action.ReminderUpdate)
		}
	case "delete":
		event.ChangedFields = []string{"deleted"}
	}
	if botToolsAuditRecordContent() {
		event.Content = redactedScheduleContent(action)
	}
	if actionErr != nil {
		event.Error = actionErr.Error()
	}
	return event
}

func queueAuditedMonitorPending(root string, action heartbeat.MonitorPendingAction) error {
	if !botToolsAuditEnabled() {
		return fmt.Errorf("audit logging must be enabled before bot-tools can change monitors")
	}
	if strings.TrimSpace(action.ActionID) == "" {
		action.ActionID = uuid.NewString()
	}
	if strings.TrimSpace(action.Source) == "" {
		action.Source = "bot_tools_mcp"
	}
	if state, ok := currentTargetState(); ok && strings.TrimSpace(action.GuildID) == "" {
		action.GuildID = strings.TrimSpace(state.GuildID)
	}
	if err := validateMonitorPendingAction(action); err != nil {
		return err
	}
	event := queuedMonitorAuditEvent(action, "queued", nil)
	if err := recordScheduleAudit(event); err != nil {
		return fmt.Errorf("record monitor audit event: %w", err)
	}
	if err := writeMonitorPending(root, action); err != nil {
		_ = recordScheduleAudit(queuedMonitorAuditEvent(action, "rejected", err))
		return err
	}
	return nil
}

func queuedMonitorAuditEvent(action heartbeat.MonitorPendingAction, status string, actionErr error) heartbeat.ScheduleMutationAuditEvent {
	event := heartbeat.ScheduleMutationAuditEvent{
		ActionID:        action.ActionID,
		Resource:        "monitor",
		Action:          action.Action,
		Status:          status,
		GuildID:         firstNonEmpty(action.GuildID, strings.TrimSpace(os.Getenv("BOT_TOOLS_GUILD_ID"))),
		OwnerChannelID:  strings.TrimSpace(action.ChannelID),
		TargetChannelID: strings.TrimSpace(action.ChannelID),
		JobID:           strings.TrimSpace(action.JobID),
		ActorID:         strings.TrimSpace(action.ActorID),
		ActorName:       strings.TrimSpace(action.ActorName),
		Source:          strings.TrimSpace(action.Source),
	}
	if action.Job != nil {
		event.GuildID = strings.TrimSpace(action.Job.GuildID)
		event.OwnerChannelID = strings.TrimSpace(action.Job.ChannelID)
		event.TargetChannelID = strings.TrimSpace(action.Job.ChannelID)
	}
	switch action.Action {
	case "create":
		event.ChangedFields = []string{"name", "schedule", "check_prompt", "notify_when", "enabled"}
	case "update":
		if action.Update != nil {
			event.ChangedFields = monitorUpdateFieldNames(*action.Update)
		}
	case "delete":
		event.ChangedFields = []string{"deleted"}
	}
	if botToolsAuditRecordContent() {
		raw, _ := json.Marshal(action)
		event.Content = secrets.RedactEnv(string(raw))
	}
	if actionErr != nil {
		event.Error = actionErr.Error()
	}
	return event
}

func recordScheduleAudit(event heartbeat.ScheduleMutationAuditEvent) error {
	store, err := audit.Open(audit.Config{
		DataDir:       dataDir(),
		DBPath:        botToolsAuditDBPath(),
		RecordContent: botToolsAuditRecordContent(),
	})
	if err != nil {
		return err
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return store.RecordBotEvent(ctx, scheduleMutationAuditBotEvent(event))
}

func scheduleMutationAuditBotEvent(event heartbeat.ScheduleMutationAuditEvent) audit.BotEvent {
	return audit.BotEvent{
		Type:            "bot_schedule_change_" + strings.TrimSpace(event.Status),
		GuildID:         event.GuildID,
		ChannelID:       event.OwnerChannelID,
		TargetID:        event.TargetChannelID,
		ParentChannelID: event.OwnerChannelID,
		JobID:           event.JobID,
		UserID:          event.ActorID,
		Username:        event.ActorName,
		Command:         event.Action,
		Source:          event.Source,
		Status:          event.Status,
		Content:         event.Content,
		Error:           event.Error,
		Metadata: map[string]any{
			"action_id":      event.ActionID,
			"resource":       event.Resource,
			"action":         event.Action,
			"changed_fields": event.ChangedFields,
		},
	}
}

func redactedScheduleContent(action pendingAction) string {
	raw, _ := json.Marshal(action)
	return secrets.RedactEnv(string(raw))
}

func cronUpdateFieldNames(update heartbeat.CronUpdate) []string {
	var fields []string
	if update.Name != nil {
		fields = append(fields, "name")
	}
	if update.Schedule != nil {
		fields = append(fields, "schedule")
	}
	if update.Prompt != nil {
		fields = append(fields, "prompt")
	}
	if update.Enabled != nil {
		fields = append(fields, "enabled")
	}
	return fields
}

func reminderUpdateFieldNames(update heartbeat.ReminderUpdate) []string {
	var fields []string
	if update.Name != nil {
		fields = append(fields, "name")
	}
	if update.ScheduleHuman != nil || update.NextRun != nil {
		fields = append(fields, "time")
	}
	if update.Prompt != nil {
		fields = append(fields, "content")
	}
	if update.Enabled != nil {
		fields = append(fields, "enabled")
	}
	if update.MentionID != nil {
		fields = append(fields, "mention_user_id")
	}
	return fields
}

func monitorUpdateFieldNames(update heartbeat.MonitorUpdate) []string {
	var fields []string
	if update.Name != nil {
		fields = append(fields, "name")
	}
	if update.Schedule != nil {
		fields = append(fields, "schedule")
	}
	if update.CheckPrompt != nil {
		fields = append(fields, "check_prompt")
	}
	if update.NotifyWhen != nil {
		fields = append(fields, "notify_when")
	}
	if update.Enabled != nil {
		fields = append(fields, "enabled")
	}
	return fields
}

func writePending(root string, action pendingAction) error {
	if err := validatePendingAction(action); err != nil {
		return err
	}
	if err := writePendingFile(root, action); err != nil {
		log.Printf("[bot-tools] write cron pending failed: %v", err)
		return fmt.Errorf("scheduled job change could not be queued; check bot logs")
	}
	return nil
}

func writePendingFile(root string, action pendingAction) error {
	dir := filepath.Join(root, "cron", "pending")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create pending dir: %w", err)
	}
	raw, err := json.Marshal(action)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, fmt.Sprintf("%020d-*.tmp", time.Now().UnixNano()))
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(raw); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	finalPath := strings.TrimSuffix(tmp, ".tmp") + ".json"
	if err := os.Rename(tmp, finalPath); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func readMonitorJob(root, jobID string) (*heartbeat.MonitorJob, error) {
	data, err := os.ReadFile(filepath.Join(root, "monitor", "monitor.json"))
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("monitor not found")
	}
	if err != nil {
		log.Printf("[bot-tools] read monitor jobs failed: %v", err)
		return nil, fmt.Errorf("monitor jobs could not be read; check bot logs")
	}
	var jobs map[string]*heartbeat.MonitorJob
	if err := json.Unmarshal(data, &jobs); err != nil {
		log.Printf("[bot-tools] parse monitor jobs failed: %v", err)
		return nil, fmt.Errorf("monitor jobs could not be read; check bot logs")
	}
	job := jobs[strings.TrimSpace(jobID)]
	if job == nil {
		return nil, fmt.Errorf("monitor not found")
	}
	copy := *job
	return &copy, nil
}

func writeMonitorPending(root string, action heartbeat.MonitorPendingAction) error {
	if err := validateMonitorPendingAction(action); err != nil {
		return err
	}
	if err := writeMonitorPendingFile(root, action); err != nil {
		log.Printf("[bot-tools] write monitor pending failed: %v", err)
		return fmt.Errorf("monitor change could not be queued; check bot logs")
	}
	return nil
}

func writeMonitorPendingFile(root string, action heartbeat.MonitorPendingAction) error {
	dir := filepath.Join(root, "monitor", "pending")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create monitor pending dir: %w", err)
	}
	raw, err := json.Marshal(action)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(raw); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	finalPath := strings.TrimSuffix(tmp, ".tmp") + ".json"
	return os.Rename(tmp, finalPath)
}

func validateMonitorPendingAction(action heartbeat.MonitorPendingAction) error {
	switch action.Action {
	case "create":
		if action.Job == nil {
			return fmt.Errorf("create monitor action missing job")
		}
		action.Job.Name = strings.TrimSpace(action.Job.Name)
		action.Job.Schedule = strings.TrimSpace(action.Job.Schedule)
		action.Job.CheckPrompt = strings.TrimSpace(action.Job.CheckPrompt)
		action.Job.NotifyWhen = strings.TrimSpace(action.Job.NotifyWhen)
		action.Job.ChannelID = strings.TrimSpace(action.Job.ChannelID)
		action.Job.GuildID = strings.TrimSpace(action.Job.GuildID)
		action.Job.CreatedBy = strings.TrimSpace(action.Job.CreatedBy)
		action.Job.CreatedByID = strings.TrimSpace(action.Job.CreatedByID)
		action.Job.Model = strings.TrimSpace(action.Job.Model)
		if action.Job.Model != "" {
			return fmt.Errorf("monitor model overrides are not supported by bot-tools; monitors use the channel/default model")
		}
		createUpdate := heartbeat.MonitorUpdate{Name: &action.Job.Name, Schedule: &action.Job.Schedule, CheckPrompt: &action.Job.CheckPrompt, NotifyWhen: &action.Job.NotifyWhen}
		if err := heartbeat.ValidateMonitorUpdate(createUpdate); err != nil {
			return err
		}
		if action.Job.Name == "" || action.Job.Schedule == "" || action.Job.CheckPrompt == "" || action.Job.NotifyWhen == "" || action.Job.ChannelID == "" || action.Job.GuildID == "" {
			return fmt.Errorf("create monitor action requires name, schedule, check_prompt, notify_when, channel_id, and guild_id")
		}
		cronExpr, scheduleHuman, err := heartbeat.ParseMonitorScheduleInput(action.Job.Schedule)
		if err != nil {
			return fmt.Errorf("invalid monitor schedule: %w", err)
		}
		action.Job.Schedule = cronExpr
		if strings.TrimSpace(action.Job.ScheduleHuman) == "" {
			action.Job.ScheduleHuman = scheduleHuman
		}
	case "delete":
		if strings.TrimSpace(action.JobID) == "" || strings.TrimSpace(action.ChannelID) == "" || strings.TrimSpace(action.ActorID) == "" {
			return fmt.Errorf("delete monitor action requires job_id, channel_id, and authenticated actor_id")
		}
	case "update":
		if strings.TrimSpace(action.JobID) == "" || strings.TrimSpace(action.ChannelID) == "" || strings.TrimSpace(action.ActorID) == "" ||
			(!action.CanManageChannel && !action.AllowChannelMember) {
			return fmt.Errorf("update monitor action requires job_id, channel_id, and an authenticated channel member")
		}
		if action.Update == nil {
			return fmt.Errorf("update monitor action requires at least one update field")
		}
		if err := heartbeat.ValidateMonitorUpdate(*action.Update); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown monitor action %q", action.Action)
	}
	return nil
}

func normalizePendingJob(job *pendingJob) {
	if job == nil {
		return
	}
	job.OwnerChannelID = strings.TrimSpace(job.OwnerChannelID)
	job.TargetChannelID = strings.TrimSpace(job.TargetChannelID)
	if job.TargetChannelID == "" {
		job.TargetChannelID = job.OwnerChannelID
	}
	if job.OwnerChannelID == "" {
		job.OwnerChannelID = job.TargetChannelID
	}
}

func validatePendingAction(action pendingAction) error {
	switch action.Action {
	case "create":
		if action.Job == nil {
			return fmt.Errorf("create action missing job")
		}
		action.Job.Name = strings.TrimSpace(action.Job.Name)
		action.Job.Schedule = strings.TrimSpace(action.Job.Schedule)
		action.Job.Prompt = strings.TrimSpace(action.Job.Prompt)
		normalizePendingJob(action.Job)
		action.Job.GuildID = strings.TrimSpace(action.Job.GuildID)
		action.Job.CreatedBy = strings.TrimSpace(action.Job.CreatedBy)
		action.Job.CreatedByID = strings.TrimSpace(action.Job.CreatedByID)
		if action.Job.Name == "" || action.Job.Schedule == "" || action.Job.Prompt == "" || action.Job.OwnerChannelID == "" || action.Job.TargetChannelID == "" || action.Job.GuildID == "" {
			return fmt.Errorf("create action requires name, schedule, prompt, channel_id, and guild_id")
		}
		if _, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(action.Job.Schedule); err != nil {
			return fmt.Errorf("invalid schedule: %w", err)
		}
	case "create_reminder":
		if action.Job == nil {
			return fmt.Errorf("create_reminder action missing job")
		}
		action.Job.Name = strings.TrimSpace(action.Job.Name)
		action.Job.ScheduleHuman = strings.TrimSpace(action.Job.ScheduleHuman)
		action.Job.Prompt = strings.TrimSpace(action.Job.Prompt)
		normalizePendingJob(action.Job)
		action.Job.GuildID = strings.TrimSpace(action.Job.GuildID)
		action.Job.CreatedBy = strings.TrimSpace(action.Job.CreatedBy)
		action.Job.CreatedByID = strings.TrimSpace(action.Job.CreatedByID)
		action.Job.NextRun = strings.TrimSpace(action.Job.NextRun)
		action.Job.MentionID = strings.TrimSpace(action.Job.MentionID)
		if action.Job.Name == "" || action.Job.Prompt == "" || action.Job.OwnerChannelID == "" || action.Job.TargetChannelID == "" || action.Job.GuildID == "" || action.Job.NextRun == "" {
			return fmt.Errorf("create_reminder action requires name, time, content, channel_id, and guild_id")
		}
		if _, err := time.Parse(time.RFC3339, action.Job.NextRun); err != nil {
			return fmt.Errorf("invalid reminder next_run: %w", err)
		}
	case "delete":
		if strings.TrimSpace(action.JobID) == "" || strings.TrimSpace(action.ContextChannelID) == "" || strings.TrimSpace(action.ActorID) == "" {
			return fmt.Errorf("delete action requires job_id, channel_id, and authenticated actor_id")
		}
	case "update":
		if strings.TrimSpace(action.JobID) == "" || strings.TrimSpace(action.ContextChannelID) == "" || strings.TrimSpace(action.ActorID) == "" ||
			(!action.CanManageChannel && !action.AllowChannelMember) {
			return fmt.Errorf("update action requires job_id, channel_id, and an authenticated channel member")
		}
		if action.Update == nil {
			return fmt.Errorf("update action requires at least one update field")
		}
		if err := heartbeat.ValidateCronUpdate(*action.Update); err != nil {
			return err
		}
	case "update_reminder":
		if strings.TrimSpace(action.JobID) == "" || strings.TrimSpace(action.ContextChannelID) == "" || strings.TrimSpace(action.ActorID) == "" {
			return fmt.Errorf("update_reminder action requires job_id, channel_id, and authenticated actor_id")
		}
		if action.ReminderUpdate == nil {
			return fmt.Errorf("update_reminder action requires at least one update field")
		}
		if err := heartbeat.ValidateReminderUpdate(*action.ReminderUpdate); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown action %q", action.Action)
	}
	return nil
}

func parseReminderTime(input, tz string) (time.Time, error) {
	return heartbeat.ParseTime(input, cronLocation(tz))
}

func cronLocation(tz string) *time.Location {
	if loc, err := time.LoadLocation(cronpolicy.TimezoneName(tz)); err == nil {
		return loc
	}
	return time.Now().Location()
}

func reminderName(content string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return "Reminder"
	}
	const max = 30
	rs := []rune(content)
	if len(rs) > max {
		rs = append(rs[:max], '.', '.', '.')
	}
	return "Reminder: " + string(rs)
}

func normalizeStoredCronJob(job *heartbeat.CronJob, metadata map[string]channelmeta.Entry) {
	if job == nil {
		return
	}
	job.OwnerChannelID = strings.TrimSpace(job.OwnerChannelID)
	job.TargetChannelID = strings.TrimSpace(job.TargetChannelID)
	if job.TargetChannelID == "" {
		job.TargetChannelID = job.OwnerChannelID
	}
	if job.OwnerChannelID == "" {
		job.OwnerChannelID = job.TargetChannelID
		if job.OneShot {
			if entry, ok := metadata[job.TargetChannelID]; ok {
				if parentID := strings.TrimSpace(entry.ParentChannelID); parentID != "" {
					job.OwnerChannelID = parentID
				}
			}
		}
	}
}

func readCronJob(root, jobID string) (*heartbeat.CronJob, error) {
	data, err := os.ReadFile(filepath.Join(root, "cron", "cron.json"))
	if os.IsNotExist(err) {
		return nil, heartbeat.ErrReminderNotFound
	}
	if err != nil {
		log.Printf("[bot-tools] read scheduled jobs failed: %v", err)
		return nil, fmt.Errorf("scheduled jobs could not be read; check bot logs")
	}
	var jobs map[string]*heartbeat.CronJob
	if err := json.Unmarshal(data, &jobs); err != nil {
		log.Printf("[bot-tools] parse scheduled jobs failed: %v", err)
		return nil, fmt.Errorf("scheduled jobs could not be read; check bot logs")
	}
	job, ok := jobs[strings.TrimSpace(jobID)]
	if !ok || job == nil {
		return nil, heartbeat.ErrReminderNotFound
	}
	metadata, err := channelmeta.Read(root)
	if err != nil {
		return nil, fmt.Errorf("scheduled job metadata could not be read; check bot logs")
	}
	copy := *job
	normalizeStoredCronJob(&copy, metadata)
	return &copy, nil
}

type cronJobEntry struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Schedule        string `json:"schedule,omitempty"`
	ScheduleHuman   string `json:"schedule_human,omitempty"`
	Prompt          string `json:"prompt"`
	Enabled         bool   `json:"enabled"`
	OneShot         bool   `json:"one_shot"`
	LastRun         string `json:"last_run,omitempty"`
	NextRun         string `json:"next_run,omitempty"`
	TargetChannelID string `json:"target_channel_id"`
	TargetType      string `json:"target_type,omitempty"`
	TargetName      string `json:"target_name,omitempty"`
}

func listCronJobs(root, ownerChannelID string, visibleTargetIDs []string) ([]cronJobEntry, error) {
	path := filepath.Join(root, "cron", "cron.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		log.Printf("[bot-tools] list scheduled jobs failed: %v", err)
		return nil, fmt.Errorf("scheduled jobs could not be listed; check bot logs")
	}
	var jobs map[string]*heartbeat.CronJob
	if err := json.Unmarshal(data, &jobs); err != nil {
		log.Printf("[bot-tools] parse scheduled jobs for list failed: %v", err)
		return nil, fmt.Errorf("scheduled jobs could not be listed; check bot logs")
	}
	metadata, err := channelmeta.Read(root)
	if err != nil {
		return nil, fmt.Errorf("scheduled job metadata could not be read; check bot logs")
	}
	ownerChannelID = strings.TrimSpace(ownerChannelID)
	visibleTargets := make(map[string]struct{}, len(visibleTargetIDs))
	for _, targetID := range visibleTargetIDs {
		if targetID = strings.TrimSpace(targetID); targetID != "" {
			visibleTargets[targetID] = struct{}{}
		}
	}
	if len(visibleTargets) == 0 {
		visibleTargets[ownerChannelID] = struct{}{}
	}
	var out []cronJobEntry
	for _, j := range jobs {
		normalizeStoredCronJob(j, metadata)
		if j == nil || j.OwnerChannelID != ownerChannelID {
			continue
		}
		visibleTargetID := j.OwnerChannelID
		if j.OneShot {
			visibleTargetID = j.TargetChannelID
		}
		if _, visible := visibleTargets[strings.TrimSpace(visibleTargetID)]; !visible {
			continue
		}
		targetMeta := metadata[j.TargetChannelID]
		out = append(out, cronJobEntry{
			ID: j.ID, Name: j.Name, Schedule: j.Schedule, ScheduleHuman: j.ScheduleHuman,
			Prompt: j.Prompt, Enabled: j.Enabled, OneShot: j.OneShot,
			LastRun: j.LastRun, NextRun: j.NextRun, TargetChannelID: j.TargetChannelID,
			TargetType: strings.TrimSpace(targetMeta.Type), TargetName: strings.TrimSpace(targetMeta.Name),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

type monitorJobEntry struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Schedule     string `json:"schedule"`
	CheckPrompt  string `json:"check_prompt"`
	NotifyWhen   string `json:"notify_when"`
	Enabled      bool   `json:"enabled"`
	LastCheckAt  string `json:"last_check_at,omitempty"`
	LastNotifyAt string `json:"last_notify_at,omitempty"`
	NextRun      string `json:"next_run,omitempty"`
}

func listMonitorJobs(root, channelID string) ([]monitorJobEntry, error) {
	path := filepath.Join(root, "monitor", "monitor.json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		log.Printf("[bot-tools] read monitor store failed: %v", err)
		return nil, fmt.Errorf("monitor list could not be loaded; check bot logs")
	}
	var jobs map[string]heartbeat.MonitorJob
	if err := json.Unmarshal(data, &jobs); err != nil {
		return nil, err
	}
	var out []monitorJobEntry
	for _, j := range jobs {
		if j.ChannelID != channelID {
			continue
		}
		out = append(out, monitorJobEntry{
			ID:           j.ID,
			Name:         secrets.RedactEnv(j.Name),
			Schedule:     j.Schedule,
			CheckPrompt:  secrets.RedactEnv(j.CheckPrompt),
			NotifyWhen:   secrets.RedactEnv(j.NotifyWhen),
			Enabled:      j.Enabled,
			LastCheckAt:  j.LastCheckAt,
			LastNotifyAt: j.LastNotifyAt,
			NextRun:      j.NextRun,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
