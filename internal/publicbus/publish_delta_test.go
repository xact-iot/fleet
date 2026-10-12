package publicbus

import (
	"testing"
)

func TestChangedSnapshotGroupsKeepsUnchangedStopTagsOutOfIngest(t *testing.T) {
	previous := snapshot{Groups: map[string]map[string]any{
		"meta":   {"lat": 49.282, "lon": -123.12, "name": "Main"},
		"display": {"arrivals_html": "old"},
	}}
	next := snapshot{Groups: map[string]map[string]any{
		"meta":   {"lat": 49.282, "lon": -123.12, "name": "Main"},
		"display": {"arrivals_html": "new"},
	}}
	changed := changedSnapshotGroups(previous, next)
	if len(changed) != 1 || len(changed["display"]) != 1 || changed["display"]["arrivals_html"] != "new" {
		t.Fatalf("wrong changed tags: %#v", changed)
	}
}
