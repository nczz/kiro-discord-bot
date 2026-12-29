# Listen Mode Matrix

The canonical listen-mode documentation now lives on the static documentation site: [Listen Modes][listen-modes].

## Short Summary

- Full-listen mode sends normal human channel messages to the agent, except messages clearly addressed to another human or explicitly mentioning another bot.
- Mention-only mode requires a real Discord mention or a direct reply to this bot to start a conversation; an active participant or room lease can continue it without repeated mentions.
- Participant leases let a human who mentions the bot or directly replies to one of its messages continue in the same target for 10 sliding minutes.
- Attachment-only direct replies are admitted even with author ping disabled; replied-to and recent discussion context follows the attachment into the agent prompt.
- Room leases let humans join an active bot task thread for 10 sliding minutes. `/pause`, runtime shutdown, thread archive, or inactivity closes the applicable lease.
- A leading real mention of another human, or a reply to another human, stays ignored unless the message also explicitly mentions this bot.
- `/pause` switches to mention-only, clears the target lease, and disables new parent-channel task threads.
- `/back` restores full-listen mode and new parent-channel task threads.
- Multi-bot channels can automatically switch to mention-only to avoid bot-to-bot loops.
- Guild-wide peer discovery is only a catalog; agent prompts and mention refs include a peer only when the shared target-aware permission resolver confirms it can view and respond in the current channel or thread. Thread checks inherit parent overwrites and apply private-membership and locked-archive constraints.
- Bot-authored Discord messages never enter agent job ingress. Peer mentions are visible notifications only; cross-runtime delegation and collaboration use A2A tasks.
- Thread agents, including manually created task threads, keep the listen behavior captured when the thread was created. Canonical persisted mode state remains rollback-compatible; capture provenance is additive metadata.
- Discord channel webhooks are ignored unless `/webhook mode:on` is set for the parent channel; even then, the webhook content must start with the bot's real mention shown by `/webhook mode:status`.
- Conversation leases affect admission only. Every message keeps its own Discord actor for permissions, audit, usage, and policy checks.
- Run `/doctor` in the target channel or thread to inspect effective behavior, target-aware permissions, thread snapshot provenance, and content-free lease counters.

[listen-modes]: https://nczz.github.io/kiro-discord-bot/guide/listen-modes.html
