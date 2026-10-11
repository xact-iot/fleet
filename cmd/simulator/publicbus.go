package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sort"
	"time"

	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
)

func runPublicBus(archive string, count int, delay time.Duration) {
	source, key, e := businput.ProducerFromEnv()
	if e != nil {
		log.Fatal(e)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	d, e := gtfs.Import(ctx, archive, gtfs.ImportOptions{})
	if e != nil {
		log.Fatal(e)
	}
	loc, e := d.Timezone()
	if e != nil {
		log.Fatal(e)
	}
	nc, e := businput.ConnectFromEnv("public-bus-simulator")
	if e != nil {
		log.Fatal(e)
	}
	defer nc.Drain()
	subject, e := businput.Subject(businput.Env("XACT_TENANT", "default"), businput.Env("XACT_SCOPE", "default"), source)
	if e != nil {
		log.Fatal(e)
	}
	epoch := fmt.Sprint(time.Now().UnixNano())
	sequence := int64(0)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		now := time.Now().UTC()
		date := now.In(loc).Format("2006-01-02")
		base, _ := gtfs.ServiceTime(date, 0, loc)
		elapsed := int(now.Add(-delay).Sub(base).Seconds())
		events := []businput.Event{}
		ids := gtfs.SortedKeys(d.Trips)
		sort.Strings(ids)
		for _, id := range ids {
			t := d.Trips[id]
			if !d.ServiceActive(t.ServiceID, date) {
				continue
			}
			times := gtfs.EffectiveTimes(t)
			if elapsed < times[0] || elapsed > times[len(times)-1] {
				continue
			}
			i := sort.Search(len(times), func(i int) bool { return times[i] >= elapsed })
			if i == 0 {
				i = 1
			}
			a, b := d.Stops[t.Stops[i-1].StopID], d.Stops[t.Stops[i].StopID]
			f := 0.0
			if times[i] > times[i-1] {
				f = float64(elapsed-times[i-1]) / float64(times[i]-times[i-1])
			}
			sequence++
			p := &businput.Position{VehicleID: fmt.Sprintf("SIM-%s", id), Lat: a.Lat + (b.Lat-a.Lat)*f, Lon: a.Lon + (b.Lon-a.Lon)*f, Trip: businput.TripRef{TripID: id, RouteID: t.RouteID, ServiceDate: date}, Status: "in_service"}
			events = append(events, businput.Event{Version: 1, ID: fmt.Sprintf("%s-%d", epoch, sequence), Source: source, Epoch: epoch, Sequence: sequence, Type: "vehicle_observation", ObservedAt: now, EntityID: p.VehicleID, Position: p})
			if len(events) >= count {
				break
			}
		}
		if len(events) == 0 {
			log.Print("No active fixture trips for the current service clock")
		}
		batches := businput.Batches(events, businput.Snapshot{ID: fmt.Sprintf("%s-%d", epoch, sequence), Stream: "positions", Timestamp: now, Full: true})
		for _, b := range batches {
			if e = businput.Send(ctx, nc, subject, b, key); e != nil {
				log.Printf("simulation input: %v", e)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
