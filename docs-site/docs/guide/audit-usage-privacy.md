# Audit, Usage, and Privacy

The audit and usage systems answer different questions:

- Audit explains what happened in Discord and through the bot.
- Usage explains which Discord user caused metered agent work.

## Audit Storage

Audit is enabled by default and stores SQLite data at `DATA_DIR/audit/discord.sqlite` unless `AUDIT_LOG_DB` overrides it.

The recorder stores Discord gateway activity and bot-side events, including message creates, updates, deletes, reactions, channel and thread events, interactions, command replies, WebShare share lifecycle and delegated actions, agent lifecycle events, final responses, and delivery success or failure metadata.

Typing events are recorded only when `AUDIT_LOG_RECORD_TYPING=true`.

MCP policy mutations are recorded as `mcp_policy_updated`; system upgrade migrations use `source=migration`. Tool calls observed inside bot-managed agent jobs use generic `agent_tool_call` and `agent_tool_result` events. A standalone external MCP server does not automatically write to this database; see the audit boundary in [Discord MCP](mcp-discord.md#audit-boundary).


## Message Deletion Attribution

Discord gateway `message_delete` events confirm that a message disappeared, but they do not identify the deletion actor. When the bot previously recorded the original message, audit queries can show the original author and, when content retention is enabled and explicitly requested, a short content snippet. That original author is not proof of who deleted the message.

Moderator or bot deletions may appear in Discord Guild Audit Log as `MESSAGE_DELETE` or `MESSAGE_BULK_DELETE`, but that is a separate Discord audit-log data source with limited fields and a finite retention window. User self-deletes generally cannot be proven from Discord gateway events alone.

## Content Recording

`AUDIT_LOG_RECORD_CONTENT=true` records message text and complete Discord embeds—including titles, descriptions, authors, footers, URLs, and fields—in audit projections. Scoped `bot_query_channel_history` and manager-authorized `bot_query_audit include_content:true` queries can return those retained embeds without exposing raw audit tables or `raw_json`. Set content recording to `false` when this retention is not acceptable; new raw payloads then redact both message `content` and `embeds`, and scoped queries cannot search or return them.

Use `AUDIT_LOG_RETENTION_DAYS` to prune old rows. The default `0` keeps all audit data.

## WebShare Audit and Privacy

WebShare audit events identify the share ID, opener Discord user, remote browser display name when available, target channel/thread, action type, allow/deny result, and revoke reason. They must not store full control/view links, fragment secrets, write tokens, relay host tokens, CDN signed URLs, or raw local filesystem paths.

Browser-originated Discord messages are intentionally visible as delegated output, for example `Alice via WebShare`. The relay remains content-blind, but operators should still treat relay access logs as sensitive metadata because room IDs, IP addresses, user agents, frame sizes, and timing can reveal usage patterns.

## Audit Command Behavior

`/audit` is slash-only:

- `/audit <limit>` privately returns recent audit rows for the current channel or thread.
- `/audit <prompt>` starts a private audit investigation agent and asks it to use `bot_query_audit`.
- Text `!audit` intentionally does not return audit rows because Discord text commands cannot guarantee private responses.

Audit management requires the same channel/admin authorization used by sensitive channel controls.

## Usage Attribution

Usage records are append-only ledgers written after completed agent work. They are attributed to the invoking Discord user when the job came from a user command, prompt, mention, WebShare delegated action, audit prompt, compact, clear, or scheduled command context.

Runtime usage data is stored in the dedicated SQLite database `DATA_DIR/usage/usage.sqlite`. On the first startup after upgrading, legacy monthly `DATA_DIR/usage/*.jsonl` ledgers are imported transactionally and moved to `DATA_DIR/usage/archive/`. The archived files are retained as migration backups and are no longer queried or written at runtime. A malformed legacy file aborts startup without partially importing that file.

For cron jobs, the record uses the job owner or configured user context. Kiro usage sums `credit` or `credits` metering metadata when present. OMP usage sums USD cost metadata from `usage_update`.

If an engine does not return metering metadata for a turn, `/usage` still counts the turn but reports the missing metadata. This means the turn happened, but the bot cannot infer credits or cost from absent ACP metadata.

## Aggregation

`/usage` privately lists the requester's guild-wide current-month usage by default. Members with Manage Guild or Administrator permission may list every user with a current-month record or select another member; long reports automatically send additional ephemeral response parts when they exceed Discord's message limit. The report groups records by resolved Discord user ID when possible. If older records only have a username, the report merges that username into a user row only when it can do so unambiguously. Ambiguous names remain separate so the bot does not misattribute usage.

`/usage-history` privately returns an aggregate usage-history summary in Discord and supports user, flexible time range, status, source, and CSV export filters. `period` accepts day counts such as `90d` plus `this-month` and `last-month`; relative day periods are capped at `3650d`. Optional `from`/`to` accept `YYYY-MM-DD`, local datetimes, or RFC3339 in `USAGE_TIMEZONE` and override `period`; `to` may only be set with `from`. Members see their own history by default. Members with Manage Guild or Administrator permission may omit `user` to inspect all users or select another member. Set `export:true` for complete row-level CSV details; the CSV includes readable Discord user display names plus user IDs/usernames and metering metadata. When older migrated rows only have the target's Discord username and no user ID, detailed history includes those legacy rows only when the selected window also has a modern row binding that username to the target user and no other user ID shares that username.

When filtering `/usage-history`, WebShare-originated agent work appears under the `webshare` source while still attributing usage to the opener whose Discord authority was delegated.

The report windows are:

- Today from local midnight in `USAGE_TIMEZONE`.
- This week from Monday local midnight.
- This month from the first day local midnight.

## Centralized Operations Reports

When `OPS_REPORT_ENDPOINT` is configured, the deployment sends one scheduled aggregate containing today-to-date, week-to-date, and month-to-date usage across the deployment. The same report includes bot version, uptime, Gateway health, agent/queue counts, usage-database health, metering coverage, and engine/source totals. Kiro credits and OMP direct USD remain separate units.

The canonical report is transport-neutral. `discord_webhook` renders it for Discord, while `http_webhook` sends the JSON object directly to an operator-controlled collector. `OPS_REPORT_DISPLAY_NAME` is the operator-managed source label; each report gets an automatic `event_id` that remains stable across retries. Reports exclude prompts, responses, usernames, Discord IDs, local paths, and raw errors. Detailed user-level investigation remains local through `/usage-history`.

Use `USAGE_RETENTION_MONTHS` to prune old rows from the online SQLite database. The default `0` retains all online usage rows. This setting does not delete archived legacy JSONL migration backups.

Usage limits are optional per-user effective USD gates. The bot checks the current day, week, and month totals before starting new agent work; if a configured ceiling is already reached, the job is rejected without adding usage. OMP USD cost counts directly, and Kiro credits count as `credits * USAGE_CREDIT_USD_RATE`. IDs in `BOT_GM_USER_IDS` bypass these gates.
