package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSandboxReservationLabels(t *testing.T) {
	checkIn := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	propID := uuid.MustParse("55555555-5555-4555-8555-555555555555")
	data := dashboardData{
		Title:     "Sandbox",
		Principal: &Principal{Role: "owner", CSRFToken: "tok"},
		Reservations: []reservationView{
			{
				ID:           uuid.MustParse("66666666-6666-4666-8666-666666666666"),
				PropertyID:   propID,
				Status:       "confirmed",
				CheckIn:      &checkIn,
				GuestName:    "Alex Guest",
				PropertyName: "Test Villa",
			},
			{
				ID:         uuid.MustParse("77777777-7777-4777-8777-777777777777"),
				PropertyID: propID,
				Status:     "inquiry",
			},
		},
	}
	srv := &Server{}
	req := httptest.NewRequest("GET", "/sandbox", nil)
	rec := httptest.NewRecorder()
	srv.renderDashboard(rec, req, "sandbox.html", data)
	if rec.Code != 200 {
		t.Fatalf("render sandbox = %d body=%s", rec.Code, rec.Body.String()[:min(300, len(rec.Body.String()))])
	}
	body := rec.Body.String()
	want := "Alex Guest - Test Villa - Confirmed - 2026-12-20 15:00"
	if !strings.Contains(body, want) {
		t.Fatalf("sandbox missing reservation label %q", want)
	}
	// Fallback still identifies the row when joined names are empty.
	if !strings.Contains(body, "Guest - "+propID.String()+" - Inquiry") {
		t.Fatalf("sandbox missing fallback reservation label")
	}
	if got := (reservationView{}).CheckInLabel(); got != "" {
		t.Fatalf("nil CheckInLabel = %q, want empty", got)
	}
}
