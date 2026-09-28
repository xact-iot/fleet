# Public bus database schema proposal

Status: earlier design proposal for the [next public-bus phase](public-bus-next-phase.md), 28 September 2026. See the [implemented schema](public-bus-database-implemented.md) for the database actually created. This proposal includes later-phase tables that are not migrated.

## Connection and portability

`PUBLIC_BUS_DATABASE_URL` selects the adapter:

```dotenv
# Embedded development installation; path resolved from the application working directory.
PUBLIC_BUS_DATABASE_URL=sqlite:./data/public-bus.db

# Alternative: separate database on the PostgreSQL server used by XACT.
# Replace connection values and configure certificate trust for the deployment.
PUBLIC_BUS_DATABASE_URL=postgres://bus_user:REDACTED@localhost:5432/public_bus?sslmode=verify-full
```

Use `database/sql` repositories with dialect-specific migrations/placeholders. The database role owns only the bus database. API keys and NATS passwords stay in environment/secret configuration, not these tables. Do not log connection passwords.

Portable conventions:

- Application-generated UUIDs stored as text; GTFS IDs are text, preserving leading zeros and case.
- Timestamps are UTC Unix milliseconds in `BIGINT`; local service dates are ISO `YYYY-MM-DD` text. GTFS schedule times are integer elapsed seconds and can exceed 86,400.
- `BOOL` below means constrained integer `0/1` in SQLite and boolean in PostgreSQL. Coordinates/distances use real/double precision. JSON diagnostic payloads are validated text so SQLite JSON extensions and PostgreSQL JSONB are not required.
- Empty optional IDs become SQL NULL; missing values are not zero. Nullable fields are marked `?` below. All others are required unless a default is stated.
- All tenant/zone scope is attached to a `feed_source`; one application instance serves one configured scope initially. Every API query is scoped through that source, including job/archive lookups.
- SQLite: foreign keys enabled on every connection, WAL on a local disk, busy timeout, one serialized writer and batched imports. PostgreSQL: bounded pool, transactions and locking around source activation. Do not use a SQLite file shared by multiple hosts.
- Do not use PostgreSQL-only arrays, GIS extensions or partitioning for required behavior. Keep coordinate indexes optional until measured.

## Relationships

```mermaid
erDiagram
  feed_source ||--o{ dataset : versions
  feed_source ||--o{ import_job : imports
  feed_source ||--o{ telemetry_source : accepts
  telemetry_source ||--o{ telemetry_inbox : receives
  feed_source ||--o{ vehicle_assignment : assigns
  dataset ||--o{ agency : contains
  agency ||--o{ route : operates
  dataset ||--o{ stop : contains
  dataset ||--o{ service : contains
  service ||--o| service_calendar : weekly
  service ||--o{ service_exception : exceptions
  route ||--o{ trip : runs
  service ||--o{ trip : schedules
  shape ||--o{ shape_point : geometry
  shape o|--o{ trip : follows
  trip ||--o{ stop_time : visits
  stop ||--o{ stop_time : receives
  trip ||--o{ frequency : repeats
  feed_source ||--o{ route_override : selects
  feed_source ||--o{ stop_override : configures
  feed_source ||--o{ device_binding : maps
  feed_source ||--o{ stop_route_slot : assigns
```

Imported tables use dataset-scoped compound keys. When a foreign key refers to another imported table, it always includes `dataset_id`; this prevents accidentally joining different feed versions. Overrides and device mappings intentionally survive dataset replacement.

## Control and import tables

| Table | Columns | Keys and constraints |
| --- | --- | --- |
| `schema_migration` | `version INTEGER`, `applied_at_ms BIGINT`, `checksum TEXT` | PK `version`; migrations run once under an adapter-appropriate lock |
| `feed_source` | `id TEXT`, `tenant TEXT`, `zone TEXT` (empty means unzoned), `name TEXT`, `provider TEXT`, `static_url TEXT`, `active_dataset_id TEXT?`, `previous_dataset_id TEXT?`, `config_revision BIGINT` default 0, `enabled BOOL`, `created_at_ms BIGINT` | PK `id`; unique `(tenant, zone, name)`; provider identifies the static configuration source (`translink` for demos or the production operator); URL is non-secret and server configured |
| `dataset` | `id TEXT`, `source_id TEXT`, `sha256 TEXT`, `selection_hash TEXT`, `import_selection_json TEXT`, `feed_version TEXT?`, `publisher_name TEXT?`, `publisher_url TEXT?`, `language TEXT?`, `feed_start_date TEXT?`, `feed_end_date TEXT?`, `downloaded_at_ms BIGINT`, `validated_at_ms BIGINT?`, `status TEXT`, `validation_summary_json TEXT`, `source_etag TEXT?`, `source_last_modified TEXT?` | PK `id`; FK `source_id`; unique `(source_id, sha256, selection_hash)` and `(source_id, id)`; selection hash includes normalized route/type selection and importer schema version; status `staging/ready/invalid/retired`; active status comes from the source pointer |
| `import_archive` | `id TEXT`, `source_id TEXT`, `origin TEXT`, `staged_by_actor_id TEXT?`, `storage_key TEXT`, `byte_count BIGINT`, `sha256 TEXT`, `created_at_ms BIGINT`, `expires_at_ms BIGINT?` | PK `id`; FK source; origin `download/local`; actor absent for scheduled fetch; application-owned storage key, never a client-provided path |
| `import_job` | `id TEXT`, `source_id TEXT`, `archive_id TEXT?`, `dataset_id TEXT?`, `actor_id TEXT`, `request_id TEXT`, `status TEXT`, `progress_rows BIGINT`, `created_at_ms BIGINT`, `started_at_ms BIGINT?`, `finished_at_ms BIGINT?`, `error_code TEXT?`, `diagnostics_json TEXT` | PK `id`; scoped FKs; unique `(source_id, actor_id, request_id)`; status `queued/running/succeeded/failed/interrupted`; diagnostics bounded |
| `mutation_result` | `source_id TEXT`, `actor_id TEXT`, `request_id TEXT`, `operation TEXT`, `request_hash TEXT`, `result_json TEXT`, `created_at_ms BIGINT` | PK `(source_id, actor_id, request_id)`; different request bodies cannot reuse an ID; retained through the supported retry window |
| `config_audit` | `id TEXT`, `source_id TEXT`, `revision BIGINT`, `actor_id TEXT`, `operation TEXT`, `before_json TEXT`, `after_json TEXT`, `created_at_ms BIGINT` | PK `id`; source FK; index `(source_id, revision)`; no secrets in payloads |

Enforce that active/previous dataset pointers belong to their source using compound FKs `(id, active_dataset_id)` and `(id, previous_dataset_id)` referencing `dataset(source_id, id)`. Create the cyclic relationship with adapter-specific DDL or equivalent constraint-safe creation ordering. Add `(source_id,id)` unique keys to scoped job/archive tables where compound references need them. Scope checks must exist in the database/repository, not only the widget.

Downloads and locally staged archives are owned by the application; there is no XACT upload record or relay. Authenticate/authorize before serving a job or idempotency result. Do not store session credentials in these tables or include them in request hashes; hash the operation and business payload. The verified actor comes from XACT session validation, never widget JSON.

Source activation uses a compare-and-swap on `config_revision`. Load/validate the target before commit; atomically update pointers, revision, audit/idempotency result and reconciliation task. The runtime swaps its immutable snapshot after commit. On process failure, startup reloads the committed pointer and finishes reconciliation.

## Imported GTFS subset

Notation: `D` below expands to `dataset_id TEXT NOT NULL`, FK `dataset(id)`.

| Table / file | Columns | Keys / relationships |
| --- | --- | --- |
| `agency` / `agency.txt` | `D`, `agency_id TEXT`, `name TEXT`, `url TEXT`, `timezone TEXT`, `language TEXT?` | PK `(dataset_id, agency_id)`; if a single-agency feed omits ID, assign a reserved internal ID consistently |
| `stop` / `stops.txt` | `D`, `stop_id TEXT`, `code TEXT?`, `name TEXT`, `description TEXT?`, `lat REAL?`, `lon REAL?`, `location_type INTEGER` default 0, `parent_station_id TEXT?`, `wheelchair_boarding INTEGER?` | PK `(dataset_id, stop_id)`; parent FK `(dataset_id,parent_station_id)` to stop; boarding stops require valid coordinates |
| `route` / `routes.txt` | `D`, `route_id TEXT`, `agency_id TEXT`, `short_name TEXT?`, `long_name TEXT?`, `description TEXT?`, `route_type INTEGER`, `color TEXT?`, `text_color TEXT?` | PK `(dataset_id, route_id)`; agency FK; at least one display name |
| `service` / derived calendar IDs | `D`, `service_id TEXT` | PK `(dataset_id, service_id)`; populate from calendar and exception records so exceptions-only service is valid |
| `service_calendar` / `calendar.txt` | `D`, `service_id TEXT`, `monday BOOL`, `tuesday BOOL`, `wednesday BOOL`, `thursday BOOL`, `friday BOOL`, `saturday BOOL`, `sunday BOOL`, `start_date TEXT`, `end_date TEXT` | PK/FK `(dataset_id, service_id)` to service; date range valid; a service may have no weekly row |
| `service_exception` / `calendar_dates.txt` | `D`, `service_id TEXT`, `service_date TEXT`, `exception_type INTEGER` | PK `(dataset_id, service_id, service_date)`; service FK; exception type 1 (add) or 2 (remove) |
| `shape` / derived shape IDs | `D`, `shape_id TEXT` | PK `(dataset_id, shape_id)` |
| `shape_point` / `shapes.txt` | `D`, `shape_id TEXT`, `sequence INTEGER`, `lat REAL`, `lon REAL`, `source_distance REAL?`, `distance_m REAL?` | PK `(dataset_id, shape_id, sequence)`; shape FK; source distance units must not be assumed to be metres; derived distance is explicitly metres |
| `trip` / `trips.txt` | `D`, `trip_id TEXT`, `route_id TEXT`, `service_id TEXT`, `headsign TEXT?`, `short_name TEXT?`, `direction_id INTEGER?`, `block_id TEXT?`, `shape_id TEXT?`, `wheelchair_accessible INTEGER?`, `bikes_allowed INTEGER?` | PK `(dataset_id, trip_id)`; route/service/optional shape FKs; direction nullable or 0/1 |
| `stop_time` / `stop_times.txt` | `D`, `trip_id TEXT`, `stop_sequence INTEGER`, `stop_id TEXT`, `arrival_seconds INTEGER?`, `departure_seconds INTEGER?`, `stop_headsign TEXT?`, `pickup_type INTEGER` default 0, `drop_off_type INTEGER` default 0, `timepoint INTEGER?`, `source_shape_distance REAL?` | PK `(dataset_id, trip_id, stop_sequence)`; trip and stop FKs; times nonnegative when present; repeated stop IDs allowed |
| `frequency` / `frequencies.txt` | `D`, `trip_id TEXT`, `start_seconds INTEGER`, `end_seconds INTEGER`, `headway_seconds INTEGER`, `exact_times INTEGER` default 0 | PK `(dataset_id, trip_id, start_seconds)`; trip FK; end greater than start, headway positive, exact flag 0/1 |

Validate timetable ordering with explicit handling of optional intermediate times. Preserve NULL source times and compute interpolated values in derived runtime state with provenance. Do not clamp after-midnight times into a SQL time-of-day type. Translate them using the agency timezone and tested service-day semantics.

Import only selected fixed-stop bus services and their dependency closure. If required features fall outside the retained schema, activation must warn/block the affected selected service; the table list is not a claim of support for every GTFS extension. Source definitions: [GTFS Schedule](https://gtfs.org/documentation/schedule/reference/).

## Operator settings and stable XACT identities

| Table | Columns | Keys / behavior |
| --- | --- | --- |
| `source_bus_type` | `source_id TEXT`, `route_type INTEGER` | PK `(source_id,route_type)`; explicit allowlist; initial type 3 |
| `route_override` | `source_id TEXT`, `route_id TEXT`, `enabled BOOL`, `display_name TEXT?`, `updated_at_ms BIGINT` | PK `(source_id,route_id)`; logical GTFS ID, no FK to a particular dataset |
| `stop_override` | `source_id TEXT`, `stop_id TEXT`, `enabled BOOL`, `display_name TEXT?`, `lat REAL?`, `lon REAL?`, `updated_at_ms BIGINT` | PK `(source_id,stop_id)`; coordinate override either both supplied or both absent |
| `device_binding` | `source_id TEXT`, `entity_kind TEXT`, `external_id TEXT`, `xact_device_type TEXT`, `xact_device_id TEXT`, `active BOOL`, `last_seen_dataset_id TEXT?`, `updated_at_ms BIGINT` | PK `(source_id,entity_kind,external_id)`; unique `(source_id,xact_device_type,xact_device_id)`; entity kind `stop/vehicle`; dataset FK scoped to source |
| `stop_route_slot` | `source_id TEXT`, `stop_id TEXT`, `route_id TEXT`, `slot_no INTEGER`, `active BOOL`, `updated_at_ms BIGINT` | PK `(source_id,stop_id,route_id)`; unique `(source_id,stop_id,slot_no)`; slot positive; do not reassign a retired slot to another route |
| `reconcile_task` | `id TEXT`, `source_id TEXT`, `revision BIGINT`, `status TEXT`, `created_at_ms BIGINT`, `finished_at_ms BIGINT?`, `error_code TEXT?` | PK `id`; unique `(source_id,revision)`; resumes device reconciliation after activation/restart |
| `device_sync_state` | `source_id TEXT`, `xact_device_type TEXT`, `xact_device_id TEXT`, `desired_revision BIGINT`, `ack_revision BIGINT?`, `desired_hash TEXT`, `ack_hash TEXT?`, `last_ack_at_ms BIGINT?`, `retry_at_ms BIGINT?`, `last_error TEXT?` | PK `(source_id,xact_device_type,xact_device_id)`; snapshot hash distinguishes changing ETA values within one configuration revision |

Every table above has a source FK. A stable deterministic encoding/hash plus stored mapping produces XACT-safe IDs no longer than the current 64-character fleet limit; enforce uniqueness and fail safely on collision. Preserve the original external ID. Retired overrides/mappings remain visible as orphaned configuration, not silently attached to unrelated new IDs.

Serving-route membership is derived from `stop_time -> trip -> route`; no manually maintained stop/route join table is required. `stop_route_slot` is a presentation identity mapping, not the source of schedule truth. A cached membership index may be rebuilt per dataset for performance.

## Telemetry sources and production assignments

`feed_source` identifies schedule/configuration scope; it is not a live producer. The independent programs in [public-bus-input-contract.md](public-bus-input-contract.md) register as telemetry sources mapped to that scope. These application tables contain no XACT-specific bus schema additions.

| Table | Columns | Keys / behavior |
| --- | --- | --- |
| `telemetry_source` | `id TEXT`, `source_id TEXT`, `name TEXT`, `kind TEXT`, `purpose TEXT`, `credential_ref TEXT`, `enabled BOOL`, `max_live_age_seconds INTEGER`, `created_at_ms BIGINT` | PK `id`; FK source; kind `mobile/translink/simulator/replay`; purpose `production/demo/test`; credential reference is not the secret; unique `(source_id,id)` |
| `vehicle_input_binding` | `source_id TEXT`, `vehicle_id TEXT`, `telemetry_source_id TEXT`, `external_vehicle_id TEXT`, `enabled BOOL`, `authority_revision BIGINT` | PK `(source_id,vehicle_id)` establishes one authoritative position source; unique `(telemetry_source_id,external_vehicle_id)`; scoped source FK; source switch is an audited operation |
| `vehicle_assignment` | `id TEXT`, `source_id TEXT`, `vehicle_id TEXT`, `reporter_id TEXT`, `dataset_id TEXT?`, `trip_id TEXT?`, `service_date TEXT?`, `instance_start_seconds INTEGER?`, `valid_from_ms BIGINT`, `valid_to_ms BIGINT?`, `assigned_by_actor_id TEXT`, `revision BIGINT` | PK `id`; source FK; optional dataset/trip FKs must be scoped to source; timed vehicle/reporter authorization with optional trip instance; repository prevents overlapping conflicting assignments transactionally |
| `telemetry_inbox` | `telemetry_source_id TEXT`, `event_id TEXT`, `producer_epoch TEXT`, `sequence_no BIGINT`, `observed_at_ms BIGINT`, `received_at_ms BIGINT`, `payload_hash TEXT`, `payload_json TEXT`, `processing_status TEXT` | PK `(telemetry_source_id,event_id)`; source FK; accepted event journal supports retry/restart recovery; no session or device secrets in payload |

Source credentials and phone enrollment are managed by the application's credential layer or generic XACT facilities; do not use one global mobile token in production. Registered identity determines allowed organisation, source and vehicles. The data-source purpose is authoritative server configuration, never inferred only from a producer-supplied flag. Event envelopes preserve both live source identity and immutable schedule references when available.

Set a bounded offline/retry window, initially 24 hours, and retain deduplication records at least that long; older events are explicitly rejected or handled by a separate history import. Journal compaction must retain identifiers/hashes through the retry window and any unprocessed work. After restart rebuild current state from valid journal entries and expire by observation time; historical buffered reports do not become live because their receipt time is new. Apply only complete source snapshots. Define source/stream ordering and snapshot chunk manifests in the implementation migration.

## Runtime state and observation history

Live vehicle snapshots, trip updates and arrival queues are initially memory-resident, keyed by `(dataset_id, trip_id, service_date, start_time, stop_sequence)` as appropriate. Keep source observation time, receive time, provenance and expiry separately. On restart, reload configuration/assignments, recover accepted unprocessed journal events, clear stale published arrivals, and rebuild from fresh observations. Do not treat a saved arrival queue as current truth.

Persist reconciliation status and mutation outcomes; do not put every countdown tick into SQLite. `device_sync_state` is updated on meaningful acknowledgements with bounded/coalesced writes. Bounded observations and prediction samples are required from the phone-compatible baseline to evaluate its accuracy. Aggregated historical models remain Stage 6:

| Table | Principal columns and keys | Purpose |
| --- | --- | --- |
| `stop_observation` | PK `id`; `source_id`, `telemetry_source_id`, `purpose`, `dataset_id`, `trip_id`, `service_date`, `instance_start_seconds`, `stop_sequence`, `stop_id`, `vehicle_id`, `arrival_earliest_ms?`, `arrival_latest_ms?`, `departure_earliest_ms?`, `departure_latest_ms?`, `quality`, `observed_at_ms`; unique trip-instance/visit identity | Observed intervals with uncertainty; never fabricated exact arrivals from sparse GPS |
| `prediction_sample` | PK `id`; source/telemetry source/purpose/dataset/trip instance/stop sequence, `issued_at_ms`, `predicted_at_ms`, `method`, `model_version?`, `freshness_seconds` | Evaluate predictions made before the arrival against later observations |
| `segment_stat` | PK `(source_id, pattern_hash, from_sequence, to_sequence, day_class, time_bucket, model_version)`; `sample_count`, `median_seconds`, `p90_seconds`, `updated_at_ms` | Pattern-aware travel model; shape/ordered-stop changes create a new pattern hash |

Add scoped FKs and indexes in those migrations. Use a nonnullable instance-start sentinel for ordinary scheduled trips in unique keys; do not rely on nullable unique-key behavior. Store dwell models with the same day/time conditioning. Proposed retention: raw observations and prediction samples 30 days, aggregates 180 days; make both configurable and assess volume during the baseline pilot. Exclude demo/simulator observations and provider predictions from production training; source provenance must remain available after journal compaction. Retain datasets referenced by observations until history is purged or archived.

## Indexes and transaction rules

Required indexes beyond primary/unique keys:

```text
route(dataset_id, route_type, short_name)
trip(dataset_id, route_id, service_id)
trip(dataset_id, service_id)
stop_time(dataset_id, stop_id, trip_id, stop_sequence)
service_exception(dataset_id, service_date, service_id)
import_job(source_id, status, created_at_ms)
import_archive(source_id, expires_at_ms)
device_binding(source_id, active)
stop_route_slot(source_id, stop_id, active)
device_sync_state(source_id, retry_at_ms)
telemetry_source(source_id, enabled)
vehicle_assignment(source_id, vehicle_id, valid_from_ms)
telemetry_inbox(telemetry_source_id, processing_status, received_at_ms)
```

The stop-time primary key already supports ordered trip traversal. Build an in-memory stop/date index after dataset load so ETA ticks do not scan all stop times. Benchmark query plans and full-feed import on both adapters before adding indexes that increase import cost.

A download job can exist before its archive row is available; after the fetch, link the scoped archive ID and preserve its hash/provenance. Archive cleanup must not delete a file used by a running job.

Import batches write only the staging dataset. Validate before activation; failed batches leave a failed job and discardable staging rows. Activation is a short transaction; no network call occurs inside it. Acquire a source lock or revision compare-and-swap to serialize concurrent activation/override updates. Only one runtime leader publishes a given source in this phase; SQLite deployment is single process.

Database commit and XACT publication are not one distributed transaction. The committed desired revision plus reconciliation tasks provides eventual synchronization; expose `active revision` and `XACT synchronized revision` separately. On reconnect regenerate complete desired snapshots, including inactive/invalid flags that clear obsolete display values. Retry failed acknowledgements with bounded backoff.

Delete datasets only when they are neither active, previous, needed for in-flight service days, referenced by retained history, nor used by a running job. Restrict pointer/history deletions; imported child rows may cascade when safe. Keep identity maps and audit independently of dataset cleanup. Back up SQLite with a consistent backup mechanism and PostgreSQL with standard database backups; prove configuration restore before development cutover.
