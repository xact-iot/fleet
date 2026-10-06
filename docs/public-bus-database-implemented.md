# Public bus application database (implemented schema)

The public bus application owns this database independently of XACT. `PUBLIC_BUS_DATABASE_URL` chooses `sqlite:./data/public-bus.db` or a `postgres://`/`postgresql://` connection string to a **different database** from XACT. The schema is created by `internal/busconfig/store.go`. One database is bound to one `tenant/scope`; `configuration.scope` rejects accidental reuse by another scope. SQLite runs with WAL, foreign keys and one connection. PostgreSQL uses the same logical schema with `BYTEA` instead of `BLOB` and positional parameters. Timestamps use UTC Unix milliseconds, dates use `YYYY-MM-DD`, and IDs are text.

| Table | Columns and keys | Purpose |
| --- | --- | --- |
| `schema_migration` | `version` PK, `applied_at_ms` | Schema version 1 record. |
| `configuration` | `id` PK fixed to 1, `revision`, `active_dataset`, `previous_dataset`, `scope` | Active schedule pointer, rollback pointer and optimistic configuration revision. |
| `dataset` | `id` PK, `sha256`, `selection_hash`, `version`, `start_date`, `end_date`, `imported_at_ms`, `summary`, `content` (`BLOB`/`BYTEA`); unique `(sha256, selection_hash)` | Immutable validated GTFS subset, gzip-compressed JSON. The content holds agencies, bus routes, stops, trips and stop times, calendars and exceptions, shapes and exact frequencies. A different route selection creates a distinct dataset. |
| `config_value` | `(kind,id)` PK, `data` | JSON source, reporter, assignment, route override and stop override settings. |
| `import_job` | `id` PK, `status`, `actor`, `created_at_ms`, `updated_at_ms`, `dataset_id`, `error`, `request_json` | Asynchronous direct-feed or staged-archive import status. |
| `mutation_result` | `(actor,request_id)` PK, `request_hash`, `result_json` | Idempotent, revision-checked configuration mutations. |
| `config_audit` | `id` PK, `revision`, `actor`, `operation`, `created_at_ms`, `data` | Auditable configuration changes. |
| `stop_route_slot` | `(stop_id,route_id)` PK, unique `(stop_id,slot_no)`, `slot_no>0`, `active` | Stable `route1`, `route2` etc. tag assignment for shared stops. Retired slots are not reassigned to another route. |
| `telemetry_inbox` | `(source_id,event_id)` PK, `observed_at_ms`, `received_at_ms`, `payload_hash`, `payload_json`; index on `received_at_ms` | Atomic deduplication journal for input batches and events. Source and batch IDs are checked against hashes on retry; only newly inserted events affect live state. Trip completion decisions commit in the same transaction. Dynamic telemetry is not replayed on startup. |
| `device_sync_state` | `(device_type,device_id)` PK, `desired_json`, `desired_hash`, `ack_hash`, `last_ack_at_ms`, `last_error` | Desired XACT snapshots, acknowledged hash and retry state. The application does not require a distributed SQL/XACT transaction. |
| `observation` | `id` PK, `source_id`, `purpose`, `kind`, `observed_at_ms`, `data`; index on `observed_at_ms` | Bounded raw observation history with source provenance for later accuracy analysis. |

`dataset.content` is a compressed, validated snapshot rather than normalized GTFS SQL tables. The three widget tabs query its decoded stops, routes and schedule through the application. This simplifies atomic activation of a weekly feed and keeps SQLite and PostgreSQL behavior aligned. A future schema can normalize hot timetable indexes if full-feed profiling calls for it. The earlier [schema proposal](public-bus-database-schema.md) contains additional planned tables and is **not** a description of the migrations currently applied.

Importing stages an immutable dataset. Activation changes the pointer and revision in a transaction; startup reloads the committed pointer and reconciles XACT devices. Raw journal records expire after 48 hours, while input rejects observations older than 24 hours. Observations expire after 30 days. Historical segment statistics and learned travel-time models remain a later phase requiring field data. Back up the bus database separately from XACT, and keep API keys, phone tokens and NATS passwords in environment or restricted bootstrap files rather than dataset content.


Trip lifecycle completion watermarks use `config_value` with kind `trip_completion` and an ID containing dataset and trip-instance identity. They retain the trip reference and completion time, without restoring positions. Lifecycle outcomes are recorded in `observation` with kind `lifecycle`. A bus row in `device_sync_state` that is absent from current live snapshots represents an RTDB device queued for deletion; the row is removed only after XACT acknowledges deletion. New live sessions use new device names.
