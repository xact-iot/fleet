package arrivals

import "maps"

// CloneState is a rollback snapshot for atomically journaling a batch and its
// completion decisions. Input positions and geometry caches are immutable.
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
	return &copy
}
