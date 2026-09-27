#!/usr/bin/env bash
set -euo pipefail

repo_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
config_file="$repo_dir/.env"

if [[ -f "$config_file" ]]; then
  set -a
  # shellcheck source=/dev/null
  source "$config_file"
  set +a
fi

if [[ -z "${FLEET_INGEST_TOKEN:-}" ]]; then
  if [[ -f "$config_file" ]]; then
    echo "Set FLEET_INGEST_TOKEN in $config_file or the environment." >&2
    exit 1
  fi
  command -v openssl >/dev/null || { echo "openssl is required to generate an ingest token." >&2; exit 1; }
  new_token="$(openssl rand -hex 32)"
  if (umask 077; set -C; printf 'FLEET_INGEST_TOKEN=%s\n' "$new_token" > "$config_file") 2>/dev/null; then
    FLEET_INGEST_TOKEN="$new_token"
    export FLEET_INGEST_TOKEN
    echo "Created $config_file with a new ingest token." >&2
  else
    set -a
    # shellcheck source=/dev/null
    source "$config_file"
    set +a
    if [[ -z "${FLEET_INGEST_TOKEN:-}" ]]; then
      echo "Set FLEET_INGEST_TOKEN in $config_file or the environment." >&2
      exit 1
    fi
  fi
fi

go_bin="${GO_BIN:-}"
if [[ -z "$go_bin" ]]; then
  if command -v go >/dev/null; then go_bin="$(command -v go)"
  elif [[ -x /usr/local/go/bin/go ]]; then go_bin=/usr/local/go/bin/go
  else echo "Go is required (or set GO_BIN)." >&2; exit 1
  fi
fi
if ! command -v "$go_bin" >/dev/null; then
  echo "Go executable not found: $go_bin" >&2
  exit 1
fi

simulator_url="${SIMULATOR_URL:-http://127.0.0.1:8091}"
simulator_kind="${SIMULATOR_KIND:-public_bus}"
simulator_count="${SIMULATOR_COUNT:-20}"

cd "$repo_dir"
exec "$go_bin" run ./cmd/simulator \
  -url "$simulator_url" -kind "$simulator_kind" -count "$simulator_count" "$@"
