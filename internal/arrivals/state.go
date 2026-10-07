package arrivals

import "maps"

// CloneState copies mutable state for rollback and snapshot publication.
// Callers must synchronize cloning with writes to the engine. The dataset,
// input payloads, and cached geometry slices are immutable and shared, but
// geometry cache maps must be copied because they are populated lazily.
func (e *Engine) CloneState() *Engine {
	copy := *e
	copy.Tracks = make(map[string]*Track, len(e.Tracks))
	for key, track := range e.Tracks {
		t := *track
		copy.Tracks[key] = &t
	}
	copy.Outcomes = make([]*Track, 0, len(e.Outcomes))
	for _, track := range e.Outcomes {
		t := *track
		copy.Outcomes = append(copy.Outcomes, &t)
	}
	copy.Counts = maps.Clone(e.Counts)
	copy.Completed = maps.Clone(e.Completed)
	copy.Vehicles = maps.Clone(e.Vehicles)
	copy.Estimates = maps.Clone(e.Estimates)
	copy.Updates = maps.Clone(e.Updates)
	copy.Alerts = maps.Clone(e.Alerts)
	copy.SourceMaxAges = maps.Clone(e.SourceMaxAges)
	copy.shapeDistances = maps.Clone(e.shapeDistances)
	copy.stopProgress = maps.Clone(e.stopProgress)
	return &copy
}
