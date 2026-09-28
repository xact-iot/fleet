package publicbus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"sort"
	"strings"
	"time"

	"fleet-tracking/internal/businput"
)

func DeviceID(kind, external string) string {
	h := sha256.Sum256([]byte(kind + "/" + external))
	return kind + "_" + hex.EncodeToString(h[:20])
}

type snapshot struct {
	Type   string                    `json:"type"`
	ID     string                    `json:"id"`
	Groups map[string]map[string]any `json:"groups"`
}

func (a *App) Snapshots(now time.Time) []snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.engine
	if e.Dataset == nil {
		return nil
	}
	d := e.Dataset
	boards := e.Boards(now, func(s, r string) bool { return enabled(a.routeOverrides, a.stopOverrides, s, r) })
	byStop := map[string][]int{}
	for i, v := range a.slots {
		byStop[v.StopID] = append(byStop[v.StopID], i)
	}
	out := []snapshot{}
	for stop, indices := range byStop {
		st, exists := d.Stops[stop]
		if !exists {
			// Retire the old device below using its last known coordinates.
			continue
		}
		name := st.Name
		if o := a.stopOverrides[stop]; o.Name != "" {
			name = o.Name
		}
		groups := map[string]map[string]any{"meta": {"lat": st.Lat, "lon": st.Lon, "name": name, "stop_id": stop, "stop_code": st.Code, "online": true}, "status": {"active": false, "message": "No arrivals in the next 2 hours"}}
		var fragment strings.Builder
		fmt.Fprintf(&fragment, `<section style="font:inherit;color:inherit;padding:8px"><strong>%s</strong><table style="width:100%%;border-collapse:collapse"><tbody>`, html.EscapeString(name))
		active := []int{}
		real := false
		sort.Slice(indices, func(i, j int) bool { return a.slots[indices[i]].Number < a.slots[indices[j]].Number })
		for _, i := range indices {
			slot := a.slots[i]
			route := d.Routes[slot.RouteID]
			routeName := route.Name()
			if o := a.routeOverrides[slot.RouteID]; o.Name != "" {
				routeName = o.Name
			}
			g := map[string]any{"route_id": slot.RouteID, "name": routeName, "active": slot.Active}
			arr := boards[stop][slot.RouteID]
			if slot.Active {
				active = append(active, slot.Number)
				fmt.Fprintf(&fragment, `<tr><th style="text-align:left;padding:4px">%s</th><td>`, html.EscapeString(routeName))
			}
			for n := 1; n <= 3; n++ {
				prefix := fmt.Sprintf("arrival%d_", n)
				g[prefix+"minutes"] = -1
				g[prefix+"valid"] = false
				g[prefix+"at"] = int64(0)
				g[prefix+"source"] = ""
				g[prefix+"destination"] = ""
				if slot.Active && len(arr) >= n {
					v := arr[n-1]
					g[prefix+"minutes"] = v.Minutes
					g[prefix+"valid"] = true
					g[prefix+"at"] = v.At.UnixMilli()
					g[prefix+"source"] = v.Source
					g[prefix+"destination"] = v.Destination
					real = real || v.Source != "scheduled"
					when := fmt.Sprintf("%d min", v.Minutes)
					if v.Minutes == 0 {
						when = "Due"
					}
					fmt.Fprintf(&fragment, `<div>%s <small>%s · %s</small></div>`, when, html.EscapeString(v.Destination), html.EscapeString(v.Source))
				}
			}
			if slot.Active {
				if len(arr) == 0 {
					fragment.WriteString("No upcoming arrivals")
				}
				if alert := e.AlertText(stop, slot.RouteID, now); alert != "" {
					fmt.Fprintf(&fragment, "<div>%s</div>", html.EscapeString(alert))
				}
				fragment.WriteString("</td></tr>")
			}
			groups[fmt.Sprintf("route%d", slot.Number)] = g
		}
		fragment.WriteString("</tbody></table>")
		for _, feed := range a.Feeds {
			if feed.ID == "translink" {
				fragment.WriteString(`<p style="font-size:.75em;opacity:.7">Route and arrival data used in this product or service is provided by permission of TransLink. TransLink assumes no responsibility for the accuracy or currency of the Data used in this product or service.</p>`)
				break
			}
		}
		if len(active) == 0 {
			fragment.WriteString("<p>Stop inactive</p>")
		}
		fragment.WriteString("</section>")
		groups["status"]["active"] = len(active) > 0
		groups["status"]["active_route_slots"] = joinInts(active)
		groups["status"]["realtime_available"] = real
		groups["status"]["stale"] = !real
		groups["display"] = map[string]any{"arrivals_html": fragment.String()}
		out = append(out, snapshot{"PUBLIC_BUS_STOP", DeviceID("stop", stop), groups})
	}
	for key, v := range e.Vehicles {
		p := v.Position
		if p == nil {
			continue
		}
		src := a.sources[v.Source]
		stale := !src.Enabled || now.Sub(v.ObservedAt) > time.Duration(src.MaxAgeSeconds)*time.Second
		groups := map[string]map[string]any{"meta": {"lat": p.Lat, "lon": p.Lon, "online": !stale, "ts": v.ObservedAt.UnixMilli(), "estimated": false}, "status": {"stale": stale, "kind": "public_bus", "state": p.Status, "source": v.Source, "trip_id": p.Trip.TripID, "route_id": p.Trip.RouteID}}
		if p.Bearing != nil {
			groups["meta"]["orientation"] = *p.Bearing
		}
		if p.Speed != nil {
			groups["status"]["speed_kph"] = *p.Speed * 3.6
		}
		out = append(out, snapshot{"PUBLIC_BUS", DeviceID("vehicle", key), groups})
	}
	return out
}
func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = fmt.Sprint(n)
	}
	return strings.Join(s, ",")
}
func (a *App) Publish(ctx context.Context, now time.Time) error {
	if a.Publisher == nil {
		return nil
	}
	a.publishMu.Lock()
	defer a.publishMu.Unlock()
	snapshots := a.Snapshots(now)
	present := map[string]bool{}
	for _, v := range snapshots {
		present[v.Type+"/"+v.ID] = true
	}
	// Retire previously published devices even when they are absent after activation.
	rows, e := a.Store.DB.QueryContext(ctx, `SELECT device_type,device_id,desired_json FROM device_sync_state`)
	if e != nil {
		return e
	}
	for rows.Next() {
		var typ, id, raw string
		if e = rows.Scan(&typ, &id, &raw); e != nil {
			rows.Close()
			return e
		}
		if !present[typ+"/"+id] {
			var v snapshot
			if json.Unmarshal([]byte(raw), &v) == nil {
				v.Groups["meta"]["online"] = false
				v.Groups["status"]["active"] = false
				v.Groups["status"]["stale"] = true
				v.Groups["display"] = map[string]any{"arrivals_html": "<p>Inactive</p>"}
				for name, g := range v.Groups {
					if strings.HasPrefix(name, "route") {
						g["active"] = false
						for n := 1; n <= 3; n++ {
							g[fmt.Sprintf("arrival%d_valid", n)] = false
							g[fmt.Sprintf("arrival%d_minutes", n)] = -1
						}
					}
				}
				snapshots = append(snapshots, v)
			}
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	var first error
	for _, v := range snapshots {
		raw, _ := json.Marshal(v)
		hash := businput.Hash(v)
		var ack string
		var last int64
		e = a.Store.DB.QueryRowContext(ctx, a.Store.Query(`SELECT ack_hash,last_ack_at_ms FROM device_sync_state WHERE device_type=? AND device_id=?`), v.Type, v.ID).Scan(&ack, &last)
		if e == nil && ack == hash && now.UnixMilli()-last < 600000 {
			continue
		}
		if _, e = a.Store.Exec(ctx, `INSERT INTO device_sync_state(device_type,device_id,desired_json,desired_hash) VALUES(?,?,?,?) ON CONFLICT(device_type,device_id) DO UPDATE SET desired_json=excluded.desired_json,desired_hash=excluded.desired_hash`, v.Type, v.ID, string(raw), hash); e != nil {
			return e
		}
		errText := ""
		if e = a.Publisher.PublishDevice(ctx, v.Type, v.ID, v.Groups); e != nil {
			errText = e.Error()
			if first == nil {
				first = e
			}
			a.Store.Exec(ctx, `UPDATE device_sync_state SET last_error=? WHERE device_type=? AND device_id=?`, errText, v.Type, v.ID)
		} else {
			a.Store.Exec(ctx, `UPDATE device_sync_state SET ack_hash=?,last_ack_at_ms=?,last_error='' WHERE device_type=? AND device_id=?`, hash, now.UnixMilli(), v.Type, v.ID)
		}
	}
	return first
}
