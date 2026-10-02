#!/usr/bin/env bash
set -euo pipefail
repo_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
if [[ -f "$repo_dir/.env" ]]; then set -a; source "$repo_dir/.env"; set +a; fi
# The shared .env also configures the public bus app. Prefer adapter-specific
# credentials so this process publishes with its own scoped service account.
if [[ -n "${TRANSLINK_NATS_CREDS_FILE:-}" ]]; then
  export NATS_USER="${TRANSLINK_NATS_USER:-app:translink}"
  export NATS_CREDS_FILE="$TRANSLINK_NATS_CREDS_FILE"
elif [[ -n "${TRANSLINK_NATS_PASSWORD:-}" ]]; then
  export NATS_USER="${TRANSLINK_NATS_USER:-app:translink}"
  export NATS_PASSWORD="$TRANSLINK_NATS_PASSWORD"
  unset NATS_CREDS_FILE
fi
if [[ -z "${TRANSLINK_API_KEY:-}" || -z "${NATS_USER:-}" || ( -z "${NATS_PASSWORD:-}" && -z "${NATS_CREDS_FILE:-}" ) ]]; then
  echo "Set TRANSLINK_API_KEY and scoped NATS credentials; see docs/public-bus-operations.md" >&2
  exit 1
fi
go_bin="${GO_BIN:-$(command -v go || true)}"
if [[ -z "$go_bin" && -x /usr/local/go/bin/go ]]; then go_bin=/usr/local/go/bin/go; fi
if [[ -z "$go_bin" ]]; then echo "Go is required (or set GO_BIN)." >&2; exit 1; fi
cd "$repo_dir"
exec "$go_bin" run ./cmd/translink-adapter "$@"
