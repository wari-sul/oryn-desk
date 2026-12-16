package knowledge_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
)

var (
	tenantA = uuid.MustParse("a1111111-1111-4111-8111-111111111111")
	tenantB = uuid.MustParse("b2222222-2222-4222-8222-222222222222")
)

type env struct {
	ctx   context.Context
	db    storetest.DB
	owner *pgx.Conn
	pool  *pgxpool.Pool
	svc   *knowledge.PGService
}

func eachOwner(t *testing.T, fn func(t *testing.T, e env)) {
	t.Helper()
	for _, o := range storetest.Owners() {
		t.Run(string(o), func(t *testing.T) {
			ctx := context.Background()
			d := storetest.NewDB(t, o)
			owner, err := pgx.Connect(ctx, d.OwnerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close(ctx)
			pool, err := store.NewPool(ctx, d.OwnerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			fn(t, env{ctx: ctx, db: d, owner: owner, pool: pool, svc: knowledge.NewService(pool)})
		})
	}
}

func ownerScoped(t *testing.T, ctx context.Context, owner *pgx.Conn, tenant uuid.UUID, fn func(pgx.Tx) error) {
	t.Helper()
	err := pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error {
		if err := store.ScopeTenant(ctx, tx, tenant); err != nil {
			return err
		}
		return fn(tx)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func seedTenant(t *testing.T, e env, tenant uuid.UUID, tag string) {
	t.Helper()
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			tenant, "Tenant "+tag, "tenant-"+tag)
		return err
	})
}

func seedProperty(t *testing.T, e env, tenant uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `
			INSERT INTO properties (id, tenant_id, name, address, timezone, check_in_time, check_out_time,
				pre_checkin_window_hours, host_tone, wifi_name, wifi_password, door_code, access_instructions)
			VALUES ($1, $2, 'Sunny Loft', '1 Demo Street', 'Europe/London', '15:00', '11:00',
				24, '', 'HomeWifi', 'wifi-secret-pass', '9876', 'Keypad on the left.')`,
			id, tenant)
		return err
	})
	return id
}

func setTenantSettings(t *testing.T, e env, tenant uuid.UUID, settings string) {
	t.Helper()
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `UPDATE tenants SET settings = $2::jsonb WHERE id = $1`, tenant, settings)
		return err
	})
}

func setPropertyTone(t *testing.T, e env, tenant, property uuid.UUID, tone string) {
	t.Helper()
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `UPDATE properties SET host_tone = $2 WHERE tenant_id = $1 AND id = $3`, tenant, tone, property)
		return err
	})
}

func seedGuest(t *testing.T, e env, tenant uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `
			INSERT INTO guests (id, tenant_id, external_id, name, language)
			VALUES ($1, $2, 'guest-1', 'Ada Guest', 'de')`, id, tenant)
		return err
	})
	return id
}

func seedReservation(t *testing.T, e env, tenant, propertyID, guestID uuid.UUID, status string, checkIn, checkOut time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `
			INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status, check_in, check_out, total_amount, currency)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 450.00, 'EUR')`,
			id, tenant, propertyID, guestID, "res-"+id.String()[:8], status, checkIn, checkOut)
		return err
	})
	return id
}

func equalJSON(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got invalid JSON %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want invalid JSON %q: %v", want, err)
	}
	return reflect.DeepEqual(g, w)
}

func bundleBySource(t *testing.T, bundle knowledge.KnowledgeBundle) map[string]knowledge.StructuredKnowledge {
	t.Helper()
	out := map[string]knowledge.StructuredKnowledge{}
	for _, item := range bundle.Items {
		out[item.Source] = item
	}
	return out
}

func TestKnowledgeCRUDAndTenantIsolation(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		seedTenant(t, e, tenantB, "b")
		propA := seedProperty(t, e, tenantA)
		propB := seedProperty(t, e, tenantB)
		ctx := e.ctx

		fields := json.RawMessage(`{"house_rules":"No smoking indoors","quiet_hours":"22:00-08:00"}`)
		if err := e.svc.UpsertForm(ctx, tenantA, propA, fields, "House notes"); err != nil {
			t.Fatalf("UpsertForm: %v", err)
		}
		bundle, err := e.svc.GetBundle(ctx, tenantA, propA)
		if err != nil {
			t.Fatalf("GetBundle: %v", err)
		}
		if len(bundle.Items) != 1 || bundle.Items[0].Source != "form" {
			t.Fatalf("bundle after form = %+v, want 1 form item", bundle.Items)
		}
		if !equalJSON(t, bundle.Items[0].Fields, string(fields)) {
			t.Fatalf("form fields = %s, want %s", bundle.Items[0].Fields, fields)
		}

		// Re-upsert updates the single form row instead of adding another.
		fields2 := json.RawMessage(`{"house_rules":"No parties","quiet_hours":"22:00-08:00"}`)
		if err := e.svc.UpsertForm(ctx, tenantA, propA, fields2, "House notes v2"); err != nil {
			t.Fatalf("UpsertForm again: %v", err)
		}
		if err := e.svc.UpsertFreeText(ctx, tenantA, propA, "Be kind to neighbors.", "Free text"); err != nil {
			t.Fatalf("UpsertFreeText: %v", err)
		}
		if err := e.svc.UpsertFreeText(ctx, tenantA, propA, "Updated free text.", "Free text v2"); err != nil {
			t.Fatalf("UpsertFreeText again: %v", err)
		}
		if err := e.svc.ImportFromPMS(ctx, tenantA, propA, json.RawMessage(`{"description":"Sunny loft listing"}`)); err != nil {
			t.Fatalf("ImportFromPMS: %v", err)
		}
		if err := e.svc.ImportFromPMS(ctx, tenantA, propA, json.RawMessage(`{"description":"Updated listing"}`)); err != nil {
			t.Fatalf("ImportFromPMS again: %v", err)
		}

		bundle, err = e.svc.GetBundle(ctx, tenantA, propA)
		if err != nil {
			t.Fatalf("GetBundle final: %v", err)
		}
		if len(bundle.Items) != 3 {
			t.Fatalf("bundle items = %d, want 3 (form, free_text, pms_import): %+v", len(bundle.Items), bundle.Items)
		}
		bySource := bundleBySource(t, bundle)
		if !equalJSON(t, bySource["form"].Fields, string(fields2)) {
			t.Fatalf("form fields after re-upsert = %s, want %s", bySource["form"].Fields, fields2)
		}
		if bySource["free_text"].FreeText != "Updated free text." {
			t.Fatalf("free_text = %q, want updated text", bySource["free_text"].FreeText)
		}
		if !strings.Contains(string(bySource["pms_import"].Fields), "Updated listing") {
			t.Fatalf("pms_import fields = %s, want updated listing", bySource["pms_import"].Fields)
		}

		// Tenant isolation: B cannot read or write A's knowledge.
		if err := e.svc.UpsertForm(ctx, tenantB, propB, json.RawMessage(`{"house_rules":"B rules"}`), "B form"); err != nil {
			t.Fatalf("tenant B UpsertForm on own property: %v", err)
		}
		bundleB, err := e.svc.GetBundle(ctx, tenantA, propB)
		if err != nil {
			t.Fatalf("tenant A GetBundle on B property: %v", err)
		}
		if len(bundleB.Items) != 0 {
			t.Fatalf("tenant A sees %d knowledge rows for B property, want 0", len(bundleB.Items))
		}
		bundleAForB, err := e.svc.GetBundle(ctx, tenantB, propA)
		if err != nil {
			t.Fatalf("tenant B GetBundle on A property: %v", err)
		}
		if len(bundleAForB.Items) != 0 {
			t.Fatalf("tenant B sees %d knowledge rows for A property, want 0", len(bundleAForB.Items))
		}
		if err := e.svc.UpsertForm(ctx, tenantB, propA, json.RawMessage(`{"x":1}`), "cross"); err == nil {
			t.Error("tenant B upsert on tenant A property succeeded, want error")
		}
		if _, err := e.svc.AssembleContext(ctx, tenantB, propA, nil, time.Now()); err == nil {
			t.Error("tenant B AssembleContext on tenant A property succeeded, want error")
		}
	})
}

func assertRedacted(t *testing.T, pc knowledge.PropertyContext, wantReason string) {
	t.Helper()
	if pc.AccessEligible {
		t.Fatalf("AccessEligible = true, want false (reason %q)", wantReason)
	}
	if pc.AccessDeniedReason != wantReason {
		t.Fatalf("AccessDeniedReason = %q, want %q", pc.AccessDeniedReason, wantReason)
	}
	if pc.DoorCode != "" || pc.WifiName != "" || pc.WifiPassword != "" || pc.AccessInstructions != "" {
		t.Fatalf("access fields leaked while ineligible: door=%q wifi=%q wifipass=%q instructions=%q",
			pc.DoorCode, pc.WifiName, pc.WifiPassword, pc.AccessInstructions)
	}
}

// Mutation check: disabling the access gate in AssembleContext must make the
// redacted cases below fail, because credentials would leak into the context.
func TestAssembleContextAccessGate(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)
		guest := seedGuest(t, e, tenantA)
		ctx := e.ctx

		if err := e.svc.UpsertForm(ctx, tenantA, prop, json.RawMessage(`{"house_rules":"No smoking indoors"}`), "House notes"); err != nil {
			t.Fatalf("UpsertForm: %v", err)
		}

		checkIn := time.Date(2030, 1, 10, 15, 0, 0, 0, time.UTC)
		checkOut := time.Date(2030, 1, 12, 11, 0, 0, 0, time.UTC)
		windowStart := checkIn.Add(-24 * time.Hour)

		confirmed := seedReservation(t, e, tenantA, prop, guest, "confirmed", checkIn, checkOut)
		checkedIn := seedReservation(t, e, tenantA, prop, guest, "checked_in", checkIn, checkOut)
		inquiry := seedReservation(t, e, tenantA, prop, guest, "inquiry", checkIn, checkOut)
		cancelled := seedReservation(t, e, tenantA, prop, guest, "cancelled", checkIn, checkOut)

		mustAssemble := func(reservationID *uuid.UUID, now time.Time) knowledge.PropertyContext {
			t.Helper()
			pc, err := e.svc.AssembleContext(ctx, tenantA, prop, reservationID, now)
			if err != nil {
				t.Fatalf("AssembleContext(res=%v, now=%s): %v", reservationID, now.Format(time.RFC3339), err)
			}
			return pc
		}

		// Eligible: exactly at window start, mid-window, checked_in, and at checkout.
		for name, pc := range map[string]knowledge.PropertyContext{
			"at window start":  mustAssemble(&confirmed, windowStart),
			"mid window":       mustAssemble(&confirmed, checkIn.Add(-time.Hour)),
			"checked_in":       mustAssemble(&checkedIn, checkIn),
			"exactly checkout": mustAssemble(&confirmed, checkOut),
		} {
			if !pc.AccessEligible || pc.AccessDeniedReason != "" {
				t.Errorf("%s: eligible=%v reason=%q, want true with empty reason", name, pc.AccessEligible, pc.AccessDeniedReason)
			}
			if pc.DoorCode != "9876" || pc.WifiName != "HomeWifi" || pc.WifiPassword != "wifi-secret-pass" || pc.AccessInstructions != "Keypad on the left." {
				t.Errorf("%s: access fields missing when eligible: door=%q wifi=%q pass=%q instructions=%q",
					name, pc.DoorCode, pc.WifiName, pc.WifiPassword, pc.AccessInstructions)
			}
		}

		eligible := mustAssemble(&confirmed, checkIn)
		if eligible.GuestName != "Ada Guest" || eligible.GuestLanguage != "de" ||
			eligible.ReservationStatus != "confirmed" || eligible.TotalAmount != "450.00" || eligible.Currency != "EUR" {
			t.Fatalf("reservation context = %+v, want Ada/de/confirmed/450.00/EUR", eligible.ReservationStatus)
		}
		if eligible.CheckIn == nil || !eligible.CheckIn.Equal(checkIn) || eligible.CheckOut == nil || !eligible.CheckOut.Equal(checkOut) {
			t.Fatalf("context times = %v/%v, want %v/%v", eligible.CheckIn, eligible.CheckOut, checkIn, checkOut)
		}
		if eligible.HouseRules != "No smoking indoors" {
			t.Fatalf("HouseRules = %q, want form house_rules", eligible.HouseRules)
		}
		if eligible.PropertyName != "Sunny Loft" || eligible.Timezone != "Europe/London" {
			t.Fatalf("property context = %q/%q, want Sunny Loft/Europe/London", eligible.PropertyName, eligible.Timezone)
		}

		// Redacted cases: one minute before the window, one minute after
		// checkout, unconfirmed statuses inside the window, and no reservation.
		assertRedacted(t, mustAssemble(&confirmed, windowStart.Add(-time.Minute)), "outside_pre_checkin_window")
		assertRedacted(t, mustAssemble(&confirmed, checkOut.Add(time.Minute)), "after_checkout")
		assertRedacted(t, mustAssemble(&inquiry, checkIn), "reservation_not_confirmed")
		assertRedacted(t, mustAssemble(&cancelled, checkIn), "reservation_not_confirmed")
		assertRedacted(t, mustAssemble(nil, checkIn), "no_reservation")

		redacted := mustAssemble(&inquiry, checkIn)
		if redacted.GuestName != "Ada Guest" || redacted.ReservationStatus != "inquiry" {
			t.Fatalf("inquiry context should still carry reservation facts, got guest=%q status=%q", redacted.GuestName, redacted.ReservationStatus)
		}
		none := mustAssemble(nil, checkIn)
		if none.ReservationStatus != "" || none.GuestName != "" || none.CheckIn != nil || none.CheckOut != nil {
			t.Fatalf("nil reservation context has reservation facts: %+v", none.ReservationStatus)
		}
	})
}

func TestSandboxAccessDetails(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)

		d, err := e.svc.SandboxAccessDetails(e.ctx, tenantA, prop)
		if err != nil {
			t.Fatalf("SandboxAccessDetails: %v", err)
		}
		if d.DoorCode != "9876" || d.WifiName != "HomeWifi" || d.WifiPassword != "wifi-secret-pass" || d.AccessInstructions != "Keypad on the left." {
			t.Fatalf("details = %+v, want seeded property access fields", d)
		}
		if _, err := e.svc.SandboxAccessDetails(e.ctx, tenantB, prop); err == nil {
			t.Fatal("tenant B SandboxAccessDetails on tenant A property succeeded, want error")
		}
	})
}

func TestAssembleContextHostTonePrecedence(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)

		assembleTone := func() string {
			t.Helper()
			pc, err := e.svc.AssembleContext(e.ctx, tenantA, prop, nil, time.Now())
			if err != nil {
				t.Fatalf("AssembleContext: %v", err)
			}
			return pc.HostTone
		}

		if got := assembleTone(); got != "warm_professional" {
			t.Errorf("no tenant setting: tone = %q, want warm_professional", got)
		}
		setTenantSettings(t, e, tenantA, `{"host_tone":"concise_friendly"}`)
		if got := assembleTone(); got != "concise_friendly" {
			t.Errorf("tenant default: tone = %q, want concise_friendly", got)
		}
		setPropertyTone(t, e, tenantA, prop, "luxury_concierge")
		if got := assembleTone(); got != "luxury_concierge" {
			t.Errorf("property override: tone = %q, want luxury_concierge", got)
		}
		setPropertyTone(t, e, tenantA, prop, "")
		if got := assembleTone(); got != "concise_friendly" {
			t.Errorf("empty property tone: tone = %q, want tenant concise_friendly", got)
		}
		setTenantSettings(t, e, tenantA, `{}`)
		if got := assembleTone(); got != "warm_professional" {
			t.Errorf("empty tenant setting: tone = %q, want warm_professional", got)
		}
	})
}

func TestConcurrentUpsertsKeepSingleRowPerSource(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)
		const writers = 8
		var wg sync.WaitGroup
		errs := make(chan error, writers)
		for i := range writers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				errs <- e.svc.UpsertForm(e.ctx, tenantA, prop,
					json.RawMessage(fmt.Sprintf(`{"writer":%d}`, i)), fmt.Sprintf("writer %d", i))
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent UpsertForm: %v", err)
			}
		}
		bundle, err := e.svc.GetBundle(e.ctx, tenantA, prop)
		if err != nil {
			t.Fatalf("GetBundle: %v", err)
		}
		if len(bundle.Items) != 1 {
			t.Fatalf("bundle items after concurrent upserts = %d, want 1: %+v", len(bundle.Items), bundle.Items)
		}
		if bundle.Items[0].Source != "form" {
			t.Fatalf("bundle source = %q, want form", bundle.Items[0].Source)
		}
	})
}

func TestAssembleContextChannelFromReservationAndConversation(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "chan")
		prop := seedProperty(t, e, tenantA)
		guest := seedGuest(t, e, tenantA)
		now := time.Now().UTC()
		res := seedReservation(t, e, tenantA, prop, guest, "confirmed", now.Add(2*time.Hour), now.Add(48*time.Hour))
		ownerScoped(t, e.ctx, e.owner, tenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `UPDATE reservations SET source = 'Airbnb' WHERE tenant_id = $1 AND id = $2`, tenantA, res)
			return err
		})
		pc, err := e.svc.AssembleContext(e.ctx, tenantA, prop, &res, now)
		if err != nil {
			t.Fatal(err)
		}
		if pc.Channel != "airbnb" {
			t.Fatalf("channel from reservation = %q, want airbnb", pc.Channel)
		}
		// Access rules are unchanged: channel does not grant access.
		if pc.AccessEligible != true || pc.DoorCode != "9876" {
			t.Fatalf("eligible inside window = %v code=%q, want true/9876", pc.AccessEligible, pc.DoorCode)
		}
		conv := uuid.New()
		ownerScoped(t, e.ctx, e.owner, tenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `
				INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, external_thread_id, channel, status)
				VALUES ($1, $2, $3, $4, $5, $6, 'booking', 'open')`,
				conv, tenantA, prop, guest, res, "thread-"+conv.String())
			return err
		})
		pc, err = e.svc.AssembleContext(e.ctx, tenantA, prop, &res, now)
		if err != nil {
			t.Fatal(err)
		}
		if pc.Channel != "booking" {
			t.Fatalf("channel from conversation = %q, want booking", pc.Channel)
		}
	})
}
