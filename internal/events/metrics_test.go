package events

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegistryWrite(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounterVec("test_total", "test counter", "label")
	c.Inc("a")
	c.Inc("a")
	h := r.NewHistogram("test_hist", "test hist", []float64{0.1, 0.5})
	h.Observe(0.05)
	g := r.NewGauge("test_gauge", "test gauge")
	g.Set(3)

	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		"# TYPE test_total counter",
		`test_total{label="a"} 2`,
		"# TYPE test_hist histogram",
		`test_hist_bucket{le="0.1"} 1`,
		"# TYPE test_gauge gauge",
		"test_gauge 3",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q:\n%s", want, body)
		}
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("content type = %q", ct)
	}
}

func TestHelpers(t *testing.T) {
	if !ValidRole(RoleOwner) || ValidRole("admin") {
		t.Fatal("role validation")
	}
	if !IsHardEscalation(EscalationComplaint) || IsHardEscalation("other") {
		t.Fatal("escalation validation")
	}
	r := DefaultRegistry()
	_ = r.Write
}
