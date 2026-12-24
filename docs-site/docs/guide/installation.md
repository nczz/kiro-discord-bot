# Installation

This page is the canonical installation guide. The short `INSTALL.md` in the repository is kept as an agent-friendly checklist and points back here for details.

## 1. Prepare an ACP Engine

Install and authenticate at least one supported ACP engine before starting the bot.

Kiro CLI and OMP are external agent CLIs. `kiro-discord-bot` does not package or maintain either CLI; it only starts them as ACP engines and applies Discord-side policy, audit, usage, and delivery behavior around them. Use the upstream installation instructions when they differ from the examples below.

For Kiro CLI:

```bash
curl -fsSL https://cli.kiro.dev/install | bash
export PATH="$HOME/.local/bin:$PATH"
kiro-cli --version
```

For interactive hosts, use:

```bash
kiro-cli login
```

For headless hosts, set `KIRO_API_KEY` in the bot service environment.

For OMP, start from the official project site: [omp.sh](https://omp.sh/). Install and authenticate `omp`, then expose it with `OMP_PATH` when it is not already on `PATH`. New production deployments should use a bot-specific profile and authenticate it before enabling the OMP engine:

```bash
omp --version
omp setup
```

For an isolated production profile:

```bash
OMP_PROFILE=kiro-discord-bot omp setup
```

Keep the CLIs updated through their own commands:

```bash
kiro-cli update -y
omp update --check
omp update
```

Restart the bot after updating either CLI so ACP preflight and future agent sessions use the new binary.

### Supported Engine Versions

The support window is explicit and conservative:

| Engine path | Minimum supported | Latest validated | Status |
| --- | --- | --- | --- |
| Kiro V2 | `2.36.0` | `3.14.0` | Default production path. The minimum is where Kiro introduced the `acp --agent-engine` selector used by the bot. |
| Kiro V3 | `3.14.0` | `3.14.0` | Opt-in. Older V3 releases are not claimed as supported because this adapter depends on the current V3 ACP authentication, config-option, metrics, and extension contracts. |
| OMP | `16.1.23` | `19.8.14` | Opt-in. The minimum is the historical adapter baseline; the latest validated release passed the current real-runtime smoke. |

Upstream evidence: Kiro introduced the ACP engine selector in [CLI 2.36.0](https://kiro.dev/changelog/cli/2-36/); OMP release artifacts exist for the [16.1.23 baseline](https://github.com/can1357/oh-my-pi/releases/tag/v16.1.23) and [19.8.14 validated release](https://github.com/can1357/oh-my-pi/releases/tag/v19.8.14).

These versions were last validated on 2026-12-24. “Latest validated” is evidence, not a permanent upper bound: a newer release must pass preflight and the release smoke before production rollout. Intermediate versions inside a window are expected to preserve the same ACP v1 contract, but every patch is not exercised in CI. Versions below the documented minimum are unsupported and should be upgraded before deploying the bot.

The bot deliberately does not select behavior from a CLI version string. The actual gate is the real binary: it must start with the configured adapter, negotiate ACP v1, complete a prompt, and pass `/doctor`. See [Agent Engines](agent-engines.md) for detailed compatibility and fallback behavior.

### Recommended Engine Paths

| Path | Use when | Notes |
| --- | --- | --- |
| Kiro-only | You are installing for the first time or want the most conservative production path. | No OMP setup required. |
| Dual-engine | You want Kiro as the default but selected channels or threads may switch to OMP. | Install and authenticate both engines before enabling `/engine` switches. |
| OMP-only | This bot process should use only OMP. | Make sure `omp` is authenticated for the same OS service user that runs the bot. |

## 2. Create a Discord Bot

Create an application in the Discord Developer Portal, then configure:

| Area | Required setting |
| --- | --- |
| OAuth2 scopes | `bot`, `applications.commands` |
| Base permissions | View Channels, Send Messages, Send Messages in Threads, Create Public Threads, Read Message History, Add Reactions, Use Slash Commands |
| Optional permissions | Manage Webhooks for WebShare delegated identity, Manage Threads, Embed Links, Attach Files, depending on enabled features |
| Privileged intents | Message Content Intent; Server Members Intent when using `discord_list_members`, `discord_search_members`, or `bot_resolve_mentions` member lookup |

The Interactions Endpoint URL in General Information must be empty. If it is set, Discord sends slash commands to that endpoint instead of the gateway connection, and commands time out.

## 3. Download or Build

Use the latest release archive for your OS and architecture:

| OS | Arch | Archive |
| --- | --- | --- |
| macOS | arm64 | `kiro-discord-bot_darwin_arm64.tar.gz` |
| macOS | amd64 | `kiro-discord-bot_darwin_amd64.tar.gz` |
| Linux | amd64 | `kiro-discord-bot_linux_amd64.tar.gz` |
| Linux | arm64 | `kiro-discord-bot_linux_arm64.tar.gz` |

Example:

```bash
curl -fsSL https://github.com/nczz/kiro-discord-bot/releases/latest/download/kiro-discord-bot_darwin_arm64.tar.gz | tar xz
```

To build from source:

```bash
VERSION=$(git describe --tags --always 2>/dev/null || echo "dev")
go build -ldflags "-X main.Version=$VERSION" -o kiro-discord-bot .
go build -o mcp-discord-server ./cmd/mcp-discord
go build -o mcp-media-server ./cmd/mcp-media
```

## 4. Configure Environment

The bot does not automatically load `.env`. A foreground shell, launchd, systemd, or Docker must inject environment variables.

Minimum configuration:

```env
DISCORD_TOKEN=your-bot-token
DISCORD_GUILD_ID=your-guild-id
DEFAULT_CWD=/projects
DATA_DIR=./data
BOT_LOCALE=en
```

Recommended production additions:

```env
KIRO_API_KEY=your-headless-key
AGENT_ENGINE=kiro
AGENT_ENGINES_ENABLED=kiro
KIRO_AGENT_ENGINE=v2
ALLOWED_CWD_ROOTS=/projects
CRON_TIMEZONE=Asia/Taipei
USAGE_TIMEZONE=Asia/Taipei
PREFLIGHT_MODE=strict
THREAD_AGENT_MAX=0
THREAD_AGENT_IDLE_SEC=900
```

For a dual-engine bot:

```env
AGENT_ENGINE=kiro
AGENT_ENGINES_ENABLED=kiro,omp
OMP_PATH=omp
```

For an OMP-only bot:

```env
AGENT_ENGINE=omp
AGENT_ENGINES_ENABLED=omp
OMP_PATH=omp
```

Use `/doctor` after startup to inspect effective runtime values. Sensitive values are redacted. See [Environment Reference](environment.md) for every supported variable and default.

See [Agent Engines](agent-engines.md) before enabling OMP or allowing `/engine` switches in production.

## 5. Run Once in Foreground

```bash
set -a
. ./.env
set +a
./kiro-discord-bot
```

Expected log sequence:

1. ACP preflight starts and reports each enabled engine.
2. `kiro-discord-bot <version> starting`.
3. Slash commands register.
4. `Bot running as <name>#<discriminator>`.

## 6. Initialize a Discord Channel

In a Discord channel, run `/cwd`. The setup panel lets a channel manager select or create a project under `DEFAULT_CWD`. Once setup completes, the channel can start agent work and the built-in `bot-tools` MCP server is enabled with a safe default allowlist.

Run `/doctor` in the initialized channel to verify the channel can view, send, create threads, read history, and talk to the enabled ACP engine.

## 7. Decide What to Enable Next

Basic operation does not require external MCP servers. Add capabilities deliberately:

- Use `/memory` and `/flashmemory` for lightweight prompt rules.
- Use `/steering create` for versioned project guidance.
- Use `/mcp manage` to enable MCP tools per channel.
- Use `/cron` only when the channel has a clear owner for scheduled work.
