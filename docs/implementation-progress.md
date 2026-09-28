# Public bus implementation progress

Scope: implement next-phase stages 1–5, with standalone demo sources and phone-compatible input. Historical-model training/native phone packaging require field observations and remain the later milestones described in the plan.

- [x] GTFS model, validated import and service-time resolution
- [x] SQLite/PostgreSQL configuration, activation, audit and input journal
- [x] Common input pipeline, standalone TransLink adapter, simulator and phone ingress
- [x] Trip matching, arrival calculation and XACT stop/vehicle snapshots
- [x] Generic XACT application registration, scoped NATS access and live session authorization (review patch prepared; application to XACT awaits approval)
- [x] Three-tab configuration plugin using current dashboard theme
- [x] Launchers, installation, reference phone client and operator documentation
- [x] Unit and integration tests, real static/realtime feed checks, full-feed ETA benchmark, XACT server/UI builds; visual browser check unavailable in this session

Existing changes to preserve: fleet requirements document and previous planning docs; XACT public-dashboard files, map-widget.ts, store.ts and their tests were modified before implementation began.
