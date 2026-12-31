---
name: decision-failure-patterns
description: Use when a change involves architecture direction, known limitations, recurring production failures, or regression prevention.
---

# Decision And Failure Patterns

This file records how to avoid repeating known wrong turns. Use it when a task touches architecture direction, multi-bot behavior, cron/thread delivery, MCP tools, cwd/Kiro settings, stuck agents, release/deploy, or any recurring runtime failure.

## When To Update This File

Update this file when any of these happen:

- A proposed fix is rejected because it solves the symptom in the wrong layer.
- A behavior is intentionally left unsupported or out of scope.
- A production/runtime issue reveals a reusable debugging pattern.
- A bug fix adds a regression test for a failure that could return.
- A release/deploy incident exposes a missing verification signal.
- A future issue should be opened, but the current change should not start that architecture work.
- A new architecture layer, shared helper, runtime mode, deployment target, or MCP tool category changes the source of truth documented in steering.
- The root `AGENTS.md` entrypoint stops matching the active project architecture, security boundaries, verification expectations, or cross-agent source-of-truth map.

Do not hide these decisions only in chat history. Future maintainers need the decision, tradeoff, and trigger conditions in the repository.

## Decision Record Template

Use this shape for significant direction changes:

```text
Decision:
- What we decided.

Context:
- Current behavior and evidence.
- User goal or operational problem.

Rejected alternatives:
- Option and why it was rejected.

Current scope:
- What this change will do now.
- What this change explicitly will not do.

Future trigger:
- What evidence or requirement should reopen the decision.

Verification:
- Tests, logs, docs, or runtime checks that prove the current scope.
```

## Current Architecture Non-Goals

These are deliberate boundaries unless a new architecture task changes them:

- This project is not currently a single-process orchestrator for multiple Discord bot identities.
- Multiple deployed bots in one Discord server are independent runtimes. They may share code and configuration patterns, but they do not have a reliable distributed coordination layer through Discord mentions.
- Do not rely on bot-to-bot tag conversations as a durable task handoff mechanism. Discord delivery order, network delay, thread membership, permissions, and bot filtering can make that unreliable.
- Do not teach agents to coordinate by recursively asking each other questions in Discord. That creates latency, loop, mention-target, and accountability problems.
- Do not patch multi-bot coordination by weakening `requiresHumanMention`, peer filtering, MCP policy, or safe egress.
- If reliable multi-bot orchestration becomes a product goal, design it as an explicit server-side architecture with owned routing, state, audit, and bot identity boundaries.

### Discord Model Center Uses Engine-Advertised Catalogs

Decision:

- `/model` without an ID and `/models` open one private, requester-bound Model Center for the current channel/thread engine. Browsing another engine remains `/engine`; selecting a model requires a separate Apply action.
- Model catalog discovery, validation, busy-state rejection, dynamic switching, restart fallback, and rollback stay in `channel.Manager`. The Discord layer owns only localized grouping, filtering, pagination, expiring interaction state, and audit delivery.
- Kiro keeps `auto` and presentation-only model-family groups. OMP keeps exact provider routes from `provider/model-id`; OMP roles are not model choices, and an OMP `kiro/*` provider remains OMP engine execution.

Context:

- The old `/models` emitted a potentially multi-message text list while `/model` required an exact manually typed ID. Kiro currently has a compact curated catalog, while an authenticated OMP profile can advertise hundreds of provider-scoped models.
- Discord string selects accept at most 25 options and 100 characters per option field. A complete UI therefore requires provider/family grouping, search, pagination, and short opaque values rather than raw catalog IDs in component state.
- Model restart while a worker has accepted active or queued work can interrupt user operations. UI-only protection would leave direct `/model <id>` as a bypass.

Rejected alternatives:

- A combined engine-and-model picker was rejected because engine switches create a fresh ACP session, clear engine-scoped models, and require a different rollback boundary.
- Calling `omp models --json` from the bot was rejected because the ACP-advertised session catalog is the runtime authority and already respects the selected profile, CWD, extensions, and compatibility path.
- Immediate switching from a select menu was rejected because one misclick can restart a thread/session.
- Name-based inference of vision, reasoning, context, cost, or provider was rejected. Unknown Kiro IDs remain selectable under Other; OMP routing comes only from the exact selector prefix.

Current scope:

- Slash `/model` with no ID and `/models` use the private panel. Advanced slash `/model <id>` and text `!model <id>` remain supported and share Manager validation and busy rules.
- Panel state binds requester, guild, target, and engine; expires after inactivity; stores catalogs behind opaque tokens; revalidates target engine and catalog on Apply; and uses empty allowed mentions.
- Kiro may enrich active ACP entries with context and credit metadata from `kiro-cli chat --list-models`, but active ACP availability remains authoritative. OMP inactive catalogs continue to use `session/options` or the temporary-session fallback.
- Active or queued worker/agent work blocks model changes. Failed restart restores the previous session and attempts to restore the previous agent.

Future trigger:

- Revisit cross-engine selection only if the product adds a single atomic Manager transaction that validates, switches engine and model, and restores the complete prior runtime on failure.
- Add OMP role or preset management as a separate feature only when ACP advertises a stable role contract; do not mix local profile configuration into model selection.

Verification:

- Regression coverage must include Kiro metadata/default handling, OMP provider grouping, 25-item limits, provider/model pagination, filtering, requester and target binding, expiry, stale engine/catalog rejection, busy channel/thread work, same-model no-op, restart rollback, locale parity, docs, and real Discord component rendering.

### Scheduled Work Separates Owner Scope From Delivery Target

Decision:

- Every scheduled job has a parent-channel owner and a Discord delivery target. Recurring jobs normally use the same channel for both; a reminder created in a thread is owned by the parent channel and delivered to that exact thread.
- Discord slash schedule listings aggregate all owner jobs in the parent channel; thread slash views include parent recurring jobs as read-only context and reminders for that exact thread, never sibling-thread reminders. Bot-tools MCP instead exposes the visible owner inventory because its output remains inside the requesting agent turn.
- Schedule controls are reauthorized by the scheduler at mutation time. Discord slash/buttons/WebShare keep creator/manager authorization and thread-local presentation. Bot-tools MCP uses a separate explicit mode: when the corresponding schedule tool is exposed, any authenticated local member of the owner channel may list, create, or update across creators; reminder visibility still requires access to its delivery target, and delete remains creator-or-manager only.

Context:

- The legacy scheduler overloaded one `channel_id` as administration scope, runtime/CWD scope, delivery target, and list filter. A reminder could be created successfully in a thread but remain invisible from the parent `/cron-list`.
- Command documentation said thread reminders were supported while the interaction gate still rejected `/remind` and `/cron-list` in threads. Manager status could not overcome that channel-only rejection.
- Requiring operators to enter every child thread to discover schedules violates the parent channel's ownership model and makes operational review incomplete.

Rejected alternatives:

- Special-casing one requester, reminder, thread, or manager ID was rejected because the defect was in the shared ownership model.
- Showing every sibling-thread reminder in Discord's thread-local slash UI was rejected because it leaks unrelated private-thread work and creates a noisy local view. MCP may list sibling reminders only when fresh task context says the requester can view each delivery target.
- Treating a scheduler-created execution thread as the job owner or delivery target was rejected because deleting that output thread should allow recreation, not disable the recurring job.
- Authorizing buttons only when `/cron-list` is rendered was rejected because Discord components can outlive permission changes.
- Allowing child-thread controls to mutate parent recurring jobs was rejected because a local thread view should not carry parent-scope destructive authority.
- Sending one Discord follow-up per job was rejected because map order was unstable and a large owner inventory could create noisy, rate-limit-prone interactions.

Current scope:

- Persistence keeps legacy `channel_id` as the delivery-target JSON key and adds `owner_channel_id`; legacy one-shot reminders recover owners from channel metadata and live Gateway state.
- Scheduler runtime initialization, CWD, temporary agents, and usage attribution use the owner. Availability checks and notifications use the delivery target. Agent-backed reminders reuse an existing delivery thread rather than creating a nested thread.
- Deleting an owner disables every owned schedule. Deleting a delivery thread disables reminders targeted there. Deleting a scheduler-created execution thread clears only its reusable reference.
- Discord slash/buttons and WebShare use the parent aggregate/thread-local creator/manager rules. Bot-tools MCP tool exposure is the ordinary-member grant boundary for owner-scoped list/create/update of cron, reminder, and monitor resources. It rejects remote A2A and background scheduled-agent contexts, filters reminder targets through current Discord visibility/private-thread membership, and never widens destructive delete beyond creator-or-manager.
- MCP schedule mutations synchronously persist a queued audit event before publishing pending work, then record applied/rejected status from the maintenance loop. Audit unavailability fails closed. Creator identity is immutable; a substantive shared update transfers future usage accountability to the updater.
- Discord `/cron-list` sorts by next run and name, renders at most four jobs as Components V2 containers with each job's controls directly beneath its text, places navigation after all job containers, and re-renders the current page after mutations.
- Permanent deletion requires a confirmation interaction and repeats scheduler authorization at confirmation time.
- Reminder confirmations expose the absolute time, timezone, delivery target, execution mode, and management command. Editing content without changing a relative time expression preserves the original absolute deadline.
- `/cron-run` autocomplete excludes reminders and submits stable job IDs. Exact-name fallback fails on duplicates instead of relying on map iteration. Legacy `!cron list` redirects to the private slash command instead of publishing prompts.

Future trigger:

- Revisit the model only if schedules need multiple delivery targets, cross-parent ownership, role-based grants narrower than exposed-tool channel membership, or a server-wide schedule inventory. Extend the explicit owner/target and caller-surface authorization contracts instead of overloading one Discord ID again.

Verification:

- Regression coverage must prove legacy migration, deterministic slash pagination, parent aggregation, slash creator filtering, GM/manager access, thread read-only recurring jobs, confirmation-time reauthorization, stable recurring lookup, unchanged relative deadlines, MCP shared listing/update, private-thread exclusion, creator/manager-only delete, durable queued/applied audit, accountability transfer, remote/background denial, existing-thread reuse, and distinct owner/delivery lifecycle behavior.

### Strict Pure mcp-discord

Decision:

- `mcp-discord` is a pure Discord REST MCP server. `/mcp manage` / MCP proxy tool exposure is the local grant boundary; Discord bot token permissions and Discord API responses decide guild/channel resource scope and operation success.
- Remove local `mcp-discord` guild/channel allowlists, read-only env caps, write-tool env caps, destructive env caps, bot-tools target binding authorization, and target-state mention bridges. Keep direct formatting, inert raw mentions with empty `AllowedMentions`, upload source denylist, and download path root/traversal guard.

Context:

- Local env/session caps made authorized tools fail with `channel ... is not allowed for this mcp-discord session` even when `/mcp manage` exposed the requested `discord_*` tools.
- Product direction wants strict pure REST semantics: tool exposure is managed at MCP proxy level, and Discord access errors such as `403 Missing Access` reflect token/API permissions.

Rejected alternatives:

- Keeping guild/channel allowlists as defense-in-depth was rejected because it creates a second resource policy that conflicts with `/mcp manage` and obscures Discord permission failures.
- Keeping `MCP_DISCORD_ALLOWED_WRITE_TOOLS`, `MCP_DISCORD_READ_ONLY`, or `MCP_DISCORD_ALLOW_DESTRUCTIVE` as bot-managed caps was rejected because tool grant belongs to MCP proxy exposure.
- Reusing `BOT_TOOLS_CHANNEL_ID`, `BOT_TOOLS_TARGET_CHANNEL_ID`, or `BOT_TOOLS_GUILD_ID` for `mcp-discord` was rejected because those bindings belong to bot-owned safe egress/admin `bot-tools`.

Current scope:

- `BOT_TOOLS_TARGET_STATE_PATH` is injected only into `bot-tools`. Bot-owned named mention lookup and task-local placeholder grants use `bot_resolve_mentions`; pure administrative lookup uses read-only `discord_search_members`.
- `bot-tools` remains binding-sensitive and keeps channel/session target binding, authenticated actor context, safe egress queue, redaction/sanitizer, and audit semantics.
- Direct `discord_*` writes preserve caller payload semantics and do not gain bot safe-egress redaction or bot-task mention refs.
- Read tools must preserve the Discord API resource set unless their names and descriptions explicitly declare a narrower query. `discord_list_channels` returns all guild channel types visible to the token; active threads are explicit because Discord's guild-channels endpoint excludes threads. Bounded collection endpoints expose cursor pagination, and `discord_get_user` uses direct Get User with optional guild enrichment rather than a mandatory local membership gate.

Future trigger:

- If product needs resource-level Discord scoping beyond token permissions, design it as an explicit MCP proxy/channel-policy feature with user-visible management and docs, not hidden env caps inside `mcp-discord`.
- If Discord adds app-level scoped tokens or richer resource grants, revisit whether token provisioning should become the primary least-privilege mechanism.

Verification:

- Regression tests should prove legacy env vars no longer restrict direct helpers, all local/temporary `mcp-discord` injection omits bot binding and target-state keys, URL `mcp-discord` servers are allowed, channel/member/reaction inventory remains pageable and complete within the Discord API contract, direct user lookup does not require a guild, `bot_resolve_mentions` owns task-local grants, and bot-tools binding remains intact.

### Tagged Discord Webhook Prompts Are Explicit Per-Channel Input, Not Bot Handoff

Decision:

- Discord channel webhook messages stay ignored by default. A parent channel must explicitly enable `/webhook mode:on`, and accepted webhook content must start with the bot's real Discord mention shown by `/webhook mode:status`.

Context:

- Discord webhooks are bot-authored messages with spoofable display names and URLs that can leak. Treating all bot-authored or all webhook messages as agent work would weaken the bot-to-bot loop guard in `bot.handleMessage`.

Rejected alternatives:

- Accepting every webhook message in a listening channel was rejected because CI/Zapier/n8n-style webhooks can be noisy and unauthenticated beyond possession of the URL.
- Reusing ordinary bot-authored Discord messages for webhook ingress was rejected because all non-webhook bot messages are notification-only and never become agent jobs.
- Letting webhook text execute `!` or slash-style administration commands was rejected because a webhook is not an authenticated Discord actor.

Current scope:

- `/webhook mode:on|off|status` controls a parent-channel allow switch.
- Matching webhook input is prompt text only; it never becomes a privileged lifecycle/admin command.

Future trigger:

- If webhook IDs, external signatures, or per-integration policy become product requirements, design a dedicated policy store and audit model instead of weakening the current leading-mention gate.

Verification:

- Regression tests should cover default ignore, enabled + leading mention acceptance, missing/non-leading mention rejection, persistence, command status hint, and runtime routing past the bot-authored message gate.

### Webhook Embeds Belong To Scoped Audit History, Not Automatic Ingress

Decision:

- Discord Gateway message creates and updates persist complete embed payloads through `audit.Store` only when `AUDIT_LOG_RECORD_CONTENT=true`.
- `bot_query_channel_history` is the normal bot-owned path for agents to inspect retained webhook titles, descriptions, fields, authors, footers, and URLs in the current channel/thread scope. Manager-authorized `bot_query_audit include_content:true` may expose the same retained details.
- `mcp-discord` remains a pure live Discord REST surface for current-state lookup and recovery; it is not the canonical bot history store.

Context:

- Embed-only webhook messages have empty `Message.Content`, but Discord supplies report details under `Message.Embeds`. The old audit projection stored only text content, while direct MCP reads omitted IDs or embed fields.
- Persisting an observed message and admitting it as agent work are different security decisions. Webhook display names are spoofable, webhook URLs are bearer capabilities, and automatic execution would weaken the existing ingress gate.

Rejected alternatives:

- Depending only on `discord_*` live reads was rejected because history should remain queryable through the bot-owned, target-scoped audit path and may need to survive Discord-side deletion.
- Exposing `raw_json` or arbitrary SQL was rejected because it bypasses the scoped history contract and content-retention controls.
- Treating embed-only webhook messages as prompts was rejected because persistence must not grant execution authority.

Current scope:

- Audit projections retain embeds, author metadata, and webhook IDs; content search includes embed text and fields.
- `AUDIT_LOG_RECORD_CONTENT=false` removes message content and embeds from new raw payloads and projections.
- Message updates preserve stored embeds when Discord omits the field and clear them only when Discord explicitly sends an empty embed array.
- Tagged webhook prompt admission remains unchanged.

Future trigger:

- Add per-integration webhook authentication or selective retention only when operators need different execution or privacy policy per webhook identity.

Verification:

- Regression coverage must prove complete field persistence and query, target/guild scoping, content-disabled redaction, message-update preserve/clear semantics, schema migration, MCP pagination, and unchanged webhook ingress gates.

### Deployment Operations Reports Are Transport-Neutral Out-Of-Band Egress

Decision:

- Deployment operations reports use a canonical content-free payload owned by `internal/opsreport`. `discord_webhook` is the default sink adapter, while `http_webhook` posts the same canonical JSON to an operator-controlled endpoint.
- `OPS_REPORT_DISPLAY_NAME` is the configured source label. No mandatory instance ID is introduced; every scheduled report instead receives a persisted random `event_id` that remains stable across retries.

Context:

- Operators need each independent bot deployment to publish current day/week/month usage and runtime health into a central operations destination.
- Existing cron and monitor jobs invoke ACP agents, require channel context, consume metering, and produce nondeterministic output. They are the wrong layer for deterministic deployment telemetry.
- A report endpoint is explicitly configured by the deployment operator and is not associated with a work channel.

Rejected alternatives:

- Hard-coding the report model to Discord webhook `content` or `embeds` was rejected because it prevents generic collectors and future sinks from consuming a stable schema.
- Reusing cron/monitor prompts was rejected because it adds agent cost, channel/CWD dependencies, and nondeterministic output.
- A mandatory deployment instance ID was rejected for the current operator-managed model; display name is sufficient for source recognition, while `event_id` handles retry correlation.
- Applying a work channel's silent state was rejected because the sink is deployment-level and has no authenticated channel owner. An unset endpoint is the explicit disabled state.

Current scope:

- One daily schedule emits day-to-date, week-to-date, and month-to-date usage, deployment runtime counters, Gateway state, and data-quality signals.
- Reports omit prompts, responses, usernames, Discord IDs, local paths, endpoint credentials, and raw internal errors.
- Delivery is at-least-once with persisted schedule/pending state, bounded retry, empty Discord allowed mentions, delivery audit events, and no historical flood on first enablement.

Future trigger:

- Add an optional stable source ID only when a collector must correlate renamed or reinstalled deployments.
- Add another sink as a new `opsreport.Sink` adapter; do not change the canonical report into a destination-specific payload.

Verification:

- Regression tests must cover usage windows, transport payloads, mention suppression, endpoint redaction, retry classification, stable event IDs across retries, first-start suppression, restart state, localized Discord rendering, and bot runtime adaptation.


### WebShare Relay Is Delegated Discord Target Control, Not User Identity Emulation

Decision:

- WebShare relay links are capability-bearing delegated sessions scoped to one Discord guild channel/thread target and opener user. The bot may let the link holder act through the opener's permission context inside that target, but it must never use Discord user tokens, selfbot behavior, or unmarked webhook spoofing to impersonate the opener.
- The relay is a pure Go/self-host service. It routes opaque end-to-end encrypted WebSocket frames between browser clients and the bot's outbound host connection. It does not parse Discord or agent payloads.

Context:

- Product direction requires an OMP-like relay link, bot-initiated relay connection, no default time limit, full channel parity from the web UI, web-side prompt/command/message/thread/attachment capability, and Discord-side lockout for the opener until the share is stopped.
- Discord does not allow a bot to truly send messages as a normal user account. Webhook display names/avatars are overrideable, but webhook messages remain distinguishable webhook-authored Discord messages.
- Existing `/webhook mode` is intentionally explicit and prompt-only; WebShare is a separate authenticated/delegated control surface and must not weaken the webhook leading-mention gate or bot-authored loop guard.

Rejected alternatives:

- User token or selfbot integration is rejected because it violates Discord platform boundaries and would collapse audit/accountability.
- Treating WebShare browser input as fake `discordgo.MessageCreate` or fake slash `InteractionCreate` is rejected because it would forge Discord event identity, IDs, response semantics, and permission evidence.
- Cloudflare Workers/Durable Objects relay is rejected for this product shape because the selected deployment target is pure Go/self-host behind optional reverse proxies such as nginx.
- Parse-all mentions from web-originated messages are rejected. WebShare may mention users/bots only through explicit selected `AllowedMentions`; `@everyone`/`@here` stay disabled unless a future decision adds a separate capability.

Current scope:

- Plan source of truth: `docs/webshare-relay-implementation-plan.md`.
- First implementation is expected to include full channel parity: live view, agent prompt, bot command bridge, normal channel message posting, selected user/bot mentions, thread creation/selection, web upload, scoped Discord attachment fetch, interrupt/control, opener Discord lockout, audit, and reverse-proxy-compatible Go relay deployment.
- Discord-visible messages must be marked as delegated, for example `Alice via WebShare`; webhook display may be added only if it remains marked and cannot loop back into webhook prompt input.

Future trigger:

- Reopen this decision if Discord exposes an official delegated user/app interaction model, if multi-instance relay scaling becomes required, if `@everyone`/role mention delegation is explicitly required, or if attachment access needs a different per-file approval model.

Verification:

- Regression coverage must prove opener lockout on Discord prompt/command paths, permission recheck on every web action, no fake Discord event injection, explicit `AllowedMentions`, target-scoped attachment fetch, encrypted relay frame routing, host auth outside query strings, no secret/link/path leakage in logs/audit, and unchanged `/webhook mode` behavior.

### WebShare Agent Final Uses The Discord Bot Message As The Canonical Answer

Decision:

- WebShare `agent_event` frames carry lifecycle only (`queued`, `running`, `complete`, `interrupted`, `error`). Final answer content is delivered once through the normal Discord bot reply and mirrored back as a `channel_event` or `thread_event`.

Context:

- The original WebShare path emitted the same final text directly as a `KDB Agent` event and also sent it through Discord. The live mirror then returned the Discord bot message, so the browser rendered two answers even though only one agent job ran.
- WebShare-owned prompt webhooks already stop at the bot-authored message guard; weakening that guard or changing prompt routing would solve the wrong problem.

Rejected alternatives:

- Filtering bot-authored live events is rejected because it would hide the canonical Discord result and unrelated bot messages that belong in the live target mirror.
- Content/time-based browser deduplication is rejected because equal text can be legitimate and long Discord replies are split into multiple canonical messages.
- Keeping a direct content-bearing agent fallback is rejected because it can display a successful-looking answer when Discord delivery failed.

Current scope:

- Parent-channel replies use the existing long Discord reply helper; thread replies remain owned by the worker. A successful lifecycle completion contains no answer content.
- Discord delivery failure emits a localized WebShare error and does not emit a fallback answer.
- The browser shows queued/running lifecycle as status, not as a chat author named `KDB Agent`.

Future trigger:

- If WebShare must remain authoritative while the Discord gateway is unavailable, add message-ID-correlated delivery acknowledgements from the Discord send helpers. Do not restore a second uncorrelated answer stream.

Verification:

- Regression coverage must include parent channels, threads, long split replies, delivery failure, lifecycle presentation, and the existing no-webhook-reentry guard.

### Thread Permissions And Listen Snapshots Are Target-Aware

Decision:

- Resolve effective Discord permissions through one target-aware layer. Guild channels use their own overwrite scope; public/private threads use the parent channel overwrite scope plus thread membership and locked-archive constraints.
- Keep `thread_modes.json` as the rollback-compatible canonical mode store. Persist capture source, reason, parent, and policy version separately in `thread_listen_meta.json`; source precedence makes bot-job capture win a raced Gateway event without rewriting legacy snapshots.

Context:

- A Discord library permission helper evaluated a thread against the thread object's empty overwrites and omitted a deny on the parent channel. A guild peer that could not view the parent was therefore classified as able to respond, and a new thread captured automatic multi-bot mention-only behavior even though no peer was actually eligible.
- Gateway `ThreadCreate` and worker callbacks can observe the same bot-created thread in either order. First-write-wins made the persisted result depend on event timing.

Rejected alternatives:

- Special-casing one thread or deployment was rejected because permission inheritance affects peer routing, mention references, diagnostics, audit authority, webhook checks, and bot-tools targets.
- Clearing or silently recomputing all existing snapshots was rejected because operators may rely on their established thread behavior.
- Replacing `thread_modes.json` with a new schema was rejected because rollback binaries must keep reading and writing the canonical state.
- Keeping a short permission TTL cache was rejected because revoked Discord access must disappear on the next decision.

Current scope:

- New thread captures evaluate the parent target and persist deterministic provenance. Bot-job capture outranks the provisional Gateway event; explicit snapshots outrank both.
- Existing snapshots remain immutable and appear as legacy provenance. If an older rollback binary changes the canonical mode, a mismatched sidecar entry is ignored on the next upgrade.
- Explicit `/pause` and `/back`, conversation leases, human-intent guards, bot-authored ingress rejection, webhook admission, and A2A routing keep their existing precedence.

Future trigger:

- Revisit thread constraints if Discord changes permission inheritance, private-thread membership APIs, or locked-thread send semantics. Extend the shared resolver rather than adding caller-specific exceptions.

Verification:

- Regression coverage must reproduce the parent-deny library gap, public/private/locked thread constraints, immediate permission revocation, deterministic Gateway/worker ordering, legacy and rollback state compatibility, localized diagnostics, and unchanged listen-mode/lease behavior.

## Current Safe Egress Decisions

### Document Files Are Extracted To Text, Not Rewritten In Original Format

Decision:

- `bot_send_file` may accept document formats with extractable readable text such as PDF, DOCX, and XLSX, but the bot-side safe egress output is an extracted, redacted `.txt` copy. The original binary document is not uploaded back to Discord.

Context:

- Safe egress is a security boundary for agent-accessible local files. Text files can be redacted directly, but binary document containers may hide content in headers, footers, comments, metadata, formulas, hidden sheets, embedded objects, or compressed streams.
- Rebuilding a PDF/DOCX/XLSX that preserves original format while proving every secret-bearing location was removed requires format-specific sanitization guarantees this project does not currently own.

Rejected alternatives:

- Rewriting PDF/DOCX/XLSX in place or generating a same-extension sanitized copy was rejected because it can leave unredacted content in unsupported document parts, corrupt the file, or imply a stronger guarantee than tests can prove.
- Uploading unsupported binary files after filename/content redaction was rejected because the original bytes may contain secrets that the bot cannot inspect safely.

Current scope:

- Text files are redacted and uploaded as sanitized text copies.
- Supported extractable document formats are converted to readable text, redacted, and uploaded as `.redacted.txt` copies.
- Unsupported binary files, unreadable files, oversized files, and files that expand beyond the safe extraction limit are refused instead of uploaded.

Future trigger:

- Reopen original-format output only if the project adds a format-specific sanitizer with tests for hidden document parts, comments, metadata, formulas, embedded objects, malformed files, and output-openability for each supported format.

Verification:

- Regression tests should cover extracted document redaction, compressed PDF text extraction, safe display names, temp directory creation, unsupported binary refusal, extraction/output size limits, locale reasons, MCP tool wording, and README behavior alignment.

### Discord MCP Direct Tools Preserve Caller Payloads

Decision:

- `discord_send_message`, `discord_reply_message`, `discord_edit_message`, `discord_send_embed`, and `discord_send_file` are direct Discord REST side-effect tools. They preserve caller-provided text/embed/file content except for established mention-control escaping and split prefixes. They do not apply bot safe-egress secret redaction, document extraction, or sanitized file rewriting.

Context:

- `discord_*` tools exist for operator-approved direct Discord workflows where the caller intentionally chooses the Discord REST surface. MCP proxy policy controls tool exposure; Discord token/API permissions control resource access and action success.
- `bot_*` tools exist for bot-owned safe egress from ordinary agents and remote/A2A delivery. That path remains redacted, queued, audited, and file-sanitized.

Regression expectation:

- Direct Discord MCP tests should prove payload preservation, proxy exposure semantics, Discord permission boundaries, split behavior, and `AllowedMentions` guards.
- Bot MCP and safe-egress tests should continue proving redaction, sanitizer behavior, queue semantics, audit, and transient-file cleanup.

### Discord MCP File Upload Has Source Denylist

Decision:

- `discord_send_file` preserves original file bytes only for paths that pass the upload source denylist. Defaults block bot runtime/deployment roots, Kiro config/runtime roots, and OMP config/session roots. `MCP_DISCORD_UPLOAD_DENY_PATHS` appends operator wildcard patterns.

Context:

- Direct Discord MCP upload is intentionally not bot safe egress and should not silently rewrite files. A denylist hit therefore refuses upload instead of producing a redacted copy.
- The denylist is a source-path exfiltration guard, not a content scanner. Users who need sanitized delivery of sensitive bot files should use `bot_send_file`.
- `DATA_DIR` must stay bot-owned. Placing `DEFAULT_CWD`, download directories, or other user-content workspaces inside it is not a best practice because later transfer workflows may point at sensitive bot state or pressure operators to weaken denylist coverage.

Regression expectation:

- Tests should cover default `DATA_DIR` blocking, custom wildcard matching, symlink-resolved blocking, ordinary binary pass-through, and deny errors that do not reveal local paths.



## Current ACP Protocol Decisions

### Engine Version Support Is Evidence-Bounded

Decision:

- Public documentation carries an explicit support table with a minimum supported and latest validated version for each adapter: Kiro V2 `2.36.0`→`3.14.0`, Kiro V3 `3.14.0`, and OMP `16.1.23`→`19.8.14`, last validated on 2026-12-24.
- Kiro V2's minimum is tied to the upstream introduction of `acp --agent-engine`; Kiro V3 uses the exact current validated baseline because older V3 launch/auth/config behavior has not been proven against this adapter. OMP's minimum is the historical adapter baseline.
- These bounds are documentation and release-policy gates, not runtime semver branches. Runtime behavior remains driven by ACP major negotiation and advertised capabilities.
- A newer release can raise “latest validated” only after exact-binary real-runtime smoke. A minimum can rise only when a concrete launch or protocol dependency requires it. Intermediate releases are expected to preserve ACP v1 but are not claimed as individually tested.

Rejected alternatives:

- Claiming every version less than or equal to the latest was rejected: older releases can predate required launch flags, while a newer patch can change behavior without changing ACP major.
- Using CLI version strings to enable protocol behavior was rejected because capability advertisements and the real handshake are authoritative.
- Calling the tested latest version a permanent maximum was rejected; it is a dated validation baseline.

Verification:

- English and Traditional Chinese installation, engine, release, and contributing pages carry the same policy.
- `docs-site` verification checks generated navigation and links. Release smoke remains the evidence required to advance a latest-validated version.

### Agent CLI Upgrades Are Compatibility-Set Transactions

Decision:

- A production upgrade that crosses an adapter support boundary treats KDB and every changed Kiro/OMP binary as one compatibility set.
- The staged KDB runs standalone preflight with the service user's exact environment before the old Discord Gateway is stopped. Production startup uses `PREFLIGHT_MODE=strict`; `warn` is not release evidence.
- Drain, backup, cutover, and rollback apply to the complete compatibility set. Authentication, runtime data, MCP policy, and agent profile directories are preserved.

Context:

- KDB `2.38.3` launched `kiro-cli acp` without an explicit Kiro harness. Kiro 3.x could auto-select a harness while the bot continued using V2-only flags and session behavior.
- Replacing an agent CLI under a running bot allows a new channel or thread to spawn the new binary before deployment has completed.
- Startup with warn-mode preflight can leave the Discord Gateway healthy while an enabled engine is unusable.

Rejected alternatives:

- Runtime semver branching was rejected because ACP major negotiation and advertised capabilities are authoritative.
- Updating every agent CLI before KDB was rejected because the old adapter may not drive the new CLI deterministically.
- Updating KDB first on a host below its minimum CLI boundary was rejected because strict startup would correctly fail.
- Rolling back only KDB or only the agent CLI was rejected because it can recreate the incompatible pair.

Verification:

- Release validation runs exact-binary Kiro V2, Kiro V3, and OMP prompt smokes.
- The release binary exposes `--version`, standalone `preflight`, and `deployment-drain-check` commands that do not start a Discord Gateway.
- Deployment evidence records archive checksum, prior and new binary versions, strict preflight, startup banner, restart count, `/doctor`, and the one-gateway invariant.

### ACP Major Versions Fail Closed Before Session Setup

Decision:

- The client sends ACP major v1 and accepts only a negotiated v1 before selecting the v1 protocol path. Canonical integer `1` and legacy string `"1"` decode to the same typed value.
- Missing, malformed, fractional, v2, and unknown versions terminate the ACP child before `session/new`, `session/load`, `session/resume`, or `session/options`.
- Kiro V2/V3 remain explicit harness adapters inside ACP v1; protocol version never selects a Kiro generation. ACP v2 remains preview-only until a dedicated adapter and full compatibility suite exist.
- Preflight returns a typed protocol report. `/doctor` includes the negotiated major, and release ACP smoke runs both Kiro V2 and V3; OMP remains an independent smoke.

Rejected alternatives:

- Continuing after an unknown major was rejected because JSON-RPC method names do not prove compatible semantics.
- Silently coercing floats or names such as `1.0` and `"v1"` was rejected; only the historical quoted integer form is tolerated.
- Adding an environment flag to force a protocol major was rejected. Negotiation is a wire contract, not an operator preference.

Verification:

- Unit tests cover integer and legacy string v1, missing values, malformed values, fractional values, and future majors.
- Process-level coverage proves unsupported versions are rejected before a live `Agent` is returned.
- Real Kiro V2, Kiro V3, and OMP smokes assert negotiated v1 through the same startup path.

### Stable ACP v1 Lifecycle Features Are Capability-Gated

Decision:

- Stable optional methods are invoked only when their matching `agentCapabilities.sessionCapabilities` entry is present. The shared transport supports `session/options`, `session/set_title`, and `session/delete`; missing capabilities fail before a wire request.
- Inactive non-Kiro model discovery sets an options-query intent. Agents advertising `sessionCapabilities.options` receive `session/options`, which does not create a session. Older agents continue through the existing short-lived `session/new` fallback.
- When options are advertised, an OMP startup model is sent as a validated setup-time `configOptions` entry using the advertised option ID. The setup response must confirm the requested value; an omitted or ignored value fails startup instead of silently persisting the wrong model. Older OMP versions keep the post-handshake `session/set_config_option` path.
- The client advertises boolean config options because it decodes, snapshots, and sets boolean values. Standard `session_info_update` title and `updatedAt` fields are tracked independently from Kiro V3 vendor metadata.

Rejected alternatives:

- Inferring lifecycle support from agent name, version, or current OMP/Kiro behavior was rejected; ACP adds compatible v1 features through capabilities.
- Calling `session/options` and silently falling back after an advertised method fails was rejected. A broken advertised contract must fail visibly; fallback is only for agents that omit the capability.
- Replacing the backward-compatible temporary-session probe was rejected while current Kiro and OMP releases do not advertise stable options.

Verification:

- Unit tests cover capability shapes, request methods, normalized titles, idempotent `-32002` delete, initial option validation, standard metadata set/clear, and boolean capability advertisement.
- Manager tests prove options-capable model listing never reaches `session/new` and options-capable model startup sends the advertised config ID.

### Prompt stopReason Is Surfaced, Not Used For Success/Error Reclassification

Decision:

- `acp.Agent` parses the `session/prompt` result `stopReason` and exposes it via `StopReason()`, mirroring the turn-scoped `TurnMetrics()`/`ContextUsage()` accessor pattern. The worker reads it inside `OnComplete` and appends a localized notice only for abnormal reasons (`max_tokens`, `refusal`, `cancelled`). `end_turn`/empty is the silent common case.

Context:

- Verified against kiro-cli 2.10.0: the prompt result is `{"stopReason":"end_turn"}`. Previously `AskAsyncMulti` discarded it with `_ = raw`, so a token-limited or refused turn looked identical to a clean completion.
- This ties to the failure pattern "Agent Produced Output But Worker Did Not Finish".

Rejected alternatives:

- Changing the `OnComplete(response, err)` signature to add stopReason was rejected: it would touch both worker delivery paths plus every test fake, for data that fits the existing accessor pattern.
- Reclassifying `max_tokens`/`refusal` as errors was rejected: it would entangle the delicate `suppressGenericKiroErrorAfterEgress` logic. Current scope only appends a user-visible notice and records `stop_reason` in `agent_job_completed` audit metadata.

Current scope:

- Surface + notice + audit across the three delivery paths (thread async, inline async, sync fallback). No change to success/error classification or suppression logic.

Future trigger:

- If product needs to retry-on-`max_tokens` or block-on-`refusal`, design explicit turn-outcome handling rather than overloading the notice.

Verification:

- `acp` unit tests for reset/parse; `channel` runtime-path tests asserting the inline final reply contains the notice on `max_tokens` and omits it on `end_turn`.

### Subagent List Update Is Rendered Count-First, Best-Effort On Element Fields

Decision:

- `_kiro.dev/subagent/list_update` is parsed into `SubagentState` using only the verified top-level arrays (`subagents`, `pendingStages`). Element fields (`name`/`status`/`description`) are extracted best-effort from common key names and may be empty. The thread path renders a one-line progress message when there is activity; inline/silent skip it.

Context:

- kiro-cli 2.10.0 (default `--agent-engine v2`) emits the notification proactively, but the observed payload was always `{"subagents":[],"pendingStages":[]}`. Multiple probes (including a prompt explicitly asking for parallel subagents) never populated the arrays, so element shapes are unverified.

Rejected alternatives:

- Building a fully-typed parser for element fields was rejected per the project rule against speculative parsers for unobservable structures. Counts come from verified keys; field extraction is guarded and degrades to empty.

Current scope:

- Defensive parse + count-based progress line + best-effort entry labels. No assumption about element field semantics.

Future trigger:

- Once a populated payload is captured at runtime, enrich `SubagentEntry` with the real field names and add a parser test for that shape.

### Kiro V3 Is Explicit Opt-In Behind a Separate ACP Adapter

Decision:

- `KIRO_AGENT_ENGINE` explicitly selects `v2` or `v3`; the conservative default remains `v2`.
- V2 and V3 use separate `dialectProfile` adapters because both negotiate ACP protocol v1 while launch flags, session inputs, model switching, metrics, compaction, and optional methods differ.
- V3 starts with CLI-owned authentication. The client continues to advertise terminal and filesystem callbacks as unavailable; unknown agent-to-client requests receive JSON-RPC `-32601` instead of a permission-shaped fake success.

Context:

- The previous decision was based on Kiro CLI 2.10.0, whose experimental V3 path requested `_kiro/terminal/shell_type` and stalled. Current Kiro CLI documents a stable V3 ACP client contract that respects negotiated client capabilities, moves model/mode inputs to session metadata/config options, reports metrics through `session_info_update`, and advertises optional request methods through `agentCapabilities._meta.kiro.extensionMethods`.
- ACP protocol version cannot distinguish the Kiro harness generation. Relying on Kiro's auto-selection also lets V2-only flags silently change the selected harness, so runtime and preflight must receive the same explicit setting.

Rejected alternatives:

- Inferring V3 from `protocolVersion`, Kiro CLI version, agent name, or response shape was rejected because both harnesses negotiate protocol v1 and deployments can advertise different extension surfaces.
- Sending V2-only `--agent`, `--model`, or trust flags to V3 was rejected because current Kiro CLI rejects them.
- Calling `_kiro/session/compact` without capability advertisement was rejected; optional methods are gated by the running server's extension list.
- Implementing client-owned access-token forwarding was rejected for this scope. `--auth-method cli` keeps token handling in Kiro CLI and prevents token material from entering bot callbacks or logs.

Current scope:

- V2 remains the default rollback path.
- V3 supports initial model/mode session metadata, model config updates, standard mode changes, dynamic config/mode/command state, `session_info_update` usage and compaction status, and advertised manual compaction.
- Standard permission options are authoritative. Approval never falls back to an unrelated first option. `TRUST_TOOLS` remains a Kiro V2 launch allowlist and never becomes blanket client-side approval for V3 or OMP.

Future trigger:

- Add a client callback only when a required V3 feature advertises it and the bot can implement its full request/response and security contract. Do not special-case one observed private request.

Verification:

- Unit and race tests cover adapter selection, V3 launch/session inputs, dynamic state, metrics, capability-gated compaction, permission option selection, and explicit unknown-request errors.
- Release validation must run real V2 and V3 handshake/prompt smokes against the installed Kiro CLI; V3 compaction is verified only when the running server advertises `_kiro/session/compact`.

### Dual-Engine: omp Integrated As An ACP Dialect, Not A Second Agent Type

Decision:

- omp (Oh My Pi) is integrated via `omp acp` as a SECOND ACP dialect of the existing `acp.Agent`, not
  a separate agent type. A `dialectProfile` (acp/dialect.go) captures the only points that differ from
  kiro-cli: launch args, model setter, cancel framing, session/new result parsing, and metrics source.
  Transport, handshake, streaming, tool_call, `session/request_permission` (+ TRUST policy / OnRequest
  approved/denied shape — verified accepted by omp), MCP injection, stopReason, and session/load are shared.
- The dialect is carried in `AgentOptions.Dialect` (zero value `DialectKiro`), NOT a new positional
  `StartAgent` parameter. This keeps the `StartAgent` signature stable for all ~15 call sites (prod +
  tests + preflight) and is idiomatic (the project already extends spawn behavior via AgentOptions).

Context:

- Verified (kiro 2.10.0 + omp 16.1.23): omp model switch = `session/set_config_option{configId:"model"}`
  (not session/set_model); cancel must be a NOTIFICATION (no id); session/new returns `configOptions[]`
  (not modes/models); usage = cumulative USD `cost` + tokens via `usage_update` + prompt-result `usage`
  (kiro uses credits via `_kiro.dev/metadata`); omp reads `AGENTS.md` (so does kiro) but not `.kiro/steering`;
  MCP per-channel policy is enforced by the bot's mcp-proxy at transport level (engine-agnostic — both
  engines forward injected env to the MCP subprocess). Full plan: docs/dual-engine-integration-plan.md.

Rejected alternatives:

- A positional `StartAgent(dialect)` param (breaks 15 call sites; no benefit over AgentOptions).
- A separate `ompAgent` type / interface explosion across manager/cron (rejected: both engines ARE
  `*acp.Agent`; only the dialect field varies, so `*acp.Agent` stays everywhere).
- Sharing one DATA_DIR / SQLite across two bot runtimes to allow multi-identity (rejected: violates the
  independent-runtime non-goal; the chosen product shape is M2 = single bot, single DATA_DIR, switchable
  engine, so the concern is moot).

Current scope:

- Implemented across all stages: kiroProfile keeps kiro byte-identical; ompProfile drives `omp acp`
  (configOptions→models/modes, set_config_option model switch, session/cancel as notification, USD
  usage via usage_update + prompt usage). `AGENT_ENGINE`/`AGENT_ENGINES_ENABLED`/`OMP_PATH` config with
  engine-aware preflight and KIRO_* gating (pure-omp runs without kiro-cli). `Session.Engine` resolves
  per scope (default→channel→thread→/engine override) and is preserved across all session reconstructions.
  `/engine` (slash+bang) switches engine via stop→fresh-session→restart→history-prefix replay. Usage is
  per-engine: credits (kiro) vs USD cost (omp), never cross-summed; footer + /usage render both. Steering
  is mirrored into a managed block in `AGENTS.md` (cross-engine) while `.kiro/steering` stays kiro-rich.
  Product shape is M2 (single bot identity, switchable engine, single DATA_DIR).

Future trigger:

- If a third ACP engine appears, add another dialect profile; do not fork the agent.

Verification:

- `go build ./...`, `go vet`, and `go test ./acp ./channel ./bot` pass with kiro behavior unchanged at
  each stage commit; omp dialect gets its own parse/cost/cancel tests + a gated ACP smoke.

### Dynamic Agent Capacity Replaces Fixed Deployment Counts

Decision:

- Agent startup capacity is controlled by live host pressure, not by a deployment-time fixed count. `THREAD_AGENT_MAX=0` is the default and means no legacy thread-only hard cap; channel, thread, model-list, cron/monitor, and audit temp agents all pass through `channel.Manager` capacity checks before spawning an ACP child.
- When capacity is constrained, the manager first reclaims idle non-active channel/thread agents. It never kills active work to make room. If resources remain constrained, the new start is refused with a localized capacity error and `/doctor` shows capacity signals.
- Default thresholds are intentionally small-host friendly: require roughly 256 MiB free reserve plus the measured average RSS of currently live ACP agents for the next ACP child. If no live agent measurement is available yet, fall back to a 256 MiB cold-start estimate. CPU is pressured only around load1 >= 3x logical CPUs. These thresholds are guards, not exact sizing claims; the check re-runs before each start.
- `AGENT_CAPACITY_MODE=auto` is the default. `AGENT_CAPACITY_MODE=off` is an operator escape hatch that disables the dynamic host-resource gate without disabling explicit legacy limits such as `THREAD_AGENT_MAX>0`.
- If operators set `THREAD_AGENT_MAX>0`, that legacy cap still follows the same policy: close inactive thread agents automatically before refusal, then list the remaining working thread agents so users know to wait instead of manually closing idle agents.

Context:

- Deployment hosts vary widely. Requiring operators to guess a safe `THREAD_AGENT_MAX` is unfriendly and left channel agents without any global resource guard.
- The owning layer is `channel.Manager`, because it already owns ACP lifecycle, worker maps, and idle cleanup. Bot and heartbeat adapters must remain thin.

Rejected alternatives:

- Starting more Discord bot processes for one token is rejected by the gateway runtime invariant.
- Keeping a fixed thread-only cap is rejected because it underuses strong hosts and does not protect weak hosts from channel or temp agents.
- Auto-killing active agents is rejected because it loses user work and breaks the existing capacity/cleanup safety model.

Regression expectation:

- Tests must prove healthy resource signals allow a start, unknown signals fall back to CPU-derived capacity, constrained capacity reclaims idle agents without evicting active work, explicit thread caps auto-close inactive thread agents before refusal, refusal messages list working threads, and `AGENT_CAPACITY_MODE=off` bypasses only the dynamic resource gate.

### One-Time Reminder Updates Use The Scheduler-Owned Mutation Path

Decision:

- `heartbeat.CronTask.UpdateReminder` is the single mutation path for pending one-time reminders. It serializes updates with due-job selection, rejects a reminder that is already running, validates a future `next_run` when enabled, and persists through `CronStore`.
- `bot_create_reminder` derives creator identity from authenticated local Discord context; tool arguments cannot self-assert ownership. `bot_update_reminder` is a default-enabled, non-destructive, idempotent bot-tool. It requires the exact reminder delivery target and either creator ownership or Manage Channels permission. Create and update MCP calls write pending actions; the maintenance loop applies them before scanning due jobs.
- `/cron-list` exposes reminder pause/resume and editing through the same scheduler-owned service instead of mutating the store directly. Thread reminders remain exact-thread scoped; recurring cron jobs remain parent-channel scoped.
- A one-time reminder is terminal after any execution attempt. The existing scheduler completion path removes it from storage, so completed reminders do not remain in `/cron-list`.

Context:

- Delete-and-recreate loses identity and creates an avoidable gap where no reminder exists. Direct store writes race the scheduler's due scan and can execute stale reminder data.
- MCP requests and Discord component interactions need one authorization and race boundary rather than separate implementations.

Rejected alternatives:

- Adding only a delete tool and teaching the agent to recreate reminders is rejected because it is not atomic and changes reminder identity.
- Letting MCP or bot handlers edit `cron.json` directly is rejected because `heartbeat` owns scheduler lifecycle and execution state.
- Keeping completed one-time reminders disabled in the list is rejected because they are terminal events, not recurring job history.

Regression expectation:

- Tests must cover immutable-field preservation, past-time rejection, exact-target and creator/manager authorization, running-update rejection, pending-action ingestion before due selection, `/cron-list` edit controls, default-policy migration, and removal after one-shot execution.

## Known Failure Patterns

### Manual Thread Loses Parent Listen Mode

Symptoms:

- `/pause` is active on a parent channel, but an unmentioned message in a manually created thread still triggers the bot.
- The thread message is handled as a parent-channel message instead of being routed through the thread listen policy.
- `/doctor` and persisted parent settings show mention-only while the new thread has no creation-time listen snapshot.

First checks:

- `bot/handler.go` `handleThreadCreate`, `resolveThreadParent`, and `handleMessage`.
- `channel.Manager` thread snapshot and parent pause state.
- Discord gateway state for the thread and the `ThreadCreate` event's `ParentID`.
- Whether a resolver failure or an empty `ThreadCreate` parent was cached as a non-thread.

Root cause:

- Manual `ThreadCreate` handling cached only the parent mapping; it did not capture the effective listen mode.
- Parent resolution used the Discord REST endpoint before checking gateway state. A transient REST failure could return an empty parent, so the message bypassed thread mention gating.

Fix pattern:

- Resolve thread parents from `discordgo.State` first, keep REST as fallback, and never cache an empty parent from an incomplete thread event.
- Capture the effective parent listen mode exactly once when every thread is created. Preserve that snapshot over later parent `/pause` or `/back` changes.
- Keep parent pause as a direct mention-only fallback when no snapshot exists; thread-local overrides and snapshots retain precedence.

Regression expectation:

- Tests must cover manually created threads under `/pause`, state-first parent resolution without REST, immutable creation-time snapshots, and old full-listen snapshots surviving later parent mode changes.


### Duplicate Gateway Runtime For One Bot Identity

Symptoms:

- One Discord prompt receives two bot replies from the same bot identity.
- Usage/audit records for the same channel show different engines, for example Kiro credits and OMP USD, at the same time.
- Process inspection shows more than one `kiro-discord-bot`/local test bot gateway process using the same Discord token; one may have `kiro-cli acp` while another has `omp acp`.

First checks:

- Process/service metadata on every host and VM that may run the bot.
- Token identity by hash only; never print or paste token values.
- `Session.Engine` for the affected channel/thread and `/status` effective engine.
- Whether deploy or rollback started a replacement runtime before stopping the old runtime.

Regression expectation:

- Deployment docs and release handoff must state the invariant: one Discord bot token/identity maps to one online gateway runtime. Dual-engine switching happens inside one bot process through `Session.Engine`, not through parallel Kiro and OMP bot processes.


### CWD Or Kiro Settings Pollution

Symptoms:

- Agent appears to understand the wrong project.
- `.kiro/settings`, `mcp.json`, `cli.json`, or steering files are read or written under an unexpected root.
- `/doctor` and runtime behavior disagree about the effective cwd.

First checks:

- `channel.Manager.ValidateCWD`
- `internal/paths`
- `internal/kirosettings`
- manager `agentOptsForTarget`
- `/doctor` output
- startup cwd/default-cwd logs

Regression expectation:

- Cover `/cwd`, thread agents, cron temp agents, and project steering paths through the Manager path, not handler-local path joins.

### Cron Owner And Delivery Target Drift

Symptoms:

- A cron job is created successfully but does not appear in `/cron-list`.
- Manual trigger sends to the parent channel instead of the thread.
- Scheduled execution and manual execution disagree about the target.

First checks:

- `heartbeat/cron.go`
- `internal/cronpolicy`
- `bot/cron_adapter.go`
- stored job owner channel vs delivery thread metadata
- `DATA_DIR/cron/<jobID>/history.jsonl`

Regression expectation:

- Test creation from channel and thread, `/cron-list`, manual trigger, scheduled execution, timezone, and history persistence.

### Agent Produced Output But Worker Did Not Finish

Symptoms:

- Discord shows tool output or safe egress output, then the job remains processing.
- The agent reports a generic Kiro internal error after a useful tool result was already delivered.
- Worker completion, final response, and pending safe egress state disagree.

First checks:

- `channel/worker.go`
- `acp/agent.go`
- `bot/safe_egress.go`
- `internal/botegress`
- ACP stderr ring buffer
- timeout/cancel paths

Regression expectation:

- Test delivered safe egress followed by agent error separately from true undelivered failure. Do not hide real failures just because any tool ran.


### Timeout Owns The Terminal Reason Across ACP Shutdown

Decision:

- A job context timeout or explicit cancellation outranks later ACP pipe, transport, or child-process errors when selecting the user-visible terminal reason and audit `reason`.
- Child-process exit closes the ACP transport exactly once so every pending request completes promptly. The worker keeps cancel/interrupt/stop escalation active and does not release the queue until the backend request has returned or the process has exited.
- Every started thread, inline, or fallback job records one terminal job event plus response and usage evidence where those stores are configured. Folded progress becomes immutable after its terminal update.
- `ASK_TIMEOUT_SEC=0` is the default and gives interactive channel, thread, fallback, and audit requests no deadline. A positive value restores the same terminal timeout/cancel/escalation contract. A2A follows the same rule through `A2A_TASK_TIMEOUT_SEC=0`.
- Unlimited interactive/A2A execution does not weaken lifecycle or resource safety: explicit cancellation, service shutdown, backend exit, usage limits, and the dynamic agent-capacity gate still apply. Scheduled cron/monitor work keeps its separate bounded `CRON_TIMEOUT_MIN` default because repeated background work must not occupy a slot indefinitely without a user waiting on it.

Context:

- A request reached `ASK_TIMEOUT_SEC`, cancellation and process escalation ran, and the child process exited, but the pending ACP request stayed blocked until the stdout read loop later returned a closed-file error. That secondary error replaced the timeout in Discord, and the read-error path omitted terminal job, response, and usage audit events.

Rejected alternatives:

- Increasing `ASK_TIMEOUT_SEC` was rejected as a fix for this lifecycle bug because it only delays the same failure. The later unlimited-by-default policy is a UX choice made after terminal ownership was corrected, not a substitute for that correction.
- Hiding only the closed-file text was rejected because the pending request, incomplete audit trail, and duplicate terminal race would remain.
- Releasing the worker queue immediately at the deadline was rejected because the backend could still be running; it would disable escalation and allow overlapping work on one agent.

Regression expectation:

- ACP tests must prove process exit unblocks an in-flight asynchronous prompt with `ErrAgentProcessExited` and leaves agent state stopped.
- Worker tests must prove a timeout followed by a read/process error remains timeout, emits one terminal audit sequence, does not expose the secondary transport cause to Discord, and rejects late completion/progress updates.

### Unlimited Agent Turn Remains Live But Loses Effective Progress

Symptoms:

- A folded progress card keeps updating, but `Latest` shows isolated word fragments rather than a readable activity description.
- Tool-call count is unusually high or no tool has run recently, yet the card gives no indication whether the agent is still reasoning or which operator controls are safe.

Decision:

- ACP `agent_thought_chunk` notifications are streamed deltas, not complete messages. Preserve the optional message identity, accumulate deltas in a bounded UTF-8 buffer, and reset that buffer on a new identified thought, tool activity, plan update, or subagent update.
- Folded cards refresh periodically while a request remains active. They show the latest tool-activity age, warn after 15 minutes without tool activity, warn at 100 tool calls, and point to `/cancel` plus `/interrupt`.
- These diagnostics never auto-cancel work. An unlimited interactive task remains unlimited until the agent finishes, the user cancels or interrupts it, the service shuts down, or the backend exits.

Rejected alternatives:

- Restoring a default timeout or tool-call budget was rejected because it would silently undo the unlimited-runtime contract and can terminate valid long work.
- Rendering every thought delta as a complete status was rejected because ACP explicitly streams partial text.
- Unbounded accumulation was rejected because a long reasoning stream would retain memory indefinitely.

Regression expectation:

- ACP parsing preserves thought text and optional message identity.
- Folded runtime-path tests prove chunk reconstruction, semantic-boundary reset, bounded valid UTF-8, periodic stale-activity refresh, localized controls, and no automatic terminal transition.

### Completed Job Retains Processing Reactions

Symptoms:

- An inline or thread job sends its final response and records `agent_job_completed`, but the source message still shows `🔄`, `🔁`, `💭`, `⚙️`, or another progress reaction beside the terminal reaction.
- A WebShare prompt gains `⏳` after the worker has already switched to a running reaction.
- Reaction REST failures leave no evidence, so a missing or stale terminal indicator looks like unfinished agent work.

First checks:

- `channel/reaction.go`: every job must use one serialized reaction state machine; do not issue independent remove/add pairs from callbacks.
- `channel/worker.go`: inline, thread, fallback, timeout, read-error, cancellation, and delivery-failure paths must share the same per-job state.
- `channel/manager.go` and `bot/handler.go`: queued-reaction ownership must be established before worker enqueue and rolled back when enqueue fails.
- `bot_audit_events`: compare `agent_job_completed` or `agent_job_failed` with raw gateway reaction ordering before concluding that the agent is still active.

Regression expectation:

- Runtime-path tests must delay a progress-reaction add across completion and prove that only the terminal reaction remains.
- Terminal reconciliation must retry transient cleanup, log unresolved REST failures, and reject late callback transitions.
- Remote A2A jobs must not treat an origin runtime message ID as a local Discord reaction target.
- Delivery failure may intentionally retain `❌` plus one classified hint reaction; no processing reaction may coexist with that terminal pair.

### Engine-Scoped Model Leakage

Symptoms:

- A channel or thread works on one engine, then fails after switching to another engine with an unavailable model error.
- Kiro receives an OMP-only model such as `openai-codex/gpt-5.6-luna` after `/engine kiro` or `/reset`.
- Creating or reopening a thread repeatedly fails until the parent channel runs `/model <kiro-model>` again.

First checks:

- `channel/engine.go`: `/engine` must clear persisted `Session.Model` when changing engine.
- `channel/manager.go`: channel/thread startup must validate or clear persisted startup models before `acp.StartAgent`.
- `channel/manager.go`: thread spawn model precedence is default → parent channel → thread override → explicit command override.
- `acp/dialect.go`: Kiro passes model at launch; OMP selects model via `session/set_config_option`.

Regression expectation:

- Test channel and thread engine switches clear persisted model and session reuse state.
- Test startup clears an unavailable persisted Kiro model and starts without `--model`.
- Test OMP startup retries without a configured model when `session/set_config_option` reports the model unavailable.
- Test thread engine overrides do not inherit or clear the parent channel's model from another engine.
- Test explicit `/model` startup failures remain user-visible instead of falling back silently.

### MCP Tool Used For Normal Replies

Symptoms:

- Agent calls `bot_send_message`, `discord_send_message`, or `discord_reply_message` for a normal final answer.
- Message lands in the wrong channel/thread.
- Long content fails with Discord 400 because a tool path skipped shared splitting.

First checks:

- `.kiro/steering/discord-mcp.md`
- `cmd/mcp-discord`
- `mcpproxy`
- `internal/botmcp`
- `internal/botegress`
- `internal/discordfmt`

Regression expectation:

- Normal replies should flow through the bot delivery path. Tool write paths remain available when the task needs Discord side effects, but they must preserve their owning semantics: `bot_*` safe egress uses redaction/sanitization/queue/audit; `discord_*` direct REST tools avoid redaction/sanitization while keeping policy, splitting, mention suppression, and error handling.

### Multi-Bot Mention Confusion

Symptoms:

- A bot answers a prompt intended for another bot.
- Bots ask each other follow-up questions instead of completing the user's task.
- Thread mode changes who responds.
- Peer discovery logs look correct at startup but behavior differs in a channel or thread.
- Agent prompt lists guild-wide bots as same-channel `peer_bot` entries or retains a peer after its target permissions are revoked.

First checks:

- `bot/peers.go`
- mention parsing in `bot/handler.go`
- `BOT_PEERS`
- startup `user_peers` / `role_only_peers` logs
- channel and thread member visibility
- prompt mention refs and persisted worker/session mention refs
- `docs/listen-mode-matrix.md`

Regression expectation:

- Guild discovery remains a catalog only. Cover direct human mention, bot-only mention, mixed mentions, channel mode, thread mode, role-only peers, effective target permission denial, permission revocation after a cached check, and stale session/dynamic mention ref removal. A peer without current target view and response permissions must not appear in agent prompt context or render as an allowed mention. Do not make bot-to-bot coordination a hidden side effect.

#### Human Conversation Leases Extend A Turn, Not Authority

Decision:

- Full-listen ignores a human message that starts with another human's structured mention or replies to another human unless the message also explicitly mentions this bot.
- Mention-only still requires explicit activation to start a conversation. A human's direct Discord reply to this bot is explicit activation even when author ping is disabled; an attachment-only direct reply is admitted and retains its replied-to/recent discussion context. After activation, a runtime-only 10-minute sliding participant lease permits that actor's unmentioned follow-ups; replying to a Discord-confirmed agent final response may add another actor.
- An active bot task thread uses a 10-minute sliding room lease so another human may join without a mention. `/pause`, runtime/agent cleanup, thread archive/delete, or inactivity closes the applicable lease.

Context:

- Shared-channel users commonly address each other with leading mentions or Discord replies. Treating those messages as agent work makes the bot interrupt human conversation and consumes tokens.
- Requiring every participant to mention the bot on every follow-up makes legitimate group collaboration unnatural.
- Discord may populate a reply-author structured mention even when an attachment-only reply has no textual content. Treating that mention as a task-body target can silently discard the image before reaction, download, queueing, or ACP execution.

Rejected alternatives:

- Sending every message to the ACP agent for an answer/no-answer classification was rejected because input context and inference cost are already incurred before the decision.
- Requiring text beside every attachment was rejected because it breaks the natural follow-up flow after the bot asks for a clearer image.
- Accepting every attachment-only message in mention-only mode was rejected because unrelated uploads in shared channels would become agent work. The activation is the direct reply relationship, not the attachment alone.
- A channel-wide lease that admits every human in a shared parent channel was rejected because unrelated conversation would become agent work.
- Raw `@name` parsing, unresolved `<@...>` text, and per-message member REST lookup were rejected in favor of Discord's structured mentions and tracked delivered message IDs.

Current scope:

- Lease admission changes queue eligibility only. Each admitted message retains its own Discord actor for command authorization, confirmations, MCP policy, usage, and audit; no participant inherits the activator's authority.
- Leading-human and reply-to-human intent guards override participant and room leases. An explicit self mention overrides those guards. A leading peer mention continues to route to that peer even when the message is a reply to this bot.
- Direct bot replies retain the replying human's actor identity and do not inherit command, confirmation, MCP, usage, or audit authority. Attachments continue through the established download, manifest, image-size, redaction, and discussion-context paths.
- Lease state and tracked response IDs are content-free, bounded by the lease TTL, and intentionally not persisted across runtime restart.

Regression expectation:

- Cover leading standard/nickname human mentions, explicit self-mention override, human reply suppression, participant renewal/expiry, tracked reply joining, untracked reply rejection, room joining, `/pause` clearing, archive/delete cleanup, Discord-delivery-only reply anchors, content-free `/doctor` output, direct bot replies with author ping enabled or disabled, attachment-only replies, structured reply-author mentions without a direct reply, leading-peer redirects, large path-only images, and replied-to discussion context.

#### Discord Bot Mentions Are Notification-Only; A2A Owns Delegation

Decision:

- Bot-authored Discord messages never enter agent job ingress, regardless of thread state, mentions, reactions, peer catalog membership, or target permissions. Explicitly enabled tagged webhooks remain a separate, earlier-gated ingress path.
- Peer mention references are only for an explicitly human-requested visible notification. A Discord mention does not delegate work or trigger the peer. Cross-runtime delegation, review, comparison, and collaboration must use A2A task state, policy, audit, deduplication, and quotas.

Context:

- For this incident, the delegator runtime is the bot/channel runtime that initiated the original A2A task, and the executor runtime is the peer that handled it. In a production Discord thread, the task had already completed when both runtimes began accepting the other bot's Discord result mention as a fresh job.
- Both agents repeatedly wrote acknowledgements such as "No reply" or "ending the loop", but each final answer still rendered an allowed mention to the other bot. The completed thread origin kept the result gate open, producing an unbounded ping-pong loop.
- Prompt wording and enqueue-time peer revocation were not safety boundaries. Worker-time suppression could close ordinary final delivery, but the ACP job could still use exposed pure `discord_*` MCP tools to resolve and send a bot mention.
- Adding a hidden per-job authorization cap to `mcp-discord` was rejected because that server intentionally preserves pure Discord REST semantics. Accepting bot-authored Discord jobs therefore could not provide an end-to-end non-recursion guarantee without violating an existing architecture boundary.

Rejected alternatives:

- Content filters for "No reply", punctuation, empty acknowledgements, or loop-related wording were rejected because arbitrary model text can still mention a peer.
- Cooldowns, per-thread counters, duplicate-text detection, and hop metadata were rejected because they delay or hide the loop while preserving a second, weaker coordination protocol.
- Known-peer checks, completed-origin checks, terminal prompt instructions, and `Job.Handoff` mention suppression were rejected because direct Discord MCP writes remain an independent egress path.
- Removing or weakening pure `discord_*` tools was rejected; A2A already owns authenticated, policy-gated cross-runtime work.

Regression expectation:

- A bot-authored message that mentions this bot in a completed thread must cause no origin lookup, reaction, queue entry, ACP turn, bot-tools target-state write, or Discord reply.
- Tagged webhook ingress must remain separately gated before the generic bot-authored guard. Human messages and A2A tasks must retain their existing paths.
- No `Job.Handoff`, `bot_handoff` source, or bot-result acceptance gate may recreate Discord mentions as a delegation protocol.

### A2A Receiver Consent Versus Sender Delegation

Symptoms:

- `bot_a2a_trust_peer` on the receiver says a peer may delegate into the channel, but `bot_a2a_delegate` on the sender returns `unauthorized_target`.
- `bot_a2a_peers` shows the receiver runtime online and inbound-allowed, but `peerPolicy.outboundDelegateTargets` is empty.
- Direct human requests to delegate feel blocked by an extra sender-side setup step, while cron or remote A2A delegation still needs durable policy.

First checks:

- Sender channel policy `delegate_targets`: durable outbound authorization for scheduled, cron, remote A2A, or recurring delegation.
- Bot-tools target state `source` and `remote_a2a`: direct `message`, `thread`, and slash `/a2a ask` may use an ephemeral one-shot runtime target; `cron` and `remote_a2a` must fail closed without persistent `delegate_targets`.
- Audit metadata `authorization_mode` and `persistent_delegate_target` on `a2a_task_send_requested`.

Regression expectation:

- Cover direct human one-shot delegation without mutating `delegate_targets`, plus cron/remote rejection without persistent outbound policy.

### Release Artifact Or Runtime Version Mismatch

Symptoms:

- Host service is active but still running an old binary.
- Local build was deployed when the user asked for the GitHub-built artifact.
- Different hosts run different versions after a release.

First checks:

- GitHub release/tag identity
- downloaded artifact name, architecture, and checksum when available
- service unit or launchd plist executable path
- startup version banner
- `/doctor`
- journal/launchd logs

Regression expectation:

- Deployment handoff must report each target separately and include artifact identity plus runtime version evidence.


### macOS TMPDIR Go Module Cache Preflight Failure

Symptoms:

- `scripts/release-preflight.sh` fails during `go test ./...`.
- Errors say `no required module provides package ...` for dependencies already listed in `go.mod`.
- The same `go test ./...` passes outside the script or passes when using `/tmp` for `GOMODCACHE`.

Cause:

- macOS per-app `TMPDIR` under `/var/folders/...` can produce a bad release-preflight module cache state.
- The failure is cache/environment related, not a missing dependency or `go.mod` problem.

Fix:

- Prefer a stable cache base for release preflight: `TMP_BASE=/tmp scripts/release-preflight.sh`.
- The preflight script should normalize `/var/folders/...` `TMPDIR` to `/tmp` unless `TMP_BASE`, `GOCACHE`, or `GOMODCACHE` are explicitly set.

### MCP Server Binary Installed As Main Bot

Symptoms:

- `mcp-discord` or another MCP server process starts a full `kiro-discord-bot` runtime instead of a stdio MCP server.
- Process tree shows recursion such as `kiro-discord-bot -> kiro-cli -> kiro-cli-chat -> mcp-discord-server -> kiro-cli`.
- The same Discord `message_create` raw event appears multiple times with identical payload hashes, and one user message is enqueued/answered multiple times.
- Memory climbs quickly and OOM kills `kiro-cli-chat` or the service after an agent uses the MCP server.

First checks:

- Compare release artifact binary hashes on the host: the main bot, `mcp-discord`, and `mcp-media` must be distinct; compatibility paths such as `mcp-discord-server` and `mcp-media-server` must match their corresponding MCP binary, never the main bot.
- Read the active MCP config (`KIRO_MCP_CONFIG`) and verify each command path points to the matching MCP binary.
- Inspect process ancestry after startup and after a lightweight MCP initialize smoke; MCP servers must not spawn a new full bot or gateway listener.
- Check `discord_events` and `bot_audit_events` for duplicate counts grouped by `message_id` after restart.

Regression expectation:

- Deployment handoff must include per-binary checksums for the main bot and MCP binaries, plus process-tree evidence that MCP server commands do not recurse into another bot runtime.

### User-Visible Timestamp Shows Wrong Timezone

Symptoms:

- Cron thread title shows UTC or server-local time instead of the configured `CRON_TIMEZONE`.
- `/cron-list` last_run/next_run times do not match the user's expected timezone.
- Cron execution separator lines in threads use a different timezone than the schedule.

First checks:

- `bot/cron_adapter.go`: all `time.Now().Format(...)` must use `.In(loc)`.
- `bot/handler_cron.go`: `buildCronCard` must receive and apply a `*time.Location`.
- `heartbeat/cron.go`: history display must use `.In(c.location)`.
- `CRON_TIMEZONE` env var value and whether it was loaded correctly at startup.
- `/doctor` runtime overview.

Root cause pattern:

- `time.Now().Format("01/02 15:04")` uses the process-local timezone (often UTC on servers), not the user-configured `CRON_TIMEZONE`.
- `time.Parse(time.RFC3339, ...)` preserves the stored offset but does not convert to the display timezone — correct only by accident when the writer and reader use the same location.

Fix pattern:

- Always call `.In(loc)` before `.Format(...)` for any user-visible timestamp.
- Obtain location from `CRON_TIMEZONE` via the shared Bot helper (`cronLocationOrLocal`) or `c.location` inside CronTask.
- Do not rely on RFC3339 offset preservation as a substitute for explicit timezone conversion.

Regression expectation:

- All user-visible time outputs in cron/thread/slash responses must show in `CRON_TIMEZONE`.
- Test with a non-UTC `CRON_TIMEZONE` to catch implicit local-time bugs.

### Discord Gateway Session Wedged While Process Stays Alive

Symptoms:

- Bot process remains active under systemd/launchd/Docker, but Discord users get no response.
- Service manager does not restart because the process never exits.
- Discord Gateway WebSocket heartbeat/session is stale, but discordgo does not surface a fatal error or complete automatic reconnect.

First checks:

- `/doctor` Gateway watchdog section: heartbeat ACK age, stale threshold, reconnect attempts, last reconnect error.
- Service logs for `[discord-gateway] stale gateway detected`, recovery attempts, and process-manager restart.
- Confirm there is still exactly one gateway runtime for the Discord token before testing replies.

Fix pattern:

- Detect Gateway health from Discord heartbeat ACK freshness, not from user message traffic.
- Let `heartbeat.GatewayTask` own stale detection and escalation through `GatewayDeps`; keep discordgo session operations inside `bot`.
- On stale Gateway, close and reopen the Discord session once per watchdog attempt, wait for `Open()` to return, and reset state on Ready/Resumed handlers.
- After repeated failed reconnects, exit non-zero so the process manager restarts the bot. Do not call `systemctl` from inside the bot.
- On systemd hosts, prefer `Type=notify` + `WatchdogSec`; the bot should send `READY=1` after Gateway open and `WATCHDOG=1` only while Gateway heartbeat ACKs are fresh.

- Tests must cover fresh heartbeat no-op, stale ACK reconnect, repeated recovery failure escalation, disabled watchdog no-op, and `/doctor` Gateway status output.
- Deployment docs must keep a restart policy example beside the default-on Gateway watchdog env vars.

### Deployment Stops Active Agent Work Without A Terminal Discord State

Symptoms:

- A progress card remains in a running state after a service deployment or host restart.
- Audit history contains `agent_job_started` and tool events but no `agent_job_completed` or `agent_job_failed`.
- Partial tool side effects remain even though no final agent response was delivered.

Root cause pattern:

- The process stops workers and ACP children before the active callback writes Discord, reaction, usage, and audit terminal state.
- In-memory progress message ownership is lost on process exit, so a new process cannot identify the stale card.

Fix pattern:

- `channel.Manager` owns shutdown ordering: stop accepting work, terminalize queued and active jobs through `Worker`, then stop ACP processes, then close stores.
- Persist only the minimum recovery identifiers for accepted jobs. Remove a record only after terminal handling succeeds under the job's Discord-egress policy; retain it for restart reconciliation when required delivery fails.
- After Discord Gateway startup, reconcile leftover records as interrupted. Never replay the prompt because prior tool calls may already have caused side effects.
- Gate deployments with `scripts/deployment-drain-check.sh` and give the service manager enough stop time for Discord and audit finalization.

Rejected shortcuts:

- Increasing ACP process kill delay does not create a terminal callback or recover progress ownership.
- Editing one known stale Discord message does not fix future deployments.
- Automatically replaying interrupted prompts can duplicate writes, uploads, notifications, or other side effects.
- Deleting the recovery journal to force a deployment hides accepted work and is not a valid drain.

Regression expectation:

- Graceful shutdown rejects new work, terminalizes active and queued work, reconciles source reactions, and records a reason-coded terminal audit event before agent stop.
- Process-restart reconciliation terminalizes persisted progress without invoking an agent or replaying a prompt.
- The recovery journal contains no prompt, attachment, CWD, token, or tool payload and is removed when no accepted jobs remain.

### Deleted Discord Target Continues Dynamic Work

Symptoms:

- Cron, reminder, or monitor history records a zero-duration Discord `Unknown Channel` or `Missing Access` failure on every scheduled run.
- A target deleted while the runtime was offline remains enabled after the next startup.
- Queued egress, A2A ingress, or a WebShare host remains active for a target that can no longer receive Discord output.

Root cause pattern:

- Discord target lifecycle was handled only at the delivery call site. Persisted scheduler, policy, delegated-session, and egress owners were never told that the target disappeared.
- Retrying the same persisted job cannot recover a deleted Discord snowflake and can repeatedly allocate an agent before delivery fails.

Fix pattern:

- `bot` owns the Discord `ChannelDelete` and `ThreadDelete` event boundary and coordinates target deactivation across package owners.
- `heartbeat` atomically disables target-bound cron and monitor records, clears queued manual runs, cancels in-flight evaluations, and prevents a stale completion from overwriting the disabled state.
- `channel.Manager` stops target and child-thread runtimes, removes deleted target sessions and mode state, and disables target-bound A2A policy while preserving policy history.
- Safe egress discards target-bound pending actions, WebShare sessions are revoked, and target metadata and in-memory caches are removed.
- Gateway Ready reconciles every currently dynamic or queued target through Discord REST, and each scheduled execution repeats the availability check before allocating an agent. Only definitive `403`/`404` or Discord missing/unknown target errors trigger fail-closed deactivation; transient Discord failures remain retryable.

Rejected shortcuts:

- Disabling one observed cron ID fixes one symptom but leaves other automation owners and offline deletion gaps unchanged.
- Treating every execution error as target deletion would disable valid work during transient Discord or network failures.
- Deleting all historical audit, usage, or policy rows would remove evidence without improving runtime safety.

Regression expectation:

- Tests must cover online thread/channel deletion, offline deletion reconciled at Ready, cancellation of active scheduled work, stale completion not reviving disabled jobs, parent-channel cleanup of child thread state, queued egress removal, and A2A policy deactivation.

## Architecture Decision Checklist

Before implementing a structural change, answer:

1. Is the change solving the root problem or only suppressing a symptom?
2. Which layer owns the concern today?
3. Which existing helper or policy would be bypassed by the easy fix?
4. What current limitation should be documented instead of patched around?
5. What future issue should own larger architecture work?
6. What regression test proves the chosen boundary?
7. What evidence would make this decision wrong later?

If these answers are unclear, stop at a design proposal instead of editing code.

## Regression Test Standard

Every recurring failure should leave a test or an explicit reason why a runtime-only verification is the best available guard.

A good regression test:

- Exercises the runtime path, not just a new private helper.
- Covers the original failure symptom and at least one nearby edge case.
- Proves the shared helper or policy layer is used.
- Fails clearly when ownership, target, or policy is wrong.
- Avoids real Discord, secrets, or local machine paths unless explicitly marked as integration-only.

## Handoff Standard For Known Failures

When closing a fix for a known failure pattern, include:

- the failure pattern name
- the root cause layer
- the rejected shortcut
- the shared helper or policy used
- the regression test or runtime signal
- whether docs, steering, and i18n changed
- whether a larger architecture issue remains out of scope
