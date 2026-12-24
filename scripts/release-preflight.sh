#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

RUN_DOCKER_BUILD="${RUN_DOCKER_BUILD:-1}"
RUN_ACP_SMOKE="${RUN_ACP_SMOKE:-0}"
RUN_OMP_SMOKE="${RUN_OMP_SMOKE:-0}"
DOCKER_IMAGE="${DOCKER_IMAGE:-kiro-discord-bot:preflight}"
DEFAULT_TMP_BASE="${TMPDIR:-/tmp}"
case "$DEFAULT_TMP_BASE" in
  /var/folders/*) DEFAULT_TMP_BASE="/tmp" ;;
esac
TMP_BASE="${TMP_BASE:-$DEFAULT_TMP_BASE}"
GOCACHE="${GOCACHE:-$TMP_BASE/kiro-discord-bot-gocache}"
GOMODCACHE="${GOMODCACHE:-$TMP_BASE/kiro-discord-bot-gomodcache}"
ACP_RUNTIME_HOME="${ACP_RUNTIME_HOME:-$ROOT_DIR/.tmp/release-preflight-kiro-home}"

step() {
  printf '\n==> %s\n' "$*"
}

need_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    printf 'missing required command: %s\n' "$1" >&2
    exit 1
  fi
}

is_true() {
  value="$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')"
  case "$value" in
    1|true|yes|on) return 0 ;;
    *) return 1 ;;
  esac
}

need_cmd go

need_cmd npm

step "webshare web build"
(cd webshare-web && npm run build)

step "webshare embedded asset sync"
diff -qr webshare-web/dist internal/websharerelay/webroot


GO_TEST_ENV=(
  env
  -u KIRO_CLI
  -u KIRO_AGENT_ENGINE
  -u ALLOWED_CWD_ROOTS
  -u NATS_URL
  -u NATS_CREDS_FILE
  -u NATS_TOKEN
  -u NATS_TLS_CA_FILE
  -u A2A_AGENT_ID
  -u A2A_RUNTIME_ID_MODE
  -u A2A_AGENT_NAME
  -u A2A_AGENT_DESCRIPTION
  -u A2A_REQUIRE_CONFIRMATION_FOR_REMOTE
  -u A2A_PRODUCTION_SECURITY
)



step "go test ./..."
"${GO_TEST_ENV[@]}" GOCACHE="$GOCACHE" GOMODCACHE="$GOMODCACHE" go test ./...

step "go vet ./..."
GOCACHE="$GOCACHE" go vet ./...

step "go build ./..."
GOCACHE="$GOCACHE" GOMODCACHE="$GOMODCACHE" go build ./...

if command -v docker >/dev/null 2>&1; then
  step "docker compose config --quiet"
  docker compose config --quiet

  if is_true "$RUN_DOCKER_BUILD"; then
    step "docker build -t $DOCKER_IMAGE ."
    docker build -t "$DOCKER_IMAGE" .

    step "docker image kiro-cli smoke"
    docker run --rm --entrypoint kiro-cli "$DOCKER_IMAGE" --version
  else
    step "docker build skipped (RUN_DOCKER_BUILD=$RUN_DOCKER_BUILD)"
  fi
else
  step "docker unavailable; skipped compose and image checks"
fi

if is_true "$RUN_ACP_SMOKE"; then
  if [[ -z "${KIRO_CLI:-}" ]]; then
    printf 'RUN_ACP_SMOKE=1 requires KIRO_CLI=/path/to/kiro-cli\n' >&2
    exit 1
  fi
  ACP_MCP_CONFIG="$ACP_RUNTIME_HOME/settings/mcp.json"
  mkdir -p "$(dirname "$ACP_MCP_CONFIG")"
  printf '{"mcpServers":{}}\n' > "$ACP_MCP_CONFIG"

  step "Kiro V2 ACP smoke with $KIRO_CLI"
  GOCACHE="$GOCACHE" GOMODCACHE="$GOMODCACHE" KIRO_CLI="$KIRO_CLI" KIRO_HOME="$ACP_RUNTIME_HOME" KIRO_MCP_CONFIG="$ACP_MCP_CONFIG" KIRO_AGENT_ENGINE=v2 go test -count=1 -run '^TestPreflightCheck$' -v ./acp

  step "Kiro V3 ACP smoke with $KIRO_CLI"
  GOCACHE="$GOCACHE" GOMODCACHE="$GOMODCACHE" KIRO_CLI="$KIRO_CLI" KIRO_HOME="$ACP_RUNTIME_HOME" KIRO_MCP_CONFIG="$ACP_MCP_CONFIG" KIRO_AGENT_ENGINE=v3 go test -count=1 -run '^TestPreflightCheck$' -v ./acp
else
  step "Kiro V2/V3 ACP smoke skipped (set RUN_ACP_SMOKE=1 KIRO_CLI=/path/to/kiro-cli)"
fi

if is_true "$RUN_OMP_SMOKE"; then
  OMP_BIN="${OMP_PATH:-omp}"
  step "OMP ACP smoke with $OMP_BIN"
  GOCACHE="$GOCACHE" GOMODCACHE="$GOMODCACHE" RUN_OMP_SMOKE=1 OMP_PATH="$OMP_BIN" go test -count=1 -run '^TestOmpSmoke$' -v ./acp
else
  step "OMP ACP smoke skipped (set RUN_OMP_SMOKE=1 OMP_PATH=/path/to/omp)"
fi

step "git diff --check"
git diff --check

step "release preflight passed"
