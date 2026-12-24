# Architecture

`kiro-discord-bot` is a Discord gateway bot that manages ACP agent sessions, channel state, thread state, MCP policy, cron jobs, audit events, and delivery behavior. Kiro CLI and OMP are implemented as replaceable agent engines behind the same manager, command, usage, and audit layers.

## Runtime Components

```text
Discord Gateway
  -> command/message router
  -> Channel Manager
       -> channel agent
       -> thread agents
       -> temp agents for private audit/cron flows
  -> MCP Policy Store
       -> catalog discovery
       -> channel policy
       -> policy proxy
  -> bot-tools MCP
  -> audit recorder
  -> cron/reminder scheduler
```

## Agent Runtime Isolation

The bot treats user Kiro MCP settings as a catalog, not as direct runtime inheritance. Kiro agent sessions use an isolated runtime home under `DATA_DIR/kiro-agent-runtime`, and the runtime MCP config is kept empty unless the bot injects channel-approved servers through ACP.

This prevents a user's global Kiro MCP configuration from silently becoming available in every Discord channel.

OMP sessions are launched through the same ACP transport and MCP injection path, but they do not receive `KIRO_HOME` or `KIRO_MCP_CONFIG`. The bot passes `--session-dir DATA_DIR/omp-agent-runtime/sessions` to OMP child processes so ACP session files are bot-managed without moving the existing OMP auth/model database. When `OMP_PROFILE` is configured, auth/settings/cache state is profile-scoped as well; leaving it empty keeps OMP's default profile for backward compatibility. OMP model, mode, and thinking catalogs come from ACP session config options and stay synchronized through `config_option_update`. Thinking changes require an active session. Inactive model discovery uses a short-lived probe; `session/options` prevents session creation when advertised, while older agents retain the temporary-session fallback.

Every ACP child must negotiate major version 1 before session setup. The typed negotiation boundary accepts the canonical integer `1` and legacy string `"1"`; malformed, v2, and unknown versions terminate before a session can be created or resumed. Kiro harness generation remains an explicit adapter choice inside v1.

Stable ACP lifecycle methods remain capability-gated. The transport supports `session/options`, `session/set_title`, and `session/delete`, tracks standard `session_info_update` title/time fields, and never infers support from an agent name or version. These methods are transport capabilities, not additional Discord commands.

## Channel and Thread State

Parent channels own:

- CWD binding.
- Persistent session metadata.
- Memory and flash memory blocks.
- MCP policy.
- Cron jobs.
- Default thread/listen settings.

Threads can spawn independent agents with the parent channel's context and a bounded thread transcript. Before starting a new channel, thread, or temporary agent, the manager checks live host capacity from CPU/load and memory signals. If capacity is constrained, it reclaims inactive agents first; active work is not evicted by capacity cleanup.

## MCP Policy Proxy

Enabled MCP servers are launched through the bot's policy proxy. The proxy:

- Filters `tools/list` so the agent only sees allowed tools.
- Rejects unauthorized `tools/call`.
- Applies the channel's allowlist.
- Keeps policy enforcement outside agent prompt behavior.

Engine-specific disabled-tool settings are not treated as the security boundary.

## Delivery and Redaction

Normal agent final answers are delivered by the bot. The bot handles secret redaction, message splitting, file egress policy, and Discord delivery errors. `bot_send_message` is intentionally not the default path for final answers; it is a controlled extra egress tool for explicit notifications or handoffs.

ACP prompt results may include a `stopReason`. Normal `end_turn` completion is silent; abnormal reasons such as `max_tokens`, `refusal`, or `cancelled` are surfaced as localized notices appended to the final answer and recorded in job audit metadata. The bot does not reclassify those turns as delivery failures unless ACP itself returns an error.

Kiro subagent progress notifications are rendered conservatively. The bot trusts the verified top-level subagent and pending-stage counts, and displays best-effort labels only when the notification includes recognizable names or statuses.

This rendering is Kiro-specific. OMP tool and progress updates use the shared ACP update path when available.

## Audit

Audit storage records semantic bot events such as command calls, command responses, agent job lifecycle, and final response delivery. Audit prompt investigations use short-lived private agents with only the audit query tool injected.

See [Agent Engines](agent-engines.md), [Bot Tools MCP](bot-tools.md), [Audit, Usage, and Privacy](audit-usage-privacy.md), and [Security Model](security-model.md) for the detailed behavior and trust boundaries that sit on top of this architecture.
