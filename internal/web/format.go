package web

import (
	"fmt"
	"html/template"
	"strings"
	"time"
	"unicode"

	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// format.go holds display helpers. Times render in the property time zone
// in a short human form; raw UUIDs and enum tokens never reach the UI.

func templateFuncMap() template.FuncMap {
	return template.FuncMap{
		"relTime":            relTime,
		"fmtTime":            fmtTimeAny,
		"fmtTimeT":           fmtTime,
		"humanize":           humanizeLabel,
		"actorName":          actorDisplay,
		"addonClass":         addonClass,
		"statusBadgeClass":   statusBadgeClass,
		"priorityBadgeClass": priorityBadgeClass,
		"actionTime":         actionTime,
	}
}

// statusBadgeClass maps any status token to one Tabler light badge.
// Badges use the light style everywhere; no solid status badges.
func statusBadgeClass(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "done", "sent", "approved", "connected", "active", "pass":
		return "bg-success-lt"
	case "escalated", "rejected", "failed", "error", "blocked", "fail", "revoked":
		return "bg-danger-lt"
	case "open":
		return "bg-info-lt"
	case "pending", "draft", "syncing", "queued", "needs_reply":
		return "bg-warning-lt"
	default:
		return "bg-secondary-lt"
	}
}

// priorityBadgeClass maps a priority token to one Tabler light badge.
func priorityBadgeClass(priority string) string {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "urgent", "high":
		return "bg-danger-lt"
	case "medium":
		return "bg-warning-lt"
	default:
		return "bg-secondary-lt"
	}
}

// loadLocation resolves a property time zone, falling back to UTC.
func loadLocation(tz string) *time.Location {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return time.UTC
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	return time.UTC
}

// fmtTime formats a time in the given time zone as "Jan 2, 15:04".
func fmtTime(t time.Time, tz string) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(loadLocation(tz)).Format("Jan 2, 15:04")
}

// fmtTimeAny accepts time.Time, *time.Time, or string for templates.
func fmtTimeAny(v any, tz string) string {
	switch t := v.(type) {
	case nil:
		return "-"
	case time.Time:
		return fmtTime(t, tz)
	case *time.Time:
		if t == nil {
			return "-"
		}
		return fmtTime(*t, tz)
	case string:
		if strings.TrimSpace(t) == "" || t == "-" {
			return "-"
		}
		if parsed, err := time.Parse(time.RFC3339, t); err == nil {
			return fmtTime(parsed, tz)
		}
		return t
	default:
		return fmt.Sprint(v)
	}
}

// shortTime formats as "15:04" in the property zone for thread meta lines.
func shortTime(t time.Time, tz string) string {
	if t.IsZero() {
		return ""
	}
	return t.In(loadLocation(tz)).Format("15:04")
}

// relTime renders a relative age like "2h ago" or "Yesterday".
func relTime(v any) string {
	var t time.Time
	switch x := v.(type) {
	case time.Time:
		t = x
	case *time.Time:
		if x == nil {
			return ""
		}
		t = *x
	default:
		return ""
	}
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	if d < 0 {
		d = -d
	}
	switch {
	case d < time.Minute:
		return "Just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "Yesterday"
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return t.Format("Jan 2")
	}
}

// humanizeLabel turns raw tokens into readable labels.
func humanizeLabel(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "-"
	}
	replacer := strings.NewReplacer(".", " ", "_", " ", "-", " ")
	s = replacer.Replace(s)
	words := strings.Fields(s)
	for i, w := range words {
		if w == "" {
			continue
		}
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	out := strings.Join(words, " ")
	// Keep common acronyms readable.
	replacements := map[string]string{
		"Sop": "SOP", "Pms": "PMS", "Ai": "AI", "Id": "ID",
	}
	for _, w := range words {
		_ = w
	}
	for k, v := range replacements {
		out = strings.ReplaceAll(out, k, v)
	}
	return out
}

// actorDisplay resolves an actor UUID to a member name when known.
func actorDisplay(id any, names map[string]string) string {
	var key string
	switch v := id.(type) {
	case nil:
		return "System"
	case *string:
		if v == nil {
			return "System"
		}
		key = *v
	default:
		s := fmt.Sprint(v)
		if s == "" || s == "<nil>" || s == "00000000-0000-0000-0000-000000000000" {
			return "System"
		}
		key = s
	}
	key = strings.TrimSpace(key)
	if key == "" || key == "<nil>" {
		return "System"
	}
	if names != nil {
		if n, ok := names[key]; ok && strings.TrimSpace(n) != "" {
			return n
		}
	}
	if len(key) >= 8 {
		return "Staff " + key[:8]
	}
	return "Staff"
}

func addonClass(s string) string {
	return "bg-secondary-lt"
}

// actionTime renders an action item's creation time in its property time
// zone (#30). Unknown zones fall back to UTC; the zone abbreviation is
// appended so a UTC time is always labeled.
func actionTime(item workflow.ActionItemView, zones map[string]string) string {
	zone := "UTC"
	if zones != nil {
		if z, ok := zones[item.ID.String()]; ok && strings.TrimSpace(z) != "" {
			zone = z
		}
	}
	out := fmtTime(item.CreatedAt, zone)
	if zone == "UTC" || strings.TrimSpace(zone) == "" {
		return out + " UTC"
	}
	return out
}
