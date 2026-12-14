package publicbus

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strconv"
	"time"
)

// Bus devices are instances of one RTDB template, so operators manage the
// actions for a late, off-route or lost bus once on Templates.PublicBus
// instead of on every trip's device.
const (
	busTemplateDevice  = "PublicBus"
	busTemplateName    = "Templates." + busTemplateDevice
	busTemplateVersion = 1
	// Session-less ingest is acknowledged when queued, not when applied. Let the
	// template's tags exist before instances try to link to them.
	busTemplateSettle = 3 * time.Second
	busTemplateRetry  = 5 * time.Minute
)

type templatePublisher interface {
	PublishTemplate(context.Context, string, map[string]map[string]any) error
	PublishDeviceWithTemplate(context.Context, string, string, string, map[string]map[string]any) error
}

// Guarded by publishMu.
type busTemplateState struct {
	readyAt     time.Time
	nextAttempt time.Time
}

func templateTag(value any, description, units string) map[string]any {
	tag := map[string]any{"value": value, "description": description}
	if units != "" {
		tag["units"] = units
	}
	return tag
}

func templateAlarm(tag map[string]any, hi, lo *float64, hiMessage, loMessage, rtnMessage string) map[string]any {
	event := func(enabled bool, severity, message string) map[string]any {
		// Operators choose who is notified on the template; never page anyone by default.
		return map[string]any{"enabled": enabled, "severity": severity, "message": message, "notificationId": "none"}
	}
	limits := map[string]any{"hiEvent": event(hi != nil, "WARN", hiMessage), "lowEvent": event(lo != nil, "WARN", loMessage), "rtnEvent": event(true, "INFO", rtnMessage)}
	if hi != nil {
		limits["hi"] = *hi
	}
	if lo != nil {
		limits["lo"] = *lo
	}
	tag["limits"] = limits
	return tag
}

// busTemplateGroups mirrors every tag in busSnapshots so all instance tags link
// to the template. Values are in the normal range so the template never alarms.
// Default actions are included only when provisioning a new template version;
// later sends must not overwrite limits or notifications an operator changed.
func busTemplateGroups(withActions bool) map[string]map[string]any {
	groups := map[string]map[string]any{
		"meta": {
			"lat":               templateTag(0.0, "Latitude", "deg"),
			"lon":               templateTag(0.0, "Longitude", "deg"),
			"online":            templateTag(true, "Position is current", ""),
			"ts":                templateTag(0.0, "Position observed at", "ms"),
			"estimated":         templateTag(false, "Position is estimated", ""),
			"orientation":       templateTag(0.0, "Heading", "deg"),
			"orientation_known": templateTag(false, "Heading was reported", ""),
			"vehicle_id":        templateTag("", "Source vehicle identity", ""),
			"vehicle_label":     templateTag("", "Public vehicle label", ""),
			"session":           templateTag("", "Trip session", ""),
		},
		"status": {
			"stale":                   templateTag(false, "Position is no longer updating", ""),
			"kind":                    templateTag("public_bus", "Vehicle kind", ""),
			"state":                   templateTag("", "Reported vehicle status", ""),
			"source":                  templateTag("", "Telemetry source", ""),
			"trip_id":                 templateTag("", "GTFS trip", ""),
			"route_id":                templateTag("", "GTFS route", ""),
			"speed_kph":               templateTag(0.0, "Speed", "km/h"),
			"active":                  templateTag(true, "Trip is active", ""),
			"lifecycle":               templateTag("", "Trip lifecycle state", ""),
			"reason":                  templateTag("", "Trip lifecycle reason", ""),
			"service_date":            templateTag("", "Service date", ""),
			"start_time":              templateTag("", "Scheduled trip start", ""),
			"next_stop_id":            templateTag("", "Next stop", ""),
			"next_stop_sequence":      templateTag(0.0, "Next stop sequence", ""),
			"progress_m":              templateTag(0.0, "Distance travelled along trip", "m"),
			"remaining_m":             templateTag(0.0, "Distance remaining on trip", "m"),
			"delay_seconds":           templateTag(0.0, "Schedule delay (positive is late)", "s"),
			"delay_valid":             templateTag(false, "Schedule delay is reliable", ""),
			"confidence":              templateTag("", "Prediction confidence", ""),
			"observation_age_seconds": templateTag(0.0, "Age of last position", "s"),
			"deviation":               templateTag(false, "Bus is off route", ""),
			"distance_from_route_m":   templateTag(0.0, "Distance from route", "m"),
			"deviation_since":         templateTag(0.0, "Off route since", "ms"),
			"destination":             templateTag("", "Trip headsign", ""),
			"direction":               templateTag(0.0, "GTFS direction", ""),
		},
	}
	if withActions {
		late, early, on := 300.0, -180.0, 0.5
		status := groups["status"]
		templateAlarm(status["delay_seconds"].(map[string]any), &late, &early, "Bus running more than 5 minutes late", "Bus running more than 3 minutes early", "Bus back on schedule")
		templateAlarm(status["deviation"].(map[string]any), &on, nil, "Bus off route", "", "Bus back on route")
		templateAlarm(status["stale"].(map[string]any), &on, nil, "Bus position not updating", "", "Bus position updating again")
	}
	return groups
}

// busTemplateName returns the template for new bus payloads, or "" while bus
// devices must stay standalone (no permission yet, or template still settling).
func (a *App) busTemplateName(now time.Time) string {
	if a.busTemplate.readyAt.IsZero() || now.Before(a.busTemplate.readyAt) {
		return ""
	}
	return busTemplateName
}

// ensureBusTemplate provisions the template once per process. Failures are
// retried later; buses publish as standalone devices in the meantime.
func (a *App) ensureBusTemplate(ctx context.Context, now time.Time) {
	publisher, ok := a.Publisher.(templatePublisher)
	if !ok || !a.busTemplate.readyAt.IsZero() || now.Before(a.busTemplate.nextAttempt) {
		return
	}
	var stored string
	err := a.Store.DB.QueryRowContext(ctx, a.Store.Query(`SELECT data FROM config_value WHERE kind='xact_template' AND id=?`), busTemplateDevice).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("XACT bus template: %v", err)
		a.busTemplate.nextAttempt = now.Add(busTemplateRetry)
		return
	}
	// Always resend tags so a reset RTDB still has a template to link to.
	upgrade := stored != strconv.Itoa(busTemplateVersion)
	if err = publisher.PublishTemplate(ctx, busTemplateDevice, busTemplateGroups(upgrade)); err != nil {
		log.Printf("XACT bus template %s not provisioned, buses stay standalone: %v", busTemplateName, err)
		a.busTemplate.nextAttempt = now.Add(busTemplateRetry)
		return
	}
	if upgrade {
		if _, err = a.Store.Exec(ctx, `INSERT INTO config_value(kind,id,data) VALUES('xact_template',?,?) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data`, busTemplateDevice, strconv.Itoa(busTemplateVersion)); err != nil {
			// Default actions would be resent next start; still use the template.
			log.Printf("XACT bus template version: %v", err)
		}
		log.Printf("XACT bus template %s provisioned (version %d)", busTemplateName, busTemplateVersion)
	}
	a.busTemplate.readyAt = now.Add(busTemplateSettle)
}
