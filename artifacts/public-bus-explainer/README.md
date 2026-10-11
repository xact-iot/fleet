# XACT Bus customer explainer

An animated, narrated introduction for municipalities and public transport operators.

## Delivery

- `xact-bus-explainer-v2.mp4`: revised cut, approximately 1 minute 43 seconds, 1920 × 1080, 24 fps, H.264 video and AAC audio. Includes slightly slower narration, a quiet original music bed and the designed feature text. There are no caption overlays, embedded subtitles or separate subtitle files.
- `poster.png`: opening artwork.
- `narration.txt`: the voiceover script.
- `storyboard.json` and `timeline.json`: editable content and scene timing.
- `narrate.py` and `render.py`: reproducible narration and animation sources.

## Story

1. A clearer picture for drivers, operators and passengers.
2. A low-cost starting point using existing Android phones and a small pilot.
3. Bus number entry, suggested editable trip fields and explicit Start trip.
4. Live map position, direction of travel and early/late feedback.
5. A shared operations map of buses, routes and stops.
6. Passenger information: routes, destinations, bus identifiers and labelled estimated/scheduled arrival times.
7. GTFS imports, manual schedules, driver phone enrollment and assignments.
8. Offline report retries and withdrawal of stale live estimates.
9. A municipal pilot, with budget planning for devices, data, hosting, setup and support.

Displays and service data are illustrative. Passenger information is presented through a configured municipal dashboard; the video does not claim a separate passenger mobile application. Costs are described qualitatively, with no invented pricing, savings percentage or subscription terms. The debug live-follow testing mode is not presented as a production feature.

Feature references: repository `README.md`, `mobile/README.md` and `docs/public-bus-operations.md`. The animation uses locally drawn graphics and local Noto Sans Display fonts. Narration uses the `en-GB-RyanNeural` synthetic voice through Edge TTS. The ambient music is synthesized by `render.py`.

In the revised cut, XACT is spoken as the single word “exact” while its written branding remains **XACT Bus**. Narration runs about 8.5% slower than the first cut. The previous `.srt` was removed, and the new `-v2` video name avoids VLC automatically loading a previously downloaded subtitle file with the old name. The original MP4 is retained as the first cut.

## Rebuild

Python requires Pillow, NumPy, imageio-ffmpeg and edge-tts. This session used the bundled Python runtime and temporary dependencies at `/tmp/publicbus-video-deps`:

```sh
PYTHONPATH=/tmp/publicbus-video-deps /home/james/.cache/codex-runtimes/codex-primary-runtime/dependencies/python/bin/python3 artifacts/public-bus-explainer/narrate.py
PYTHONPATH=/tmp/publicbus-video-deps /home/james/.cache/codex-runtimes/codex-primary-runtime/dependencies/python/bin/python3 artifacts/public-bus-explainer/render.py
```

Run from the repository root. Narration generation requires network access. Rendering is local and does not change the application or its deployed configuration. Voice audio is automatically regenerated when the spoken script or voice settings change; `voice-NN.json` records those settings and is not a subtitle file. `finalize.py` verifies the full revised video decodes and contains no subtitles.
