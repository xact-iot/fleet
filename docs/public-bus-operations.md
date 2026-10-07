# Public bus application: development and deployment

This application sits on top of XACT. The existing public-bus driver and generic fleet simulator remain separate legacy demos. The new processes are `cmd/public-bus` (configuration, ingest, ETAs and XACT devices), `cmd/translink-adapter` (independent live demo input) and `cmd/simulator -gtfs <file>` (independent repeatable demo input). Production uses enrolled phone reporters through the same input contract. `PUBLIC_BUS_ENVIRONMENT=production` rejects TransLink, simulator and replay sources; use `demo` or `test` to run them.

## Database and schedules

Set `PUBLIC_BUS_DATABASE_URL=sqlite:./data/public-bus.db`, or point it to a dedicated PostgreSQL database with a `postgres://` DSN. Do not point it at XACT's own database. The [implemented schema](public-bus-database-implemented.md) lists every table. The application fetches HTTPS GTFS archives itself. For a ZIP on the user’s computer, the widget uploads up to 25 MB through XACT, which stages it in `PUBLIC_BUS_IMPORT_DIR`; the app then imports it into its own database. Set `PUBLIC_BUS_IMPORT_DIR` in the XACT server environment to the same absolute directory used by the app. The installed local XACT configuration uses `/home/james/projects/fleet-tracking/data/imports`. An operator can also stage a local ZIP there, or run:

```sh
PUBLIC_BUS_DATABASE_URL=sqlite:./data/public-bus.db go run ./cmd/public-bus -import ./google_transit.zip
```

The import is staged. An authorized user reviews Stops, Routes and Schedule in the XACT widget and activates a dataset. A failed or expired dataset cannot be activated. Rollback restores the previous dataset pointer. The current [TransLink static feed](https://www.translink.ca/about-us/doing-business-with-translink/app-developer-resources/gtfs/gtfs-data) is useful for testing; schedule files change weekly. The parser selects bus route type 3 by default and retains only dependencies for selected trips. It rejects unsupported headway-only service rather than inventing trip instances.

On startup, the application loads saved routes, stops, schedules and configuration. Live bus state starts empty and waits for new telemetry; previously received positions, trip updates and alerts are not replayed. Until fresh telemetry arrives, stop arrivals use the saved schedule. Telemetry remains stored for deduplication and historical analysis.

## Generic XACT integration

The generic XACT patch at `integration/xact-generic.patch` was applied to the sibling XACT checkout. It adds administrator-installed application manifests, role/permission/session lookup, browser NATS subjects limited to registered application operations, scoped service credentials and a UI request helper. It contains no bus-specific behavior. The patch is against the current sibling XACT working tree and preserves unrelated existing edits. Build and test XACT after applying it.

The widget and manifest were installed into XACT's default `PLUGIN_DIR/widgets/` and `PLUGIN_DIR/applications/` as `public-bus-config.js` and `public_bus.json`. For a different deployment, install `plugins/widgets/public-bus-config/public-bus-config.js` as `PLUGIN_DIR/widgets/public-bus-config.js` and `plugins/widgets/public-bus-config/application.json` as `PLUGIN_DIR/applications/public_bus.json`. The manifest grants the generic resource `public-bus-config` with `read` and `manage`; an XACT administrator must grant the relevant roles those permissions. The bus application rechecks the live XACT session and permission on every config request. Configuration requests flow `configuration widget → NATS → bus application`. Local ZIP bytes go through XACT’s authenticated upload endpoint into the shared import directory; import parsing and feed downloads are done by the bus application. The browser receives no TransLink API key.

After changing service subjects in the source manifest, update the installed `PLUGIN_DIR/applications/public_bus.json` and restart **XACT**. XACT loads service permissions at startup; restarting only the public bus app does not reload them. The public bus app reconnects and retries publishing after XACT returns, so another GTFS import is unnecessary. A publish permission violation for `PUBLIC_BUS.PUBLIC_BUS_ROUTE.<name>` or `PUBLIC_BUS.PUBLIC_BUS_STOP.<name>` means the corresponding nested subject is missing from the running broker's permissions. NATS `*` matches one segment, so the vehicle permission `PUBLIC_BUS.BUSES.*` does not cover those nested paths.

A publish violation for `_INBOX.app_translink...` concerns a feed acknowledgment,
not an RTDB coordinate subject. XACT dynamically permits one response to each
received request for 30 seconds. Delayed or queued replies can outlive that grant.
Do not add broad inbox publish permissions. The adapter uses a 25-second request
budget and sends its deadline with the batch; public-bus discards expired queued
requests and logs slow acknowledgments. Position history commits in the input
journal transaction, and full stop-board rendering runs outside the input lock.
Bus positions publish before static devices, and bulk route/stop synchronization
checks for fresh bus positions between submissions at a ten-second target interval.
A slow individual submission can extend that interval. Lifecycle decisions are
persisted before interleaved bus deletions, and publication remains serialized.
After updating these implementations, rebuild/restart **public-bus and the
Translink adapter**; the existing XACT permission manifest remains sufficient.

Configure explicit XACT service accounts by adding a `services` array to the installed manifest, replacing `default` below with the actual tenant/scope. Set each password environment variable on the XACT server, and use the same value as `NATS_PASSWORD` with the matching `NATS_USER` in each client process. The XACT service registry loads at startup; restart XACT after changing the manifest or secrets.

```json
"services": [
  {"username":"app:public_bus","password_env":"PUBLIC_BUS_NATS_PASSWORD",
   "publish":["xact.internal.ingest_request.default.PUBLIC_BUS.PUBLIC_BUS_STOP.*","xact.internal.ingest_request.default.PUBLIC_BUS.PUBLIC_BUS_ROUTE.*","xact.internal.ingest_request.default.PUBLIC_BUS.BUSES.*","xact.app.v1.default.public_bus.default.ingest.phone"],
   "subscribe":["xact.app.v1.default.public_bus.default.request.*","xact.app.v1.default.public_bus.default.ingest.*","_INBOX.app_public_bus.>"]},
  {"username":"app:translink","password_env":"TRANSLINK_NATS_PASSWORD",
   "publish":["xact.app.v1.default.public_bus.default.ingest.translink"],
   "subscribe":["_INBOX.app_translink.>"]},
  {"username":"app:bus_simulator","password_env":"BUS_SIMULATOR_NATS_PASSWORD",
   "publish":["xact.app.v1.default.public_bus.default.ingest.simulator"],
   "subscribe":["_INBOX.app_bus_simulator.>"]}
]
```

Use `./start-public-bus-app.sh` for the application and `./start-translink-adapter.sh` for the demo adapter after setting credentials. The application needs `XACT_TENANT`, `XACT_SCOPE`, `XACT_ZONE` when used, `NATS_URL`, `NATS_USER=app:public_bus`, `NATS_PASSWORD`, and `XACT_API_URL` pointing to the XACT `/xact` base URL. Bind `FLEET_LISTEN_ADDR` behind HTTPS for phone use. For the demo adapter set `TRANSLINK_API_KEY`, `BUS_INPUT_SOURCE_ID=translink`, `NATS_USER=app:translink` and its password, then run `go run ./cmd/translink-adapter`. `-once -inspect` fetches and decodes one snapshot of each realtime feed without publishing. Set `BUS_INPUT_SOURCE_ID=simulator`, `NATS_USER=app:bus_simulator` and its password for the simulator. The simulator mode is `go run ./cmd/simulator -gtfs ./google_transit.zip`.

A restricted `PUBLIC_BUS_BOOTSTRAP` JSON file supplies initial `sources`, enrolled `reporters`, `assignments` and HTTPS `feeds`. Sources are objects with `id`, `kind` (`mobile`, `translink`, `simulator` or `replay`), `purpose`, `enabled` and `max_age_seconds`. Example demo source: `{"id":"translink","kind":"translink","purpose":"demo","enabled":true,"max_age_seconds":90}`. Example static feed: `{"id":"translink","name":"TransLink static GTFS","url":"https://gtfs-static.translink.ca/gtfs/google_transit.zip"}`. Feed URLs must be configured by the operator and use HTTPS. The bootstrap is applied only when the database has no configuration revision; later changes use the widget. Restrict file permissions because reporter token hashes are stored there.

## Phone reporters and map

Enroll each phone with a distinct random token (store its SHA-256 hex digest in a bootstrap `reporter` entry), source ID, reporter ID and vehicle ID. Assign the reporter to a trip and service date in the widget for a bounded time window. Reports include that assignment ID; the server replaces any producer-supplied source/trip with the enrollment and assignment. The [reference reporter](../examples/phone-reporter.py) shows the JSON and headers. A deployed phone app should persist batch/event IDs across retries, queue briefly while offline, enforce TLS and stop sending after its assignment ends. The application rejects observations older than 24 hours and only treats fresh positions as live.

Add XACT Area Map icon layers for `PUBLIC_BUS.PUBLIC_BUS_STOP.*` and `PUBLIC_BUS.BUSES.*`, plus a **route** layer for `PUBLIC_BUS.PUBLIC_BUS_ROUTE.*` (prefix patterns with `<zone>.` when set). Activate a GTFS dataset to build these devices from its stored routes, shapes, trips, stops and agencies. Routes publish a flat `route.coordinates` array of lat/lon pairs, `route.name`, `route.color`, `route.width` and `route.zoom`; the route layer uses these default tag paths. Names include the GTFS agency name, and stop `meta.agency_name` lists every agency serving a shared stop. Routes and stops live below the `PUBLIC_BUS` container. Device names use the GTFS stop street/intersection name (or stop code), and route number plus long name/destinations (or the most common trip endpoints). Names contain only ASCII letters, digits and underscores and are limited to 64 characters; a stable 12-digit hexadecimal suffix derived from the GTFS ID distinguishes duplicate names. GTFS IDs remain in the metadata. Display overrides do not rename devices; changing the source GTFS name creates a new readable identity and retires the previous device. Legacy top-level routes and stops are excluded from all publishing, including retirement updates, so ingest cannot recreate removed top-level containers. Existing top-level nodes remain until removed in XACT. Update existing map layers and NATS service permissions to the nested paths and remove legacy top-level publish permissions. Each route uses its most common trip shape, or the stop path when that feed has no shape. The default route width is 4 pixels at zoom 10, and the map increases it by 25% of that base width per zoom level. The GTFS `route_color` is used when it is a valid six-digit color; otherwise the line is blue. Startup publishes the active dataset, and widget activation or override edits trigger a refresh. Stops use GTFS coordinates. Each active route at a stop gets a stable `routeN` group with its name and `arrival1_*` through `arrival3_*` tags. The `arrivalN_at` timestamps are exact; the published `arrivalN_minutes` values are refreshed every five minutes with a stable per-stop offset that spreads updates over time. They refresh immediately when the arrival itself changes. The stop card shows local clock times and `status.eta_precision_minutes` records the countdown precision. The app sends only changed tags to XACT, and refreshes scheduled values once per minute. Dense icon layers on the Area Map cluster nearby stops and draw individual markers as the user zooms in. `display.arrivals_html` contains only escaped timestamped arrival lines, with destination and source text, up to three arrivals per active route. It omits stop and route headings, service alerts, attribution paragraphs and empty-route messages, and is empty when there are no arrivals; `status.stale` signals schedule-only fallback. In the Area Map layer editor, select the generic **HTML Widget** for the zoomed marker, set its HTML to `${tag('display.arrivals_html')}`, and set the desired zoom threshold. XACT binds that widget to the selected stop device and sanitizes the rendered HTML. Zoomed-out icons retain the standard hover label. Buses live below `PUBLIC_BUS.BUSES` and use the existing XACT map location tags. Legacy direct vehicle paths under `PUBLIC_BUS` are excluded from all publishing and retirement updates. TransLink requires its attribution legend in any public display using its route or arrival data; the configuration widget includes it when the TransLink feed is configured. Public maps using the compact stop hover must show the legend elsewhere in their UI.

## ETA method

The application first resolves GTFS service calendars, exceptions, after-midnight times, exact frequencies and active route/stop settings. It starts with the next three scheduled trips within two hours. A phone position is matched to the trip's shape (or stop polyline), with accuracy, progress and plausibility checks; observed deviation from interpolated schedule progress shifts the upcoming stop times. Fresh provider trip updates can cancel or skip trips. In demo mode, provider arrival predictions can be enabled with `PUBLIC_BUS_PROVIDER_PREDICTIONS=true`; production uses phone data and schedule fallback. Positions expire after their source freshness limit (90 seconds by default); the board then returns to scheduled times. Historical time-of-day/day-of-week segment models require field observations and validation and are a later phase.

The current schema stores observations and source provenance for that validation. It does not pretend a speed-only straight-line estimate is reliable in traffic. A full current TransLink static feed imported in testing (233 bus routes, 8,588 stops and 57,273 trips), and the adapter decoded current position, trip-update and alert feeds. See [input contract](public-bus-input-contract.md) for batch/snapshot semantics.

The TransLink launcher accepts `TRANSLINK_NATS_PASSWORD` (matching XACT's server setting), with `TRANSLINK_NATS_USER` defaulting to `app:translink`. These override shared `NATS_USER`/`NATS_PASSWORD` for the adapter only. Alternatively set `TRANSLINK_NATS_CREDS_FILE`. Install the `app:translink` service above and restart XACT when adding this account.

The bus map layer should enable icon rotation and use the relative tag `meta.orientation`, so each marker uses its own heading. The app prefers a supplied bearing; otherwise it derives one from successive positions, retains it during stationary GPS jitter, and uses the trip geometry for an initial estimate when near the trip path. `meta.orientation_known` indicates whether a heading is available; orientation defaults to zero until one can be determined.


## Active bus lifecycle

Use the Data Sources tab to select an enrolled driver phone, route, service date and concrete scheduled departure. The server derives vehicle and route identity from enrollment and the selected trip, validates exact-frequency start times and prevents overlapping production ownership of a trip. Reporting window defaults cover an hour before departure through two hours after the scheduled finish. End assignment removes its live eligibility; it does not claim that the physical trip completed.

Fresh observations create a bus device under `PUBLIC_BUS.BUSES` named exactly by its `vehicle_id` (for example `PUBLIC_BUS.BUSES.81207`). The public-facing GTFS `vehicle.label` is available as the string tag `meta.vehicle_label`; `meta.vehicle_id` retains the internal reference. The label is empty when the provider does not supply it. A trip session remains separate in `meta.session`; the device name stays stable across trips and restarts. Vehicle IDs must be valid XACT device tokens, at most 64 characters. The source's `max_age_seconds` controls ETA freshness (normally 90 seconds). A stale bus remains visible during the grace period, but its delay no longer changes stop estimates. After one hour without a newer usable observation, the application deletes that RTDB bus node and its tags. Enrollment and observation history remain in the application database. A current observation can reactivate an uncompleted assignment with a new session; a completed instance stays closed. Retirement is scoped to the trip session, so delayed old updates or deletes cannot affect a later trip at the same vehicle path. The first publish of a new session sends a full snapshot. On restart, synchronization removes old session-suffixed bus paths before publishing the vehicle-ID paths. Upgrade and restart XACT before restarting public-bus to enable session-scoped retirement.

Terminal completion requires prior ordered, plausible trip progress and proximity within an accuracy-aware 100 m radius of its final stop area. Nearby trailing no-pickup stops are included, covering a final passenger drop-off followed by an operational endpoint. A reported stop sequence must identify that final stop area; without it, a current successful geometry match must reach the terminal along-route window. Three fresh terminal observations spanning 90 seconds complete a trip normally. If positions stop updating after a qualifying terminal observation, the lifecycle timer completes the trip with reason `terminal_stale` once both the source freshness limit and terminal dwell have elapsed, before marking it stale. Repeated old timestamps do not refresh that timer. Poor GPS, deviation, explicitly moving buses, proximity without prior progress, and early stop sequences do not qualify. A loop's first stop does not count as its finish. Driver completion messages, depot inference and short-turn classification remain deferred. Completion decisions are committed atomically with the input journal and survive restart, without replaying positions or ETA estimates.

Departure from the assigned shape by more than 150 m, adjusted for GPS accuracy, triggers a deviation after at least three observations spanning 60 seconds. Recovery requires 30 seconds inside a 75 m corridor. Poor accuracy, ambiguous matching and deviation withdraw unreliable live estimates; stop cards retain schedule fallback. Missing shapes use stop geometry for approximate matching and do not trigger deviation detection. Signed delay, next stop, progress, confidence and deviation are published on each live bus. Exact-frequency departures and service times beyond 24:00 use their own trip-instance clocks. Completed trip instances are removed from the stop board; telemetry loss alone does not cancel the scheduled service.

The Data Sources tab displays current bus lifecycle state, observation time, delay and deviation. `get_status` includes `lifecycle`, `lifecycle_policy`, and `lifecycle_counts` (counts since application startup). Lifecycle transitions are also stored as observations of kind `lifecycle`.

Thresholds are provisional and should be tuned with driver observations. Supported application environment settings:

| Setting | Default |
| --- | --- |
| `PUBLIC_BUS_INACTIVITY_TIMEOUT` | `1h` |
| `PUBLIC_BUS_TERMINAL_COMPLETION` | `true` |
| `PUBLIC_BUS_TERMINAL_RADIUS_M` | `100` |
| `PUBLIC_BUS_TERMINAL_DWELL` | `90s` |
| `PUBLIC_BUS_DEVIATION_DETECTION` | `true` |
| `PUBLIC_BUS_DEVIATION_DISTANCE_M` | `150` |
| `PUBLIC_BUS_DEVIATION_DURATION` | `60s` |
| `PUBLIC_BUS_RECOVERY_DISTANCE_M` | `75` |
| `PUBLIC_BUS_RECOVERY_DURATION` | `30s` |

Durations and distances must be positive, and the recovery corridor must be narrower than the deviation corridor. The inference flags can be disabled independently while inactivity removal remains enabled.

### XACT rollout

Build the updated XACT server and public bus application, and install the matching configuration widget/application manifest. The manifest adds `list_trip_instances`, `end_assignment` and the bus-only publish subject `xact.internal.delete_request.default.PUBLIC_BUS.BUSES.*`; adapt tenant and `.zone.<zone>` routing when configured. Restart XACT to load the updated service permissions before restarting the bus application. No additional phone protocol fields are needed for this phase.

Deletion uses an acknowledged NATS request with an explicit delete permission. The receiver validates that the device address matches the authorized subject, processes updates and deletion in the same device queue, and durably records retirement separately from the RTDB tree. It rejects late writes to retired paths and removes retired devices restored from an older tree snapshot during XACT startup. Failed deletes remain in the application's synchronization table for retry; a retry targets the recorded old device, never the current trip's device. Map deletion handling removes markers/clusters and closes an old selected bus card. At application startup, synchronization records remove old bus devices while routes and stops continue loading from saved configuration.
