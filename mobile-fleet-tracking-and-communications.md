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

Production mobile reporter apps, route adherence, emergency alarms, pickup requests, delivery schedules, and passenger communication can be specified separately. They are not part of this POC.

## Public Bus system

Flesh out the public bus driver module to manage the functions of the public bus fleet module.

In order to test with a realistic development system use the live data from Vancouver's Translink system
https://www.translink.ca/about-us/doing-business-with-translink/app-developer-resources/gtfs

This will mean replacing the bus simulator with a driver to read Translink data. The API key is in the .env file.

### Configuration widget

This is an XACT plugin widget.

Can import GTFS files. Read in the subset of data required by this project.
See corresponding data in GTFS format. https://gtfs.org/documentation/overview/

At a minimum
 - Captures Bus Stops
 - Captures Bus Routes
 - Captures Schedule

 Each class of capture should be a new tab in the widget.

 - Similar to XACT, either embedded SQLite or Postgresql can be used to store configuration data. An environment variable selects the connection string. The Postgresql server can be shared with XACT, but use a different database. 

 - Create a .md document showing the data base schema.

 - The communication between the config widget and the driver should preferably be via NATS messages, but consideration can be given to a REST API provided cross origin access and other security issues can be cleanly solved. 

### Bus stops

These are XACT devices shown on the map. The driver must build the stops according to the configuration. Each stop has tags that are shown in a HTML widget linked to an icon on the map, either by hover or zooming in. The tags are

route1
  |------- name
  |------- next bus arrival time minutes
  |------- 2nd bus arrival time minutes
  |------- 3rd bus arrival time minutes
route2 
  |------
  |------

More than one route only if the stop is shared by multiple routes

### Processing

Calculates and updates the bus arrival time tags for each bus stop. Investigate and describe the best way to do this, e.g. bus speed/distance calculations, historic travel time from last stop (adjusted for time of day, day of week), schedule etc