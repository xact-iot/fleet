package xact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"fleet-tracking/internal/fleet"
	nats "github.com/nats-io/nats.go"
)

const ingestPrefix = "xact.internal.ingest_request."

var subjectToken = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

type requester interface {
	RequestWithContext(context.Context, string, []byte) (*nats.Msg, error)
}

type Publisher struct {
	conn   requester
	tenant string
	zone   string
}

type tagData struct {
	Groups       map[string]map[string]any
	DirectTags   map[string]any
	TSUnixMilli  int64
	TemplateName string `json:",omitempty"`
}

// TemplatesDeviceType is the organisation-root branch holding reusable RTDB
// device templates. Template names are relative to the organisation, so they
// are always published without a zone.
const TemplatesDeviceType = "Templates"

type ingestEvent struct {
	Operation  string  `json:"operation,omitempty"`
	Session    string  `json:"session,omitempty"`
	Tenant     string  `json:"tenant"`
	Zone       string  `json:"zone"`
	DeviceType string  `json:"device_type"`
	DeviceName string  `json:"device_name"`
	TagData    tagData `json:"tag_data"`
}

type ingestReply struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

func NewPublisher(conn requester, tenant, zone string) (*Publisher, error) {
	if conn == nil || !subjectToken.MatchString(tenant) || (zone != "" && !subjectToken.MatchString(zone)) {
		return nil, errors.New("invalid NATS connection, tenant, or zone")
	}
	return &Publisher{conn: conn, tenant: tenant, zone: zone}, nil
}

func ConnectFromEnv() (*Publisher, func(), error) {
	password := os.Getenv("NATS_INTERNAL_PASSWORD")
	if password == "" {
		return nil, nil, errors.New("NATS_INTERNAL_PASSWORD is required")
	}
	tenant := os.Getenv("XACT_TENANT")
	if tenant == "" {
		tenant = "default"
	}
	zone := os.Getenv("XACT_ZONE")
	if !subjectToken.MatchString(tenant) || (zone != "" && !subjectToken.MatchString(zone)) {
		return nil, nil, errors.New("XACT_TENANT or XACT_ZONE contains invalid NATS subject characters")
	}
	serverURL := os.Getenv("NATS_URL")
	if serverURL == "" {
		serverURL = nats.DefaultURL
	}
	nc, err := nats.Connect(serverURL,
		nats.Name("fleet-tracking-driver"),
		nats.UserInfo("internal", password),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
		nats.Timeout(5*time.Second),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to XACT NATS: %w", err)
	}
	p, err := NewPublisher(nc, tenant, zone)
	if err != nil {
		nc.Close()
		return nil, nil, err
	}
	return p, nc.Close, nil
}

func (p *Publisher) Publish(ctx context.Context, v fleet.Vehicle) error {
	if !subjectToken.MatchString(v.ID) || !fleet.ValidKind(v.Kind) {
		return errors.New("invalid device name or kind for NATS subject")
	}
	deviceType := strings.ToUpper(string(v.Kind))
	subject := ingestPrefix + p.tenant
	if p.zone != "" {
		subject += ".zone." + p.zone
	}
	subject += "." + deviceType + "." + v.ID
	event := ingestEvent{
		Tenant: p.tenant, Zone: p.zone, DeviceType: deviceType, DeviceName: v.ID,
		TagData: tagData{
			Groups: map[string]map[string]any{
				"meta":   {"lat": v.Lat, "lon": v.Lon, "orientation": v.HeadingDeg, "online": !v.Stale, "ts": v.ObservedAt.UnixMilli(), "estimated": v.Estimated},
				"status": {"speed_kph": v.SpeedKPH, "state": v.Status, "problem": v.Problem, "stale": v.Stale, "kind": string(v.Kind)},
			},
			TSUnixMilli: time.Now().UnixMilli(),
		},
	}
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	message, err := p.conn.RequestWithContext(requestCtx, subject, data)
	if err != nil {
		return fmt.Errorf("NATS ingest request: %w", err)
	}
	var reply ingestReply
	if err := json.Unmarshal(message.Data, &reply); err != nil {
		return fmt.Errorf("invalid NATS ingest reply: %w", err)
	}
	if reply.Status != "accepted" {
		return fmt.Errorf("NATS ingest %s: %s", reply.Status, reply.Error)
	}
	return nil
}

// PublishDevice sends an application-owned device snapshot through native XACT ingest.
func (p *Publisher) PublishDevice(ctx context.Context, deviceType, id string, groups map[string]map[string]any) error {
	return p.ingest(ctx, p.zone, deviceType, id, "", groups)
}

// PublishDeviceWithTemplate also links the device node to an RTDB template,
// for example "Templates.PublicBus". Matching tags share the template's
// pipeline, so limits, events and notifications are managed once.
func (p *Publisher) PublishDeviceWithTemplate(ctx context.Context, deviceType, id, templateName string, groups map[string]map[string]any) error {
	if templateName != "" && !validDeviceTypePath(templateName) {
		return errors.New("invalid XACT template name")
	}
	return p.ingest(ctx, p.zone, deviceType, id, templateName, groups)
}

// PublishTemplate provisions or updates the template device Templates.<name>.
func (p *Publisher) PublishTemplate(ctx context.Context, name string, groups map[string]map[string]any) error {
	return p.ingest(ctx, "", TemplatesDeviceType, name, "", groups)
}

func (p *Publisher) ingest(ctx context.Context, zone, deviceType, id, templateName string, groups map[string]map[string]any) error {
	if !validDeviceTypePath(deviceType) || !subjectToken.MatchString(id) || len(id) > 64 {
		return errors.New("invalid XACT device identity")
	}
	subject := ingestPrefix + p.tenant
	if zone != "" {
		subject += ".zone." + zone
	}
	subject += "." + deviceType + "." + id
	session := ""
	if meta := groups["meta"]; meta != nil {
		session, _ = meta["session"].(string)
	}
	raw, err := json.Marshal(ingestEvent{Session: session, Tenant: p.tenant, Zone: zone, DeviceType: deviceType, DeviceName: id, TagData: tagData{Groups: groups, TSUnixMilli: time.Now().UnixMilli(), TemplateName: templateName}})
	if err != nil {
		return err
	}
	timeout := 5 * time.Second
	if session != "" {
		timeout = 35 * time.Second
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply, err := p.conn.RequestWithContext(c, subject, raw)
	if err != nil {
		return err
	}
	var result ingestReply
	if err = json.Unmarshal(reply.Data, &result); err != nil {
		return err
	}
	if result.Status != "accepted" {
		return fmt.Errorf("XACT ingest rejected: %s", result.Error)
	}
	return nil
}

// Device type containers may be nested in RTDB; each component must still be
// a literal NATS token, never a wildcard or an empty path component.
func validDeviceTypePath(path string) bool {
	for _, token := range strings.Split(path, ".") {
		if !subjectToken.MatchString(token) {
			return false
		}
	}
	return true
}

// DeleteDevice retires a legacy unversioned device path.
func (p *Publisher) DeleteDevice(ctx context.Context, deviceType, id string) error {
	return p.DeleteDeviceSession(ctx, deviceType, id, "")
}

// DeleteDeviceSession retires only this trip session at a reusable vehicle path.
func (p *Publisher) DeleteDeviceSession(ctx context.Context, deviceType, id, session string) error {
	if !validDeviceTypePath(deviceType) || !subjectToken.MatchString(id) || len(id) > 64 {
		return errors.New("invalid XACT device identity")
	}
	subject := "xact.internal.delete_request." + p.tenant
	if p.zone != "" {
		subject += ".zone." + p.zone
	}
	subject += "." + deviceType + "." + id
	raw, err := json.Marshal(ingestEvent{Operation: "delete", Session: session, Tenant: p.tenant, Zone: p.zone, DeviceType: deviceType, DeviceName: id})
	if err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	msg, err := p.conn.RequestWithContext(c, subject, raw)
	if err != nil {
		return err
	}
	var result ingestReply
	if err = json.Unmarshal(msg.Data, &result); err != nil {
		return err
	}
	if result.Status != "accepted" {
		return fmt.Errorf("XACT delete rejected: %s", result.Error)
	}
	return nil
}
