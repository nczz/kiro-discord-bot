# Command Reference

Commands are available as slash commands. Most also have `!` text-command equivalents for environments where slash commands are less convenient. Sensitive admin and account-usage surfaces use private interaction responses where Discord supports ephemeral replies.

## Channel Setup and State

| Command | Purpose |
| --- | --- |
| `/cwd` | Open the private project/CWD setup panel. Use this to initialize or move a channel to an allowed project. |
| `/start <cwd>` | Advanced direct CWD binding. Prefer `/cwd` for normal setup. |
| `/status` | Show agent state, queue length, context use, session ID, and uptime. |
| `/doctor` | Run deployment, permission, and ACP diagnostics for the current target. |
| `/reset` | Reset the current channel or thread agent session. |
| `/restart` | Stop all active runtimes in the current parent channel; the next message starts fresh runtime processes with the same channel settings. |
| `/clear` | Clear conversation history for the current target. |
| `/compact` | Ask the active engine to compact conversation context where supported; if usage stays high, use `/clear` to start a clean target session. |

In a parent channel, `/clear` clears the active agent session and the bot-local channel chat log used for future session continuity. In a Discord thread, `/clear` clears the active thread agent session when one is running, truncates the bot-local `thread-<id>` chat log, and clears saved ACP session metadata so `/reset` cannot reload the previous agent session. The local thread cleanup still runs when no active in-memory thread agent exists. Discord messages that remain visible in the thread may still be used to rebuild context on future turns, so delete or edit details that should not be retained. Memory rules, flash memory, steering, and project files still apply.

## Work Control

| Command | Purpose |
| --- | --- |
| `/cancel` | Ask the current ACP session to cancel the active task. |
| `/interrupt` | Soft-cancel first, then interrupt the process group if the same task remains stuck. |
| `/pause` | Switch the current target to mention-only mode. In a parent channel, also disables new task threads. |
| `/back` | Restore full-listen mode and new task threads for the parent channel or current thread. |
| `/thread [on|off]` | Show or set whether future parent-channel tasks create Discord threads. |
| `/silent [on|off|compact|full|folded]` | Control progress output visibility. Default is `folded`: one live progress card while keeping the final answer unchanged. `on`/`compact` posts compact tool starts; `off`/`full` posts detailed tool output. |
| `/webhook mode:<status|on|off>` | Show or set tagged Discord channel webhook listening. When enabled, a webhook message must start with a real bot mention such as `<@BOT_ID>`; use `/webhook mode:status` in the channel to see the exact tag for this bot. |
| `/webshare start/stop/status/revoke` | Manage a WebShare browser control link for the current channel or thread. The link delegates the opener's Discord authority for this target until stopped or revoked; see [WebShare](webshare.md). |

In `folded` mode, streamed ACP thought chunks are reconstructed into a bounded rolling activity line instead of being shown as isolated fragments. The card also shows the age of the latest tool activity. After 15 minutes without tool activity, or after 100 tool calls, it adds an informational warning and the `/cancel` and `/interrupt` controls. These warnings never cancel work automatically; tasks with an unlimited timeout continue until the agent finishes or an operator intervenes.

`/webshare start` privately returns control and view links when WebShare is enabled and the requester can manage the target. `/webshare stop` ends the opener's active share and clears their Discord-side lockout. `/webshare status` shows the active share state. `/webshare revoke` is the manager emergency path for leaked links or unavailable openers. WebShare messages are visibly marked `via WebShare`; v1 allows only explicitly selected user mentions plus the bot, never roles, `@everyone`, or `@here`.

## Model and Agent Mode

| Command | Purpose |
| --- | --- |
| `/model` | Open the private Model Center for the current channel/thread engine. Browse by Kiro family or exact OMP provider route, search, select, review, and apply. |
| `/model <model-id>` | Advanced direct switch for the current channel/thread agent. Kiro can use its fallback model list; OMP validates the exact `provider/model-id` from the ACP session. Active or queued work blocks the switch. |
| `/models` | Open the same private Model Center as `/model`. Kiro can fall back to `kiro-cli`; for an inactive OMP scope the bot uses a short-lived ACP probe. Agents with `session/options` are queried without creating a session; older agents fall back to a temporary session. |
| `/agent` | List available modes for the current channel/thread agent. |
| `/agent <mode-id>` | Switch agent mode, such as planner/guide modes or OMP modes advertised by the active ACP session. |
| `/thinking` | List the reasoning-effort levels advertised by the active ACP session. |
| `/thinking <level>` | Switch reasoning effort after validating the current, model-dependent choice list. OMP advertises this as the `thought_level` config category; unsupported agents fail closed. |
| `/engine` | Show the current agent engine (kiro/omp) and which engines are enabled. |
| `/engine <kiro_or_omp>` | Switch the engine for this channel/thread (only engines listed in `AGENT_ENGINES_ENABLED`). Starts a fresh session on the new engine; recent conversation context is replayed. |

The Model Center only browses the current engine. Use `/engine` separately when changing between Kiro and OMP; engine switches clear the engine-scoped model selection. Kiro's `auto` is an engine model choice. An OMP selector such as `kiro/auto` means the OMP engine is using its Kiro provider route—it does not switch the target to the Kiro engine. OMP roles such as `default`, `smol`, `slow`, and `plan` are routing configuration, not model IDs in this panel.

## Memory and Steering

| Command | Purpose |
| --- | --- |
| `/memory` | Add, list, remove, or clear persistent Discord-native memory rules. |
| `/flashmemory` | Manage session-scoped emphasis rules. |
| `/steering <status|create|edit>` | Manage shared `AGENTS.md` guidance for the current project. |

If a memory rule is visible in `/memory list`, it affects future turns. To retire stale persistent guidance completely, remove it, then run `/clear` and `/reset`.

See [Daily Workflows](daily-workflows.md) for the operational difference between memory, flash memory, steering, and session cleanup.

## MCP and Admin

| Command | Purpose |
| --- | --- |
| `/mcp status` | Show catalog and current channel policy status. |
| `/mcp enable` / `/mcp disable` | Enable or disable a server at channel scope. |
| `/mcp manage` | Open the private MCP policy panel, scan tools, and manage tool allowlists. |
| `/audit [limit]` | Privately inspect recent audit events for the current channel or thread. |
| `/usage [user]` | Privately show guild-wide agent usage for today, week, and month-to-date, including credits or USD cost when the engine reports metering metadata. Members see their own usage by default; members with Manage Guild or Administrator permission may omit `user` for all users or choose another member. |
| `/usage-history [user] [period] [from] [to] [status] [source] [export]` | Privately inspect guild-wide usage history. The Discord message is an aggregate summary to keep reports readable; set `export:true` to attach the matching row-level CSV with readable Discord user names plus IDs and usage metadata. `period` accepts relative day counts such as `7d`, `30d`, or `90d`, plus `this-month` and `last-month`; relative day periods are capped at `3650d`. `from`/`to` accept `YYYY-MM-DD`, local datetimes, or RFC3339 and override `period` (`to` date-only values include the full local day; `to` requires `from`). Status choices: `all`, `success`, `failed`; source choices: `all`, `message`, `webhook`, `webshare`, `command`, `cron`, `reminder`, `monitor`. Members see their own history by default; members with Manage Guild or Administrator permission may omit `user` for all users or choose another member. |

Use slash `/audit` for audit data and slash `/usage` or `/usage-history` for usage data. Text `!audit` does not return audit rows, and text `!usage` only returns a slash-only notice, because Discord cannot make those replies private.
Bot managers are members with the relevant Discord management permission or user IDs listed in `BOT_GM_USER_IDS`. When a GM allowlist is configured, non-manager users may still see manager-only slash commands, but the bot rejects them before executing the command.

See [Audit, Usage, and Privacy](audit-usage-privacy.md) for how audit rows, audit prompt investigations, and usage attribution work.

## Scoped Skills

Use scoped skills to save reviewed reusable procedures for a server, channel, project, or channel/project pair. Prefer natural-language requests for creating and updating skills; slash commands are fallback and admin shortcuts. See [Scoped Skills](scoped-skills.md) for scope precedence, bot-tools behavior, audit, and recovery.

| Command | Purpose |
| --- | --- |
| `/skill list [query]` | Managers see installed skills, including disabled skills; other users see only effective skills. |
| `/skill get skill_id:<id-or-slug>` | Managers can read one installed skill after scope checks; other users can read only effective skills. |
| `/skill create` | Create a skill from explicit fields; it is installed disabled by default. |
| `/skill disable` / `/skill enable` / `/skill restore` / `/skill rollback` | Manage lifecycle state for an authorized scope. |
| `/skill history skill_id:<id-or-slug> [scope]` | Show recent lifecycle audit history. |

## A2A

Use A2A commands only after NATS/process A2A is enabled; bots with A2A disabled do not register `/a2a` or `bot_a2a_*` MCP tools, so ordinary sessions do not spend context on unavailable delegation surfaces. Start with `/a2a peers`, then have a channel manager run `/a2a allow peer_agent:<runtime>` in the receiving channel to establish receiver consent. Delegation and status flows require the relevant enabled policy/readiness. For setup from NATS server through Discord policy, see [Enable A2A with NATS](a2a-nats-setup.md). For protocol terms, see [A2A Protocol Model](a2a-protocol.md).

| Command | Purpose |
| --- | --- |
| `/a2a peers` | List visible runtime peers, skills, trust, stale/online status, and delivery readiness. |
| `/a2a allow peer_agent:<runtime>` | Immediately allow that exact runtime to send work into this channel. |
| `/a2a ask peer_agent:<runtime> message:<text>` | Queue a normal delegated task for a runtime. |
| `/a2a status [task]` | Inspect durable task state and events. A queued task is not complete until status reaches a terminal state. |
| `/a2a cancel task:<task>` | Request cancellation for a remote A2A task. |
| `/a2a reply task:<task> input:<text>` | Provide input when a task is `TASK_STATE_INPUT_REQUIRED`. |
| `/a2a authorize task:<task> approve:true_or_false` | Approve or deny when a task is `TASK_STATE_AUTH_REQUIRED`. |
| `/a2a revoke peer_agent:<runtime>` | Stop allowing that exact runtime to send work into this channel. |

Expert policy changes are intentionally kept out of the normal `/a2a` slash surface. Normal commands cover peer discovery, receiver-side allow/revoke, task queueing, status, cancellation, input, and authorization. Capabilities, outbound delegate targets, transcript sharing, and policy-wide limits require the trusted admin/operator policy path; do not expect a normal bot-tools policy workflow for these changes.


## Scheduling

| Command | Purpose |
| --- | --- |
| `/cron` | Create a recurring scheduled task through a form. |
| `/cron-prompt <description>` | Create a scheduled task from natural language. |
| `/cron-list` | Privately list visible scheduled tasks in deterministic four-item pages. Parent channels aggregate child-thread reminders; thread views exclude sibling reminders and show parent recurring jobs read-only. |
| `/cron-run <name>` | Run a recurring task manually. Autocomplete excludes reminders and selects by stable job ID. |
| `/monitor-prompt <description>` | Create a background monitor from natural language. |
| `/monitor-list` | List background monitors with pause/resume/run/edit/delete buttons. |
| `/monitor-run <name>` | Run a monitor check manually. It still only posts publicly if the condition matches. |
| `/remind <time> <content>` | Create a one-time reminder that tags the requester when due. |

Create and manage recurring cron jobs and monitors in the parent channel. `/remind` may be used in a thread for delivery to that exact thread. `/cron-list` in the parent aggregates reminders from child threads; in a thread it shows parent recurring jobs read-only plus reminders for that exact thread. Members see their own reminders, while channel managers see the complete owner inventory and manage recurring jobs from the parent channel. Cron agents use the owner channel's current CWD at execution time. Text `!cron list` redirects to the private slash command instead of publishing schedule prompts.

Monitor slash commands (`/monitor-prompt`, `/monitor-list`, `/monitor-run`, and monitor management buttons) require Manage Channels permission for the target channel.

See [Cron and Reminders](cron-reminders.md) for scheduling scope, monitor behavior, MCP-created jobs, and owner expectations.

## Thread-only Helpers

Inside a Discord thread, the same slash commands usually target the thread agent when that is least surprising: `/status`, `/reset`, `/cancel`, `/interrupt`, `/compact`, `/clear`, and `/model`. `!close` closes the current thread agent, and `!close-thread <thread_id>` can close an inactive thread agent from the parent channel scope.
