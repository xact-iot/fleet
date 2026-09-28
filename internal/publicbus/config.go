package publicbus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"fleet-tracking/internal/businput"
)

type Source struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Purpose       string `json:"purpose"`
	Enabled       bool   `json:"enabled"`
	MaxAgeSeconds int    `json:"max_age_seconds"`
}
type Reporter struct {
	ID        string `json:"id"`
	TokenHash string `json:"token_hash,omitempty"`
	SourceID  string `json:"source_id"`
	VehicleID string `json:"vehicle_id"`
	Enabled   bool   `json:"enabled"`
}
type Assignment struct {
	ID         string           `json:"id"`
	VehicleID  string           `json:"vehicle_id"`
	ReporterID string           `json:"reporter_id"`
	Trip       businput.TripRef `json:"trip"`
	ValidFrom  time.Time        `json:"valid_from"`
	ValidTo    time.Time        `json:"valid_to"`
}
type Override struct {
	Enabled bool   `json:"enabled"`
	Name    string `json:"name,omitempty"`
}
type Feed struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}
type Bootstrap struct {
	Sources     []Source     `json:"sources"`
	Reporters   []Reporter   `json:"reporters"`
	Assignments []Assignment `json:"assignments"`
	Feeds       []Feed       `json:"feeds"`
}
type Session struct {
	ApplicationID string          `json:"application_id"`
	UserID        string          `json:"user_id"`
	Tenant        string          `json:"tenant"`
	Resource      string          `json:"resource"`
	Permissions   map[string]bool `json:"permissions"`
	ExpiresAt     time.Time       `json:"expires_at"`
	InboxPrefix   string          `json:"inbox_prefix"`
}
type Authorizer interface {
	Session(context.Context, string) (Session, error)
}
type XACTAuthorizer struct {
	URL    string
	Client *http.Client
}

func (a XACTAuthorizer) Session(ctx context.Context, token string) (Session, error) {
	var out Session
	if token == "" {
		return out, errors.New("session required")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(a.URL, "/")+"/api/v1/applications/public_bus/session", nil)
	if e != nil {
		return out, e
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := a.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	res, e := client.Do(req)
	if e != nil {
		return out, errors.New("XACT authorization unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return out, errors.New("session invalid or authorization unavailable")
	}
	e = json.NewDecoder(http.MaxBytesReader(nil, res.Body, 64<<10)).Decode(&out)
	return out, e
}
func SecretHash(s string) string { v := sha256.Sum256([]byte(s)); return hex.EncodeToString(v[:]) }
func LoadBootstrap(file string) (Bootstrap, error) {
	var b Bootstrap
	if file == "" {
		return b, nil
	}
	raw, e := os.ReadFile(file)
	if e != nil {
		return b, e
	}
	e = json.Unmarshal(raw, &b)
	return b, e
}
func ValidateSource(v Source, environment string) error {
	if !businput.Token.MatchString(v.ID) {
		return errors.New("invalid source ID")
	}
	switch v.Kind {
	case "mobile", "translink", "simulator", "replay":
	default:
		return errors.New("unsupported source kind")
	}
	switch v.Purpose {
	case "production", "demo", "test":
	default:
		return errors.New("invalid source purpose")
	}
	if environment == "production" && (v.Kind != "mobile" || v.Purpose != "production") {
		return errors.New("production accepts only production mobile sources")
	}
	if v.MaxAgeSeconds < 5 || v.MaxAgeSeconds > 600 {
		return errors.New("source freshness must be 5–600 seconds")
	}
	return nil
}
func validateFeed(f Feed) error {
	u, e := url.Parse(f.URL)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || !businput.Token.MatchString(f.ID) {
		return errors.New("feed requires an ID and configured HTTPS URL")
	}
	return nil
}
