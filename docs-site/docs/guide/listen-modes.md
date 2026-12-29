# Listen Modes

Listen mode determines when a Discord message becomes agent work. It is the main safety layer that prevents accidental bot-to-bot loops while keeping single-bot channels ergonomic.

## Parent Channel Modes

| Mode | Trigger | Thread behavior | Typical use |
| --- | --- | --- | --- |
| Full-listen | Any normal human message except one clearly addressed to another human or explicitly mentioning another bot | New tasks open threads by default | A channel with one assistant bot |
| Mention-only | Real Discord mention or a direct reply to this bot starts a conversation; an active lease permits follow-ups | Parent-channel replies without new threads unless re-enabled | Shared channels or quiet periods |
| Automatic multi-bot mention-only | Real mention or a direct reply to this bot starts a conversation; an active lease permits follow-ups | Depends on the target's current thread setting | Channels where multiple peer bots can respond |

`/pause` switches a parent channel to mention-only and disables new task threads. `/back` restores full-listen behavior and turns new task threads back on.

## Job Reaction Status

When a Discord message becomes a job, the bot keeps exactly one progress reaction on that source message. This applies to inline replies, newly created task threads, and thread follow-ups. Progress may rotate through `🔄`, `💭`, `✨`, `🔁`, `🛠️`, `⚙️`, `🔧`, or `📋`; terminal state replaces all tracked progress with `✅`, `⚠️`, or `❌`. Remote A2A task IDs are never treated as local Discord reaction targets.

A delivery failure may intentionally add one diagnostic hint beside `❌`, such as `🔒` for missing permission or `🌐` for a transport/server failure. That two-reaction combination is terminal, not an indication that work is still running. Reaction transitions are serialized per job; failures are retried during terminal reconciliation and logged if Discord still refuses the update.

## Thread Behavior

Each task thread, including one created manually in Discord, keeps the listen mode captured when it was created. The capture evaluates peer eligibility against the parent channel's effective permission overwrites; a thread cannot become mention-only merely because a library omitted inherited parent denies. Later parent-channel changes do not silently rewrite old thread behavior.

The canonical persisted mode schema stays backward-compatible. New releases store capture source, reason, parent, and policy version as additive metadata. Older snapshots remain unchanged and are reported as legacy provenance; rollback binaries can continue using the canonical mode state.

Thread agents are independent from the parent channel agent. Work in one thread does not block the parent channel or another thread.

## Mentions

Use real Discord mentions from the Discord UI. Plain text such as `@BuildBot` may not trigger the bot. When multiple peer bot mentions appear at the start of a human message, they are treated as routing metadata and removed from the task text delivered to each mentioned bot.

A direct Discord reply to this bot is explicit activation even when the reply has author ping disabled. This includes attachment-only replies: the attachment enters the normal download and prompt manifest path, while the replied-to message and recent discussion are supplied as untrusted context so the agent can interpret the follow-up. Large images remain path-only under the documented attachment limits; they are not silently dropped.

A message that starts with a structured mention of another human, or replies to another human, is ignored before reactions, attachment handling, queueing, or agent execution unless the same message explicitly mentions this bot. This intent guard also applies during an active lease. A leading peer-bot mention continues to route to that peer rather than being overridden by a reply. Plain-text `@name` and unresolved raw mention text do not trigger the guard.

The bot also provides structured mention references to the agent so final answers can mention known users or peer bots without guessing raw Discord IDs. Peer bot references are target-scoped: a bot is available for an explicitly human-requested visible notification only when it can effectively view and respond in the current channel or thread. Permission revocation removes stale peer references before delivery. A peer mention does not delegate work or trigger that bot.

## Conversation Leases

Conversation leases are enabled by default and keep follow-ups natural without sending every shared-channel message to the agent:

- Mentioning the bot or directly replying to one of this bot's messages starts a 10-minute sliding participant lease for that human in the current channel or thread.
- Replying to a tracked agent final response also joins the replying human to the participant lease, including replies with Discord's author ping disabled.
- A bot-created task thread has a 10-minute sliding room lease. During that active window, another human may join with an ordinary message and becomes a participant.
- Accepted participant or room follow-ups refresh the relevant lease. Agent final responses are tracked as reply anchors only after Discord confirms delivery.
- `/pause` clears the lease for that target. Runtime restart, agent cleanup, thread archive/delete, or 10 minutes of inactivity also closes the applicable lease.

A lease changes only whether a message may enter the agent queue. It never transfers the original caller's permissions: every participant keeps their own Discord actor identity for commands, confirmations, MCP policy, usage, and audit.

## Discord Channel Webhooks

Discord webhook messages are bot-authored and ignored by default. A channel manager can run `/webhook mode:on` to allow tagged webhook prompts for that parent channel. Even when enabled, the webhook content must start with a real mention of this bot, such as `<@BOT_ID>`; run `/webhook mode:status` in the channel to see the exact tag. Webhook messages never execute bang/slash administration commands; accepted webhook content is treated only as agent prompt text.

## Multi-bot Coordination

Peer bots are auto-discovered from guild bot members when the bot starts. This guild-wide result is only a catalog: each channel or thread prompt includes a peer only when Discord permissions allow that bot to view and respond in the current target. `BOT_PEERS` is only needed to override names/roles, add a bot discovery cannot see, or exclude a bot.

Bot-authored Discord messages are never accepted as agent jobs, even when a known peer mentions this bot in a completed thread. Peer mentions are visible notifications only. Use A2A tasks for cross-runtime delegation, review, comparison, or collaboration; A2A owns admission policy, durable task state, deduplication, quotas, and audit. Tagged webhook prompts remain a separate path and must be explicitly enabled with `/webhook mode:on`.

## Debugging Listen Mode

Run `/doctor` in the target channel or thread. It reports whether the context is open, mention-only, opened by `/back`, or in automatic multi-bot mention-only mode. For threads it also reports the captured mode, localized source/reason, and policy version, while legacy snapshots are clearly marked. Permission checks use the parent overwrite scope plus thread type/membership constraints. `/doctor` also shows content-free participant, room, and reply-anchor lease counters.
