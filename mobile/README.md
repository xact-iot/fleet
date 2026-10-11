# Fleet mobile apps

The public bus driver is an Android Flutter app. Common code lives in a local Flutter package so future minibus and delivery apps can use the same transport, GPS, durable storage and map components.

```text
mobile/
  apps/public_bus_driver/     Android shell, driver workflow and trip screens
  packages/fleet_mobile/      HTTPS client, enrollment storage, outbox, GPS and map
```

## Build and run

Use Flutter 3.44 / Dart 3.12 or later and an Android SDK. Verified with Flutter 3.44.6. Android 7 (API 24) is the minimum. iOS scaffolding, permissions and device testing are future work; shared Dart code uses cross-platform APIs.

```sh
cd mobile/apps/public_bus_driver
flutter pub get
flutter run --dart-define=SERVER_URL=https://bus.example.org
flutter build apk --debug
```

The APK is `build/app/outputs/flutter-apk/app-debug.apk`. Install with `adb install -r <apk>`. The server URL can also be entered on the enrollment screen.

For a local Android emulator with the backend on port 8091, run this from the repository root:

```sh
./start-bus-driver.sh
# Select another virtual device or backend:
./start-bus-driver.sh --avd xact_api_36 --server-url http://10.0.2.2:8091
```

The launcher starts or reuses the selected emulator, waits for Android to boot, fetches Flutter dependencies, rebuilds the debug APK, reinstalls it while preserving enrollment and saved trip data, and stops/relaunches the app. It exits after launch; the app and emulator stay running. It prefers `xact_api_36` when installed, otherwise chooses the first available AVD. It uses the cold-start software graphics settings below. Start the backend separately with `./start-public-bus-app.sh`; enrollment is still required in the app. Use `./start-bus-driver.sh --help` for executable overrides, boot timeout and extra `flutter build apk` arguments.

To run manually, first start an emulator. `flutter run` needs a running Android device; it does not launch an emulator automatically. Run from the app directory (the directory containing `pubspec.yaml`):

```sh
cd ~/projects/fleet-tracking/mobile/apps/public_bus_driver
flutter emulators
flutter emulators --launch xact_api_36
# Wait for Android to finish booting, then find its device ID:
flutter devices
flutter run -d emulator-5554 --dart-define=ALLOW_HTTP=true --dart-define=SERVER_URL=http://10.0.2.2:8091
```

`xact_api_36` is the existing emulator on this development machine; replace it with an ID from `flutter emulators` on another machine. Likewise, use the Android device ID shown by `flutter devices` if it differs from `emulator-5554`. Linux and Chrome targets cannot run this Android-only app. The Web/Linux SDK downloads printed by Flutter do not indicate an app error.

If the emulator closes during form entry, try a cold start with software graphics, Vulkan disabled and a smaller RAM allocation:

```sh
~/Android/Sdk/emulator/emulator -avd xact_api_36 -gpu swiftshader -feature -Vulkan -memory 1536 -no-snapshot
```

These settings recovered the local emulator; the original shutdown had no available crash trace, so its cause is unconfirmed. After reproducing a failure, inspect `adb logcat -d -b crash` for an Android crash. An emulator process failure may leave that buffer empty.

For slow emulator drawing or a System UI responsiveness dialog, the local recovery also used `adb shell wm size 720x1280` and `adb shell wm density 280`. Restore the original display with `adb shell wm size reset` and `adb shell wm density reset`.

For a physical Android phone, enable Developer options and USB debugging, connect it over USB, accept its debugging authorization prompt and select its ID from `flutter devices`. `10.0.2.2` is the Android emulator's address for the development host; a physical phone should use your reachable HTTPS server URL instead.

HTTP is permitted only for loopback/localhost or the Android emulator host with `ALLOW_HTTP=true`. Only the debug Android manifest permits cleartext traffic. Release builds require HTTPS. Credentials are never forwarded through redirects.

For signed releases, create `android/key.properties` (ignored by Git) with `storeFile`, `storePassword`, `keyAlias` and `keyPassword` for your operator's keystore. Use `flutter build apk --release` or `flutter build appbundle --release`. Without that file the release output is unsigned; release builds never automatically use the debug key.

## Operator setup

1. Activate a GTFS dataset or configure manual routes and schedules in the public bus application.
2. On the phone, enter **Driver Name** and copy its automatically generated **Device ID**. In the operator widget's **Drivers → Enroll driver phone**, paste that ID and click **Enroll phone**. The widget automatically generates a random enrollment token. The default mobile source is created if needed, including for an already initialized database. See the [operator guide](../docs/public-bus-operations.md).
3. Expose `/api/driver/*` and `/api/telemetry` through the same HTTPS reverse proxy to the public bus HTTP listener. Phones do not need XACT or NATS credentials.
4. Give the driver the server URL and generated enrollment token. Copy/save the token before hiding it or closing the widget; the server cannot retrieve it later. Enrollment identifies the phone; the driver enters a Bus ID before each trip. The same phone can drive different buses on successive trips.

Driver Name is self-declared identification recorded against the authenticated device in the server audit trail, rather than a separate password-based driver account. It remains `driver_id` in storage and the HTTP API for compatibility. Enrollment credentials, driver name and a random UUID for the installation use secure platform storage. The device ID survives app restart and sign-out; clearing Android app data or reinstalling requires a new enrollment. Existing operator-provided IDs can still be entered manually. No phone or SIM identifier permission is needed. Android app backup is disabled.

To enable this operator workflow after upgrading, install the updated widget and add `enroll_reporter` to XACT's installed application manifest, preserving deployment-specific service settings. Restart the public bus application and hard-refresh the dashboard (Ctrl+Shift+R) to reload both the widget and application permissions. XACT reads application operations on browser reconnect; it needs a restart only if service settings change. No database reset or re-enrollment is required; backend schema migration 2 removes legacy enrollment bus bindings and retains tokens and active assignments.

## Driver workflow

Enter driver name and enrollment details once. Enter the bus ID for this trip while parked. The app suggests the route, service date and scheduled departure, keeping every field editable. Review or adjust the form, then tap **Start trip**. Suggestions never start a session or publish a live bus. **Suggest trip again** resets manual route/date choices and refreshes the suggestion. Enrollment does not prefill a bus. The preview shows the selected trip's shape, ordered stops and current GPS position. Departures retain their GTFS service date, destination and extended times such as `25:10:00`. Exact frequency instances are selectable; non-exact frequency services are not. Service dates use the agency timezone.

Suggestions prefer an eligible dispatcher assignment for that bus and enrolled phone. Otherwise they use a departure stop within 1 km of fresh GPS (at most one minute old and at most 100 m accuracy), the bus's latest completed-session route within 24 hours from the same telemetry source, then the scheduled departure nearest the server's current time. Nearby-stop suggestions take precedence over route history. Matching a bus's past route is a hint, not a permanent vehicle binding. Driver-edited route and service date constrain subsequent suggestions; a manually selected departure is preserved when GPS arrives later. Changing the bus refreshes the departure while retaining manual route/date choices. If no candidate is available, the driver can select a route, date and departure manually.

Candidates respect active calendars and exceptions, enabled routes, completion and assignment conflicts, and the existing start window. The search includes preceding service days for GTFS times through `167:59:59`, plus tomorrow for early starts. Overnight suggestions retain the original service date and extended departure time. Schedule-based suggestions are best guesses for driver review; they do not prove the bus is allocated to that trip.

**Start trip** creates or claims a dispatcher assignment for the Bus ID entered for this trip. It records driver name and a session; fresh GPS telemetry activates the live bus. Starts are allowed from two hours before departure until two hours after scheduled finish. A new assignment expires two hours after finish; claimed assignments retain dispatcher expiry. Conflicting vehicle/reporter assignments and duplicate production trip ownership are rejected.

### Follow a live adapter bus (debug demo)

For testing from another country, use a debug build against a backend with `PUBLIC_BUS_ENVIRONMENT=demo` or `test`. The adapter must be supplying vehicle positions through an enabled demo/test input source and its trip must resolve against the active static GTFS dataset. No provider-specific mobile credentials are needed; phone enrollment remains required.

Enable **Follow live bus** on **Prepare trip**, enter the provider bus ID or its unique display number, and select **Live feed source** when multiple sources are available. Exact provider IDs take precedence over labels; ambiguous matches require a source or exact ID. The form fills the live trip's route, agency service date and original scheduled departure, including times after midnight. Every field stays editable. Review the preview and tap **Start trip**; looking up a bus alone starts nothing. Stale data disables starting until you refresh the suggestion after new feed data arrives.

The trip screen shows **Demo · Following [source] bus [ID]** and follows adapter positions on each 10-second status poll. It never substitutes your physical phone/emulator coordinates. Provider observation timestamps are preserved; duplicate polls do not fabricate new observations. **Feed stale**, **Feed unavailable**, and **Bus started another trip** withdraw the live delay while retaining the last map position. A bus handover requires ending and starting a new session rather than silently changing the reviewed trip.

Each follow session uses an isolated instance of the same route/progress/delay calculator. It does not publish synthetic phone telemetry, claim a live vehicle assignment, create duplicate dashboard buses, or complete the adapter's trip when ended. It tests the mobile workflow and common arrival calculation; real GPS permissions and the phone telemetry upload/outbox are exercised in normal mode. Follow sessions and pending start/end requests survive restart; current feed data rebuilds transient progress. Live follow is hidden in release/profile builds and the server rejects it in production environments. A normal phone session must be ended before starting a follow session.

During the trip, a large header shows `1 min late`, `2 min early` or `On time`. The map follows the bus; dragging stops follow and the location button restores it. A small footer identifies route, destination and bus. End trip, GPS retry and connection retry are in the menu. Ending requires confirmation and stops reporting immediately.

Schedule feedback comes from the existing server arrival engine. Stale, unmatched, inaccurate or off-route positions do not display old delay as a current estimate. Connection loss shows `Schedule unavailable`. Server completion stops reporting and shows `Trip complete`; use End trip to close the driver session before another trip.

## Connectivity and recovery

New GPS fixes are queued approximately every ten seconds during a trip. Android reporting uses the [geolocator foreground-service configuration](https://pub.dev/documentation/geolocator/latest/geolocator/ForegroundNotificationConfig-class.html) with an ongoing notification and wake lock; preview GPS does not use that service. Battery restrictions, process termination and permission changes require physical-device field testing. OS force-stop cannot keep reporting. Reopening resumes a saved session while eligible.

Trip data, pending start/end requests and telemetry are saved together atomically in app-private storage. Start request identity is saved before sending; lost responses retry the same request. Bootstrap can recover an existing server session. Enrollment cannot change while a trip, pending start or queued reports remain.

Offline reports retain original timestamps, assignment and batch identity and retry in order. The queue holds up to 8,640 reports (about 24 hours). The existing server 24-hour retry window still applies. Expired or permanently rejected reports are discarded and counted visibly; authentication failures retain reports. Assignment expiry can cause buffered positions to be rejected, and old positions cannot reopen completed trips.

End trip is saved immediately on the phone. Queued reports are drained before retrying the end request until acknowledgement. During disconnection, the phone shows confirmation pending and the server follows normal stale/inactivity rules. Another trip cannot start until ending is acknowledged.

Route geometry remains available offline; uncached background map tiles need connectivity. flutter_map uses its on-demand HTTP tile cache. Default tiles use OpenStreetMap with attribution and an app User-Agent. The [OSM tile policy](https://operations.osmfoundation.org/policies/tiles/) requires interactive viewing/caching and prohibits bulk offline-area downloads. For operator deployments, configure an appropriate tile service with `--dart-define=MAP_TILE_URL=https://tiles.example.org/{z}/{x}/{y}.png`. Custom providers must permit use with the displayed attribution; set `--dart-define=MAP_ATTRIBUTION="© OpenStreetMap contributors · Your provider"` when additional attribution is required.

## Driver HTTP API

All endpoints require `Authorization: Bearer <enrolled token>` and `X-Device-ID: <reporter ID>`. Responses use `Cache-Control: no-store`. Telemetry remains the existing version 1 observation contract.

| Endpoint | Purpose |
| --- | --- |
| `GET /api/driver/bootstrap` | Enrolled source, agency timezone/date, enabled routes and current session (including its chosen bus) |
| `GET /api/driver/live-bus?vehicle_id=...&source_id=...` | Debug-demo bus lookup by canonical ID or unique label; returns live trip choice, follow reference, original position/timestamp and freshness |
| `GET /api/driver/suggestion?vehicle_id=...` | Read-only trip suggestion and its reason; optional `route_id`, `date`, and GPS `lat`, `lon`, `accuracy`, `observed_at` constraints/hints |
| `GET /api/driver/departures?route_id=...&date=YYYY-MM-DD&offset=0` | Up to 100 selectable trip instances per page, GTFS times and epoch timestamps |
| `GET /api/driver/trip?dataset_id=...&trip_id=...&date=...&start_time=...` | Selected trip shape and ordered stops; stop polyline fallback without a shape |
| `POST /api/driver/start` | `{request_id, driver_id, vehicle_id, dataset_id, trip, follow?}`; creates/claims a normal assignment, or saves an isolated demo session when `follow={source_id,vehicle_id,trip}` is provided |
| `GET /api/driver/session/{id}` | Own session state, signed `delay_seconds` or null, confidence and observation time; follow sessions include the adapter position and source freshness |
| `POST /api/driver/session/{id}/end` | Idempotent close; normal trips expire assignments and complete/retire the trip, while follow sessions close only their demo session |

Start/end are audited configuration mutations and increment revision; an open dispatcher widget may need refreshing before its next edit. Sessions use `config_value` kind `driver_session`. Assignments and completion watermarks retain their existing kinds. No migration or extra NATS permissions are needed. Only the owning enrolled device can read/end its session.

## Verify

```sh
go test -race ./...
node plugins/widgets/public-bus-config/enrollment.test.cjs
cd mobile/packages/fleet_mobile
flutter pub get
flutter analyze
flutter test
cd ../../apps/public_bus_driver
flutter pub get
flutter analyze
flutter test
flutter build apk --debug
```

Backend tests cover authentication, assignment conflicts/concurrent claims, branch geometry, GTFS times beyond midnight, signed/stale feedback, start/end retries and completion persistence. Flutter tests cover immutable offline batches, authentication failures, expiry/rejection, atomic storage recovery, pending actions and compact trip-menu layout.
