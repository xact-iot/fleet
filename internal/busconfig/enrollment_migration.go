package busconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Version 2 moves vehicle ownership entirely into timed trip assignments.
// Device credentials, active assignments, sessions and history remain intact.
func (s *Store) migratePhoneEnrollments(ctx context.Context, tx *sql.Tx) error {
	var applied int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migration WHERE version=2`).Scan(&applied); err != nil {
		return err
	}
	if applied != 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,data FROM config_value WHERE kind='reporter'`)
	if err != nil {
		return err
	}
	updates := map[string]string{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		var reporter map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &reporter); err != nil || reporter == nil {
			rows.Close()
			return errors.New("invalid stored phone enrollment")
		}
		if _, exists := reporter["vehicle_id"]; exists {
			delete(reporter, "vehicle_id")
			updated, err := json.Marshal(reporter)
			if err != nil {
				rows.Close()
				return err
			}
			updates[id] = string(updated)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for id, raw := range updates {
		if _, err := tx.ExecContext(ctx, s.q(`UPDATE config_value SET data=? WHERE kind='reporter' AND id=?`), raw, id); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, s.q(`INSERT INTO schema_migration(version,applied_at_ms) VALUES(2,?)`), time.Now().UnixMilli())
	return err
}
