# Public bus application input contract

Status: proposed implementation contract, not an implemented API. Companion to the [application plan](public-bus-next-phase.md) and [database schema](public-bus-database-schema.md).

## Independent programs

```text
GTFS-realtime feeds -> configured feed adapter ---+
                                                 |
Standalone simulator / replay -------------------+-> NATS -> Public bus application -> XACT
                                                 |
Production phones -> mobile HTTPS ingress --------+
```

The application owns GTFS configuration, authorization, vehicle/trip assignments, stop inference, ETA calculation, history and XACT devices. It downloads static GTFS archives directly. The standalone adapter owns only configured GTFS-realtime acquisition and translation. The simulator and adapter are testing/demo sources; neither is required or automatically started in production.

Feed executable: `cmd/gtfs-rt-adapter`, with a dedicated launcher. Retain `cmd/simulator` as a standalone executable and add a public-bus common-contract mode. Share schema/serialization code, not an in-process provider dependency: the public-bus application must compile and run without importing the feed client or requiring its API key.

Mobile ingress is part of the application deployment, hosted in its backend or deployed separately as needed. Phones initially use authenticated HTTPS with retryable batches. The ingress converts their reports into the same NATS input contract and waits for the application's acceptance reply. No bus-specific mobile endpoint is added to XACT. Direct mobile NATS could be considered later without changing the internal event types.

Demo/simulation producers send `X-Public-Bus-Key` in each NATS request. The key must match their source ID in the application’s `PUBLIC_BUS_INPUT_KEYS` JSON map from `.env`. The app derives their source policies at every startup without widget source configuration. Missing, incorrect, removed and cross-source keys are rejected before processing. Scoped NATS credentials remain required. These keys are only enabled in demo/test environments.

The core does not enumerate input producers. Registered sources have generic `id`, optional display `name`, `purpose`, `enabled`, `max_age_seconds` and `require_assignment` fields. Sources requiring assignments accept only non-deletion vehicle observations, enforce assignment-based vehicle/trip ownership and cannot submit snapshots. Other authorized sources can submit the common event and snapshot types. Production accepts only sources registered with `purpose=production`; scope and service credentials isolate demo producers. A legacy `kind` is retained as metadata; when an older phone source has no explicit assignment policy, loading `kind=mobile` preserves assignment enforcement. Provider attribution comes from feed metadata. Adapter credentials, acquisition settings and provider translation stay outside the core; `.env` may contain settings for multiple independently launched processes.

## Common observations and optional capabilities

"Same data" means a shared observation schema, identity model and processing path. Phones need not produce provider-derived network predictions.

| Event type | Required content | Source support |
| --- | --- | --- |
| `vehicle_observation` | Vehicle identity, observation timestamp, position; optional speed, bearing, accuracy, operating status and trip context | Required for all moving-vehicle sources |
| `trip_status` | Trip-instance reference, status and effective time | Optional adapter/simulator or authorized phone/operator report; includes cancellation only when explicitly known |
| `stop_observation` | Trip/visit reference, observed arrival/departure time or interval, method and quality | Optional explicit observations; application can derive these from positions |
| `arrival_prediction` | Trip/visit reference, predicted time or delay, timing kind, generation timestamp and expiry | Optional TransLink/demo input; never required from phones |
| `service_alert` | Scoped service references, active period, severity and text | Optional provider or authorized operator input; phones are not assumed to know network-wide alerts |
| `source_health` | Stream identity, latest successful collection and provider observation time, error state | Adapter/ingress/simulator health; heartbeat does not refresh old observations |

For predicted visits preserve stop sequence, stop ID, arrival/departure distinction, schedule relationship, explicit `NO_DATA`/skip state, timing-field presence and uncertainty. Keep GTFS trip-level delay, trip relationship, replacement stop lists and snapshot semantics when supported. The adapter must not silently reduce these to GPS points or infer missing values from protobuf zero defaults. Unsupported semantics are diagnosed and excluded from prediction display.

## Envelope

Each normalized event has:

| Field | Meaning |
| --- | --- |
| `schema_version` | Initial major version `1`; reject unsupported majors |
| `event_id` | Stable unique event ID within the registered producer; retries reuse it |
| `source_id` | Registered telemetry-source ID, bound to authenticated subject/credential |
| `producer_epoch`, `sequence_no` | Producer run/session and monotonic event ordering within that epoch; never sort random epochs to infer recency |
| `type` | One of the supported event types |
| `observed_at` | UTC time of measurement or prediction generation, not transport receipt time |
| `payload` | Type-specific data; optional fields retain absence |

The application stamps `received_at`. Organisation, allowed schedule source, source purpose (`production/demo/test`) and vehicle authority come from registration, not trusted payload claims. Adapter vehicle identifiers are source-qualified; explicit registration maps them to canonical application vehicles. Phone identity comes from device enrollment, which contains no permanent vehicle binding. The driver selects the bus for each trip; a current timed assignment authorizes that device to report for the selected bus and trip. Telemetry cannot report an arbitrary vehicle outside that assignment.

Illustrative normalized phone observation:

```json
{
  "schema_version": 1,
  "event_id": "01-phone-event-example",
  "source_id": "operator_mobile",
  "producer_epoch": "phone-session-example",
  "sequence_no": 42,
  "type": "vehicle_observation",
  "observed_at": "2026-09-28T15:01:08Z",
  "payload": {
    "vehicle_id": "BUS-01",
    "lat": 15.301,
    "lon": -61.386,
    "accuracy_m": 8,
    "speed_mps": 6.5,
    "bearing_deg": 90,
    "assignment_id": "assignment-example",
    "status": "in_service"
  }
}
```

Use metres, seconds and degrees in the contract; the adapter converts provider units and the application converts display units. A missing speed is not zero. Preserve GPS uncertainty and derivation provenance. Validate bounds, future clock skew and assignment validity at the time of observation. Old reports from a previous shift may qualify for history without authorizing the phone to report for that vehicle now.

Trip references can include schedule source, provider trip ID, service date, instance start time, route/direction and stop sequence when available. The application resolves them against an explicit dataset. A phone can send a server-issued assignment ID instead of GTFS identifiers. Ambiguous or missing trip context can still update an authorized vehicle position, but must not attach an ETA to a guessed trip. Add an operator assignment control to the configuration widget; secure mobile trip selection can be added with the mobile client.

## Subjects, acknowledgement and retry

Proposed application-owned subject:

```text
xact.app.v1.<tenant>.public_bus.<scope>.ingest.<source_id>
```

Register this subject template through generic XACT application/service facilities. Each producer can publish only to its assigned source/scope and receive replies in its own permitted inbox. The application checks the authenticated source binding and payload on receipt. Widget configuration commands use their separate request subjects and session permissions; ingestion uses source/device authorization rather than a human widget session on every GPS fix.

Send bounded batches via NATS request/reply. The initial encoded message target is at most 256 KiB and always below the deployment's configured payload limit. Every reply identifies accepted, duplicate and rejected event IDs with structured reasons. Batch size and outstanding requests are bounded so a feed cannot exhaust application memory.

Current implementation: acceptance follows validation and in-memory application; it does not promise durable receipt, saved history or XACT publication. Duplicate/conflicting IDs are checked in a bounded in-process hash cache (200,000 identities, at most 48 hours). New trip completion decisions remain durable before acknowledgment. Position/lifecycle history and device synchronization checkpoints are saved in the background every 30 seconds. See [runtime persistence](public-bus-operations.md#runtime-memory-and-persistence) for loss and recovery behavior. No exactly-once network delivery is assumed.

On timeout, producers retry the same event IDs with backoff. Phones retain pending batches locally until acknowledged. Propose a 24-hour accepted offline/retry window with explicit expiry; deduplication is best effort within the bounded cache and does not survive application restart. Records outside the window receive a structured rejection and are not silently counted as delivered. A successful source heartbeat cannot reset the observation timestamp of buffered data.

## Snapshot and ordering semantics

Provider full feeds may exceed one message. Use a source/stream-scoped snapshot ID, provider feed timestamp, chunk index/count and completion manifest/hash. The application assembles chunks in memory and activates a snapshot only when all chunks are validated and complete. Retried chunks are idempotent. Expire incomplete assemblies with bounded storage; after a failure the adapter can resend or fetch a new snapshot. A partially delivered feed cannot remove existing vehicles or predictions.

Preserve `full` versus `incremental` semantics, explicit deletions, feed entity identity and observation timestamp. Apply only newer valid state for each stream/entity. Source epochs distinguish producer restarts; application comparison uses observation/provider time plus known within-epoch ordering, with clock-skew checks. Treat equal-time conflicting observations deterministically and report them instead of selecting by transport arrival order.

Missing entities in a full vehicle snapshot become absent/stale according to the configured policy; that absence is not a trip cancellation. Explicit trip cancellations and skipped visits are separate state. For phones, omission from an uploaded batch means nothing about other vehicles or trips.

Accept delayed readings into bounded observation history where valid, but do not replace a newer live position with an older report or recompute a passenger countdown as though it were fresh. Recalculate only current predictions using valid current evidence. On an authority/source change, reset incompatible live state explicitly and preserve provenance.

## Production behavior and demo isolation

- Production starts with mobile sources and the operator's schedule. The application runs with no TransLink key, adapter, predictions or alerts.
- One configured source is authoritative for each canonical vehicle's position. Any comparison producer operates in a separate scope or shadow mode and cannot compete by sending a more recent timestamp.
- Simulator/replay output is marked from server-side registration and excluded from production training. Demo deployments use distinct scope and credentials; production refuses demo sources by default.
- A source outage degrades live vehicle freshness and arrival confidence while the application continues configuration and schedule-backed boards.
- The simulator must support positions-only operation, stop dwell, delays, repeated-stop routes, GPS noise, missing trip assignments, gaps, duplicates and buffered reconnect batches. Separate optional oracle/provider predictions from observations so ETA tests cannot consume their expected answers.

## Acceptance gates

1. Independently start/stop the adapter, simulator and application; producer failure does not terminate application services. Application configuration contains no TransLink realtime credential.
2. Feed equivalent observations from each producer through the common consumer; achieve the same matching and arrival behavior for the same input/clock.
3. Run an end-to-end phone-shaped scenario with every provider prediction and alert disabled. Confirm positions, assignments, stop inference, labelled ETA estimates, schedule fallback and next-three boards.
4. Retry after a timeout and restart after acknowledgement. Within a process, reject conflicting event IDs and incomplete snapshot activation. After restart, rebuild live state from fresh inputs; acknowledged live inputs may be lost or accepted again, while persisted completed trips remain closed.
5. Buffer a phone report during disconnection, receive a newer position, then replay the old report. Preserve the newer live position and retain the old observation only with its original timestamp/quality.
6. Reject unauthenticated devices, unassigned vehicles, forged source/tenant fields and demo producers in production scope. Revoke a device credential and verify denial on the next ingress request.
7. Pilot a reference phone reporter before backend sign-off. Native mobile background tracking, operating-system permissions, power use and field operations require their own production-readiness milestone; simulator success alone does not establish them.
