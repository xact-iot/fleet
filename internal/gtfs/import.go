package gtfs

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ImportOptions struct {
	RouteIDs []string `json:"route_ids"`
	BusTypes []int    `json:"bus_types"`
}

func Import(ctx context.Context, filename string, opt ImportOptions) (*Dataset, error) {
	f, e := os.Open(filename)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if st.Size() > 100<<20 {
		return nil, errors.New("archive exceeds 100 MiB")
	}
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return nil, e
	}
	z, e := zip.NewReader(f, st.Size())
	if e != nil {
		return nil, e
	}
	files := map[string]*zip.File{}
	var total uint64
	for _, v := range z.File {
		if path.Base(v.Name) != v.Name || strings.ContainsAny(v.Name, "\\\x00") || v.FileInfo().IsDir() {
			return nil, fmt.Errorf("unsafe archive entry %q", v.Name)
		}
		if _, exists := files[v.Name]; exists {
			return nil, fmt.Errorf("duplicate archive file %s", v.Name)
		}
		if v.UncompressedSize64 > 1<<30 {
			return nil, errors.New("archive entry exceeds 1 GiB")
		}
		total += v.UncompressedSize64
		if total > 2<<30 || len(files) >= 64 {
			return nil, errors.New("archive expansion limit exceeded")
		}
		if v.CompressedSize64 > 0 && v.UncompressedSize64/v.CompressedSize64 > 1000 {
			return nil, errors.New("archive compression ratio exceeds limit")
		}
		files[v.Name] = v
	}
	for _, n := range []string{"agency.txt", "routes.txt", "stops.txt", "trips.txt", "stop_times.txt"} {
		if files[n] == nil {
			return nil, fmt.Errorf("missing %s", n)
		}
	}
	if files["calendar.txt"] == nil && files["calendar_dates.txt"] == nil {
		return nil, errors.New("calendar.txt or calendar_dates.txt is required")
	}
	d := &Dataset{SHA256: hex.EncodeToString(h.Sum(nil)), ImportedAt: time.Now().UTC(), Agencies: map[string]Agency{}, Stops: map[string]Stop{}, Routes: map[string]Route{}, Trips: map[string]*Trip{}, Calendars: map[string]Calendar{}, Shapes: map[string][]Point{}}
	read := func(name string, fn func(map[string]string) error) error {
		zf := files[name]
		if zf == nil {
			return nil
		}
		rc, e := zf.Open()
		if e != nil {
			return e
		}
		defer rc.Close()
		r := csv.NewReader(io.LimitReader(rc, int64(zf.UncompressedSize64)+1))
		r.ReuseRecord = true
		header, e := r.Read()
		if e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		// ReuseRecord reuses the header backing array for the first data row.
		header = append([]string(nil), header...)
		header[0] = strings.TrimPrefix(header[0], "\ufeff")
		seen := map[string]bool{}
		for _, v := range header {
			if seen[v] {
				return fmt.Errorf("%s duplicate column %s", name, v)
			}
			seen[v] = true
		}
		for line := 2; ; line++ {
			if e = ctx.Err(); e != nil {
				return e
			}
			row, e := r.Read()
			if e == io.EOF {
				break
			}
			if e != nil {
				return fmt.Errorf("%s line %d: %w", name, line, e)
			}
			m := make(map[string]string, len(row))
			for i, v := range row {
				m[header[i]] = v
			}
			if e = fn(m); e != nil {
				return fmt.Errorf("%s line %d: %w", name, line, e)
			}
		}
		return nil
	}
	if e = read("agency.txt", func(m map[string]string) error {
		id := m["agency_id"]
		if id == "" {
			id = "_agency"
		}
		if _, ok := d.Agencies[id]; ok {
			return errors.New("duplicate agency")
		}
		if m["agency_name"] == "" {
			return errors.New("missing agency name")
		}
		if _, e := time.LoadLocation(m["agency_timezone"]); e != nil {
			return errors.New("invalid agency timezone")
		}
		d.Agencies[id] = Agency{id, m["agency_name"], m["agency_timezone"]}
		return nil
	}); e != nil {
		return nil, e
	}
	zones := map[string]bool{}
	for _, a := range d.Agencies {
		zones[a.Timezone] = true
	}
	if len(zones) != 1 {
		return nil, errors.New("all agencies must use one timezone")
	}
	types := map[int]bool{3: true}
	if len(opt.BusTypes) > 0 {
		types = map[int]bool{}
		for _, v := range opt.BusTypes {
			if v != 3 && (v < 700 || v > 799) {
				return nil, errors.New("only bus route types supported")
			}
			types[v] = true
		}
	}
	selected := map[string]bool{}
	for _, v := range opt.RouteIDs {
		selected[v] = true
	}
	if e = read("routes.txt", func(m map[string]string) error {
		n, e := integer(m, "route_type", -1)
		if e != nil {
			return e
		}
		if !types[n] || (len(selected) > 0 && !selected[m["route_id"]]) {
			return nil
		}
		id := m["route_id"]
		if id == "" {
			return errors.New("missing route ID")
		}
		if _, ok := d.Routes[id]; ok {
			return errors.New("duplicate route")
		}
		a := m["agency_id"]
		if a == "" && len(d.Agencies) == 1 {
			for k := range d.Agencies {
				a = k
			}
		}
		if _, ok := d.Agencies[a]; !ok {
			return errors.New("unknown agency")
		}
		if m["route_short_name"] == "" && m["route_long_name"] == "" {
			return errors.New("route needs a name")
		}
		d.Routes[id] = Route{id, a, m["route_short_name"], m["route_long_name"], n, m["route_color"]}
		return nil
	}); e != nil {
		return nil, e
	}
	if len(d.Routes) == 0 {
		return nil, errors.New("no selected bus routes")
	}
	for id := range selected {
		if _, ok := d.Routes[id]; !ok {
			return nil, fmt.Errorf("selected bus route %s not found", id)
		}
	}
	services := map[string]bool{}
	shapes := map[string]bool{}
	if e = read("trips.txt", func(m map[string]string) error {
		if _, ok := d.Routes[m["route_id"]]; !ok {
			return nil
		}
		id := m["trip_id"]
		if id == "" || m["service_id"] == "" {
			return errors.New("missing trip/service ID")
		}
		if d.Trips[id] != nil {
			return errors.New("duplicate trip")
		}
		var direction *int
		if m["direction_id"] != "" {
			v, e := integer(m, "direction_id", 0)
			if e != nil || v < 0 || v > 1 {
				return errors.New("invalid direction")
			}
			direction = &v
		}
		t := &Trip{ID: id, RouteID: m["route_id"], ServiceID: m["service_id"], Headsign: m["trip_headsign"], Direction: direction, ShapeID: m["shape_id"]}
		d.Trips[id] = t
		services[t.ServiceID] = true
		shapes[t.ShapeID] = true
		return nil
	}); e != nil {
		return nil, e
	}
	if len(d.Trips) == 0 {
		return nil, errors.New("selected routes have no trips")
	}
	needed := map[string]bool{}
	if e = read("stop_times.txt", func(m map[string]string) error {
		t := d.Trips[m["trip_id"]]
		if t == nil {
			return nil
		}
		if m["location_group_id"] != "" || m["location_id"] != "" || m["start_pickup_drop_off_window"] != "" {
			return errors.New("flex service unsupported for selected trip")
		}
		seq, e := integer(m, "stop_sequence", -1)
		if e != nil || seq < 0 {
			return errors.New("invalid stop sequence")
		}
		a, e := ParseTime(m["arrival_time"])
		if e != nil {
			return e
		}
		dep, e := ParseTime(m["departure_time"])
		if e != nil {
			return e
		}
		pickup, e := integer(m, "pickup_type", 0)
		if e != nil || pickup < 0 || pickup > 3 {
			return errors.New("invalid pickup type")
		}
		drop, e := integer(m, "drop_off_type", 0)
		if e != nil || drop < 0 || drop > 3 {
			return errors.New("invalid drop-off type")
		}
		tp, e := integer(m, "timepoint", 1)
		if e != nil || tp < 0 || tp > 1 {
			return errors.New("invalid timepoint")
		}
		dist, e := optionalFloat(m["shape_dist_traveled"])
		if e != nil {
			return e
		}
		if dist != nil && *dist < 0 {
			return errors.New("negative shape distance")
		}
		id := m["stop_id"]
		if id == "" {
			return errors.New("stop ID required")
		}
		t.Stops = append(t.Stops, StopTime{id, seq, a, dep, pickup, drop, tp, m["stop_headsign"], dist})
		needed[id] = true
		return nil
	}); e != nil {
		return nil, e
	}
	allStops := map[string]Stop{}
	if e = read("stops.txt", func(m map[string]string) error {
		id := m["stop_id"]
		if id == "" {
			return errors.New("missing stop ID")
		}
		if _, ok := allStops[id]; ok {
			return errors.New("duplicate stop ID")
		}
		lt, e := integer(m, "location_type", 0)
		if e != nil {
			return e
		}
		lat, e := optionalFloat(m["stop_lat"])
		if e != nil {
			return e
		}
		lon, e := optionalFloat(m["stop_lon"])
		if e != nil {
			return e
		}
		if lat == nil || lon == nil {
			if needed[id] || lt == 0 || lt == 1 {
				return errors.New("boarding stop/station coordinates required")
			}
			lat = new(float64)
			lon = new(float64)
		}
		if *lat < -90 || *lat > 90 || *lon < -180 || *lon > 180 {
			return errors.New("coordinates out of range")
		}
		allStops[id] = Stop{id, m["stop_code"], m["stop_name"], *lat, *lon, lt, m["parent_station"]}
		return nil
	}); e != nil {
		return nil, e
	}
	for id := range needed {
		visited := map[string]bool{}
		for id != "" {
			if visited[id] {
				return nil, errors.New("parent stop cycle")
			}
			visited[id] = true
			v, ok := allStops[id]
			if !ok {
				return nil, fmt.Errorf("unknown stop %s", id)
			}
			d.Stops[id] = v
			id = v.Parent
		}
	}
	knownServices := map[string]bool{}
	if e = read("calendar.txt", func(m map[string]string) error {
		id := m["service_id"]
		if !services[id] {
			return nil
		}
		if _, ok := d.Calendars[id]; ok {
			return errors.New("duplicate calendar")
		}
		a, e := ParseDate(m["start_date"])
		if e != nil {
			return e
		}
		b, e := ParseDate(m["end_date"])
		if e != nil || b < a {
			return errors.New("invalid calendar range")
		}
		c := Calendar{ID: id, Start: a, End: b}
		for i, k := range []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"} {
			v, e := integer(m, k, -1)
			if e != nil || v < 0 || v > 1 {
				return errors.New("invalid calendar weekday")
			}
			c.Days[i] = v == 1
		}
		d.Calendars[id] = c
		knownServices[id] = true
		return nil
	}); e != nil {
		return nil, e
	}
	seenExceptions := map[string]bool{}
	if e = read("calendar_dates.txt", func(m map[string]string) error {
		id := m["service_id"]
		if !services[id] {
			return nil
		}
		date, e := ParseDate(m["date"])
		if e != nil {
			return e
		}
		n, e := integer(m, "exception_type", -1)
		if e != nil || (n != 1 && n != 2) {
			return errors.New("invalid calendar exception")
		}
		key := id + "/" + date
		if seenExceptions[key] {
			return errors.New("duplicate service exception")
		}
		seenExceptions[key] = true
		knownServices[id] = true
		d.Exceptions = append(d.Exceptions, Exception{id, date, n == 1})
		return nil
	}); e != nil {
		return nil, e
	}
	for id := range services {
		if !knownServices[id] {
			return nil, fmt.Errorf("unknown service %s", id)
		}
	}
	if e = read("shapes.txt", func(m map[string]string) error {
		id := m["shape_id"]
		if !shapes[id] {
			return nil
		}
		seq, e := integer(m, "shape_pt_sequence", -1)
		if e != nil || seq < 0 {
			return errors.New("invalid shape sequence")
		}
		lat, e := strconv.ParseFloat(m["shape_pt_lat"], 64)
		if e != nil || !finite(lat) || math.Abs(lat) > 90 {
			return errors.New("invalid shape latitude")
		}
		lon, e := strconv.ParseFloat(m["shape_pt_lon"], 64)
		if e != nil || !finite(lon) || math.Abs(lon) > 180 {
			return errors.New("invalid shape longitude")
		}
		dist, e := optionalFloat(m["shape_dist_traveled"])
		if e != nil {
			return e
		}
		d.Shapes[id] = append(d.Shapes[id], Point{seq, lat, lon, dist})
		return nil
	}); e != nil {
		return nil, e
	}
	for id, p := range d.Shapes {
		sort.Slice(p, func(i, j int) bool { return p[i].Sequence < p[j].Sequence })
		for i := 1; i < len(p); i++ {
			if p[i].Sequence == p[i-1].Sequence {
				return nil, fmt.Errorf("duplicate shape sequence %s", id)
			}
		}
	}
	if e = read("frequencies.txt", func(m map[string]string) error {
		id := m["trip_id"]
		if d.Trips[id] == nil {
			return nil
		}
		a, e := ParseTime(m["start_time"])
		if e != nil {
			return e
		}
		b, e := ParseTime(m["end_time"])
		if e != nil {
			return e
		}
		head, e := integer(m, "headway_secs", 0)
		if e != nil || head <= 0 || a == nil || b == nil || *b <= *a {
			return errors.New("invalid frequency range")
		}
		exact, e := integer(m, "exact_times", 0)
		if e != nil || exact < 0 || exact > 1 {
			return errors.New("invalid frequency exact flag")
		}
		if exact == 0 {
			return errors.New("selected headway-only service requires explicit live instances; activation not yet supported")
		}
		d.Frequencies = append(d.Frequencies, Frequency{id, *a, *b, head, true})
		return nil
	}); e != nil {
		return nil, e
	}
	if e = read("feed_info.txt", func(m map[string]string) error {
		d.Version = m["feed_version"]
		if v := m["feed_start_date"]; v != "" {
			date, e := ParseDate(v)
			if e != nil {
				return e
			}
			d.Start = date
		}
		if v := m["feed_end_date"]; v != "" {
			date, e := ParseDate(v)
			if e != nil {
				return e
			}
			d.End = date
		}
		return nil
	}); e != nil {
		return nil, e
	}
	for _, t := range d.Trips {
		sort.Slice(t.Stops, func(i, j int) bool { return t.Stops[i].Sequence < t.Stops[j].Sequence })
		if len(t.Stops) < 2 {
			return nil, fmt.Errorf("trip %s has fewer than two stops", t.ID)
		}
		previous := -1
		for i, v := range t.Stops {
			if i > 0 && v.Sequence == t.Stops[i-1].Sequence {
				return nil, fmt.Errorf("duplicate stop sequence in %s", t.ID)
			}
			if v.Arrival != nil && *v.Arrival < previous {
				return nil, fmt.Errorf("non-monotonic times in %s", t.ID)
			}
			if v.Arrival != nil {
				previous = *v.Arrival
			}
			if v.Departure != nil {
				if *v.Departure < previous {
					return nil, fmt.Errorf("departure before arrival in %s", t.ID)
				}
				previous = *v.Departure
			}
		}
		if t.Stops[0].Arrival == nil && t.Stops[0].Departure == nil {
			return nil, fmt.Errorf("trip %s missing initial time", t.ID)
		}
		last := t.Stops[len(t.Stops)-1]
		if last.Arrival == nil && last.Departure == nil {
			return nil, fmt.Errorf("trip %s missing final time", t.ID)
		}
		if t.ShapeID != "" && len(d.Shapes[t.ShapeID]) == 0 {
			d.Warnings = appendUnique(d.Warnings, "Some trips have no geometry; using stop-based matching")
		}
	}
	if d.Start == "" || d.End == "" {
		var dates []string
		for _, c := range d.Calendars {
			dates = append(dates, c.Start, c.End)
		}
		for _, v := range d.Exceptions {
			if v.Added {
				dates = append(dates, v.Date)
			}
		}
		sort.Strings(dates)
		if len(dates) > 0 {
			if d.Start == "" {
				d.Start = dates[0]
			}
			if d.End == "" {
				d.End = dates[len(dates)-1]
			}
		}
	}
	if d.Start == "" || d.End == "" || d.End < d.Start {
		return nil, errors.New("no valid service coverage")
	}
	supported := map[string]bool{}
	for _, n := range []string{"agency.txt", "routes.txt", "stops.txt", "trips.txt", "stop_times.txt", "calendar.txt", "calendar_dates.txt", "shapes.txt", "frequencies.txt", "feed_info.txt"} {
		supported[n] = true
	}
	for n := range files {
		if !supported[n] {
			d.Warnings = append(d.Warnings, "Ignored "+n)
		}
	}
	sort.Strings(d.Warnings)
	return d, nil
}
func integer(m map[string]string, k string, def int) (int, error) {
	v := m[k]
	if v == "" {
		return def, nil
	}
	n, e := strconv.Atoi(v)
	if e != nil {
		return 0, fmt.Errorf("invalid %s", k)
	}
	return n, nil
}
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func optionalFloat(s string) (*float64, error) {
	if s == "" {
		return nil, nil
	}
	n, e := strconv.ParseFloat(s, 64)
	if e != nil || !finite(n) {
		return nil, errors.New("invalid numeric value")
	}
	return &n, nil
}
func appendUnique(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}
