# Public bus implementation progress

Scope: implement next-phase stages 1–5, with standalone demo sources and phone-compatible input. Historical-model training/native phone packaging require field observations and remain the later milestones described in the plan.

- [x] GTFS model, validated import and service-time resolution
- [x] SQLite/PostgreSQL configuration, activation, audit and durable trip completions
- [x] Bounded runtime memory caches, background history/checkpoint batches and best-effort input acceptance
- [x] Common input pipeline, standalone TransLink adapter, simulator and phone ingress
- [x] Trip matching, arrival calculation and XACT stop/vehicle snapshots
- [x] Apply tested generic XACT application registration, scoped NATS access and live session authorization patch; install widget and manifest
- [x] Four-tab configuration plugin using current dashboard theme
- [x] Launchers, installation, reference phone client and operator documentation
- [x] Unit and integration tests, real static/realtime feed checks, full-feed ETA benchmark, XACT server/UI builds
- [ ] Visual browser check and deployed end-to-end run (in-app browser unavailable; XACT patch not applied)

Existing changes to preserve: fleet requirements document and previous planning docs; XACT public-dashboard files, map-widget.ts, store.ts and their tests were modified before implementation began.
