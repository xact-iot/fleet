# Mobile Fleet Tracking and Communications

A low-cost fleet monitoring platform that uses drivers' mobile phones instead of dedicated vehicle trackers. It targets smaller municipalities and operators with limited budgets and unreliable mobile connectivity.

## Current POC

Simulate about 20 vehicles on illustrative routes through a real city and show them in XACT's standard Area Map widget. XACT is the only UI. The POC does not include a separate website, mobile viewer, or custom map plugin.

### Drivers

The backend is written in Go as separate generic fleet, public bus, and minibus drivers that share telemetry processing code. Each driver exposes a REST endpoint for mobile devices to report vehicle ID, position, speed, optional heading, status, problem state, and observation time. The drivers do not serve a website or a public vehicle feed.

The driver validates reports and derives heading from consecutive positions when a device does not provide it. Orientation is measured clockwise in degrees: 0 or 360 is north, 90 east, 180 south, and 270 west. It projects moving vehicle positions between reports for a bounded interval and marks old locations as stale.

### XACT integration

Drivers publish accepted telemetry, projected positions, and stale transitions through XACT's native NATS request/reply ingest path. They report position and orientation in the `meta` tag group, including `meta.lat`, `meta.lon`, and `meta.orientation`. Speed, status, and problem indicators are reported in `status`.

The standard XACT Area Map widget reads `meta.lat` and `meta.lon` and can use status tags in its built-in icon rules. No XACT map plugin is required.

### Simulator

A standalone Go simulator sends realistic-looking location and speed reports for roughly 20 vehicles to a selected driver. Its routes are illustrative and need not match published bus routes.

## Later work

Production mobile reporter apps, route adherence, arrival estimates, emergency alarms, pickup requests, delivery schedules, and passenger communication can be specified separately. They are not part of this POC.
