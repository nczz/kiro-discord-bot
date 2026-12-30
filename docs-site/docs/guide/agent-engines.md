# Agent Engines

`kiro-discord-bot` is a Discord control plane for project-bound ACP agents. The bot owns the Discord experience, channel policy, project binding, audit, usage, cron, memory, and thread lifecycle. The agent engine owns the actual coding-agent session that reasons over the project.

Kiro CLI remains the default and best-tested engine. OMP can be enabled when a team wants an alternate ACP engine without changing the Discord workflow.

Both engines are external projects. This repository does not maintain `kiro-cli` or `omp`; it provides the Discord control plane around them. Install, authenticate, and update each CLI through its own upstream tooling. See [Installation](installation.md) for the basic commands and links.

## Why Engines Matter

Most teams should not have to think about protocol details. In practice, an engine choice answers a simpler product question:

- Which coding agent should this Discord channel talk to?
- Which authentication, model catalog, and metering system should be used?
- Can a team try another agent without rebuilding its Discord operations?

The bot keeps those decisions scoped and reversible. A channel can stay on Kiro, another channel can use OMP, and a thread can temporarily switch engines for one investigation. The surrounding controls remain the same: `/cwd`, `/mcp`, `/status`, `/usage`, `/audit`, cron, memory, steering, and thread agents.

## Kiro CLI

Kiro CLI is the default engine and the recommended starting point for new deployments. It is the path with the broadest project history in this repository and the most complete fallback behavior.

Use Kiro when you want:

- The default, best-tested production path.
- Kiro model fallback behavior for `/models` and `/model`.
- Kiro runtime settings isolated under `DATA_DIR/kiro-agent-runtime`.
- Kiro metering metadata, reported as credits when the engine provides it.
- Existing Kiro workflows and MCP catalog sources to continue working.

For a Kiro-only deployment, leave OMP disabled. Existing installations remain on the conservative Kiro V2 adapter unless they explicitly select V3.

### Version support policy

| Adapter | Minimum supported | Latest validated | Rollout posture |
| --- | --- | --- | --- |
| Kiro V2 | `2.36.0` | `3.14.0` | Default. Upgrade older CLIs before deploying this bot version. |
| Kiro V3 | `3.14.0` | `3.14.0` | Opt-in and validated only at the current baseline. |
| OMP | `16.1.23` | `19.8.14` | Opt-in; older versions are unsupported. |

Last validated: 2026-12-24. The minimum is a support boundary, not a runtime semver gate. The bot uses capability negotiation and real preflight instead of enabling behavior from version strings. Releases between the minimum and latest validated versions are expected to retain their ACP v1 contract, but are not individually guaranteed. Versions newer than the latest validated release require the same Kiro V2, Kiro V3, or OMP real-runtime smoke before production rollout.

Upgrade KDB before assuming a newer agent CLI is supported. If the installed KDB predates the adapter required by the target CLI, stage KDB and the CLI together, run the staged KDB's standalone `preflight` command as the service user, and cut over or roll back the complete compatibility set while the service is stopped. Production services should use `PREFLIGHT_MODE=strict`; `warn` is a development default, not a rollout success signal.

### Kiro V2 and V3 harnesses

Kiro's V2 and V3 harnesses both negotiate ACP protocol version 1. The bot therefore selects a dedicated adapter with `KIRO_AGENT_ENGINE` instead of guessing from the protocol response.

| Setting | Behavior |
| --- | --- |
| `KIRO_AGENT_ENGINE=v2` | Default. Starts `kiro-cli acp --agent-engine v2`, preserves V2 launch flags, V2 metadata, and `/compact` compatibility. |
| `KIRO_AGENT_ENGINE=v3` | Opt-in. Starts the explicit V3 harness with CLI-owned authentication, sends initial model/mode as session metadata, switches models through config options, consumes V3 session metrics, and gates manual compaction on the advertised `_kiro/session/compact` extension. |

The adapters remain separate because launch flags, model selection, usage updates, compaction, and optional methods differ even though the ACP major version is the same. Runtime and preflight always receive the same harness selection and permission policy. Unsupported V3 extensions fail explicitly; they are never inferred from a CLI version.

V3 uses the standard permission options supplied by the agent. The bot selects only an advertised allow or deny option; it never treats an unrelated first option as approval. Unknown agent-to-client requests receive JSON-RPC `Method not found` instead of a fake success response.

Changing `KIRO_AGENT_ENGINE` requires a process restart and fresh ACP sessions. Keep `v2` during a normal upgrade; test `v3` with strict preflight plus a real prompt and compaction smoke before a production rollout.

### ACP protocol compatibility

The client currently implements ACP major version 1. It sends v1 during `initialize` and requires the agent to select v1 before any session setup request. A numeric `1` is canonical; a quoted `"1"` remains accepted for legacy agents. ACP v2 and unknown or malformed versions fail closed, terminate the child, and surface a preflight error instead of entering a partially compatible session.

Kiro V2, Kiro V3, and the supported OMP path currently negotiate ACP v1. New non-breaking v1 features are adopted through advertised capabilities, not CLI version checks. ACP v2 is still a preview and has no production adapter; adding one requires an explicit protocol dispatch branch and full dual-engine smoke coverage. `/doctor` reports the negotiated major version after each enabled engine completes a real preflight prompt.

## OMP

OMP is an optional replaceable ACP engine. It is useful when your team already uses OMP, wants to evaluate another ACP-compatible agent, or wants a separate engine profile for selected channels.

Start from the OMP project site: [omp.sh](https://omp.sh/).

Use OMP when you want:

- A second engine behind the same Discord commands and MCP policy.
- Model and mode catalogs reported by the active ACP session.
- USD cost metadata when OMP emits `usage_update` events.
- Profile-scoped OMP auth/settings/cache through `OMP_PROFILE`.
- Bot-managed OMP session files through `OMP_SESSION_DIR`.

OMP is opt-in. Install and authenticate `omp` before enabling it, and use `/doctor` after restart to confirm readiness.

## Choosing a Deployment Shape

| Shape | Best for | Configuration |
| --- | --- | --- |
| Kiro-only | First install, conservative production rollout, existing Kiro teams. | `AGENT_ENGINE=kiro`, empty or `kiro`-only `AGENT_ENGINES_ENABLED`. |
| Dual-engine bot | Teams that want selected channels or threads to try OMP without adding another Discord bot. | `AGENT_ENGINE=kiro`, `AGENT_ENGINES_ENABLED=kiro,omp`. |
| OMP-only | Teams that intentionally do not want Kiro available in this bot process. | `AGENT_ENGINE=omp`, `AGENT_ENGINES_ENABLED=omp`. |
| Multiple bot identities | Departments that want separate Discord bot personas, data directories, and ownership. | Run one process per bot token and use distinct `DATA_DIR` values. |

Start with Kiro-only unless you already know why OMP should be available. Add OMP after the basic Discord, project, MCP, and audit workflow is stable.

## What the Bot Owns

An engine is the ACP-speaking command that the bot starts for a channel, thread, cron job, or private audit prompt. Today the supported engines are:

| Engine | Binary | Dialect | Primary use |
| --- | --- | --- | --- |
| `kiro` | `kiro-cli` | Kiro ACP | Default engine, Kiro model fallback, Kiro runtime settings, existing Kiro workflows. |
| `omp` | `omp` | OMP ACP | Alternative ACP engine with model and mode catalog reported by `session/new`, USD cost metadata when available, and OMP profile support. |

The engine does not bypass the bot's policy model. Kiro and OMP both receive tools through the same MCP policy injection path, both write usage through the bot ledger, and both are represented in audit events as the engine that handled the work.

## Scope Rules

Engine state is scoped to the Discord target, not global process state.

| Scope | Behavior |
| --- | --- |
| New channel | Uses `AGENT_ENGINE` unless a stored channel override exists. |
| Existing channel | Uses the channel's stored `Session.Engine`; empty values fall back to the runtime default. |
| New thread | Inherits the parent channel engine. |
| Existing thread | Uses the thread override first, then parent channel engine. |
| `/engine <engine>` in a channel | Switches only that channel and starts a fresh ACP session with replayed recent context. |
| `/engine <engine>` in a thread | Switches only that thread; it does not rewrite the parent channel or sibling threads. |

Switching one channel from Kiro to OMP does not affect any other channel. The bot resolves engine, binary, dialect, runtime env, MCP policy, audit attribution, and usage attribution at each spawn point.

## Configuration

| Variable | Purpose |
| --- | --- |
| `AGENT_ENGINE` | Default engine for new scopes. Default: `kiro`. |
| `AGENT_ENGINES_ENABLED` | Comma-separated engines that `/engine` may switch to. Empty means only `AGENT_ENGINE`. |
| `KIRO_CLI_PATH` | Kiro binary path. |
| `KIRO_AGENT_ENGINE` | Kiro ACP harness adapter: `v2` (default) or `v3` (opt-in). |
| `OMP_PATH` | OMP binary path. |
| `OMP_SESSION_DIR` | Optional OMP session directory. Empty means `DATA_DIR/omp-agent-runtime/sessions`. |
| `OMP_PROFILE` | Optional OMP profile for isolated auth/settings/cache. Empty keeps OMP's default profile for backward compatibility. |

For a smooth upgrade from older Kiro-only deployments, no new environment variable is required: the Kiro harness defaults to V2. Select V3 explicitly only after validating the installed Kiro CLI. Enable OMP only after installing and authenticating `omp`.

See [Environment Reference](environment.md) for every supported variable, common configuration shapes, and upgrade notes.

## Runtime Isolation

Kiro sessions receive bot-managed Kiro runtime settings:

- `KIRO_HOME=DATA_DIR/kiro-agent-runtime`
- `KIRO_MCP_CONFIG=DATA_DIR/kiro-agent-runtime/settings/mcp.json`

The bot treats user Kiro MCP settings as a catalog source, not direct runtime inheritance.

OMP sessions do not receive Kiro runtime env. The bot passes `--session-dir DATA_DIR/omp-agent-runtime/sessions` so ACP session files are bot-managed without moving the existing OMP auth/model database.

`OMP_PROFILE` is optional. If configured, OMP uses that named profile for auth, settings, sessions, and caches. Authenticate it before enabling:

```bash
OMP_PROFILE=kiro-discord-bot omp setup
```

If `OMP_PROFILE` is not configured, OMP uses the default profile. This is intentional so existing OMP installations keep working after upgrade.

## Operational Differences

| Area | Kiro CLI | OMP |
| --- | --- | --- |
| Recommended default | Yes. | No, opt-in after setup. |
| Model listing | The private Model Center groups `auto`, Anthropic/Claude, OpenAI/GPT, and other advertised models. Active ACP availability stays authoritative; `kiro-cli chat --list-models` supplies the inactive fallback and optional context/credit metadata. | The same Model Center groups exact provider routes, then searches and paginates their models. Active sessions use their live catalog. Inactive scopes use a short-lived probe: `session/options` when advertised, otherwise a temporary session for backward compatibility. |
| Model switching | V2 uses `session/set_model`; V3 uses `session/set_config_option` with `configId=model`. Selection requires an explicit Apply action and is blocked while work is active or queued. | Uses `session/set_config_option` with `configId=model`. Selection requires an explicit Apply action and is blocked while work is active or queued. |
| Thinking level | Available only when the active harness advertises a `thought_level` config option. | `/thinking` discovers the current model-dependent choices and applies the advertised config option ID. |
| Session capabilities | Optional methods are used only when advertised. Stable options, title, and delete methods fail closed when absent; standard title/time updates are tracked. | Latest OMP advertises list, resume, close, and unstable fork; the bot records these capabilities and does not assume options, title, or delete support. |
| Usage metadata | V2 reads `_kiro.dev/metadata`; V3 reads `session_info_update`. Both record credits when metering is present. | USD cost when OMP `usage_update` metadata is present. |
| Runtime settings | Isolated `KIRO_HOME` and `KIRO_MCP_CONFIG`. | Isolated `--session-dir`, optional `OMP_PROFILE`. |
| MCP injection | Same bot policy and proxy layer. | Same bot policy and proxy layer. |
| Best rollout path | Start here. | Enable after Kiro-only operation is stable or when OMP is already part of the team's workflow. |

Use `/doctor` to inspect enabled engines and effective runtime values. Use `/status`, `/model`, `/thinking`, and `/usage` after switching engines to confirm the active engine, actual model, model-dependent reasoning choices, and usage attribution. The Model Center intentionally stays on the current engine; `/engine` remains the explicit engine-switch boundary and clears the previous engine-scoped model.
