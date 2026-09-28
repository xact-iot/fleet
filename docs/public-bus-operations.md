# Public bus application: development and deployment

This application sits on top of XACT. The existing public-bus driver and generic fleet simulator remain separate legacy demos. The new processes are `cmd/public-bus` (configuration, ingest, ETAs and XACT devices), `cmd/translink-adapter` (independent live demo input) and `cmd/simulator -gtfs <file>` (independent repeatable demo input). Production uses enrolled phone reporters through the same input contract. `PUBLIC_BUS_ENVIRONMENT=production` rejects TransLink, simulator and replay sources; use `demo` or `test` to run them.

## Database and schedules

Set `PUBLIC_BUS_DATABASE_URL=sqlite:./data/public-bus.db`, or point it to a dedicated PostgreSQL database with a `postgres://` DSN. Do not point it at XACT's own database. The [implemented schema](public-bus-database-implemented.md) lists every table. The application fetches HTTPS GTFS archives itself; the widget sends only an import request over NATS, so XACT needs no upload relay. An operator can stage a local ZIP under `PUBLIC_BUS_IMPORT_DIR`, or run:

```sh
PUBLIC_BUS_DATABASE_URL=sqlite:./data/public-bus.db go run ./cmd/public-bus -import ./google_transit.zip
```

The import is staged. An authorized user reviews Stops, Routes and Schedule in the XACT widget and activates a dataset. A failed or expired dataset cannot be activated. Rollback restores the previous dataset pointer. The current [TransLink static feed](https://www.translink.ca/about-us/doing-business-with-translink/app-developer-resources/gtfs/gtfs-data) is useful for testing; schedule files change weekly. The parser selects bus route type 3 by default and retains only dependencies for selected trips. It rejects unsupported headway-only service rather than inventing trip instances.

## Generic XACT integration

The generic XACT patch at `integration/xact-generic.patch` must be reviewed and applied to XACT before the widget can work. It adds administrator-installed application manifests, role/permission/session lookup, browser NATS subjects limited to registered application operations, scoped service credentials and a UI request helper. It contains no bus-specific behavior. The patch is against the current sibling XACT working tree and preserves unrelated existing edits. Build and test XACT after applying it.

Install `plugins/widgets/public-bus-config/public-bus-config.js` in XACT's configured `PLUGIN_DIR/widgets/` and `plugins/widgets/public-bus-config/application.json` as `PLUGIN_DIR/applications/public_bus.json`. The manifest grants the generic resource `public-bus-config` with `read` and `manage`; an XACT administrator must grant the relevant roles those permissions. The bus application rechecks the live XACT session and permission on every config request. Browser requests flow `configuration widget → NATS → bus application`. Import downloads are made by the bus application. The browser receives no TransLink API key.

Configure explicit XACT service accounts by adding a `services` array to the installed manifest, replacing `default` below with the actual tenant/scope. Set each password environment variable on the XACT server, and use the same value as `NATS_PASSWORD` with the matching `NATS_USER` in each client process. The XACT service registry loads at startup; restart XACT after changing the manifest or secrets.

```json
"services": [
  {"username":"app:public_bus","password_env":"PUBLIC_BUS_NATS_PASSWORD",
   "publish":["xact.internal.ingest_request.default.PUBLIC_BUS_STOP.*","xact.internal.ingest_request.default.PUBLIC_BUS.*","xact.app.v1.default.public_bus.default.ingest.phone"],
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

Add XACT Area Map device layers for `PUBLIC_BUS_STOP.*` and `PUBLIC_BUS.*` (prefix with `<zone>.` when set). Stops use GTFS coordinates. Each active route gets a stable `routeN` group with its name and `arrival1_*` through `arrival3_*` tags. `display.arrivals_html` is the escaped arrival card; `status.stale` signals schedule-only fallback. In the Area Map layer editor, select the generic **HTML Widget** for the zoomed marker, set its HTML to `${tag('display.arrivals_html')}`, and set the desired zoom threshold. XACT binds that widget to the selected stop device and sanitizes the rendered HTML. Zoomed-out icons retain the standard hover label. Buses use the existing XACT map location tags. TransLink requires its attribution legend in any public display using its route or arrival data; both the configuration widget and stop arrival card include it when the TransLink feed is configured.

## ETA method

The application first resolves GTFS service calendars, exceptions, after-midnight times, exact frequencies and active route/stop settings. It starts with the next three scheduled trips within two hours. A phone position is matched to the trip's shape (or stop polyline), with accuracy, progress and plausibility checks; observed deviation from interpolated schedule progress shifts the upcoming stop times. Fresh provider trip updates can cancel or skip trips. In demo mode, provider arrival predictions can be enabled with `PUBLIC_BUS_PROVIDER_PREDICTIONS=true`; production uses phone data and schedule fallback. Positions expire after their source freshness limit (90 seconds by default); the board then returns to scheduled times. Historical time-of-day/day-of-week segment models require field observations and validation and are a later phase.

The current schema stores observations and source provenance for that validation. It does not pretend a speed-only straight-line estimate is reliable in traffic. A full current TransLink static feed imported in testing (233 bus routes, 8,588 stops and 57,273 trips), and the adapter decoded current position, trip-update and alert feeds. See [input contract](public-bus-input-contract.md) for batch/snapshot semantics.
