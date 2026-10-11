#!/usr/bin/env bash
set -euo pipefail
repo_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
if [[ -f "$repo_dir/.env" ]]; then set -a; source "$repo_dir/.env"; set +a; fi
export BUS_INPUT_SOURCE_ID="${BUS_SIMULATOR_SOURCE_ID:-${BUS_INPUT_SOURCE_ID:-}}"
export BUS_INPUT_KEY="${BUS_SIMULATOR_INPUT_KEY:-${BUS_INPUT_KEY:-}}"
if [[ -n "${BUS_SIMULATOR_NATS_CREDS_FILE:-}" ]]; then
  export NATS_USER="${BUS_SIMULATOR_NATS_USER:?Set BUS_SIMULATOR_NATS_USER}"
  export NATS_CREDS_FILE="$BUS_SIMULATOR_NATS_CREDS_FILE"
elif [[ -n "${BUS_SIMULATOR_NATS_PASSWORD:-}" ]]; then
  export NATS_USER="${BUS_SIMULATOR_NATS_USER:?Set BUS_SIMULATOR_NATS_USER}"
  export NATS_PASSWORD="$BUS_SIMULATOR_NATS_PASSWORD"
  unset NATS_CREDS_FILE
fi
if [[ -z "${BUS_INPUT_SOURCE_ID:-}" || -z "${BUS_INPUT_KEY:-}" || -z "${NATS_USER:-}" || ( -z "${NATS_PASSWORD:-}" && -z "${NATS_CREDS_FILE:-}" ) ]]; then
  echo "Set BUS_SIMULATOR_SOURCE_ID, BUS_SIMULATOR_INPUT_KEY and scoped NATS credentials." >&2
  exit 1
fi
go_bin="${GO_BIN:-$(command -v go || true)}"
if [[ -z "$go_bin" && -x /usr/local/go/bin/go ]]; then go_bin=/usr/local/go/bin/go; fi
if [[ -z "$go_bin" ]]; then echo "Go is required (or set GO_BIN)." >&2; exit 1; fi
cd "$repo_dir"
if [[ $# -eq 0 ]]; then echo "Usage: $0 -gtfs /path/to/schedule.zip [options]" >&2; exit 1; fi
has_gtfs=false
for arg in "$@"; do
  if [[ "$arg" == -gtfs || "$arg" == -gtfs=* || "$arg" == --gtfs || "$arg" == --gtfs=* ]]; then has_gtfs=true; fi
done
if [[ "$has_gtfs" != true ]]; then echo "A -gtfs archive is required." >&2; exit 1; fi
exec "$go_bin" run ./cmd/simulator "$@"
