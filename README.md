# Fleet tracking POC

The POC sends simulated vehicles through standalone Go drivers into XACT. **XACT's standard Area Map widget is the only map UI.** The drivers serve no website or vehicle feed; their HTTP interface accepts mobile telemetry.

The new public bus application is in `cmd/public-bus`; its [operator guide](docs/public-bus-operations.md), [implemented database schema](docs/public-bus-database-implemented.md) and [shared input contract](docs/public-bus-input-contract.md) describe GTFS configuration, phone telemetry, ETA boards and standalone TransLink/simulator demo sources. Generic XACT integration is prepared as a separate review patch. The existing POC driver and scripts below still run independently.

## Run with XACT

XACT's NATS server must be reachable from the driver. Start XACT first, then run these commands in separate terminals:

```sh
./start-driver.sh
./start-simulator.sh
```

The scripts run from any working directory. Either script creates an ignored `.env` with a random `FLEET_INGEST_TOKEN` if needed; both use that token. The driver uses `NATS_INTERNAL_PASSWORD` from the environment or from the sibling `../XACT/server/.env` file. Set `XACT_ENV_FILE` to use a different XACT configuration file. XACT binds NATS to `127.0.0.1:4222` by default.

To connect to XACT on another host or use another organisation, set `NATS_URL` and `XACT_TENANT` in `.env` or the environment. For example:

```sh
export NATS_URL=nats://127.0.0.1:4222
export XACT_TENANT=default
./start-driver.sh
```

The routes are illustrative corridors through Roseau, Dominica, not verified public bus routes. The simulator posts to the public bus driver's `http://localhost:8091/api/telemetry`. Port 8091 has no map page.

In XACT, add a device layer to a standard **Area Map** widget. Use the path pattern `PUBLIC_BUS.*` for the current organisation, or `<zone>.PUBLIC_BUS.*` if `XACT_ZONE` is set. Use the built-in icon item type. XACT places devices using `meta.lat` and `meta.lon`. Configure icon rules using `meta.online` and `status.problem` if you want stale and problem states to have distinct icons. `meta.orientation` is available as a north-referenced value from 0 to 360 degrees.

| Driver | Command | Default port | Simulator `-kind` |
| --- | --- | --- | --- |
| Generic fleet | `./start-driver.sh fleet-tracking` | 8090 | `fleet` |
| Public bus | `./start-driver.sh` | 8091 | `public_bus` |
| Minibus | `./start-driver.sh minibus` | 8092 | `minibus` |

`start-simulator.sh` defaults to 20 public buses at `http://127.0.0.1:8091`. Set `FLEET_LISTEN_ADDR` to change a driver's listening address. Set `SIMULATOR_URL`, `SIMULATOR_KIND`, or `SIMULATOR_COUNT` for other drivers, or pass the simulator's flags to the script. Use `FLEET.*` or `MINIBUS.*` as the XACT device layer pattern for those drivers.

## Mobile telemetry API

The only vehicle endpoint is `POST /api/telemetry` with `Authorization: Bearer <FLEET_INGEST_TOKEN>` and JSON such as:

```json
{
  "id": "BUS-01",
  "kind": "public_bus",
  "lat": 15.301,
  "lon": -61.386,
  "speed_kph": 24,
  "heading": 90,
  "status": "in_service",
  "problem": false,
  "observed_at": "2026-09-26T12:00:00Z"
}
```

`heading` is optional. The driver derives orientation from successive positions when it is omitted. North is 0 or 360 degrees, east 90, south 180, and west 270. Device IDs must contain only letters, digits, `_`, or `-`. `GET /health` is provided for service monitoring.

The driver forwards each accepted report to XACT over NATS request/reply on `xact.internal.ingest_request.<tenant>[.zone.<zone>].<device-type>.<device-id>`. XACT confirms admission before the REST endpoint returns `204`. If NATS ingest fails, the endpoint returns `503`; an identical report can be retried. The driver projects moving vehicles once per second for up to ten seconds between phone reports and publishes a stale status when the last report is more than 30 seconds old.

XACT receives these tags:

| Group | Tags |
| --- | --- |
| `meta` | `lat`, `lon`, `orientation`, `online`, `ts`, `estimated` |
| `status` | `speed_kph`, `state`, `problem`, `stale`, `kind` |

`meta.ts` is the phone's report timestamp in Unix milliseconds; XACT's ingest event timestamp is the time the driver publishes the update. Vehicle state is in memory and resets on driver restart. `XACT_TENANT` defaults to `default`; `XACT_ZONE` is optional. `NATS_URL` defaults to `nats://127.0.0.1:4222`. `NATS_INTERNAL_PASSWORD` is required.

## Verify

```sh
go test ./...
```
