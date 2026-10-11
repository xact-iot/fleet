package publicbus

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"fleet-tracking/internal/businput"
)

// ConfigureInputKeysFromEnv registers unassigned input sources without persisting
// secrets, source registrations, or credentials in the application database.
func (a *App) ConfigureInputKeysFromEnv(ctx context.Context) error {
	keys := map[string]string{}
	if raw := os.Getenv("PUBLIC_BUS_INPUT_KEYS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &keys); err != nil {
			return errors.New("PUBLIC_BUS_INPUT_KEYS must be a JSON object of source IDs to keys")
		}
		if keys == nil {
			return errors.New("PUBLIC_BUS_INPUT_KEYS must be a JSON object")
		}
	}
	if len(keys) > 0 && a.Environment == "production" {
		return errors.New("demo and simulation input keys require a demo or test environment")
	}
	hashes := map[string]string{}
	for id, key := range keys {
		if !businput.Token.MatchString(id) || strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") {
			return errors.New("PUBLIC_BUS_INPUT_KEYS contains an invalid source ID or key")
		}
		hashes[id] = SecretHash(key)
	}
	a.mu.Lock()
	for id := range hashes {
		if src, ok := a.sources[id]; ok && src.RequireAssignment {
			a.mu.Unlock()
			return errors.New("input key conflicts with an enrolled phone source")
		}
	}
	a.inputKeyHashes = hashes
	a.mu.Unlock()
	return a.Reload(ctx)
}

func validInputKey(key, expectedHash string) bool {
	return key != "" && expectedHash != "" && subtle.ConstantTimeCompare([]byte(SecretHash(key)), []byte(expectedHash)) == 1
}
