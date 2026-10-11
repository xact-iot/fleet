// Package businput is the provider-independent observation protocol shared by
// phones, external producers and the application consumer.
package businput

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	nats "github.com/nats-io/nats.go"
	"math"
	"os"
	"regexp"
	"strings"
	"time"
)

const Version = 1
const MaxBatchBytes = 256 << 10

var Token = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type TripRef struct {
	TripID       string `json:"trip_id,omitempty"`
	RouteID      string `json:"route_id,omitempty"`
	ServiceDate  string `json:"service_date,omitempty"`
	StartTime    string `json:"start_time,omitempty"`
	Relationship string `json:"relationship,omitempty"`
}

func (t TripRef) Key() string { return t.TripID + "/" + t.ServiceDate + "/" + t.StartTime }

type Position struct {
	VehicleID    string   `json:"vehicle_id"`
	VehicleLabel string   `json:"vehicle_label,omitempty"`
	Lat          float64  `json:"lat"`
	Lon          float64  `json:"lon"`
	Speed        *float64 `json:"speed_mps,omitempty"`
	Bearing      *float64 `json:"bearing_deg,omitempty"`
	Accuracy     *float64 `json:"accuracy_m,omitempty"`
	Trip         TripRef  `json:"trip,omitempty"`
	Sequence     *int     `json:"stop_sequence,omitempty"`
	AssignmentID string   `json:"assignment_id,omitempty"`
	Status       string   `json:"status,omitempty"`
}
type StopUpdate struct {
	StopID         string `json:"stop_id,omitempty"`
	Sequence       *int   `json:"sequence,omitempty"`
	Relationship   string `json:"relationship,omitempty"`
	Arrival        *int64 `json:"arrival_at,omitempty"`
	Departure      *int64 `json:"departure_at,omitempty"`
	ArrivalDelay   *int   `json:"arrival_delay,omitempty"`
	DepartureDelay *int   `json:"departure_delay,omitempty"`
	Uncertainty    *int   `json:"uncertainty,omitempty"`
}
type TripUpdate struct {
	Trip         TripRef      `json:"trip"`
	VehicleID    string       `json:"vehicle_id,omitempty"`
	VehicleLabel string       `json:"vehicle_label,omitempty"`
	Delay        *int         `json:"delay,omitempty"`
	Stops        []StopUpdate `json:"stops"`
}
type Alert struct {
	ID       string   `json:"id"`
	Text     string   `json:"text"`
	RouteIDs []string `json:"route_ids,omitempty"`
	StopIDs  []string `json:"stop_ids,omitempty"`
	Starts   *int64   `json:"starts,omitempty"`
	Ends     *int64   `json:"ends,omitempty"`
}
type Event struct {
	Version    int         `json:"schema_version"`
	ID         string      `json:"event_id"`
	Source     string      `json:"source_id"`
	Epoch      string      `json:"producer_epoch"`
	Sequence   int64       `json:"sequence_no"`
	Type       string      `json:"type"`
	ObservedAt time.Time   `json:"observed_at"`
	EntityID   string      `json:"entity_id,omitempty"`
	Deleted    bool        `json:"deleted,omitempty"`
	Position   *Position   `json:"position,omitempty"`
	Update     *TripUpdate `json:"update,omitempty"`
	Alert      *Alert      `json:"alert,omitempty"`
}
type Snapshot struct {
	ID        string    `json:"id"`
	Stream    string    `json:"stream"`
	Timestamp time.Time `json:"timestamp"`
	Full      bool      `json:"full"`
	Chunk     int       `json:"chunk"`
	Chunks    int       `json:"chunks"`
}
type Batch struct {
	Version  int       `json:"version"`
	ID       string    `json:"batch_id"`
	Snapshot *Snapshot `json:"snapshot,omitempty"`
	Events   []Event   `json:"events"`
}
type Result struct {
	ID     string `json:"event_id"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}
type Reply struct {
	OK      bool     `json:"ok"`
	Results []Result `json:"results"`
	Error   string   `json:"error,omitempty"`
}

func Subject(tenant, scope, source string) (string, error) {
	if !Token.MatchString(tenant) || !Token.MatchString(scope) || !Token.MatchString(source) {
		return "", errors.New("invalid input scope/source")
	}
	return "xact.app.v1." + tenant + ".public_bus." + scope + ".ingest." + source, nil
}
func Hash(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (e Event) Validate(now time.Time) error {
	if e.Version != Version || e.ID == "" || len(e.ID) > 256 || !Token.MatchString(e.Source) || e.Epoch == "" || e.Sequence < 0 {
		return errors.New("invalid event envelope")
	}
	if e.ObservedAt.IsZero() || e.ObservedAt.After(now.Add(30*time.Second)) || e.ObservedAt.Before(now.Add(-24*time.Hour)) {
		return errors.New("observation outside 24-hour retry window or clock ahead")
	}
	if e.Deleted {
		if e.EntityID == "" {
			return errors.New("deletion needs entity ID")
		}
		return nil
	}
	switch e.Type {
	case "vehicle_observation":
		p := e.Position
		if p == nil || p.VehicleID == "" || len(p.VehicleID) > 256 || !finite(p.Lat) || !finite(p.Lon) || math.Abs(p.Lat) > 90 || math.Abs(p.Lon) > 180 {
			return errors.New("invalid vehicle position")
		}
		if p.Speed != nil && (!finite(*p.Speed) || *p.Speed < 0 || *p.Speed > 60) {
			return errors.New("invalid speed")
		}
		if p.Bearing != nil && (!finite(*p.Bearing) || *p.Bearing < 0 || *p.Bearing > 360) {
			return errors.New("invalid bearing")
		}
		if p.Accuracy != nil && (!finite(*p.Accuracy) || *p.Accuracy < 0) {
			return errors.New("invalid accuracy")
		}
	case "trip_update":
		if e.Update == nil || e.Update.Trip.TripID == "" {
			return errors.New("trip update needs trip ID")
		}
	case "service_alert":
		if e.Alert == nil || len(e.Alert.Text) > 16384 {
			return errors.New("invalid alert")
		}
	case "source_health":
	default:
		return errors.New("unsupported event type")
	}
	return nil
}
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func ConnectFromEnv(name string) (*nats.Conn, error) {
	url := os.Getenv("NATS_URL")
	if url == "" {
		url = nats.DefaultURL
	}
	opts := []nats.Option{nats.Name(name), nats.Timeout(5 * time.Second), nats.MaxReconnects(-1), nats.ReconnectWait(2 * time.Second)}
	if file := os.Getenv("NATS_CREDS_FILE"); file != "" {
		opts = append(opts, nats.UserCredentials(file))
	} else {
		user, password := os.Getenv("NATS_USER"), os.Getenv("NATS_PASSWORD")
		if user == "" || password == "" || user == "internal" {
			return nil, errors.New("scoped NATS_USER/NATS_PASSWORD or NATS_CREDS_FILE required")
		}
		opts = append(opts, nats.UserInfo(user, password), nats.CustomInboxPrefix("_INBOX."+strings.ReplaceAll(user, ":", "_")))
	}
	return nats.Connect(url, opts...)
}

// Feed acknowledgments finish before XACT's 30-second dynamic reply grant expires.
const RequestTimeout = 25 * time.Second
const RequestDeadlineHeader = "X-Public-Bus-Deadline"
const InputKeyHeader = "X-Public-Bus-Key"

func Send(ctx context.Context, nc *nats.Conn, subject string, b Batch, key string) error {
	if key == "" {
		return errors.New("BUS_INPUT_KEY required")
	}
	raw, e := json.Marshal(b)
	if e != nil {
		return e
	}
	if len(raw) > MaxBatchBytes {
		return errors.New("batch exceeds input payload limit")
	}
	c, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	request := &nats.Msg{Subject: subject, Data: raw, Header: nats.Header{}}
	deadline, _ := c.Deadline()
	request.Header.Set(RequestDeadlineHeader, fmt.Sprint(deadline.UnixMilli()))
	request.Header.Set(InputKeyHeader, key)
	msg, e := nc.RequestMsgWithContext(c, request)
	if e != nil {
		return e
	}
	var reply Reply
	if e = json.Unmarshal(msg.Data, &reply); e != nil {
		return e
	}
	if !reply.OK {
		return fmt.Errorf("input rejected: %s", reply.Error)
	}
	for _, v := range reply.Results {
		if v.Status == "rejected" {
			return fmt.Errorf("event rejected: %s", v.Error)
		}
	}
	return nil
}

// Batches sizes encoded messages and includes completion metadata so partial
// feed delivery can never be mistaken for a completed full snapshot.
func Batches(events []Event, snap Snapshot) []Batch {
	out := []Batch{}
	current := Batch{Version: Version, Events: []Event{}}
	size := 1024
	for _, e := range events {
		raw, _ := json.Marshal(e)
		if size+len(raw) > MaxBatchBytes && len(current.Events) > 0 {
			out = append(out, current)
			current = Batch{Version: Version, Events: []Event{}}
			size = 1024
		}
		current.Events = append(current.Events, e)
		size += len(raw) + 1
	}
	out = append(out, current)
	for i := range out {
		x := snap
		x.Chunk = i
		x.Chunks = len(out)
		out[i].Snapshot = &x
		out[i].ID = snap.ID + "-" + fmt.Sprint(i)
	}
	return out
}
func Env(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

// ProducerFromEnv requires an explicit identity and application input key.
// Scoped NATS credentials remain necessary for transport authorization.
func ProducerFromEnv() (string, string, error) {
	source, key := os.Getenv("BUS_INPUT_SOURCE_ID"), os.Getenv("BUS_INPUT_KEY")
	if !Token.MatchString(source) || key == "" || strings.ContainsAny(key, "\r\n") {
		return "", "", errors.New("BUS_INPUT_SOURCE_ID and BUS_INPUT_KEY required")
	}
	return source, key, nil
}
