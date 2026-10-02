package publicbus

import (
	"crypto/sha256"
	"testing"
	"time"
)

func TestChangedSnapshotGroupsKeepsUnchangedStopTagsOutOfIngest(t *testing.T) {
	previous := snapshot{Groups: map[string]map[string]any{
		"meta":   {"lat": 49.282, "lon": -123.12, "name": "Main"},
		"route1": {"arrival1_minutes": 7, "arrival1_at": int64(1790712000000)},
	}}
	next := snapshot{Groups: map[string]map[string]any{
		"meta":   {"lat": 49.282, "lon": -123.12, "name": "Main"},
		"route1": {"arrival1_minutes": 6, "arrival1_at": int64(1790712000000)},
	}}
	changed := changedSnapshotGroups(previous, next)
	if len(changed) != 1 || len(changed["route1"]) != 1 || changed["route1"]["arrival1_minutes"] != 6 {
		t.Fatalf("wrong changed tags: %#v", changed)
	}
}

func TestHoldStopCountdownsKeepsTimeUntilItsSlot(t *testing.T) {
	id := "stop_one"
	digest := sha256.Sum256([]byte(id))
	minute := int64((int(digest[0]) + 1) % 5)
	now := time.Unix(minute*60, 0)
	previous := snapshot{Type: stopDeviceType, ID: id, Groups: map[string]map[string]any{
		"meta": {"online": true}, "route1": {"arrival1_at": int64(123), "arrival1_valid": true, "arrival1_minutes": 7},
	}}
	next := snapshot{Type: stopDeviceType, ID: id, Groups: map[string]map[string]any{
		"meta": {"online": true}, "route1": {"arrival1_at": int64(123), "arrival1_valid": true, "arrival1_minutes": 6},
	}}
	holdStopCountdowns(previous, &next, now)
	if next.Groups["route1"]["arrival1_minutes"] != 7 {
		t.Fatal("countdown changed outside its refresh slot")
	}
	next.Groups["route1"]["arrival1_at"] = int64(456)
	holdStopCountdowns(previous, &next, now)
	if next.Groups["route1"]["arrival1_minutes"] != 7 {
		t.Fatal("test setup should retain prior held value before changing it")
	}
	next.Groups["route1"]["arrival1_minutes"] = 6
	holdStopCountdowns(previous, &next, now)
	if next.Groups["route1"]["arrival1_minutes"] != 6 {
		t.Fatal("new arrival should refresh immediately")
	}
}
