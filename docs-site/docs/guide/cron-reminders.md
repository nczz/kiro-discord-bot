# Cron and Reminders

Scheduling is channel-scoped automation. Use it for work with a clear owner and a clear Discord audience.

## Which command should I use?

| Need | Command |
| --- | --- |
| Run the agent on a repeating schedule and post every result | `/cron-prompt <description>` or `/cron` |
| Send one future reminder once | `/remind <time> <content> [agent]` |
| Check something repeatedly but stay quiet unless a condition is true | `/monitor-prompt <description>` |
| Review or manage scheduled work | `/cron-list` or `/monitor-list` |
| Run a job immediately | `/cron-run <name>` or `/monitor-run <name>` |

Create and manage recurring cron jobs and monitors in the parent channel. `/remind` may create a one-time reminder in either the parent channel or a thread. The parent channel owns both kinds of reminder, while the exact channel or thread where `/remind` was used remains the delivery target.

`/cron-list` is scope-aware:

- In the parent channel, a channel manager sees every recurring job and every reminder owned by that channel, including reminders delivered to child threads.
- In a thread, a channel manager sees the parent channel's recurring jobs as read-only context plus reminders delivered to that exact thread; sibling-thread reminders stay hidden. Manage recurring jobs from the parent channel.
- A member without channel-management permission sees only their own one-time reminders in the same parent/thread scope. Recurring jobs and other creators' reminders stay hidden.

## Background monitors

Use `/monitor-prompt` when you want quiet recurring checks:

```text
/monitor-prompt every 10 minutes check CI and notify when main fails
/monitor-prompt weekdays 09:00 check inventory and notify when stock drops below 5
```

A monitor has two prompts:

- **Check**: what the background agent inspects.
- **Notify when**: the condition that allows a visible Discord notification.

When the condition is false, the bot records private history and schedules the next check. It does not create a thread, post a progress message, send tool output, or show the agent's final response.

When the condition is true, the bot creates or reuses the monitor thread, posts a parent-channel link, and sends the visible monitor message in that thread.

Use `/monitor-list` to pause, resume, run now, edit, or delete monitors. The edit form accepts common schedule phrases such as `every 10 minutes`, `weekdays 09:00`, `daily at 9am`, and 5-field cron expressions.

## Recurring cron jobs

Use cron jobs when every run should produce visible output. Prefer `/cron-prompt` for normal use:

```text
/cron-prompt every weekday at 09:00 check server health and post a short summary
```

Use `/cron` when you already know the exact schedule fields.

## One-time reminders

Use `/remind` for one future delivery:

```text
/remind tomorrow 09:00 Submit the release checklist
/remind +30m Check the deployment
```

If `agent` is enabled, the reminder asks the agent to work when due. Otherwise the bot sends the reminder text. The creation confirmation shows the absolute delivery time and timezone, exact delivery target, execution mode, and `/cron-list` management hint. After either execution path finishes, the one-time reminder is removed from storage and no longer appears in `/cron-list`.

`/cron-list` sorts visible work by next run and then name, with up to four items per page. Each item is a visually grouped card with its authorized pause/resume, edit, and delete controls directly beneath that item; page navigation appears only after all item cards. Editing a reminder can change its name, future delivery time, and content; submitting an unchanged relative expression such as `+30m` preserves the original absolute delivery time. A reminder creator may manage their own reminder from its parent-channel aggregate or exact delivery thread. A channel manager may manage reminders from either view, but parent recurring jobs are read-only in child threads and must be managed from the parent channel.

Delete first opens a confirmation that shows the job type and delivery target. Confirming rechecks current authorization before permanent removal.

`/cron-run` autocomplete lists recurring jobs only and sends a stable job ID when a choice is selected. A manually typed unique exact name remains supported; if multiple recurring jobs share that name, the bot refuses to choose arbitrarily and asks the manager to select from autocomplete.

The scheduler rechecks authorization whenever a control is used. An agent-backed reminder delivered to an existing thread reuses that thread; it does not create a nested scheduler thread. Legacy text `!cron list` does not publish schedule prompts and instead directs the requester to the private `/cron-list` interaction.

## Advanced: MCP-created jobs

Agents can manage schedules through bot-tools only when channel policy exposes those tools. Tool exposure grants normal use to every authenticated local Discord member in that owner channel: members may list, create, and update recurring cron jobs, reminders, and monitors across creators. Reminder rows are returned only for delivery targets the requester can view, including private-thread membership checks. Remote A2A tasks and scheduled/background agents cannot use this authority. Delete tools remain default-off and, when exposed, still require the immutable creator or a channel manager:

- `bot_create_reminder`: create a one-time reminder such as "in 10 minutes" or "tomorrow 09:00".
- `bot_update_reminder`: update a still-pending one-time reminder's name, future delivery time, content, enabled state, or mentioned user. The call queues the update; the scheduler normally applies it within 60 seconds.
- `bot_create_cron`: create a recurring job that should visibly post every run.
- `bot_create_monitor`: create a recurring background check that must stay silent unless `notify_when` matches.

Create, update, and delete operations are written as pending actions. Before queueing, the bot synchronously records the authenticated actor, action ID, resource, operation, and changed fields; audit failure rejects the call. The maintenance loop revalidates scope and running state, applies the action to the same channel-scoped stores used by slash commands, and records applied or rejected status. The immutable creator remains provenance. The last member who changes execution content/schedule or resumes a job becomes accountable for future usage. Slash commands, buttons, and WebShare retain their existing manager/creator authorization and are not widened by this MCP-only contract.

During a silent monitor check, bot-tools write actions are disabled. The agent can read allowed context, but it cannot queue Discord egress, cron/reminder changes, monitor changes, or persistent memory writes; the bot alone decides whether to notify after parsing the monitor JSON result.

## Operating practice

Cron jobs and monitors can trigger future agent work without a person present. Keep them tied to a channel owner, review `/cron-list` and `/monitor-list` regularly, and disable write-capable scheduler MCP tools in channels that should only read data.

When Discord deletes an owner channel, the bot disables every schedule it owns. When Discord deletes a reminder's delivery thread, the bot disables reminders delivered there without disabling unrelated sibling reminders or parent-channel recurring jobs. Deleting a scheduler-created execution thread only clears the reusable thread reference, so the next recurring run can create a replacement. The lifecycle coordinator also cancels affected active evaluation, discards queued actions and egress, and reconciles missing targets after Gateway Ready.
