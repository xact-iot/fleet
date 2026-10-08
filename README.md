# Fleet tracking and public bus

This repository contains the current public bus application and two older fleet telemetry drivers. XACT provides the dashboard and Area Map; none of these processes serves a map page.

The public bus application (`cmd/public-bus`) manages GTFS datasets, phone observations, ETAs, and XACT stop and vehicle devices. The [operator guide](docs/public-bus-operations.md), [database schema](docs/public-bus-database-implemented.md), and [input contract](docs/public-bus-input-contract.md) cover deployment and integration details. The generic XACT integration patch has been applied to the sibling XACT checkout and remains in `integration/` for review.

## Run the public bus application

You need Go 1.25, a running XACT instance with reachable NATS, and a dedicated SQLite or PostgreSQL database for the bus application. Install the application manifest and configuration widget in XACT, register a scoped service account, and grant the widget's `read` and `manage` permissions to the appropriate roles. Follow the [operator guide](docs/public-bus-operations.md) for the manifest, service account, and bootstrap setup.

`start-public-bus-app.sh` loads this repository's `.env` and requires `NATS_USER` plus either `NATS_PASSWORD` or `NATS_CREDS_FILE`. For the service account in the operator guide, a local `.env` can contain:

```dotenv
NATS_URL=nats://127.0.0.1:4222
NATS_USER=app:public_bus
NATS_PASSWORD=<scoped-service-password>
XACT_TENANT=default
XACT_SCOPE=default
XACT_API_URL=http://127.0.0.1:8080/xact
PUBLIC_BUS_DATABASE_URL=sqlite:./data/public-bus.db
```

Set `XACT_ZONE` when the deployment uses a zone. `PUBLIC_BUS_DATABASE_URL` defaults to `sqlite:./data/public-bus.db`; PostgreSQL must use a database separate from XACT's. `PUBLIC_BUS_ENVIRONMENT` defaults to `production`, which rejects demo sources. Set it to `demo` or `test` only when running the TransLink adapter or GTFS simulator. Keep `.env` and any `PUBLIC_BUS_BOOTSTRAP` file restricted because they contain credentials or reporter token hashes.

Start XACT first, then run:

```sh
./start-public-bus-app.sh
```

The application listens on `127.0.0.1:8091` by default; `FLEET_LISTEN_ADDR` changes the bind address. `GET /health` reports process health, and `GET /ready` succeeds once a dataset is active. For phones, serve `POST /api/telemetry` behind HTTPS. It requires an enrolled reporter token in `Authorization: Bearer ...`, an `X-Device-ID` header, and a versioned observation batch as defined in the [input contract](docs/public-bus-input-contract.md). The [reference reporter](examples/phone-reporter.py) shows the request format.

### Stage GTFS schedules

In the XACT public bus configuration widget, choose **Import → GTFS ZIP file from this computer** to upload a ZIP from Downloads (up to 25 MB). XACT stages the archive in the directory shared with the bus app; the app parses it into its own database. You can also fetch a configured HTTPS feed, or stage a local ZIP from the command line:

```sh
./start-public-bus-app.sh -import /path/to/google_transit.zip
./start-public-bus-app.sh
```

The launcher still checks scoped NATS credentials for the `-import` command. Review the staged dataset in the XACT public bus configuration widget and activate it there. For browser uploads, configure XACT server `PUBLIC_BUS_IMPORT_DIR` to the same absolute directory used by the app. The app defaults to `./data/imports` for staged local archives. The [operator guide](docs/public-bus-operations.md) explains feed configuration, route selection, activation, and rollback.

### Demo data and map

For a live TransLink demo, run the app with `PUBLIC_BUS_ENVIRONMENT=demo`, configure an enabled TransLink source, and run `start-translink-adapter.sh` with `TRANSLINK_API_KEY` and its own scoped NATS credentials (`NATS_USER=app:translink` in the example manifest). The repeatable simulator uses `go run ./cmd/simulator -gtfs /path/to/google_transit.zip` with an enabled simulator source and its own scoped NATS credentials. Each process needs its designated service account; the launch scripts load the shared `.env`, so use separate process environments when their credentials differ.

In XACT, add Area Map icon layers for `PUBLIC_BUS.PUBLIC_BUS_STOP.*` and `PUBLIC_BUS.*`, and a route layer for `PUBLIC_BUS.PUBLIC_BUS_ROUTE.*`; prefix those patterns with `<zone>.` when `XACT_ZONE` is set. The app builds stops and route paths from the active GTFS dataset in its database at startup and after widget edits. Route and stop labels include the GTFS agency name. Stops use GTFS coordinates and can show `display.arrivals_html` in an HTML Widget at higher zoom. Vehicles use `meta.lat` and `meta.lon`. See the [map setup](docs/public-bus-operations.md#phone-reporters-and-map) for details.

## Android driver app

The Flutter [public bus driver app](mobile/README.md) provides driver identification, bus/route/departure selection, a position and route map, start/end controls, periodic GPS reporting and early/late feedback. Shared mobile components live in `mobile/packages/fleet_mobile` for future minibus and delivery apps. See the mobile guide for enrollment, HTTPS setup, Android builds and offline behavior.

## Legacy fleet drivers

`legacy-start-driver.sh` is for the older generic fleet and minibus telemetry demos. Pass the driver name explicitly; its default `public-bus` target now points to the current application and does not prepare that application's scoped credentials.

| Driver | Start command | Default port | Simulator kind |
| --- | --- | --- | --- |
| Generic fleet | `./legacy-start-driver.sh fleet-tracking` | 8090 | `fleet` |
| Minibus | `./legacy-start-driver.sh minibus` | 8092 | `minibus` |

The legacy launcher needs `FLEET_INGEST_TOKEN` and `NATS_INTERNAL_PASSWORD`. It can create `.env` with a random ingest token when no file exists, and it can read the NATS password from `../XACT/server/.env` or `XACT_ENV_FILE`. `XACT_TENANT` defaults to `default`. These drivers accept one vehicle report at a time at `POST /api/telemetry` with `Authorization: Bearer <FLEET_INGEST_TOKEN>`. They publish `meta.lat`, `meta.lon`, `meta.orientation` and status tags to XACT, and keep vehicle state in memory.

`start-simulator.sh` is also a legacy wrapper. Its default `public_bus` mode now requires a GTFS archive and scoped NATS credentials, so select `fleet` or `minibus` when using it with a legacy driver. For example:

```sh
./start-simulator.sh -kind fleet -url http://127.0.0.1:8090
```

The simulator follows illustrative routes through Roseau, Dominica; they are not verified public bus routes. The current public bus app uses the GTFS simulator described above.

## Verify

```sh
go test ./...
```
