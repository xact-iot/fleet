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

if [[ -z "${NATS_INTERNAL_PASSWORD:-}" ]]; then
  xact_env="${XACT_ENV_FILE:-$repo_dir/../XACT/server/.env}"
  if [[ -f "$xact_env" ]]; then
    while IFS= read -r line || [[ -n "$line" ]]; do
      case "$line" in
        NATS_INTERNAL_PASSWORD=*)
          NATS_INTERNAL_PASSWORD="${line#NATS_INTERNAL_PASSWORD=}"
          NATS_INTERNAL_PASSWORD="${NATS_INTERNAL_PASSWORD%$'\r'}"
          first="${NATS_INTERNAL_PASSWORD:0:1}"
          last="${NATS_INTERNAL_PASSWORD: -1}"
          if [[ ( "$first" == '"' && "$last" == '"' ) || ( "$first" == "'" && "$last" == "'" ) ]]; then
            NATS_INTERNAL_PASSWORD="${NATS_INTERNAL_PASSWORD:1:${#NATS_INTERNAL_PASSWORD}-2}"
          fi
          export NATS_INTERNAL_PASSWORD
          break
          ;;
      esac
    done < "$xact_env"
  fi
fi
if [[ -z "${NATS_INTERNAL_PASSWORD:-}" ]]; then
  echo "Set NATS_INTERNAL_PASSWORD or XACT_ENV_FILE to connect to XACT." >&2
  exit 1
fi

export NATS_URL="${NATS_URL:-nats://127.0.0.1:4222}"
export XACT_TENANT="${XACT_TENANT:-default}"
driver="${1:-public-bus}"
case "$driver" in
  public-bus|fleet-tracking|minibus) ;;
  *) echo "Driver must be public-bus, fleet-tracking, or minibus." >&2; exit 2 ;;
esac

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

cd "$repo_dir"
exec "$go_bin" run "./cmd/$driver"
