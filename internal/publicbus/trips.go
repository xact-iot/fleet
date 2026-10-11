package publicbus

import (
	"context"
	"encoding/json"
	"errors"
	"fleet-tracking/internal/arrivals"
	"fleet-tracking/internal/businput"
	"fleet-tracking/internal/gtfs"
	"sort"
	"time"
)

type tripChoice struct {
	Trip        businput.TripRef `json:"trip"`
	RouteName   string           `json:"route_name"`
	Destination string           `json:"destination"`
	Direction   *int             `json:"direction,omitempty"`
	Departure   string           `json:"departure"`
	DepartureAt int64            `json:"departure_at"`
	EndAt       int64            `json:"end_at"`
}

func (a *App) tripChoices(ctx context.Context, raw json.RawMessage) (any, error) {
	var f Filter
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	if _, err := time.Parse("2006-01-02", f.Date); err != nil {
		return nil, errors.New("service date required")
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 100
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.engine.Dataset
	choices, err := a.tripChoicesLocked(d, f.Date, f.RouteID)
	if err != nil {
		return nil, err
	}
	total := len(choices)
	start := f.Offset
	if start > total {
		start = total
	}
	end := start + f.Limit
	if end > total {
		end = total
	}
	return map[string]any{"rows": choices[start:end], "total": total, "offset": start, "limit": f.Limit}, nil
}

// tripChoicesLocked enumerates concrete instances without pagination. Caller holds a.mu.
func (a *App) tripChoicesLocked(d *gtfs.Dataset, date, routeID string) ([]tripChoice, error) {
	choices := []tripChoice{}
	if d != nil {
		zone, err := d.Timezone()
		if err != nil {
			return nil, err
		}
		base, err := gtfs.ServiceTime(date, 0, zone)
		if err != nil {
			return nil, err
		}
		for _, t := range d.Trips {
			if routeID != "" && t.RouteID != routeID || !d.ServiceActive(t.ServiceID, date) || !enabled(a.routeOverrides, a.stopOverrides, "", t.RouteID) || !manualEnabled(a.manualStops, a.manualRoutes, "", t.RouteID) {
				continue
			}
			times := gtfs.EffectiveTimes(t)
			if len(times) < 2 || times[0] < 0 || times[len(times)-1] < 0 {
				continue
			}
			starts := []int{times[0]}
			freq := false
			for _, f := range d.Frequencies {
				if f.TripID != t.ID {
					continue
				}
				if !freq {
					starts = nil
					freq = true
				}
				if !f.Exact || f.Headway <= 0 {
					continue
				}
				for start := f.Start; start < f.End; start += f.Headway {
					starts = append(starts, start)
				}
			}
			for _, start := range starts {
				ref := businput.TripRef{TripID: t.ID, RouteID: t.RouteID, ServiceDate: date}
				if freq {
					ref.StartTime = gtfs.FormatTime(&start)
				}
				ref, offset, ok := arrivals.NormalizeTrip(d, ref)
				if !ok || a.engine.Completed[ref.Key()] {
					continue
				}
				choices = append(choices, tripChoice{ref, d.Routes[t.RouteID].Name(), t.Headsign, t.Direction, gtfs.FormatTime(&start), base.Add(time.Duration(start) * time.Second).UnixMilli(), base.Add(time.Duration(times[len(times)-1]+offset) * time.Second).UnixMilli()})
			}
		}
	}
	sort.Slice(choices, func(i, j int) bool {
		if choices[i].DepartureAt == choices[j].DepartureAt {
			return choices[i].Trip.Key() < choices[j].Trip.Key()
		}
		return choices[i].DepartureAt < choices[j].DepartureAt
	})
	return choices, nil
}
