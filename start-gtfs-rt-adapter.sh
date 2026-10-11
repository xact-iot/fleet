#!/usr/bin/env bash
set -euo pipefail
repo_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
if [[ -f "$repo_dir/.env" ]]; then set -a; source "$repo_dir/.env"; set +a; fi
# Keep producer identity separate from any other adapter using the shared .env.
export BUS_INPUT_SOURCE_ID="${GTFS_RT_SOURCE_ID:-${BUS_INPUT_SOURCE_ID:-}}"
export BUS_INPUT_KEY="${GTFS_RT_INPUT_KEY:-${BUS_INPUT_KEY:-}}"
# The shared .env also configures the public bus app. Prefer adapter-specific
# credentials so this process publishes with its own scoped service account.
if [[ -n "${GTFS_RT_NATS_CREDS_FILE:-}" ]]; then
  export NATS_USER="${GTFS_RT_NATS_USER:?Set GTFS_RT_NATS_USER}"
  export NATS_CREDS_FILE="$GTFS_RT_NATS_CREDS_FILE"
elif [[ -n "${GTFS_RT_NATS_PASSWORD:-}" ]]; then
  export NATS_USER="${GTFS_RT_NATS_USER:?Set GTFS_RT_NATS_USER}"
  export NATS_PASSWORD="$GTFS_RT_NATS_PASSWORD"
  unset NATS_CREDS_FILE
fi
if [[ -z "${BUS_INPUT_SOURCE_ID:-}" || -z "${BUS_INPUT_KEY:-}" || -z "${NATS_USER:-}" || ( -z "${NATS_PASSWORD:-}" && -z "${NATS_CREDS_FILE:-}" ) ]]; then
  echo "Set GTFS_RT_SOURCE_ID, GTFS_RT_INPUT_KEY and scoped NATS credentials; see docs/public-bus-operations.md" >&2
  exit 1
fi
go_bin="${GO_BIN:-$(command -v go || true)}"
if [[ -z "$go_bin" && -x /usr/local/go/bin/go ]]; then go_bin=/usr/local/go/bin/go; fi
if [[ -z "$go_bin" ]]; then echo "Go is required (or set GO_BIN)." >&2; exit 1; fi
cd "$repo_dir"
exec "$go_bin" run ./cmd/gtfs-rt-adapter "$@"
