# Public bus next phase

Status: implementation proposal, researched 28 September 2026. This phase adds interchangeable simulator and TransLink sources for development and demonstrations, establishes mobile phones as the production telemetry source, adds an application-owned GTFS configuration widget hosted by XACT, and publishes stop arrival boards. The public bus system is a complete application layered on XACT; its data-source adapters run as independent programs. The shared input boundary is specified in [public-bus-input-contract.md](public-bus-input-contract.md). The database design is in [public-bus-database-schema.md](public-bus-database-schema.md).

## Decisions

- Build the public bus application in Go using XACT's standard Area Map. Run the TransLink adapter and simulator as separate programs. Production uses phone telemetry through application-owned mobile ingress; all sources enter the same versioned observation pipeline. Retain existing generic fleet/minibus behavior.
- Use operator GTFS Schedule for production configuration. TransLink static/realtime data supplies the development/demo environment. Provider trip predictions and alerts are optional inputs; phone observations must be sufficient to run the application.
- Add an XACT configuration plugin with **Bus Stops**, **Bus Routes**, and **Schedule** tabs. The application owns its configuration database, GTFS processing, business rules and plugin package. Its source may remain in a separate closed-source repository; XACT receives only generic integration features.
- Select SQLite or PostgreSQL through `PUBLIC_BUS_DATABASE_URL`. PostgreSQL may share XACT's server, but must use a separate database and database role.
- Use direct NATS request/reply: configuration widget → NATS → public bus application. The application validates the session and enforces permissions, using generic XACT authorization information. It downloads GTFS ZIPs directly; no XACT command gateway or upload relay is required.
- Build one `PUBLIC_BUS_STOP` device per enabled boarding stop. Show its route groups in an HTML widget when zoomed in. Rich hover can follow; the current map hover is only a device label.
- Deliver phone-compatible route/trip matching, observed-delay ETA estimation and schedule fallback in the first release. Retain TransLink predictions as optional demo inputs and comparison data. Collect observed travel data immediately; evaluate the historical model later.

## Evidence and current implementation

Repository inspection found:

| Area | Current behavior | Required change |
| --- | --- | --- |
| `cmd/public-bus/main.go` | Calls the shared mobile telemetry runtime | Start the public bus application with configuration, import, authorization and realtime workers |
| `internal/run/run.go` | Requires a mobile ingest token for every driver | Require it only when mobile ingest is enabled |
| `internal/fleet/fleet.go` | In-memory vehicles, 30-second staleness, ten-second straight-line projection | Separate transit freshness and trip context; disable straight-line extrapolation for TransLink initially |
| `internal/service/server.go` | Mobile telemetry and health endpoints | Preserve shared fleet behavior; adapt public-bus mobile ingress to the common input contract with per-device authorization and offline retry |
| `internal/xact/publisher.go` | Publishes vehicle-only tag groups with an ingest acknowledgement | Add generic device snapshots and stop reconciliation; retain acknowledged delivery |
| `start-driver.sh` / `start-simulator.sh` | Simulator is the normal public-bus data source | Start the application independently; select a separate TransLink or simulator process for demos; production enables mobile ingress |
| New `cmd/translink-adapter` | Not implemented | Independent poll/decode/normalize/publish program; only this process needs the TransLink realtime key |

The sibling XACT checkout was inspected read-only:

- `ui/src/plugins/loader.ts`: actual plugin API is `window.XACT.registerWidget(meta, klass)` and `getMirrorStore()`. The older plugin manual describes a different API; implement against source. The bridge exposes the MirrorStore, whose `request(subject, payload, timeoutMs)` already supports NATS request/reply. Add a generic session-aware application helper around this transport rather than a command gateway.
- `server/web/api/handlers_permissions.go` and `server/rtdb/api/server.go`: `/api/v1/permissions/` returns role-merged permissions; `/api/v1/me/` returns the user profile. Reuse their underlying machinery for a generic session authorization view, with current roles and consistent administrator handling.
- `server/rtdb/api/nats_auth.go` and `server/rtdb/nats/browser_auth.go`: browser subjects are constrained; general bus configuration requests are not currently allowed.
- `ui/src/dashboards/widgets/map-widget.ts`: supports zoom widgets with per-device context and a configurable zoom threshold; the built-in icon hover displays the name.
- `ui/src/dashboards/widgets/html-widget.ts`: supports relative `{tag:...}` substitutions and sanitizes rendered HTML. Use this for stop boards.

### Live development-data check

A single authenticated read of each official endpoint succeeded using `TRANSLINK_API_KEY` from `.env`. No key was printed or copied into documentation. Protobuf envelopes were inspected for version, timestamp and entity counts; this is an access/structure check, not a complete decoder or static-to-realtime join test.

| Feed | HTTP | Entities in sample |
| --- | --- | --- |
| Trip Updates | 200 | 1,092 |
| Vehicle Positions | 200 | 1,207 |
| Service Alerts | 200 | 218 |

Trip/position header time: `2026-09-28T15:01:08Z`; reported GTFS Realtime version: `2.0`. These are point-in-time observations, not guarantees of coverage or cadence.

The live static ZIP was also inspected in memory: 16,146,377 bytes; feed version `26SEP_20260925`; declared dates `2026-09-07` through `2027-01-03`; agency timezone `America/Vancouver`. It contained 239 routes, 8,913 stop records and 63,023 trips **before bus filtering**. Route types included `1`, `2`, `3`, `4`, and `715`. Start with type `3`, explicitly review extended bus type `715`, and expose supported bus-type selection rather than importing rail/ferry routes accidentally. The archive included shapes, calendars and exceptions, but no `frequencies.txt`.

## Architecture and ownership

```mermaid
flowchart LR
  W[Application configuration widget in XACT] -->|Direct request/reply| N[NATS]
  N --> A[Public bus application]
  A -->|Session and widget authorization lookup| I[Generic XACT authorization API]
  S[Configured GTFS ZIP source] -->|Application fetches HTTPS| A
  R[TransLink realtime feeds] --> T[Standalone TransLink adapter]
  T -->|Common observation contract| N
  SIM[Standalone simulator] -->|Common observation contract| N
  P[Production mobile phones] -->|Authenticated HTTPS| G[Application-owned mobile ingress]
  G -->|Common observation contract| N
  A --> DB[(Application SQLite or PostgreSQL database)]
  A -->|Acknowledged device ingest over NATS| X[XACT RTDB]
  X --> M[Area Map and stop HTML boards]
```

Run one application instance per tenant/zone database scope initially. Only the application reads/writes bus tables. XACT retains users, generic permissions, dashboards and its own RTDB. The authorization lookup is a separate control-plane call; widget commands go directly over NATS to the application. A widget configuration stores only presentation settings and feed identity.

Use **public bus application** for the complete backend and **TransLink adapter** for the separate data-source executable. The application can start, stop and run without either demo producer installed. Adapter failure leaves configuration, stop devices and schedule fallback running. Only the application publishes domain devices into XACT and calculates stop boards.

Production phones send authenticated observations through a mobile ingress component owned by this application, not XACT. Initially use HTTPS to support intermittent connections and device credentials; ingress validates identity and translates to the same NATS contract. The phone wire format can be smaller than the internal envelope. This transport choice leaves the widget → NATS → application path unchanged.

Static GTFS downloads remain in the application. The adapter preserves provider trip/stop IDs and emits realtime observations, optional predictions and alerts; it neither imports static configuration nor writes application tables. The simulator uses supplied GTFS fixtures and trip assignments for realistic tests, retaining its old illustrative mode for generic fleet demonstrations.

Suggested components in the application repository:

| Component | Responsibility |
| --- | --- |
| `internal/publicbus` | Application runtime, activation/reconciliation and stop-board scheduling |
| `internal/gtfs` | Streaming ZIP/CSV import, validation, calendar/time resolution |
| `cmd/translink-adapter` / `internal/translink` | Standalone program: poll, decode and normalize TransLink feeds; publish via NATS with scoped source credentials |
| `cmd/simulator` | Standalone common-contract producer, plus existing generic fleet/minibus modes |
| `internal/businput` | Versioned input types, consumer validation, deduplication and source routing; shared producer library |
| `internal/mobileingest` | Application-owned HTTPS phone ingress, device authentication and conversion to common observations |
| `internal/busconfig` | Repository interface, migrations, import jobs and config RPC |
| `internal/arrivals` | Phone-compatible matching and ETA estimation, optional provider predictions, next-three calculation |
| `internal/xact` | Session authorization client, vehicle/stop snapshots and acknowledged publication |
| `plugins/widgets/public-bus-config/` | Application-owned plugin source/build, manifest and permission definitions |
| `examples/xact/` | Stop board HTML and Area Map configuration instructions |
| Generic XACT changes | Session-aware NATS helper, declarative application/widget registration, subject ACLs and session/effective-permission lookup |

The public bus package supplies its operation names, subjects, permission resources, widget and deployment configuration. XACT implements a reusable registration mechanism and treats these identifiers as data. No GTFS code, bus-specific routes, bus permission constants or bus database schema belongs in XACT. Keep application code and its deployment package outside the XACT source tree; an installation may load the packaged widget through XACT's plugin mechanism.

No sibling-repository changes are made as part of this planning work.

## GTFS import and configuration

Import `agency.txt`, `stops.txt`, `routes.txt`, `trips.txt`, `stop_times.txt`, and the calendar/calendar-exception combination. Retain `feed_info.txt`, `shapes.txt`, and `frequencies.txt` when present. These establish the required schedule relationships and optional geometry. See the [GTFS Schedule reference](https://gtfs.org/documentation/schedule/reference/).

The supported product scope is fixed-stop bus service. Ignore fares, transfers, pathways and provider-specific supplemental tables, but report ignored files. Reject activation of selected services that require unsupported semantics; never silently present those services as fully supported. Frequency service without exact times needs headway presentation or explicit live trip instances, not invented scheduled arrivals.

1. Select a configured GTFS download source, TransLink for demos or the production operator's feed, or an archive already staged in the application's import directory. The application fetches and stores the ZIP itself. Limit compressed/uncompressed size, entry count and compression ratio; reject unsafe archive paths. Stream CSV rows and batch database inserts.
2. Stage an immutable dataset; keep the active dataset serving passengers. Preserve source IDs as strings. Validate references, coordinates, enums, stop ordering and calendar coverage. Duplicate coordinates are warnings, not automatic errors.
3. Apply bus route selection, then retain its trips, stop times, referenced stops and parent stops, agencies, services and shapes. Keep the full stop sequence for selected trips, even if only some stops will be visible on the map.
4. Show counts, unsupported features, errors/warnings and added/changed/removed records. Configuration changes use separate overrides; do not edit imported source rows.
5. Activate through an explicit widget action with expected configuration revision. Commit the active pointer and reconcile intent atomically; load the new in-memory snapshot before switching readers. If loading fails, retain the previous snapshot and report failure.
6. Reconcile devices and route slots. Mark removed devices inactive, clear obsolete arrival values, and retain identity mappings for rollback. Do not assume that omission from an ingest message deletes an XACT tag.
7. Retain the previous usable dataset for rollback and service-day overlap. A future-only dataset may be staged but must not replace today's working schedule prematurely. Resolve each trip instance against one explicit dataset, never mix trip IDs across versions.

TransLink documents weekly static publication and advance schedule releases, so check for updates daily using conditional requests where supported; stage changed archives and show an update banner. Use declared service dates and calendar contents when activating. Source: [TransLink static data](https://www.translink.ca/about-us/doing-business-with-translink/app-developer-resources/gtfs/gtfs-data).

| Tab | Required interactions |
| --- | --- |
| Bus Stops | Search/paginate by ID, code and name; inspect coordinates and serving routes; enable/disable display; set display name; inspect XACT device and synchronization state |
| Bus Routes | Search by route number/name; inspect directions, destinations and stops; enable route monitoring; choose supported bus types; inspect shared stops |
| Schedule | Filter by route, stop and service date; inspect trips and stop times, calendars/exceptions and service beyond midnight; show feed validity and active/staged dataset |

An import/status toolbar is shared by all three tabs: source selection, producer health, vehicle/trip assignments, download/import, validation progress, preview, activation/rollback, last successful poll and errors. Viewers can inspect; users with a dedicated bus-configuration write permission can import, change overrides and activate. The public bus application checks the authenticated user's effective permissions before every operation, including reads; disabled buttons are only a UI convenience. Permission resource/action definitions are supplied by the application package through generic XACT registration. Coordinate overrides are optional and must be flagged as operator supplied.

Imported selected routes are enabled by default, and their boarding stops inherit eligibility unless explicitly disabled. Enabling a route outside the imported subset starts a new staged import from the retained or downloaded archive; it cannot simply toggle an absent route into service. Store the import selection with each dataset so identical archives imported with different subsets remain distinct.

## Direct NATS messaging and application authorization

The required command path is `configuration widget → NATS → public bus application`. Use XACT's existing browser NATS connection and session-isolated reply inbox. Add a generic helper, provisionally `XACT.applications.request(applicationId, operation, payload)`, to resolve registered subjects, attach session proof, handle timeouts and clean up on logout or organisation switch. This helper wraps the existing MirrorStore request transport; it does not proxy commands through HTTP.

### Generic XACT interfaces

All names below are proposed contracts, to be finalized in Stage 1.

| Interface | Generic XACT responsibility | Application responsibility |
| --- | --- | --- |
| Application/widget registration | Load an administrator-installed manifest of application ID, widget IDs, resource/actions and allowed subject templates; expose definitions to permission management | Supply the bus widget and action definitions in its own package; map operations to required permissions |
| NATS helper and ACLs | Permit a session to publish only within registered application subjects for its organisation and subscribe only to its own reply inbox; restrict service subscriptions to their application scope | Subscribe to its configured request subjects and return correlated responses |
| Session authorization view | Validate session proof; return identity, active organisation, current roles, session validity/expiry, reply inbox binding and effective permissions for the registered widget/resource | Obtain this view and check the required action, source/zone scope and operation rules before execution |

Registration must be authoritative server-side. Executing widget JavaScript or declaring permissions in a browser cannot grant privileges. Definitions describe available actions; existing role administration grants them. The application may use resources such as `public-bus-config` and actions `read/manage`, but XACT has no hard-coded knowledge of those names. Widget visibility or permission to place a widget on a dashboard does not imply permission to change application data.

Existing `/api/v1/permissions/` and `/api/v1/me/` are useful building blocks, but do not assume their combined output is the complete new contract. Inspection found that the permissions handler merges roles from token claims, while the server permission checker additionally handles SystemAdmin. The generic session view must use current organisation role assignments and the same effective-permission rules as XACT, including administrator behavior, expiry and revocation. Return role names for context and effective resource/action grants for authorization.

### Request identity and permission checks

NATS connection authentication alone does not give application code a verified end-user identity in a JSON message. Each request must carry verifiable session proof; a client-supplied user ID, roles list or session label is insufficient.

For the initial trusted application integration, the helper may attach the existing XACT session bearer in a transient authorization envelope. The application presents it to a generic HTTPS session-authorization endpoint; XACT validates it without sharing its JWT signing secret. Register the intended application and restrict which services can receive credential-bearing requests. Keep session credentials out of logs, persisted jobs, diagnostics, mutation hashes/results and NATS streams. Use WSS/TLS for non-local transport. An application-scoped short-lived session credential can replace the bearer later through the same generic interface.

The application checks each request as follows:

1. Ask XACT to validate the proof and obtain the session's current identity, organisation and effective widget permissions. Initially avoid positive authorization caching for configuration operations. If authorization cannot be established, reject the command.
2. Match authenticated organisation, registered application/widget and reply-inbox binding to the NATS request. Reject tenant mismatches and arbitrary reply subjects. Check the application's configured zone/source access; do not infer a zone grant merely from a subject token.
3. Map the requested operation to required actions in application code and check the returned effective permissions. Ignore payload assertions about roles or actor identity.
4. Validate the operation, apply revision/idempotency checks, execute and audit the verified actor. For asynchronous work, store the accepted job and actor without session secrets; recheck authorization for later activation/rollback and status requests. A permitted import stages data and cannot activate it implicitly.

This permits application-side enforcement even if broker ACLs admit a coarse application namespace. Role changes and revoked sessions must be denied on the next operation even while an existing NATS connection remains open. Browsers must not subscribe to application request subjects; service credentials should be scoped to the registered service, not shared with the browser.

Proposed subject family: `xact.app.v1.<tenant>.<application>.<scope>.request.<operation>`, with `public_bus` supplied as application registration data. Scope is an encoded zone or reserved unzoned token. Resolve and validate tokens through the generic helper; no unrestricted publish wildcard is added for browsers. NATS permissions govern subjects; operation-level permission enforcement remains in the application. See [NATS authorization](https://docs.nats.io/learn/security/authorization).

| Operation | Behavior |
| --- | --- |
| `list_stops`, `list_routes`, `list_schedule` | Bounded, paginated reads with dataset/revision |
| `import_start`, `import_status` | Start a job from a configured source ID or scoped staged-archive ID; application downloads/parses the archive; return job ID and progress |
| `set_overrides` | Validate settings; require expected revision |
| `activate`, `rollback` | Atomic configuration revision change; return separate device-sync status |
| `get_status` | Feed age, active dataset, job/reconciliation state |

Every request has `request_id`, protocol version and bounded business payload; every reply echoes the ID and returns `ok`, revision/data, or a structured error (`invalid`, `unauthorized`, `forbidden`, `conflict`, `unavailable`). Idempotency keys are scoped to the verified actor and source. Authenticate and authorize before returning a previously stored result. Timeouts may mean a command committed: retry with the same ID or query job status. NATS notifications are hints; database state and status queries recover after missed messages. Core NATS does not persist missed requests, so the application persists accepted jobs before acknowledging them. See [Core NATS delivery behavior](https://docs.nats.io/learn/core-nats/). No JetStream dependency is required for the first release.

## Direct GTFS downloads and local archives

The application can and should fetch the ZIP directly. The widget sends a source ID and import options over NATS. The application resolves the configured URL, downloads the archive to its staging area, validates it and exposes progress through NATS status requests. For TransLink the configured static URL is `https://gtfs-static.translink.ca/gtfs/google_transit.zip`.

ZIP bytes never pass through XACT or a NATS request. Source URLs/host rules are application configuration. Validate redirects and destination addresses against those rules, bound size/time, and keep provider credentials server-side. Downloaded content goes through the same archive and GTFS validation as any other import. Scheduled update checks can stage a new archive automatically; activation remains a separate permitted action.

For offline/custom GTFS files, support an application-owned import directory or CLI staging command. The widget can list and select scoped staged-archive IDs without supplying arbitrary server filesystem paths. A ZIP that exists only on a user's laptop needs an explicit transfer step; entering a local path cannot make it downloadable by the server. Browser file upload is not required for the TransLink workflow and is deferred. If added later, its transfer/storage mechanism belongs to the application or a separately designed generic file facility, with no bus-specific XACT relay.

## Independent source programs and deployment

The shared [input contract](public-bus-input-contract.md) separates observations from optional provider predictions. It includes source identity, event identity, observation time, vehicle/trip context and explicit data quality. The application receives the same contract regardless of producer and owns route matching, stop inference and ETA calculation.

| Process | Responsibilities | Credentials/configuration |
| --- | --- | --- |
| Public bus application | Static GTFS, operator configuration, input consumer, trip matching, arrivals, history and XACT publication | Application database, XACT integration and generic session lookup; no TransLink realtime key |
| TransLink adapter | Poll vehicle/trip/alert feeds; normalize units and preserve provider semantics; publish bounded batches and source health | `TRANSLINK_API_KEY`, source ID and scoped NATS service credentials |
| Simulator/replay | Publish the same observations; inject delays, dwell, missing GPS, offline batches and restart scenarios | Selected fixtures, deterministic seed/clock and its own scoped source credentials |
| Mobile ingress | Authenticate enrolled phones, bind reports to authorized vehicles, accept retryable batches and forward common observations | Device credential validation and mobile-source NATS credentials; no provider key |

The standalone adapter uses `/v3/gtfsrealtime`, `/v3/gtfsposition`, and `/v3/gtfsalerts` at `gtfsapi.translink.ca`, decoding generated protobuf bindings. Source: [TransLink Realtime API](https://www.translink.ca/about-us/doing-business-with-translink/app-developer-resources/gtfs/gtfs-realtime). It does not call XACT device ingest or the bus database.

| Setting | Owner and proposed behavior |
| --- | --- |
| `PUBLIC_BUS_DATABASE_URL` | Application: SQLite or separate PostgreSQL database |
| `PUBLIC_BUS_ENVIRONMENT=production` | Application: reject demo/test sources by default; an explicit demo deployment enables them |
| `PUBLIC_BUS_ARRIVAL_HORIZON=2h` | Application: initial board search horizon; extend to next service when needed |
| `BUS_INPUT_SOURCE_ID` | Producer: registered stable source ID, bound by service authorization rather than trusted solely from a payload |
| `NATS_URL` / `NATS_CREDS_FILE` | Producer-specific connection and scoped credential file; generic XACT service support must permit such identities |
| `TRANSLINK_API_KEY` | TransLink adapter only; read the existing environment variable without passing it into application/browser configuration |
| `TRANSLINK_POLL_INTERVAL=30s` | Adapter: initial trip/position poll interval, subject to account limits |
| `TRANSLINK_ALERT_POLL_INTERVAL=60s` | Adapter: initial alert interval |
| `PUBLIC_BUS_REALTIME_MAX_AGE=90s` | Application: initial TransLink entity freshness ceiling; use separate configurable phone thresholds based on reporting cadence |
| Existing XACT tenant/zone and ingest connection settings | Application only; existing internal credentials remain a compatibility ingest path, never a phone or demo-producer credential |

Remove the proposed `PUBLIC_BUS_SOURCE=translink` mode switch. Source registration and per-vehicle authority select accepted input; the application binary does not select or embed a provider. Add a launcher for `cmd/translink-adapter` and update the public-bus simulator mode to use the common contract. Keep existing generic simulator modes working.

Use explicit deployment profiles: **TransLink demo** starts the application plus adapter, **offline demo** starts the application plus simulator, and **production** starts the application plus mobile ingress. A missing producer never silently enables a simulator. Give demos separate organisations/zones/databases or equivalent application-enforced scope so sample buses cannot overwrite production vehicles.

Poll once per feed with bounded timeouts, jittered backoff and `Retry-After`; report independent freshness for positions, predictions and alerts. These are proposed defaults, not provider quotas. Redact API-key query strings in logs. Preserve timestamps and incremental/full-snapshot semantics; publish complete bounded snapshots as specified by the input contract. Normalization belongs to the adapter; interpreting cancellation, stop sequence and delay propagation belongs to the application.

Preserve provider vehicle IDs when present, and identify any trip-instance fallback explicitly. Do not assume a feed entity ID is a vehicle ID. The application creates stable XACT mappings from source-qualified identities. Missing speed, bearing or trip assignment stays unknown until derived with provenance. Phone GPS must include observation time and, when available, accuracy; old buffered readings must not move a bus backwards on the live map.

## Stop devices, tags and HTML boards

Create `<tenant>[.<zone>].PUBLIC_BUS_STOP.<mapped_stop_id>` using the existing acknowledged ingest subject convention. Map layers normally use `PUBLIC_BUS_STOP.*` or `<zone>.PUBLIC_BUS_STOP.*` within the selected tenant. Vehicles retain `PUBLIC_BUS.*`.

Preserve stop identity across reimports. Shared physical boarding stops are single devices with multiple route groups; separate opposite-side boarding stops stay separate even if names or coordinates are similar. Parent stations are retained for reference but do not automatically become arrival-board devices.

```text
meta: lat, lon, online, ts, name, stop_id, stop_code
status: active, realtime_available, stale, updated_at, config_revision,
        active_route_slots, message
route1: route_id, name, active, arrival1_minutes, arrival2_minutes,
        arrival3_minutes, arrival1_at, arrival2_at, arrival3_at,
        arrival1_valid, arrival2_valid, arrival3_valid,
        arrival1_source, arrival2_source, arrival3_source,
        arrival1_destination, arrival2_destination, arrival3_destination
route2: ... only for another route serving this stop ...
display: arrivals_html
```

Each route receives a persisted slot number; arrivals changing order must never renumber route groups. Group by route ID, with destination/direction on each arrival so a loop or shared stop is unambiguous. The board shows the next three eligible arrivals of that route across its trip instances, ordered by predicted time; suppress duplicate predictions for the same visit.

Use numeric minutes plus absolute UTC timestamps. For missing entries, prefer null if verified in XACT; otherwise use `-1` plus `arrivalN_valid=false`. Never use zero to mean missing. Define `0` as due within the next minute, positive minutes as `ceil(seconds/60)` thereafter. Once a visit is passed, remove it; a short bounded grace interval may display “Due” only without departure evidence. Label each entry `realtime`, `estimated`, or `scheduled`. A two-hour empty horizon says “No arrivals in the next 2 hours”, not “No service today”.

The current HTML widget has scalar substitution rather than dynamic route iteration. Publish a small `display.arrivals_html` fragment derived from exactly the same snapshot as the route tags, with all provider/operator strings HTML-escaped and no scripts, event handlers, external resources or arbitrary markup. Configure the existing HTML widget with `{tag:display.arrivals_html}`; XACT sanitizes the result again. This allows any number of active route rows without fixed blank `route2` sections. Machine-readable route tags remain authoritative.

Set the layer's zoomed widget to `html-widget` with a suitable threshold (initially 15) and board width. Verify relative tag context and live refresh in XACT. Show route name, destination, three arrivals, data source/freshness and alerts. Use an accessible click/tap side panel as another view. Include the attribution required by the provider's [static-data terms](https://www.translink.ca/about-us/doing-business-with-translink/app-developer-resources/gtfs/gtfs-data) in the delivered UI.

`meta.online` reflects application publication health, not whether a stationary stop has a fresh GPS fix. Mark prediction staleness separately. Publish on arrival changes, due-state transitions and a bounded heartbeat; coalesce full stop snapshots and use bounded publication concurrency. Reconnect/restart reconciliation must restore all active stops. Failed XACT delivery remains pending even after configuration activation succeeds.

## Arrival processing and recommended estimator

Production arrival processing must work from phones and the operator schedule without TransLink. The first release must match assigned trips, estimate progress along the route, infer stop passage when evidence supports it, and adjust upcoming scheduled times using a recent observed delay. Uncertain matches fall back to labelled schedule data. Provider ETAs are an optional demonstration mode and evaluation reference, not a production dependency.

Phones supply position, time, available speed/bearing/accuracy and assigned vehicle/trip context. They need not calculate predictions or fabricate GTFS Trip Updates and Service Alerts. Explicit driver/operator status events can share the contract when supported.

| Method | Strength | Limitation | Role |
| --- | --- | --- | --- |
| Provider Trip Updates | Useful predictions and comparison data | Optional; absent from the phone-only production path | Demo display or shadow comparison |
| Schedule adjusted by a valid observed delay | Works with phone observations and a matched trip | Delay can change downstream | Required first-release production estimator |
| Historical segment and dwell times | Captures day/time traffic patterns | Needs trustworthy observations and enough samples | Evaluate after live operation |
| Remaining route distance / smoothed speed | Responds to current movement | Signals, queues, stops and zero speed make it unstable | Limited short-range feature, never sole network estimator |
| Static schedule | Works without realtime | Cannot know current disruption | Explicitly labelled baseline |

Processing contract:

1. Resolve active service days in agency time (`America/Vancouver` for this feed), including calendar exceptions and prior service days whose trips extend into the current day. Store service times as elapsed seconds, including values above 24 hours; use GTFS's service-day time definition and test DST boundaries.
2. Identify each trip instance with dataset, trip ID, service date and start time where required. Match stop visits by sequence, not only stop ID, because a trip can revisit a stop. Do not guess across ambiguous matches or incompatible static versions.
3. When provider prediction display is explicitly enabled for a demo, prefer fresh explicit stop arrival time, then a valid arrival delay applied to the schedule. Departure-only data may supply a clearly labelled boarding/departure time; do not silently call it an arrival. Handle downstream delay propagation and `NO_DATA` barriers exactly as the protocol specifies; cancelled trips and skipped visits leave the board. See [Trip Updates semantics](https://gtfs.org/documentation/realtime/feed-entities/trip-updates/).
4. Use newer stop assignments and explicit replacement/new-trip stop lists only when the decoder supports them; otherwise quarantine the affected prediction and report why. Unknown trips can be displayed only with sufficient explicit stop/time/route information, never matched by route name alone. Follow the [Realtime reference](https://gtfs.org/documentation/realtime/reference/).
5. In the required phone-only path, use server-validated vehicle/trip assignments, sequence-constrained shape matching and GPS accuracy to estimate progress. Infer stop arrival/departure only with adequate proximity/progress evidence; keep an interval when sampling is sparse. For a recent confidently observed timepoint, compute `delay = observed passage time - scheduled passage time` and estimate future stops as `scheduled time + observed delay` within a bounded horizon, with safeguards against times already passed. Between stops, schedule interpolation along route progress can supply a lower-confidence estimate. Missing geometry permits stop-based matching; ambiguity or stale evidence returns to schedule fallback. Never carry yesterday's delay or use a provider prediction as an observation. Blank intermediate schedule times may be interpolated with provenance and lower confidence, not treated as exact timepoints.
6. Recompute route queues when inputs change and at minute/due boundaries. Keep known passed stops, no-pickup visits, cancellations and skips out of boarding predictions. Sort the eligible visits and publish three; retain destination and source per entry.

Check entity timestamps as well as headers. A newly fetched feed is not necessarily fresh. The initial 90-second trip/position limit and ten-minute alert limit follow [GTFS Realtime best-practice guidance](https://gtfs.org/documentation/realtime/realtime-best-practices/); tune against observations and label fallback explicitly. Feed failure must clear or downgrade stale predictions, not freeze an old countdown. Expired static schedules result in unavailable service information, not replay of yesterday's service.

### Observation collection now; historical model later

Begin bounded observation and prediction capture with the phone-compatible baseline. Collect observed segment traversal and stop dwell events using matched trip, ordered shape progress and stop sequence. Sparse GPS crossings are interval estimates; tag their uncertainty. Reject implausible jumps, ambiguous loops, detours and long gaps. Never train from provider predictions as if they were actual arrivals.

Estimate remaining time as remaining current-segment travel + subsequent segment travel + intermediate dwell. Use distance along the trip's shape rather than straight-line distance. Learn robust segment medians/quantiles by route pattern, direction, weekday/weekend/holiday and time-of-day bucket; shrink sparse buckets toward broader segment statistics and then the schedule. Bound any speed-based short-range adjustment and blend it with historical travel, especially when speed is zero.

Record prediction snapshots and compare later against observed arrival intervals. Use chronological holdout days, MAE, median and p90 absolute error, bias, coverage and stale-prediction rate, split by 0–5, 5–15 and 15–30 minute horizons. Evaluate schedule, provider and local candidates on comparable samples. Promote a local fallback only after it improves error and maintains coverage; in demos compare separately with provider predictions; in production evaluate against the phone-only baseline. Initial collection target: 2–4 weeks, longer where observations are sparse.

## Delivery sequence and acceptance gates

Effort ranges are planning estimates for one engineer familiar with Go and XACT. Stages 1–5 now include separate producers, a common input contract and a phone-compatible baseline: approximately 5–8 engineering weeks including integration contingency. Generic authentication, phone enrollment/offline delivery and trip matching are the main uncertainties; revise after Stage 1. This estimate covers the backend and a reference phone-reporting integration, not a finished native mobile app. Native background tracking, platform permissions, battery behavior and field rollout need a separate production milestone. Stage 6 also needs elapsed observation time.

| Stage | Work | Acceptance gate | Estimate |
| --- | --- | --- | --- |
| 1. Source/integration slice | Common input contract; separate TransLink adapter; simulator publisher; phone-shaped sample through HTTPS ingress; generic XACT NATS/session integration | All three inputs reach the same consumer; application runs with adapter stopped and key absent; one live trip joins static data; permission denial demonstrated | 4–6 days |
| 2. Configuration storage/import | Both adapters/migrations; import/versioning; source registration, device/trip assignments; accepted-event journal and rollback | Same fixture works in both databases; failed import leaves service intact; source identity isolation and retry/restart semantics pass | 4–6 days |
| 3. Configuration widget | Three tabs; producer health/assignments; import preview; direct NATS and application authorization | Operator imports/activates a subset and selects assignments in XACT; unauthorized calls fail; retries do not duplicate mutations | 4–6 days |
| 4. Phone-compatible arrivals | Route/stop matching, observed-delay estimator, optional provider predictions, observation capture, stop boards | Next-three boards work with all provider predictions/alerts disabled; shared stops, stale GPS, skipped/cancelled service, retired slots and restart cases pass | 6–9 days |
| 5. Deployment/hardening | Independent launchers; demo/production isolation; offline batches; reference phone pilot; load/soak and documentation | Production rejects demo credentials; delayed phone batches cannot overwrite current position; source restarts preserve deduplication; generic fleet/minibus regressions pass | 3–5 days |
| 6. Historical model | Aggregate collected observations, train/evaluate segment and dwell estimates, guarded rollout | Improves on phone-only baseline on held-out data with acceptable coverage; provider predictions remain a separate demo comparison | Estimate after data collection |

Required verification during implementation:

- Table-driven GTFS/calendar tests: string IDs, shared stops, repeated stop visits, missing calendar with exceptions-only service, holiday overrides, 25:xx times, spring/fall DST, empty optional values and frequency service.
- Replay tests with a controlled clock: exact times/delays, propagation barriers, cancellations/skips, stale entity under a fresh header, disappearing snapshots, unknown IDs, service transitions, bad protobuf, authentication/rate-limit failures and out-of-order data.
- Input contract tests: run the same fixtures through standalone adapter, simulator and phone ingress; disconnect/retry/reorder/duplicate batches; restart after durable acknowledgement; reject forged source/vehicle identities; disable provider ETAs and service alerts throughout a phone-only end-to-end test.
- Both-database integration tests: foreign keys, rollback, revision conflicts, archive/job isolation and migration recovery. NATS tests: timeout after commit, idempotency, reconnect and failed device acknowledgements.
- XACT integration/UI checks: all three tabs; escaped provider text; dynamic route count; relative HTML tags at zoom; old slots cleared; permissions enforced in the application, including expired/revoked sessions, role changes and forged caller/reply-inbox fields; missing arrivals never display as zero.
- Run existing `go test ./...` when implementation changes shared code. Benchmark full static import and selected-route operation before scaling to all supported buses. Measure rather than assume tag cardinality and map performance.

Record import duration, memory, producer health/poll latency, observation/receive age, phone accuracy and delivery backlog, assignment/join rate, unmatched IDs, estimator coverage/error, device publication backlog and acknowledgement errors. Separate simulated, provider and phone observations in metrics and history. During the initial selected-route soak, investigate every unmatched selected trip and set an evidence-based acceptance threshold. Start with several routes including a shared stop, then expand selection; the importer must still handle the entire current archive.

## Open implementation checks

These are bounded checks in Stage 1, not reasons to defer the plan:

- Verify account polling limits and feed timestamp cadence; do not infer a quota from a successful request.
- Measure static/realtime join coverage and examine extended type `715` before enabling it.
- Verify XACT null-tag semantics, tag/group retirement and acknowledgement behavior; use explicit valid/active flags where deletion is unavailable.
- Prove direct widget NATS requests, generic registration/ACLs and session/effective-permission lookup, including current-role and administrator semantics; use a second neutral example application to verify that XACT contains no bus-specific behavior.
- Verify stop HTML relative-tag rendering using the existing map widget.
- Choose and pin the Go SQLite/PostgreSQL drivers and protobuf bindings during implementation; run the same repository contract against both databases.

This document, the companion schema and the input contract are the planning deliverables. No application code, running service, database, XACT dashboard or simulator configuration has been changed.
