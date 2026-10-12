package publicbus

import (
	"fmt"
	"html"
	"strings"
	"unicode"

	"fleet-tracking/internal/gtfs"
)

func writeRouteHTML(out *strings.Builder, name, entries string) {
	fmt.Fprintf(out, `<section style="min-width:0"><h3 style="margin:0 0 6px;font:inherit;font-weight:700;font-size:0.9em;overflow-wrap:anywhere">%s</h3><div style="display:flex;flex-direction:column;gap:4px">%s</div></section>`, html.EscapeString(name), entries)
}

func writeArrivalHTML(out *strings.Builder, destination, when, bus, source string) {
	label, color := "Scheduled", "#596b75"
	switch source {
	case "estimated":
		label, color = "Live estimate", "#11766f"
	case "realtime":
		label, color = "Live prediction", "#11766f"
	}
	if destination == "" {
		destination = "Arrival"
	}
	fmt.Fprintf(out, `<div style="display:flex;align-items:flex-start;justify-content:space-between;gap:12px;padding:8px 10px;background:#f3f8fb;color:#19394a;border-radius:6px;border-left:3px solid %s"><div style="min-width:0;flex:1"><div style="font-weight:700;overflow-wrap:anywhere">%s</div>`, color, html.EscapeString(destination))
	if bus != "" {
		// Labels may already contain the word Bus; IDs generally do not.
		if !strings.EqualFold(bus, "bus") && !strings.HasPrefix(strings.ToLower(bus), "bus ") {
			bus = "Bus " + bus
		}
		fmt.Fprintf(out, `<div style="font-size:0.85em;color:#596b75;overflow-wrap:anywhere">%s</div>`, html.EscapeString(bus))
	}
	fmt.Fprintf(out, `</div><div style="flex-shrink:0;text-align:right"><div style="font-size:1.15em;font-weight:800;line-height:1.2;font-variant-numeric:tabular-nums">%s</div><div style="margin-top:4px;font-size:0.7em;font-weight:700;text-transform:uppercase;color:%s">%s</div></div></div>`, html.EscapeString(when), color, label)
}

// Headsigns sometimes start with the route name/number. Remove only known
// prefixes at a separator, retaining arbitrary destinations from other feeds.
func arrivalDestination(route gtfs.Route, headsign string) string {
	destination := strings.TrimSpace(headsign)
	short := strings.TrimSpace(route.ShortName)
	shortNames := []string{short}
	if short != "" && strings.Trim(short, "0123456789") == "" {
		if number := strings.TrimLeft(short, "0"); number != "" && number != short {
			shortNames = append(shortNames, number)
		}
	}
	// Full names must precede shorter prefixes so "17 Oak/To ..." loses
	// the entire route name, rather than just its route number.
	prefixes := []string{route.Name()}
	for _, number := range shortNames {
		prefixes = append(prefixes, strings.TrimSpace(number+" "+route.LongName))
	}
	prefixes = append(prefixes, route.LongName)
	prefixes = append(prefixes, shortNames...)
	for _, prefix := range prefixes {
		prefix = strings.TrimSpace(prefix)
		if prefix == "" || len(destination) < len(prefix) || !strings.EqualFold(destination[:len(prefix)], prefix) {
			continue
		}
		tail := destination[len(prefix):]
		// A bare long name can also start a real destination ("Oak Street").
		// Strip it only when followed by an explicit separator or nothing.
		if strings.EqualFold(prefix, strings.TrimSpace(route.LongName)) && strings.TrimSpace(tail) != "" && !strings.ContainsRune("/|:·–—-", []rune(strings.TrimSpace(tail))[0]) {
			continue
		}
		if tail != "" {
			first := []rune(tail)[0]
			if !unicode.IsSpace(first) && !strings.ContainsRune("/|:·–—-", first) {
				continue
			}
		}
		return strings.TrimLeftFunc(tail, func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune("/|:·–—-", r)
		})
	}
	return destination
}
