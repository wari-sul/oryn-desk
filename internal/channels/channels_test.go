package channels

import "testing"

func TestCanonicalNormalizeAndLabel(t *testing.T) {
	normalized := map[string]string{
		"airbnb":      Airbnb,
		" Airbnb ":    Airbnb,
		"BOOKING":     Booking,
		"BOOKING.COM": Booking,
		"homeaway":    Vrbo,
		"Marriott":    Marriott,
		"expedia":     Expedia,
		"Direct":      Direct,
	}
	for raw, want := range normalized {
		if got := Normalize(raw); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", raw, got, want)
		}
		if Label(raw) == "" {
			t.Errorf("Label(%q) empty, want label", raw)
		}
	}
	for _, raw := range []string{"airbnb", " Airbnb ", "BOOKING", "vrbo", "Marriott", "expedia", "Direct"} {
		if !Valid(raw) {
			t.Errorf("Valid(%q) = false, want true", raw)
		}
	}
	// Aliases normalize for adapter sources but are not accepted as the
	// test-booking input channel itself.
	if Valid("booking.com") {
		t.Error("booking.com accepted by strict Valid")
	}
	if got := Normalize("Unknown OTA"); got != "unknown ota" {
		t.Errorf("unknown Normalize = %q, want unknown ota", got)
	}
	if Valid("mock") {
		t.Error("mock accepted as a booking channel")
	}
	if Label("mock") != "" {
		t.Error("mock has a booking channel label")
	}
	if len(Supported()) != 6 {
		t.Errorf("Supported len = %d, want 6", len(Supported()))
	}
}
