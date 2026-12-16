package channels

import "strings"

const (
	Airbnb   = "airbnb"
	Booking  = "booking"
	Vrbo     = "vrbo"
	Marriott = "marriott"
	Expedia  = "expedia"
	Direct   = "direct"
)

var exact = map[string]string{
	"airbnb":   Airbnb,
	"booking":  Booking,
	"vrbo":     Vrbo,
	"marriott": Marriott,
	"expedia":  Expedia,
	"direct":   Direct,
}

var aliases = map[string]string{
	"airbnb":         Airbnb,
	"airbnb.com":     Airbnb,
	"booking":        Booking,
	"booking.com":    Booking,
	"booking_com":    Booking,
	"vrbo":           Vrbo,
	"vrbo.com":       Vrbo,
	"homeaway":       Vrbo,
	"homeaway.com":   Vrbo,
	"marriott":       Marriott,
	"marriott.com":   Marriott,
	"expedia":        Expedia,
	"expedia.com":    Expedia,
	"direct":         Direct,
	"direct booking": Direct,
}

var labels = map[string]string{
	Airbnb:   "Airbnb",
	Booking:  "Booking.com",
	Vrbo:     "Vrbo",
	Marriott: "Marriott",
	Expedia:  "Expedia",
	Direct:   "Direct",
}

// Canonical returns the supported channel key for an exact supported value.
func Canonical(raw string) (string, bool) {
	c, ok := exact[strings.ToLower(strings.TrimSpace(raw))]
	return c, ok
}

// Normalize returns the canonical key for known channel aliases, else the
// trimmed lowercase raw value.
func Normalize(raw string) string {
	key := strings.ToLower(strings.TrimSpace(raw))
	if c, ok := aliases[key]; ok {
		return c
	}
	return key
}

// Valid reports whether raw names one of the supported booking channels.
func Valid(raw string) bool {
	_, ok := Canonical(raw)
	return ok
}

// Label returns the guest-facing display label, or empty for an unknown channel.
func Label(raw string) string {
	c := Normalize(raw)
	if _, ok := exact[c]; ok {
		return labels[c]
	}
	return ""
}

// Supported lists the accepted booking channel keys.
func Supported() []string {
	return []string{Airbnb, Booking, Vrbo, Marriott, Expedia, Direct}
}
