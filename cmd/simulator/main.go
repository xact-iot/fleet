// The simulator follows illustrative corridors in Roseau, Dominica. They are
// geographic demo paths, not published or verified bus routes.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"fleet-tracking/internal/fleet"
)

type point struct{ lat, lon float64 }
type route []point

var routes = []route{
	{{15.2967, -61.3870}, {15.3007, -61.3886}, {15.3041, -61.3900}, {15.3095, -61.3921}, {15.3130, -61.3933}, {15.3095, -61.3921}, {15.3041, -61.3900}, {15.3007, -61.3886}},
	{{15.2946, -61.3835}, {15.2986, -61.3849}, {15.3022, -61.3863}, {15.3060, -61.3878}, {15.3100, -61.3895}, {15.3060, -61.3878}, {15.3022, -61.3863}, {15.2986, -61.3849}},
	{{15.2990, -61.3810}, {15.3018, -61.3830}, {15.3035, -61.3860}, {15.3050, -61.3890}, {15.3035, -61.3860}, {15.3018, -61.3830}},
	{{15.2956, -61.3900}, {15.2983, -61.3876}, {15.3012, -61.3850}, {15.3047, -61.3821}, {15.3081, -61.3790}, {15.3047, -61.3821}, {15.3012, -61.3850}, {15.2983, -61.3876}},
}

func distance(a, b point) float64 {
	lat := (a.lat + b.lat) * math.Pi / 360
	dx := (b.lon - a.lon) * 111.2 * math.Cos(lat)
	dy := (b.lat - a.lat) * 111.2
	return math.Hypot(dx, dy)
}

func (r route) position(km float64) point {
	total := 0.0
	for i := 1; i < len(r); i++ {
		total += distance(r[i-1], r[i])
	}
	total += distance(r[len(r)-1], r[0])
	if total == 0 {
		return r[0]
	}
	km = math.Mod(km, total)
	for i := 1; i < len(r); i++ {
		length := distance(r[i-1], r[i])
		if km <= length {
			f := km / length
			return point{r[i-1].lat + (r[i].lat-r[i-1].lat)*f, r[i-1].lon + (r[i].lon-r[i-1].lon)*f}
		}
		km -= length
	}
	length := distance(r[len(r)-1], r[0])
	f := km / length
	return point{r[len(r)-1].lat + (r[0].lat-r[len(r)-1].lat)*f, r[len(r)-1].lon + (r[0].lon-r[len(r)-1].lon)*f}
}

func orientation(a, b point) float64 {
	east := (b.lon - a.lon) * math.Cos(a.lat*math.Pi/180)
	north := b.lat - a.lat
	return math.Mod(math.Atan2(east, north)*180/math.Pi+360, 360)
}

func main() {
	endpoint := flag.String("url", "http://localhost:8091", "driver base URL")
	kind := flag.String("kind", "public_bus", "fleet, public_bus, or minibus")
	count := flag.Int("count", 20, "number of vehicles")
	archive := flag.String("gtfs", "", "GTFS ZIP for standalone public-bus NATS simulation")
	delay := flag.Duration("delay", 2*time.Minute, "simulated delay against the schedule")
	flag.Parse()
	if !fleet.ValidKind(fleet.Kind(*kind)) || *count < 1 || *count > 1000 {
		log.Fatal("invalid kind or count")
	}
	if *kind == "public_bus" {
		if *archive == "" {
			log.Fatal("public bus simulation requires -gtfs <archive.zip> and scoped NATS credentials")
		}
		runPublicBus(*archive, *count, *delay)
		return
	}

	token := os.Getenv("FLEET_INGEST_TOKEN")
	if token == "" {
		log.Fatal("FLEET_INGEST_TOKEN is required")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	start := time.Now()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		now := time.Now().UTC()
		for i := 0; i < *count; i++ {
			r := routes[i%len(routes)]
			speed := 14.0 + float64(i%5)*2
			progress := float64(i)*0.31 + now.Sub(start).Hours()*speed
			p := r.position(progress)
			heading := orientation(p, r.position(progress+0.01))
			status := "in_service"
			problem := i == 6
			if problem {
				status = "delayed"
			} else if i%9 == 0 {
				status = "full"
			}
			t := fleet.Telemetry{ID: fmt.Sprintf("BUS-%02d", i+1), Kind: fleet.Kind(*kind), Lat: p.lat, Lon: p.lon, SpeedKPH: speed, Heading: &heading, Status: status, Problem: problem, ObservedAt: now}
			body, _ := json.Marshal(t)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(*endpoint, "/")+"/api/telemetry", bytes.NewReader(body))
			if err != nil {
				log.Print(err)
				continue
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				log.Printf("%s: %v", t.ID, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				log.Printf("%s: driver HTTP %d", t.ID, resp.StatusCode)
			}
		}
		log.Printf("sent %d %s positions", *count, *kind)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
