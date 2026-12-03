# AGENTS.md — kiro-discord-bot Agent Contract

This file is the cross-agent entrypoint for this repository. Read it before making claims, edits, reviews, or deployment suggestions. It is intentionally short; deeper contracts live in `.kiro/steering/` and `docs/`.

## Source-of-truth map

- Project architecture and recurring rules: `.kiro/steering/project.md`.
- Evidence-first review, debugging, handoff, and no-go triggers: `.kiro/steering/360-review-handoff.md`.
- Architecture decisions, non-goals, accepted limitations, and failure patterns: `.kiro/steering/decision-failure-patterns.md`.
- Discord MCP operating and safety rules: `.kiro/steering/discord-mcp.md`.
- Public contributor contract and GitHub Pages docs: `docs-site/docs/guide/contributing.md` and `docs-site/docs/zh-TW/guide/contributing.md`.
- Scoped skills lifecycle/security contract: `docs-site/docs/guide/scoped-skills.md`, `docs-site/docs/zh-TW/guide/scoped-skills.md`, and `docs/scoped-skills-implementation-plan.md`.
- A2A NATS work: `docs/a2a-nats-integration-spec.md`, `docs/a2a-nats-implementation-guide.md`, and `docs/a2a-nats-implementation-progress.md`.

If these sources conflict, stop and report the conflict. Do not invent behavior from chat memory.

## Non-negotiable principles

- Correctness first. Preserve the existing architecture and fix problems at the owning layer.
- User-facing behavior must stay aligned across code, tests, locale files, and `docs-site/docs/`.
- `docs-site/docs/` is the GitHub Pages source of truth. README files stay compact and link to the site.
- Keep decisions out of chat-only memory. Update steering or design docs when architecture direction, non-goals, known limitations, or regression expectations change.
- Never weaken security, audit, redaction, `AllowedMentions`, MCP policy, CWD validation, or safe egress to improve UX.
- Never expose raw bot runtime state paths such as `DATA_DIR/ch-*`, `sessions.json`, `policy.sqlite`, or audit DB paths in normal user-facing output.
- Version-controlled documentation and examples must de-identify environment-specific evidence. Do not commit real host aliases, bot/account names, private channel or project labels, Discord snowflakes, private topology, or local runtime paths. Describe actors with role terms defined at first use—such as delegator, executor, originating channel, and receiving channel—and preserve exact public commands, code symbols, and repository identifiers when they are relevant.
- A Discord bot token/identity must have exactly one gateway runtime online. Dual-engine means one bot process selects Kiro or OMP per `Session.Engine`; never run separate Kiro and OMP bot processes with the same token.
- Default user communication is Traditional Chinese unless the user asks otherwise. Commit messages use English conventional commits.

## Architecture boundaries

- `bot/` routes Discord commands, interactions, replies, audit integration, and UI behavior. Do not put core business state here when a manager/service package owns it.
- `channel/` owns per-channel/session lifecycle, workers, CWD validation, thread behavior, MCP policy, and runtime orchestration.
- `acp/` owns ACP child process transport and protocol handling. Do not spawn or control `kiro-cli`/`omp` directly outside this boundary.
- `heartbeat/` owns cron, reminders, cleanup, and background maintenance through interfaces.
- `internal/botmcp/`, `mcpproxy/`, and `cmd/mcp-discord/` own MCP tools and policy boundaries.
- `internal/discordfmt`, `internal/secrets`, `internal/botegress`, and established bot/channel helpers own Discord output formatting, redaction, and safe delivery.
- `internal/opsreport` owns the transport-neutral deployment report contract, persisted delivery state, and webhook sink adapters. Discord rendering remains localized and must reuse `internal/discordfmt`.

## Discord output and i18n

- Reuse existing Discord reply/egress helpers. Do not hand-roll 2000-character splitting, code-fence repair, Markdown downgrade, part prefixes, or mention controls.
- Any Discord write path must preserve policy checks, secret redaction, empty `AllowedMentions` where appropriate, delivery error handling, and audit/semantic events.
- User-facing strings must use locale keys in `locale/lang/en.json` and `locale/lang/zh-TW.json`.
- Locale keys must stay in parity. Any `%s` populated by Go errors, technical reasons, or internal state needs a reason map or equivalent localization layer; unknown values must be redacted before fallback display.
- User-visible times must be formatted in the intended timezone, usually `CRON_TIMEZONE`, not implicit local time.

## MCP, permissions, and runtime data

- MCP servers are a catalog until explicitly exposed by channel policy. Do not assume a configured server is available to every agent.
- New MCP tools require read-only/write/destructive classification, policy exposure rules, audit/redaction behavior, and tests.
- Lifecycle/admin actions require authenticated Discord actor context. An agent or MCP client cannot self-assert guild, channel, actor, target, or project authority through normal tool arguments.
- Skill installs and imports never grant missing MCP tools and never mutate MCP policy as a side effect.
- Project/CWD input must flow through `channel.Manager.ValidateCWD` or an established manager/path helper.
- Guild-wide bot peer discovery is only a catalog. Agent prompt context and mention refs may include a peer only when that peer has effective view and response permissions in the current channel or thread; revoke stale peer refs when permissions change. Peer mentions are visible notifications only: bot-authored Discord messages never enter agent job ingress, and cross-runtime work must use A2A task state.

## Collaboration workflow

- For parallel agent work, the parent agent defines shared interfaces, permission boundaries, data ownership, and verification commands before assigning slices.
- Each slice must use existing package ownership and helpers instead of creating duplicate local logic.
- Preserve user work. Treat unrelated dirty files as user changes unless explicitly told otherwise.
- For complex reviews or handoffs, follow `.kiro/steering/360-review-handoff.md`.
- For recurring bugs, rejected approaches, non-goals, or future triggers, update `.kiro/steering/decision-failure-patterns.md`.
- Before committing documentation, replace operational names and IDs with defined role-based terms. Arbitrary proper names, unexplained A/B labels, and placeholders whose role a public reader cannot infer are not acceptable anonymization.

## Private deployment operations

- When the user requests an update or deployment of the deployment host group, read the private profile at `$HOME/.config/kiro-discord-bot/deployment-profile.yaml` before researching targets. This file is outside the repository and is the source for private host inventory only.
- Expand `$HOME` placeholders only in the local execution context; never print resolved private paths in normal user-facing output.
- The private profile MUST contain deployment metadata, not secrets or executable shell commands. Never copy its contents, host credentials, tokens, `.env` values, raw runtime paths, Discord identities, or raw logs into the repository or normal user-facing output.
- Re-discover every target through the configured SSH or Incus path before changing anything. Do not infer current versions, services, configuration, or gateway state from an old deployment record.
- Use a verified GitHub release artifact matching each target architecture. Before stopping a service, create a rollback backup and confirm required configuration files are readable.
- Preserve existing environment and MCP configuration. Verify artifact checksums, service health, process status, restart count, MCP runtime compatibility, and the one-gateway-per-identity invariant after deployment.
- Write deployment reports outside the repository, under the private state location configured by the operator. Remove temporary installers and archives after verification; retain rollback backups.
- Do not modify repository code or documentation, create commits, push, or publish a release as part of a host deployment unless the user explicitly requests those actions.
- Stop and report before rollout if the private profile is missing or inconsistent, a target is unreachable, an artifact checksum is wrong, configuration cannot be backed up, a service cannot recover, an identity conflict is detected, or a repository change appears necessary.

The private deployment profile is an operational input, not a replacement for this repository's architecture, security, MCP, or release contracts.

## Verification expectations

- Run verification that matches the changed behavior. Prefer the smallest command or smoke scenario that exercises the real runtime path.
- Go behavior change: run focused package tests, then broader tests when the contract changed across packages.
- User-facing command or Discord output change: verify slash/bang dispatch, locale parity, helper reuse, redaction/mention behavior, and docs.
- Docs-site change: run `cd docs-site && npm run verify`.
- Release/deployment change: run `scripts/release-preflight.sh`; ACP smoke requires explicit local/runtime capability.
- Do not claim completion from scaffolding, private helper tests, or stale notes when the real path was not exercised.
