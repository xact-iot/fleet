package translink

import (
	"encoding/json"
	"fleet-tracking/internal/businput"
	pb "github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
	"google.golang.org/protobuf/proto"
	"testing"
	"time"
)

func TestNormalizePreservesPublicVehicleLabelSeparatelyFromID(t *testing.T) {
	for _, label := range []string{"81207", "Bus 07 – Express", ""} {
		t.Run(label, func(t *testing.T) {
			now := uint64(time.Now().Unix())
			descriptor := &pb.VehicleDescriptor{Id: proto.String("internal-123"), Label: proto.String(label)}
			feed := &pb.FeedMessage{Header: &pb.FeedHeader{GtfsRealtimeVersion: proto.String("2.0"), Timestamp: &now}, Entity: []*pb.FeedEntity{{Id: proto.String("position"), Vehicle: &pb.VehiclePosition{Vehicle: descriptor, Position: &pb.Position{Latitude: proto.Float32(49.28), Longitude: proto.Float32(-123.12)}, Timestamp: &now}}, {Id: proto.String("trip"), TripUpdate: &pb.TripUpdate{Vehicle: descriptor, Trip: &pb.TripDescriptor{TripId: proto.String("trip-1"), StartDate: proto.String("20261007")}, Timestamp: &now}}}}
			raw, err := proto.Marshal(feed)
			if err != nil {
				t.Fatal(err)
			}
			for _, stream := range []string{"positions", "trips"} {
				batches, err := Normalize(raw, "translink", stream)
				if err != nil {
					t.Fatal(err)
				}
				if len(batches) != 1 || len(batches[0].Events) != 1 {
					t.Fatalf("%s normalized events: %#v", stream, batches)
				}
				// Verify the transport encoding preserves the distinction as well.
				payload, err := json.Marshal(batches[0])
				if err != nil {
					t.Fatal(err)
				}
				var batch businput.Batch
				if err = json.Unmarshal(payload, &batch); err != nil {
					t.Fatal(err)
				}
				event := batch.Events[0]
				id, actual := "", ""
				if stream == "positions" {
					id, actual = event.Position.VehicleID, event.Position.VehicleLabel
				} else {
					id, actual = event.Update.VehicleID, event.Update.VehicleLabel
				}
				if id != "internal-123" || actual != label {
					t.Fatalf("%s id=%q label=%q", stream, id, actual)
				}
			}
		})
	}
}
