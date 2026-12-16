package web

import (
	"encoding/json"
	"fmt"
	"github.com/wari-sul/oryn-desk/internal/ai"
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
		"channelLabel":       channelLabel,
		"auditTargetEntry":   auditTargetEntry,
		"followUps":          followUps,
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

// channelLabel renders a readable channel badge label. Unknown channels
// fall back to a humanized raw value; empty renders nothing.
func channelLabel(channel string) string {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "":
		return ""
	case "airbnb":
		return "Airbnb"
	case "booking", "bookingcom", "booking.com":
		return "Booking.com"
	case "vrbo":
		return "Vrbo"
	case "marriott":
		return "Marriott"
	case "expedia":
		return "Expedia"
	case "direct":
		return "Direct"
	case "test", "testchat":
		return "Test"
	case "mock":
		return "Mock"
	default:
		return humanizeLabel(channel)
	}
}

// auditTargetEntry renders one audit entry target: a precomputed readable
// label when the settings page resolved one, otherwise the kind of thing
// from the action, never a bare UUID.
func auditTargetEntry(entry workflow.AuditEntryView, labels map[string]string) string {
	if labels != nil {
		if label, ok := labels[entry.ID.String()]; ok && strings.TrimSpace(label) != "" {
			return label
		}
	}
	return auditKindLabel(entry.Action, entry.Target)
}

// auditKindLabel falls back to the kind of thing when no readable label
// was resolved.
func auditKindLabel(action, target string) string {
	if strings.TrimSpace(target) == "" {
		return "-"
	}
	if looksLikeUUID(target) {
		return "Item"
	}
	return target
}

// looksLikeUUID reports a canonical 8-4-4-4-12 UUID shape, so an
// unresolved audit target never renders as a bare ID.
func looksLikeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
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

// followUps lists the action item titles the AI asked for during a turn.
func followUps(calls []ai.ToolCall) []string {
	var out []string
	for _, c := range calls {
		if c.Name != "create_action_item" {
			continue
		}
		var args struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(c.Arguments, &args)
		if args.Title == "" {
			args.Title = "Follow up with guest"
		}
		out = append(out, args.Title)
	}
	return out
}
