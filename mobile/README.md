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

For a local Android emulator with the backend on port 8091:

```sh
flutter run --dart-define=ALLOW_HTTP=true --dart-define=SERVER_URL=http://10.0.2.2:8091
```

HTTP is permitted only for loopback/localhost or the Android emulator host with `ALLOW_HTTP=true`. Only the debug Android manifest permits cleartext traffic. Release builds require HTTPS. Credentials are never forwarded through redirects.

For signed releases, create `android/key.properties` (ignored by Git) with `storeFile`, `storePassword`, `keyAlias` and `keyPassword` for your operator's keystore. Use `flutter build apk --release` or `flutter build appbundle --release`. Without that file the release output is unsigned; release builds never automatically use the debug key.

## Operator setup

1. Activate a GTFS dataset or configure manual routes and schedules in the public bus application.
2. Enroll an enabled reporter with a unique device ID, hashed token, vehicle ID and enabled `mobile` source. See the [operator guide](../docs/public-bus-operations.md).
3. Expose `/api/driver/*` and `/api/telemetry` through the same HTTPS reverse proxy to the public bus HTTP listener. Phones do not need XACT or NATS credentials.
4. Give drivers the server URL, device ID, original enrollment token and their operator driver ID. Each device is restricted to its enrolled bus; changing buses requires dispatcher re-enrollment.

Driver ID is self-declared identification recorded against the authenticated device in the server audit trail, rather than a separate password-based driver account. Enrollment credentials and driver ID use secure platform storage. Android app backup is disabled.

## Driver workflow

Enter driver ID and enrollment details once. Choose bus ID, route, service date and a scheduled departure while parked. The preview shows the selected trip's shape, ordered stops and current GPS position. Departures retain their GTFS service date, destination and extended times such as `25:10:00`. Exact frequency instances are selectable; non-exact frequency services are not. Service dates use the agency timezone.

**Start trip** creates or claims a dispatcher assignment for the enrolled bus. It records driver ID and a session; fresh GPS telemetry activates the live bus. Starts are allowed from two hours before departure until two hours after scheduled finish. A new assignment expires two hours after finish; claimed assignments retain dispatcher expiry. Conflicting vehicle/reporter assignments and duplicate production trip ownership are rejected.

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
| `GET /api/driver/bootstrap` | Enrolled bus/source, agency timezone/date, enabled routes and current session |
| `GET /api/driver/departures?route_id=...&date=YYYY-MM-DD&offset=0` | Up to 100 selectable trip instances per page, GTFS times and epoch timestamps |
| `GET /api/driver/trip?dataset_id=...&trip_id=...&date=...&start_time=...` | Selected trip shape and ordered stops; stop polyline fallback without a shape |
| `POST /api/driver/start` | `{request_id, driver_id, vehicle_id, dataset_id, trip}`; creates/claims assignment and saves session |
| `GET /api/driver/session/{id}` | Own session state, signed `delay_seconds` or null, confidence and observation time |
| `POST /api/driver/session/{id}/end` | Idempotent close, assignment expiry, durable trip completion and RTDB retirement |

Start/end are audited configuration mutations and increment revision; an open dispatcher widget may need refreshing before its next edit. Sessions use `config_value` kind `driver_session`. Assignments and completion watermarks retain their existing kinds. No migration or extra NATS permissions are needed. Only the owning enrolled device can read/end its session.

## Verify

```sh
go test -race ./...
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
