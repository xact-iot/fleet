#!/usr/bin/env bash
set -euo pipefail

repo_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
avd="${ANDROID_AVD:-}"
server_url="${SERVER_URL:-http://10.0.2.2:8091}"
boot_timeout="${EMULATOR_BOOT_TIMEOUT:-180}"

usage() {
  cat <<'EOF'
Usage: ./start-bus-driver.sh [--avd NAME] [--server-url URL] [-- FLUTTER_BUILD_ARGS...]

Start (or reuse) an Android emulator, rebuild the debug APK, and relaunch the app.
The backend must be started separately; the default URL is http://10.0.2.2:8091.
Prefers xact_api_36 when installed, otherwise uses the first available AVD.

Environment: ANDROID_AVD, SERVER_URL, ANDROID_HOME/ANDROID_SDK_ROOT,
             FLUTTER_BIN, ADB_BIN, EMULATOR_BIN, EMULATOR_BOOT_TIMEOUT (seconds).
Extra arguments after -- are passed to flutter build apk (e.g. -- --verbose).
Reinstallation keeps enrollment and saved trip data. The launcher exits after
opening the app; the app and emulator stay running.
EOF
}

fail() { echo "$*" >&2; exit 1; }

while (($#)); do
  case "$1" in
    --avd|--server-url)
      (($# >= 2)) && [[ -n "$2" ]] || fail "Missing value for $1."
      if [[ "$1" == --avd ]]; then avd="$2"; else server_url="$2"; fi
      shift 2
      ;;
    --help|-h) usage; exit 0 ;;
    --) shift; break ;;
    *) fail "Unknown option: $1. Use --help for usage." ;;
  esac
done
[[ "$boot_timeout" =~ ^[1-9][0-9]*$ ]] || fail "EMULATOR_BOOT_TIMEOUT must be a positive integer."

sdk_dir="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Android/Sdk}}"
flutter_bin="${FLUTTER_BIN:-$(command -v flutter || true)}"
if [[ -z "$flutter_bin" ]]; then
  for candidate in "$HOME/flutter/flutter/bin/flutter" "$HOME/flutter/bin/flutter"; do
    if [[ -x "$candidate" ]]; then flutter_bin="$candidate"; break; fi
  done
fi
adb_bin="${ADB_BIN:-$sdk_dir/platform-tools/adb}"
emulator_bin="${EMULATOR_BIN:-$sdk_dir/emulator/emulator}"
if [[ -z "${ADB_BIN:-}" && ! -x "$adb_bin" ]]; then adb_bin="$(command -v adb || true)"; fi
if [[ -z "${EMULATOR_BIN:-}" && ! -x "$emulator_bin" ]]; then emulator_bin="$(command -v emulator || true)"; fi
command -v "$flutter_bin" >/dev/null || fail "Flutter is required. Add it to PATH or set FLUTTER_BIN."
command -v "$adb_bin" >/dev/null || fail "adb is required. Set ANDROID_HOME or ADB_BIN."
command -v "$emulator_bin" >/dev/null || fail "Android emulator is required. Set ANDROID_HOME or EMULATOR_BIN."

avds=()
while IFS= read -r name; do
  name="${name//$'\r'/}"
  [[ -z "$name" ]] || avds+=("$name")
done < <("$emulator_bin" -list-avds)
((${#avds[@]})) || fail "No Android virtual devices found. Create one in Android Studio's Device Manager."
if [[ -z "$avd" ]]; then
  avd="${avds[0]}"
  for name in "${avds[@]}"; do
    if [[ "$name" == xact_api_36 ]]; then avd="$name"; break; fi
  done
fi
found=false
for name in "${avds[@]}"; do
  if [[ "$name" == "$avd" ]]; then found=true; break; fi
done
"$found" || fail "Android virtual device '$avd' not found. List devices with: $emulator_bin -list-avds"
"$adb_bin" start-server

# Match the AVD name instead of assuming its device ID is emulator-5554.
find_device() {
  local devices serial state rest running_avd
  devices="$("$adb_bin" devices)" || return 1
  while read -r serial state rest; do
    [[ "$serial" == emulator-* && "$state" == device ]] || continue
    running_avd="$("$adb_bin" -s "$serial" emu avd name 2>/dev/null | head -n 1 | tr -d '\r')" || continue
    if [[ "$running_avd" == "$avd" ]]; then printf '%s\n' "$serial"; return 0; fi
  done <<< "$devices"
  return 1
}

device="$(find_device || true)"
emulator_pid=""
emulator_log=""
if [[ -z "$device" ]]; then
  emulator_log="$(mktemp "${TMPDIR:-/tmp}/bus-driver-emulator.XXXXXX.log")"
  echo "Starting $avd; emulator log: $emulator_log"
  # Cold boot and software graphics follow the recovery settings in mobile/README.md.
  nohup "$emulator_bin" -avd "$avd" -gpu swiftshader -feature -Vulkan \
    -memory 1536 -no-snapshot >"$emulator_log" 2>&1 </dev/null &
  emulator_pid=$!
else
  echo "Using $avd ($device)."
fi

echo "Waiting for Android to finish booting (up to ${boot_timeout}s)..."
deadline=$((SECONDS + boot_timeout))
while ((SECONDS < deadline)); do
  if [[ -n "$emulator_pid" ]] && ! kill -0 "$emulator_pid" 2>/dev/null; then
    fail "Emulator exited before boot completed. See $emulator_log."
  fi
  if [[ -z "$device" ]]; then device="$(find_device || true)"; fi
  if [[ -n "$device" ]]; then
    booted="$("$adb_bin" -s "$device" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r' || true)"
    if [[ "$booted" == 1 ]]; then break; fi
    device=""
  fi
  sleep 2
done
[[ -n "$device" ]] || fail "Android did not boot within ${boot_timeout}s.${emulator_log:+ See $emulator_log.}"

cd "$repo_dir/mobile/apps/public_bus_driver"
apk="$PWD/build/app/outputs/flutter-apk/app-debug.apk"
app_id="com.fleettracking.public_bus_driver"

echo "Fetching bus driver dependencies..."
"$flutter_bin" pub get
echo "Rebuilding the bus driver with server $server_url..."
# Remove only this generated APK so a build with incompatible output options
# cannot silently reinstall an older binary.
rm -f -- "$apk"
"$flutter_bin" build apk --debug \
  --dart-define=ALLOW_HTTP=true --dart-define="SERVER_URL=$server_url" "$@"
[[ -f "$apk" ]] || fail "Build did not produce $apk. Use debug APK build options without flavors or split-per-ABI output."

echo "Installing the rebuilt bus driver on $device (keeping saved data)..."
"$adb_bin" -s "$device" install -r -t "$apk"
echo "Relaunching the bus driver..."
"$adb_bin" -s "$device" shell am start -W -S -n "$app_id/.MainActivity"
echo "Bus driver relaunched on $device. The app and emulator stay running."
