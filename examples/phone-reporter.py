#!/usr/bin/env python3
"""One-shot reference reporter for the production phone input contract.

A phone app should persist batch_id/event_id for retries and send positions while
its assigned trip is active. This script is a diagnostic client, not a phone app.
"""
import argparse
import json
import os
import sys
import uuid
from datetime import datetime, timezone
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen

p = argparse.ArgumentParser(description=__doc__)
p.add_argument("--url", default=os.getenv("PUBLIC_BUS_URL", "http://127.0.0.1:8091"))
p.add_argument("--lat", type=float, required=True)
p.add_argument("--lon", type=float, required=True)
p.add_argument("--speed-mps", type=float)
p.add_argument("--bearing-deg", type=float)
a = p.parse_args()
device = os.environ["PUBLIC_BUS_PHONE_ID"]
vehicle = os.environ["PUBLIC_BUS_VEHICLE_ID"]
assignment = os.environ["PUBLIC_BUS_ASSIGNMENT_ID"]
secret = os.environ["PUBLIC_BUS_PHONE_TOKEN"]
now = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
event_id = uuid.uuid4().hex
position = {"vehicle_id": vehicle, "assignment_id": assignment, "lat": a.lat, "lon": a.lon}
if a.speed_mps is not None:
    position["speed_mps"] = a.speed_mps
if a.bearing_deg is not None:
    position["bearing_deg"] = a.bearing_deg
batch = {"version": 1, "batch_id": uuid.uuid4().hex, "events": [{
    "schema_version": 1, "event_id": event_id, "producer_epoch": device,
    "sequence_no": 1, "type": "vehicle_observation", "observed_at": now,
    "position": position,
}]}
body = json.dumps(batch).encode()
request = Request(a.url.rstrip("/") + "/api/telemetry", data=body, method="POST", headers={
    "Authorization": "Bearer " + secret, "X-Device-ID": device,
    "Content-Type": "application/json",
})
try:
    with urlopen(request, timeout=15) as response:
        print(response.read().decode())
except HTTPError as exc:
    print(f"HTTP {exc.code}: {exc.read().decode()}", file=sys.stderr)
    sys.exit(1)
except URLError as exc:
    print(f"Connection failed: {exc.reason}", file=sys.stderr)
    sys.exit(1)
