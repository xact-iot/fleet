# Public bus: active trips, arrivals and bus retirement

Status: implemented, 3 October 2026. The implementation follows this plan; see public-bus-operations.md for the deployed behavior, defaults and rollout steps. Terminal departure-without-dwell inference remains deferred; completion uses confirmed dwell. Operator correction of a completed instance is not exposed in this phase.

## Intended behavior

A driver phone reports positions for an enrolled vehicle and a server-authorized scheduled trip. The application determines the trip's route, progress, delay and upcoming stop arrivals, and detects sustained route deviations. When its trip is completed or it has supplied no usable new telemetry for one hour, the application deletes the bus device and its child tags from the RTDB and stops using it for live predictions. A new authorized trip with fresh telemetry creates a new RTDB device, potentially with a different device name. Enrollment, static schedules and historical observations remain in the public bus application database.

Production behavior is based on phone observations and the static schedule. TransLink remains a demo/test source. Neither automatic retirement nor arrival calculation depends on provider-specific status fields or full snapshots. Explicit driver completion and depot geofences are deferred. Ending a scheduled time window is not proof of having reached the destination, and losing contact is not proof of completion.

## Existing implementation and gaps

- `internal/publicbus/mobile.go` authenticates reporters, verifies assignment windows and replaces phone-supplied trip information with the server assignment.
- `internal/publicbus/rpc.go` checks trip existence, active service dates and overlapping vehicle assignments. The widget has a basic assignment editor.
- `internal/arrivals/engine.go` already matches GPS observations against trip geometry, estimates schedule delay, tracks passed stops and falls back to schedules when observations become stale. Matching currently rejects positions more than 100 m off the geometry without reporting a deviation. Frequency instances need consistent handling across progress, delay and board calculations.
- `internal/publicbus/publish.go` continues publishing all stored vehicles, marking old observations stale/offline. There is no trip lifecycle or one-hour eviction. Retirement updates mark absent devices inactive but preserve XACT nodes and their coordinates.
- `internal/publicbus/app.go` tracks last contact per source, which cannot determine whether an individual bus is inactive. The normal synchronization loop provides a place for timer-driven expiry.
- Dynamic telemetry is no longer replayed on startup. Static configuration and schedules load normally. XACT synchronization records remain available to retire previously published buses.
- XACT already has device deletion through the ingest REST API, including tenant/zone addressing and API-key authentication (`server/rtdb/ingest/rest/handler.go` and `server/rtdb/ingest/delete.go`). The fleet publisher currently exposes only NATS upserts; it needs an acknowledged deletion operation. Verify map handling of RTDB subtree deletion, including clusters and open cards. A new visibility condition is not needed for bus removal.

## 1. Establish the scheduled trip as the unit of activity

Use an immutable trip-instance identity containing dataset/version, trip ID, service date and start time where required for an exact frequency instance. Derive route ID, direction, headsign, stop sequence and geometry from the selected trip. Do not match against an entire route's combined branches or use a route ID alone as the schedule identity.

Extend assignment validation to normalize route information, reject conflicts and verify frequency start times. Retain service timezone, calendar exceptions and times beyond 24:00. Allow one active assignment per vehicle and prevent two production vehicles from owning the same trip instance unless that service model is explicitly supported. Keep reporter enrollment distinct from a trip assignment.

Improve the configuration widget to select a vehicle/reporter, route, service date and scheduled departure, then select the concrete trip instance. Continue using dispatcher-created assignments for this phase; automatic trip discovery and driver trip selection are later options. An assignment authorizes a trip but does not alone make the bus active: fresh telemetry is required.

Define handover when a vehicle begins its next authorized trip: clear the previous trip's live estimate and deviation state, preserve its recorded outcome and initialize the new trip. Assignment expiry or revocation ends eligibility for live service, with a distinct reason rather than a completed classification. Dataset changes revalidate assignments and clear incompatible live state.

Deliverable: a canonical vehicle-to-trip association shared by ingest, matching, arrival boards and publication.

## 2. Add a trip lifecycle and per-vehicle freshness

Represent assignment eligibility separately from operational state. Proposed states are awaiting telemetry, active, stale, completed and inactive. Record the last accepted advancing observation time, receipt time, progress, stop sequence, completion evidence and retirement reason per vehicle/trip instance.

Use two clocks and two thresholds:

| Rule | Proposed behavior |
| --- | --- |
| Live prediction freshness | Use the source freshness setting, initially 90 seconds. After it expires, mark the position stale and stop using its delay for live ETAs. Keep the last position visible with stale styling during the grace period. |
| Inactivity | After 60 minutes without an accepted newer observation, remove the bus from active publication. Calculate expiry from observation freshness rather than allowing an upload of hour-old data to refresh activity. |
| Terminal completion | Retire after the ordered-progress and terminal evidence rules in phase 4 are satisfied. |
| Assignment expiry/revocation | End live eligibility and remove the marker with an assignment-ended reason; do not assert physical trip completion. |

Duplicate batches, older timestamps, rejected observations and source heartbeats do not refresh the vehicle activity clock. A new current position can reactivate a timed-out vehicle if its assignment remains valid and its trip has not completed. A completed trip cannot reactivate through ordinary position updates; the next valid assignment or an audited operator correction is required.

For a fresh but low-accuracy position, keep communication freshness distinct from match confidence. It may establish that the phone is communicating without supplying a trustworthy ETA or completion/deviation evidence.

Run expiry even when no new input arrives. Use injected time for deterministic testing. Publish state transitions promptly, retaining the existing changed-tag and acknowledged retry behavior.

Persist only the minimal lifecycle decision metadata needed to prevent replay/reopening of completed instances, including the completion watermark and reason. Do not restore positions or ETA estimates on restart. Startup deletes previously published bus devices and waits for fresh observations; buffered old data remains eligible for historical recording but not live activation.

Deliverable: deterministic expiry and explicit completion/inactivity reasons, independent of TransLink.

## 3. Extend progress, delays and arrival estimates

Reuse and strengthen the existing arrival engine rather than adding a second calculator. Match positions to the assigned trip's shape, using stop geometry as a documented lower-confidence fallback when a shape is absent. Track ordered stop progress and remaining distance. Use stop order, prior progress, heading and plausible movement to resolve overlapping segments and loops; do not allow GPS jitter to jump to the last segment.

Calculate delay against the scheduled time at the matched progress, with the correct service date and frequency-instance offset. Preserve signed delay so early running is distinguishable from late running. Smooth small noisy changes while retaining real delay changes. Avoid accumulating repeated updates as additional delay.

Estimate only remaining stop arrivals: scheduled arrival plus the current validated delay, constrained by physical travel time and known departures/dwell where available. Do not predict an arrival before the observation time or at a passed stop. Label each arrival scheduled or estimated and expose observation age and confidence. Keep exact timestamps authoritative; preserve the current five-minute display countdown unless the display requirement changes.

Use the configured source freshness limit consistently in map status and boards; the current engine-wide limit must not silently diverge from source configuration. When stale, unmatched or deviating, withdraw unreliable live adjustments and show clearly labelled schedule fallback. Suppress arrivals for a positively completed trip instance even if an early finish would otherwise leave future schedule rows. An inactive/offline bus does not prove its scheduled service is cancelled: scheduled arrivals remain labelled as unconfirmed schedule information. Never suppress a later departure on the same route by accident.

Deliverable: consistent arrival boards and vehicle metadata for trip, next stop, progress, signed delay, prediction source and confidence.

## 4. Detect the end of the assigned trip

Treat the final stop of the assigned trip as the endpoint; a route can have multiple destinations and directions. Proposed initial completion evidence is all of:

1. Several good observations show ordered progress through the final approach, with progress close to the final scheduled stop.
2. The vehicle enters an accuracy-aware terminal radius, initially around 100 m.
3. Repeated observations confirm arrival and a short terminal dwell, initially 60–120 seconds. A documented departure-after-arrival rule can support trips that do not dwell, after simulator validation.

These are tunable starting values, not operationally validated constants. Reject evidence from inaccurate GPS, isolated jumps or ambiguous matching. Missing reliable terminal evidence leaves the trip active/stale until inactivity or assignment expiry resolves it. Do not complete a trip solely because its scheduled end time has passed or because one position is close to the terminus.

Loop trips require evidence of traversing the intervening stop sequence before returning to the shared start/end. A phone starting at the terminal cannot establish completion by proximity alone. Test routes that pass near their own endpoints, long terminal queues, short turns and back-to-back departures. Short-turn detection is deferred; report uncertainty or deviation instead of inventing completion.

On completion, clear live vehicle predictions and remaining arrivals for that trip instance, persist the retirement reason and audit outcome, and queue deletion of its RTDB device. Subsequent fresh positions for the same completed instance remain historical until an explicit correction or next assignment.

Deliverable: conservative automatic trip completion with explainable evidence.

## 5. Detect sustained route deviations

Measure distance to the assigned trip's geometry separately from along-route progress. A poor match must produce an explicit outcome instead of silently leaving an old estimate in use.

For adequate GPS accuracy and shape quality, flag a deviation after the position stays outside a configurable corridor for repeated observations and a minimum elapsed duration. Proposed test defaults are 150 m for 60 seconds across at least three observations. Include GPS uncertainty in the decision. Clear after sustained positions inside a narrower corridor, initially 75 m for 30 seconds, to avoid oscillation.

Keep the bus active while off-route. Publish deviation distance, time, confidence and recovery. Suspend unreliable arrival adjustments until a valid forward-progress match is re-established. A legitimate diversion can still be flagged as a deviation; this phase detects departure from the scheduled geometry, not its cause. Missing/coarse shapes lower confidence or disable automatic deviation alerts. Do not automatically label the bus completed or change its trip because it is off-route.

Deliverable: visible, stable deviation state with honest arrival fallback.

## 6. Delete inactive RTDB bus devices and recreate on a new trip

Treat each bus RTDB device as a representation of a live trip session. Keep the physical vehicle ID, reporter enrollment and trip history in the application database. The RTDB device name is a separate identity and may change between trips. Record physical vehicle ID, trip-instance ID and a session/generation ID in live metadata. Prefer a readable route/vehicle name with a short unique session suffix, within XACT's name restrictions; names must remain stable during a live session.

On completion, one-hour inactivity or assignment termination:

1. Stop accepting that session's position into live publication and withdraw its arrival estimates.
2. Persist the lifecycle decision and a pending delete containing the exact tenant, zone, device type, device name and session generation.
3. Delete that device and its descendants from the RTDB through an acknowledged XACT operation. An already absent device counts as success. Retain and retry pending deletes on failure and after restart.
4. After acknowledgement, remove its live entry and obsolete upsert data from `device_sync_state`. Retain history and lifecycle records in the application database. Never publish an offline retirement snapshot to the deleted path: ordinary ingest would recreate it.

Extend the publisher interface with `DeleteDevice`. Plan an application-authorized NATS delete request alongside acknowledged ingest so the existing scoped service credentials can remain the normal transport; reuse XACT's device-deletion implementation. Grant explicit delete permission only for the application's bus subtree and acknowledge only after deletion succeeds. The existing API-key REST delete endpoint is a possible alternative if deployment already provides suitable credentials; current NATS publish permission does not authorize REST deletion.

Serialize each session's upserts and deletion, invalidate queued upserts when retiring it, and reject stale session/generation writes at the XACT receiver so delayed ingest cannot resurrect the old path. Retry deletions against the recorded old path; never reconstruct their target from a vehicle's current trip. A new session uses a distinct device identity, preventing an old delete retry from deleting a new trip. If device names are ever reused, require receiver-side generation checks for deletion as well.

On fresh telemetry for a new valid trip, create its session/device and publish a full initial snapshot. For an inactive bus returning to its still-valid, uncompleted assignment, create a new session with a new generation; do not restore its expired estimates. Completed instances remain closed until a next assignment or audited correction.

At startup, reconcile tracked old bus devices through pending deletes before resuming their publication. Acknowledged deletions must not be retried against new sessions. Routes and stops continue using their existing independent synchronization behavior.

Verify that RTDB deletion notifications remove normal markers, clustered markers, zoom widgets and selection/detail cards. Fix deletion-event handling if necessary; retain bus status styling for stale vehicles during their one-hour grace period.

Deliverable: inactive bus nodes disappear from the RTDB, and a new active trip creates a device without leaving orphan nodes or restoring deleted sessions.

## Delivery order and verification

Implement association and lifecycle first, followed by acknowledged RTDB deletion, session recreation and verification of map deletion handling. Extend matching/ETAs next, then terminal completion, and finally deviation detection and operator presentation. Gate terminal and deviation inference behind configuration until deterministic fixtures demonstrate acceptable behavior.

Use phone-format simulator fixtures as the primary acceptance suite, with TransLink as an additional compatibility smoke test. Exercise:

- A driver assigned to a scheduled trip: movement updates progress, delay and only upcoming stop arrivals.
- Early/late trips, after-midnight service, calendar exceptions and separate exact-frequency departures.
- No observations: live ETA expires near 90 seconds, marker remains stale during grace, and disappears at 60 minutes without requiring another input event.
- Duplicate, reordered and offline-buffered batches: no artificial activity refresh or reopening of completed trips, including after restart.
- Restart: static routes/stops/schedules load, old RTDB bus devices are deleted, pending deletes resume, and only fresh telemetry creates a live session.
- Terminal dwell and confirmed final progress: completion removes the marker and remaining arrival rows; loops and terminal proximity alone do not complete.
- Sustained off-route movement: deviation activates, unreliable ETA withdraws and on-route recovery clears the state.
- Poor GPS and missing shapes: no false completion/deviation and explicit prediction confidence/fallback.
- Next-trip handover, assignment expiry/revocation, configuration reload and dataset activation: no old-trip predictions or contradictory ownership.
- Upsert/delete failure and retry, including a crash after deletion but before recording acknowledgement: no resurrected sessions, orphan nodes or accidental deletion of a newer trip.
- A next trip with a different device name and timeout/reactivation of an uncompleted trip: old nodes are removed and each new live session appears once.
- Map clustering/zoom/detail views: RTDB deletion removes every representation of the old bus.

Record transition counts by reason, rejected/stale observations, unmatched positions, ETA confidence and publication failures. Provide an operator view showing vehicle, assignment, last observation, state/reason, delay and deviation. Initial release keeps thresholds configurable and documents them as provisional until field data validates them.

## Deferred work

Driver start/complete status events, driver trip-selection UX, depot geofences, automatic route/trip inference, block-based next-trip assignment, short-turn classification, and learned traffic/segment travel-time models are outside this phase. Physical deletion of inactive bus RTDB devices is included; enrollment and application history are retained. Their future inputs should feed the same lifecycle rather than create separate retirement paths.
