// Package translink belongs to the standalone demo adapter. The application does
// not import it and does not require any provider credentials.
package translink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"fleet-tracking/internal/businput"
	pb "github.com/MobilityData/gtfs-realtime-bindings/golang/gtfs"
	"google.golang.org/protobuf/proto"
)

type Client struct {
	Key  string
	HTTP *http.Client
}
type HTTPError struct {
	Status     int
	RetryAfter time.Duration
}

func (e HTTPError) Error() string { return fmt.Sprintf("TransLink HTTP %d", e.Status) }
func (c Client) Fetch(ctx context.Context, stream string) ([]byte, error) {
	paths := map[string]string{"positions": "gtfsposition", "trips": "gtfsrealtime", "alerts": "gtfsalerts"}
	p, ok := paths[stream]
	if !ok {
		return nil, errors.New("unknown feed stream")
	}
	if c.Key == "" {
		return nil, errors.New("TRANSLINK_API_KEY required")
	}
	endpoint := "https://gtfsapi.translink.ca/v3/" + p + "?" + url.Values{"apikey": []string{c.Key}}.Encode()
	req, e := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if e != nil {
		return nil, errors.New("cannot create provider request")
	}
	req.Header.Set("User-Agent", "PublicBus-DemoAdapter/1.0")
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	r, e := client.Do(req)
	if e != nil {
		return nil, errors.New("TransLink network request failed")
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		retry := time.Duration(0)
		if n, e := strconv.Atoi(r.Header.Get("Retry-After")); e == nil {
			retry = time.Duration(n) * time.Second
		} else if t, e := http.ParseTime(r.Header.Get("Retry-After")); e == nil {
			retry = time.Until(t)
		}
		return nil, HTTPError{r.StatusCode, retry}
	}
	b, e := io.ReadAll(io.LimitReader(r.Body, (20<<20)+1))
	if e != nil || len(b) > 20<<20 {
		return nil, errors.New("invalid or oversized provider response")
	}
	return b, nil
}
func trip(t *pb.TripDescriptor) businput.TripRef {
	if t == nil {
		return businput.TripRef{}
	}
	date := t.GetStartDate()
	if d, e := time.Parse("20060102", date); e == nil {
		date = d.Format("2006-01-02")
	}
	return businput.TripRef{TripID: t.GetTripId(), RouteID: t.GetRouteId(), ServiceDate: date, StartTime: t.GetStartTime(), Relationship: t.GetScheduleRelationship().String()}
}
func Normalize(raw []byte, source, stream string) ([]businput.Batch, error) {
	var f pb.FeedMessage
	if e := proto.Unmarshal(raw, &f); e != nil {
		return nil, errors.New("invalid GTFS realtime protobuf")
	}
	if f.Header == nil || f.Header.Timestamp == nil {
		return nil, errors.New("feed header timestamp required")
	}
	mode := f.Header.GetIncrementality()
	if mode != pb.FeedHeader_FULL_DATASET && mode != pb.FeedHeader_DIFFERENTIAL {
		return nil, errors.New("unknown feed incrementality")
	}
	at := time.Unix(int64(f.Header.GetTimestamp()), 0).UTC()
	snapshotID := businput.Hash(raw)
	events := []businput.Event{}
	for i, entity := range f.Entity {
		v := businput.Event{Version: 1, Source: source, Epoch: snapshotID, Sequence: int64(i), ObservedAt: at, EntityID: entity.GetId(), Deleted: entity.GetIsDeleted()}
		switch stream {
		case "positions":
			v.Type = "vehicle_observation"
			if entity.Vehicle == nil && !v.Deleted {
				continue
			}
			if !v.Deleted {
				p := entity.Vehicle
				if p.Position == nil {
					continue
				}
				ref := trip(p.Trip)
				id := p.GetVehicle().GetId()
				if id == "" {
					if ref.TripID == "" {
						continue
					}
					id = "trip:" + ref.Key()
				}
				position := &businput.Position{VehicleID: id, VehicleLabel: p.GetVehicle().GetLabel(), Lat: float64(p.Position.GetLatitude()), Lon: float64(p.Position.GetLongitude()), Trip: ref, Status: p.GetCurrentStatus().String()}
				if p.Position.Speed != nil {
					x := float64(p.Position.GetSpeed())
					position.Speed = &x
				}
				if p.Position.Bearing != nil {
					x := float64(p.Position.GetBearing())
					position.Bearing = &x
				}
				if p.CurrentStopSequence != nil {
					x := int(p.GetCurrentStopSequence())
					position.Sequence = &x
				}
				if p.Timestamp != nil {
					v.ObservedAt = time.Unix(int64(p.GetTimestamp()), 0).UTC()
				}
				v.Position = position
			}
		case "trips":
			v.Type = "trip_update"
			if entity.TripUpdate == nil && !v.Deleted {
				continue
			}
			if !v.Deleted {
				p := entity.TripUpdate
				u := &businput.TripUpdate{Trip: trip(p.Trip), VehicleID: p.GetVehicle().GetId(), VehicleLabel: p.GetVehicle().GetLabel()}
				if p.Timestamp != nil {
					v.ObservedAt = time.Unix(int64(p.GetTimestamp()), 0).UTC()
				}
				if p.Delay != nil {
					x := int(*p.Delay)
					u.Delay = &x
				}
				for _, s := range p.StopTimeUpdate {
					x := businput.StopUpdate{StopID: s.GetStopId(), Relationship: s.GetScheduleRelationship().String()}
					if s.StopSequence != nil {
						n := int(*s.StopSequence)
						x.Sequence = &n
					}
					if s.Arrival != nil {
						if s.Arrival.Time != nil {
							x.Arrival = s.Arrival.Time
						}
						if s.Arrival.Delay != nil {
							n := int(*s.Arrival.Delay)
							x.ArrivalDelay = &n
						}
						if s.Arrival.Uncertainty != nil {
							n := int(*s.Arrival.Uncertainty)
							x.Uncertainty = &n
						}
					}
					if s.Departure != nil {
						if s.Departure.Time != nil {
							x.Departure = s.Departure.Time
						}
						if s.Departure.Delay != nil {
							n := int(*s.Departure.Delay)
							x.DepartureDelay = &n
						}
					}
					u.Stops = append(u.Stops, x)
				}
				v.Update = u
			}
		case "alerts":
			v.Type = "service_alert"
			if entity.Alert == nil && !v.Deleted {
				continue
			}
			if !v.Deleted {
				p := entity.Alert
				a := &businput.Alert{ID: entity.GetId(), Text: text(p.HeaderText)}
				if detail := text(p.DescriptionText); detail != "" && detail != a.Text {
					a.Text += " — " + detail
				}
				for _, s := range p.InformedEntity {
					if s.RouteId != nil {
						a.RouteIDs = append(a.RouteIDs, s.GetRouteId())
					}
					if s.StopId != nil {
						a.StopIDs = append(a.StopIDs, s.GetStopId())
					}
				}
				for _, r := range p.ActivePeriod {
					if r.Start != nil && (a.Starts == nil || int64(*r.Start) < *a.Starts) {
						n := int64(*r.Start)
						a.Starts = &n
					}
					if r.End != nil && (a.Ends == nil || int64(*r.End) > *a.Ends) {
						n := int64(*r.End)
						a.Ends = &n
					}
				}
				v.Alert = a
			}
		default:
			return nil, errors.New("invalid stream")
		}
		v.ID = businput.Hash(v)
		events = append(events, v)
	}
	return businput.Batches(events, businput.Snapshot{ID: snapshotID, Stream: stream, Timestamp: at, Full: mode == pb.FeedHeader_FULL_DATASET}), nil
}
func text(t *pb.TranslatedString) string {
	if t == nil {
		return ""
	}
	for _, v := range t.Translation {
		if v.GetLanguage() == "en" || v.GetLanguage() == "" {
			return v.GetText()
		}
	}
	if len(t.Translation) > 0 {
		return t.Translation[0].GetText()
	}
	return ""
}
