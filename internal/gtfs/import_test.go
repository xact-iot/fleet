package gtfs

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func feedZIP(t *testing.T, overrides map[string]string) string {
	t.Helper()
	files := map[string]string{
		"agency.txt":         "agency_id,agency_name,agency_url,agency_timezone\na,Example,https://example.org,America/Vancouver\n",
		"routes.txt":         "route_id,agency_id,route_short_name,route_long_name,route_type\nr,a,1,Main,3\nrail,a,T,Train,0\n",
		"stops.txt":          "stop_id,stop_name,stop_lat,stop_lon\ns1,First,49.280,-123.120\ns2,Second,49.290,-123.110\n",
		"trips.txt":          "route_id,service_id,trip_id,trip_headsign,shape_id\nr,weekday,t1,Second,sh1\nrail,weekday,t2,Station,\n",
		"stop_times.txt":     "trip_id,arrival_time,departure_time,stop_id,stop_sequence\nt1,23:55:00,23:55:00,s1,1\nt1,24:15:00,24:15:00,s2,2\n",
		"calendar.txt":       "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\nweekday,1,1,1,1,1,0,0,20260101,20261231\n",
		"calendar_dates.txt": "service_id,date,exception_type\nweekday,20260105,2\nweekday,20260110,1\n",
		"shapes.txt":         "shape_id,shape_pt_lat,shape_pt_lon,shape_pt_sequence\nsh1,49.280,-123.120,1\nsh1,49.290,-123.110,2\n",
	}
	for k, v := range overrides {
		files[k] = v
	}
	file := filepath.Join(t.TempDir(), "feed.zip")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for name, body := range files {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	return file
}
func TestImportBusSelectionServiceCalendarAndMidnight(t *testing.T) {
	d, err := Import(context.Background(), feedZIP(t, nil), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Routes) != 1 || len(d.Trips) != 1 || len(d.Stops) != 2 {
		t.Fatalf("wrong subset: %d routes %d trips %d stops", len(d.Routes), len(d.Trips), len(d.Stops))
	}
	if d.ServiceActive("weekday", "2026-01-05") || !d.ServiceActive("weekday", "2026-01-10") {
		t.Fatal("calendar exceptions ignored")
	}
	loc, err := d.Timezone()
	if err != nil {
		t.Fatal(err)
	}
	at, err := ServiceTime("2026-01-09", 24*3600+15*60, loc)
	if err != nil {
		t.Fatal(err)
	}
	if at.In(loc).Format("2006-01-02 15:04") != "2026-01-10 00:15" {
		t.Fatalf("after-midnight service time: %s", at.In(loc))
	}
}
func TestImportRejectsInvalidAndUnsafeFeeds(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"missing stop", map[string]string{"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence\nt1,23:55:00,23:55:00,missing,1\nt1,24:15:00,24:15:00,s2,2\n"}, "unknown stop"},
		{"headway only", map[string]string{"frequencies.txt": "trip_id,start_time,end_time,headway_secs,exact_times\nt1,06:00:00,08:00:00,600,0\n"}, "headway-only"},
		{"nonmonotonic", map[string]string{"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence\nt1,24:15:00,24:15:00,s1,1\nt1,23:55:00,23:55:00,s2,2\n"}, "non-monotonic"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Import(context.Background(), feedZIP(t, tc.files), ImportOptions{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %s, got %v", tc.want, err)
			}
		})
	}
	_ = time.UTC
}
