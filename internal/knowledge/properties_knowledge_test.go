package knowledge_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
)

func strPtr(s string) *string { return &s }

func execOwner(t *testing.T, e env, tenant uuid.UUID, sql string, args ...any) {
	t.Helper()
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, sql, args...)
		return err
	})
}

func TestRedactAccessSecretsPreservesBytes(t *testing.T) {
	in := "Check-in is at 15:00.\n" +
		"| Parking | Garage level 1 |\n" +
		"- See https://drive.google.com/photos\n" +
		"- Rated 4.9 stars.\n" +
		"The door code is 4821.\n" +
		"Bins go out on Tuesday."
	want := "Check-in is at 15:00.\n" +
		"| Parking | Garage level 1 |\n" +
		"- See https://drive.google.com/photos\n" +
		"- Rated 4.9 stars.\n" +
		"\n" +
		"Bins go out on Tuesday."
	if got := knowledge.RedactAccessSecrets(in, []string{"9999"}); got != want {
		t.Errorf("RedactAccessSecrets preserved output:\n got %q\nwant %q", got, want)
	}
	// No secret present: the text is byte-for-byte identical.
	clean := "| A | B |\n- https://drive.google.com/a.b-c\nScore 4.9/5.\nTwo  spaces\tand trailing space. \n"
	if got := knowledge.RedactAccessSecrets(clean, []string{"9999"}); got != clean {
		t.Errorf("clean text mutated:\n got %q\nwant %q", got, clean)
	}
}

func TestMarkdownParsePure(t *testing.T) {
	doc := "# Harbor Guide\n" +
		"Welcome text.\n\n" +
		"## Arrival\n" +
		"Check-in is at 15:00.\n" +
		"### Parking\n" +
		"Park in spot 12.\n\n" +
		"| Item | Detail |\n" +
		"| --- | --- |\n" +
		"| Parking | Garage level 1 |\n\n" +
		"## Wi-Fi and codes\n" +
		"The wifi password is harbor-4821.\n" +
		"## Departure\n" +
		"Checkout by 11:00.\n"
	sections, err := knowledge.ParseMarkdown(doc)
	if err != nil {
		t.Fatalf("ParseMarkdown: %v", err)
	}
	if len(sections) != 4 {
		t.Fatalf("sections = %d, want 4: %+v", len(sections), sections)
	}
	if sections[0].Title != "Harbor Guide" || !strings.Contains(sections[0].Body, "Welcome text.") {
		t.Errorf("preamble = %+v", sections[0])
	}
	arrival := sections[1]
	if arrival.Title != "Arrival" {
		t.Errorf("arrival title = %q", arrival.Title)
	}
	for _, want := range []string{"### Parking", "Park in spot 12.", "| Parking | Garage level 1 |"} {
		if !strings.Contains(arrival.Body, want) {
			t.Errorf("arrival body missing %q:\n%s", want, arrival.Body)
		}
	}
	if len(sections[2].SuspectLines) != 1 || !strings.Contains(sections[2].SuspectLines[0], "wifi password") {
		t.Errorf("suspect lines = %v, want the wifi password line", sections[2].SuspectLines)
	}
	if len(sections[3].SuspectLines) != 0 {
		t.Errorf("departure suspect lines = %v, want none", sections[3].SuspectLines)
	}
	if _, err := knowledge.ParseMarkdown(strings.Repeat("x", knowledge.MaxMarkdownBytes+1)); !errors.Is(err, knowledge.ErrValidation) {
		t.Errorf("oversized doc err = %v, want ErrValidation", err)
	}
}

func TestSectionsCRUDReorderAndLimits(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		seedTenant(t, e, tenantB, "b")
		propA := seedProperty(t, e, tenantA)
		propB := seedProperty(t, e, tenantB)
		ctx := e.ctx
		svc := e.svc

		first, err := svc.CreateSection(ctx, tenantA, propA, uuid.Nil, knowledge.CreateSectionInput{
			Title: "Arrival", Body: "Park in the garage.", Visibility: "guest",
		})
		if err != nil {
			t.Fatalf("CreateSection: %v", err)
		}
		second, err := svc.CreateSection(ctx, tenantA, propA, uuid.Nil, knowledge.CreateSectionInput{
			Title: "Host only", Body: "Internal opener note.", Visibility: "host",
		})
		if err != nil {
			t.Fatalf("CreateSection host: %v", err)
		}
		if second.Position != first.Position+1 {
			t.Errorf("positions = %d, %d, want sequential", first.Position, second.Position)
		}
		list, err := svc.ListSections(ctx, tenantA, propA)
		if err != nil || len(list) != 2 {
			t.Fatalf("ListSections = %v, %d", err, len(list))
		}
		// Reorder flips them.
		if err := svc.ReorderSections(ctx, tenantA, propA, uuid.Nil, []uuid.UUID{second.ID, first.ID}); err != nil {
			t.Fatalf("ReorderSections: %v", err)
		}
		list, _ = svc.ListSections(ctx, tenantA, propA)
		if list[0].ID != second.ID || list[1].ID != first.ID {
			t.Errorf("after reorder = %+v", list)
		}
		if err := svc.ReorderSections(ctx, tenantA, propA, uuid.Nil, []uuid.UUID{first.ID}); err == nil {
			t.Error("partial reorder succeeded, want validation error")
		}
		// Update visibility and body.
		updated, err := svc.UpdateSection(ctx, tenantA, propA, second.ID, uuid.Nil, knowledge.UpdateSectionInput{
			Visibility: strPtr("guest"), Body: strPtr("Now public."),
		})
		if err != nil {
			t.Fatalf("UpdateSection: %v", err)
		}
		if updated.Visibility != "guest" || updated.Body != "Now public." {
			t.Errorf("updated = %+v", updated)
		}
		// Size limits at the boundary.
		if _, err := svc.CreateSection(ctx, tenantA, propA, uuid.Nil, knowledge.CreateSectionInput{
			Title: strings.Repeat("t", knowledge.MaxSectionTitleRunes+1), Body: "x",
		}); !errors.Is(err, knowledge.ErrValidation) {
			t.Errorf("long title err = %v, want ErrValidation", err)
		}
		if _, err := svc.CreateSection(ctx, tenantA, propA, uuid.Nil, knowledge.CreateSectionInput{
			Title: "T", Body: strings.Repeat("b", knowledge.MaxSectionBodyRunes+1),
		}); !errors.Is(err, knowledge.ErrValidation) {
			t.Errorf("long body err = %v, want ErrValidation", err)
		}
		if _, err := svc.CreateSection(ctx, tenantA, propA, uuid.Nil, knowledge.CreateSectionInput{
			Title: "T", Body: "x", Visibility: "everyone",
		}); !errors.Is(err, knowledge.ErrValidation) {
			t.Errorf("bad visibility err = %v, want ErrValidation", err)
		}
		// Tenant isolation.
		if listB, err := svc.ListSections(ctx, tenantB, propA); err != nil || len(listB) != 0 {
			t.Errorf("tenant B sections of A property = %v, %d, want empty", err, len(listB))
		}
		if _, err := svc.CreateSection(ctx, tenantB, propA, uuid.Nil, knowledge.CreateSectionInput{Title: "X", Body: "y"}); !errors.Is(err, knowledge.ErrNotFound) {
			t.Errorf("tenant B create on A property err = %v, want ErrNotFound", err)
		}
		_ = propB
		// Delete.
		if err := svc.DeleteSection(ctx, tenantA, propA, first.ID, uuid.Nil); err != nil {
			t.Fatalf("DeleteSection: %v", err)
		}
		list, _ = svc.ListSections(ctx, tenantA, propA)
		if len(list) != 1 {
			t.Errorf("after delete = %d sections, want 1", len(list))
		}
		if err := svc.DeleteSection(ctx, tenantA, propA, first.ID, uuid.Nil); !errors.Is(err, knowledge.ErrNotFound) {
			t.Errorf("second delete err = %v, want ErrNotFound", err)
		}
	})
}

func TestSaveImportedSectionsDefaultHost(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)
		ctx := e.ctx
		parsed, err := knowledge.ParseMarkdown("## Arrival\nPark in spot 12.\n\n## Codes\nThe door code is 4821.\n")
		if err != nil {
			t.Fatal(err)
		}
		created, err := e.svc.SaveImportedSections(ctx, tenantA, prop, uuid.Nil, parsed)
		if err != nil {
			t.Fatalf("SaveImportedSections: %v", err)
		}
		if len(created) != 2 {
			t.Fatalf("created = %d", len(created))
		}
		for _, sec := range created {
			if sec.Visibility != "host" {
				t.Errorf("imported section %q visibility = %q, want host", sec.Title, sec.Visibility)
			}
		}
		if _, err := e.svc.SaveImportedSections(ctx, tenantA, prop, uuid.Nil, nil); !errors.Is(err, knowledge.ErrValidation) {
			t.Errorf("empty import err = %v, want ErrValidation", err)
		}
	})
}

func TestAssembleContextHostSectionsAndAddressGate(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)
		guest := seedGuest(t, e, tenantA)
		ctx := e.ctx
		if _, err := e.svc.CreateSection(ctx, tenantA, prop, uuid.Nil, knowledge.CreateSectionInput{
			Title: "Parking", Body: "Garage spot 12 by the lift.", Visibility: "guest",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.CreateSection(ctx, tenantA, prop, uuid.Nil, knowledge.CreateSectionInput{
			Title: "Host secret", Body: "Alarm code is 9911 for staff only.", Visibility: "host",
		}); err != nil {
			t.Fatal(err)
		}
		checkIn := time.Date(2030, 1, 10, 15, 0, 0, 0, time.UTC)
		checkOut := time.Date(2030, 1, 12, 11, 0, 0, 0, time.UTC)
		confirmed := seedReservation(t, e, tenantA, prop, guest, "confirmed", checkIn, checkOut)
		inquiry := seedReservation(t, e, tenantA, prop, guest, "inquiry", checkIn, checkOut)

		assemble := func(res *uuid.UUID, now time.Time) knowledge.PropertyContext {
			t.Helper()
			pc, err := e.svc.AssembleContext(ctx, tenantA, prop, res, now)
			if err != nil {
				t.Fatalf("AssembleContext: %v", err)
			}
			return pc
		}
		// Inquiry: no address, no host section, guest section present.
		pc := assemble(&inquiry, checkIn)
		if pc.PropertyAddress != "" {
			t.Errorf("inquiry address = %q, want empty", pc.PropertyAddress)
		}
		for _, item := range pc.Knowledge.Items {
			if item.Title == "Host secret" || strings.Contains(item.FreeText, "9911") {
				t.Errorf("host section leaked into context: %+v", item)
			}
		}
		foundGuest := false
		for _, item := range pc.Knowledge.Items {
			if item.Title == "Parking" {
				foundGuest = true
			}
		}
		if !foundGuest {
			t.Errorf("guest section missing from context: %+v", pc.Knowledge.Items)
		}
		// Confirmed inside the stay: address present. Past checkout: gone.
		if pc2 := assemble(&confirmed, checkIn); pc2.PropertyAddress != "1 Demo Street" {
			t.Errorf("confirmed address = %q, want street", pc2.PropertyAddress)
		}
		if pc3 := assemble(&confirmed, checkOut.Add(time.Hour)); pc3.PropertyAddress != "" {
			t.Errorf("past checkout address = %q, want empty", pc3.PropertyAddress)
		}
		// No reservation: no address.
		if pc4 := assemble(nil, checkIn); pc4.PropertyAddress != "" {
			t.Errorf("no-reservation address = %q, want empty", pc4.PropertyAddress)
		}
	})
}

func TestAssembleContextDoorCodeModes(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)
		guest := seedGuest(t, e, tenantA)
		ctx := e.ctx
		checkIn := time.Date(2030, 1, 10, 15, 0, 0, 0, time.UTC)
		checkOut := time.Date(2030, 1, 12, 11, 0, 0, 0, time.UTC)
		confirmed := seedReservation(t, e, tenantA, prop, guest, "confirmed", checkIn, checkOut)
		assemble := func() knowledge.PropertyContext {
			t.Helper()
			pc, err := e.svc.AssembleContext(ctx, tenantA, prop, &confirmed, checkIn)
			if err != nil {
				t.Fatalf("AssembleContext: %v", err)
			}
			return pc
		}
		setMode := func(mode string) {
			execOwner(t, e, tenantA, `UPDATE properties SET door_code_mode = $2 WHERE tenant_id = $1 AND id = $3`, tenantA, mode, prop)
		}
		setPhone := func(phone string) {
			execOwner(t, e, tenantA, `UPDATE guests SET phone = $2 WHERE tenant_id = $1 AND id = $3`, tenantA, phone, guest)
		}

		// none: eligible for wifi, never a door code.
		setMode("none")
		pc := assemble()
		if pc.DoorCodeMode != "none" || pc.DoorCode != "" || !pc.AccessEligible || pc.WifiPassword == "" {
			t.Errorf("none mode pc = mode %q door %q eligible %v wifi %q", pc.DoorCodeMode, pc.DoorCode, pc.AccessEligible, pc.WifiPassword)
		}
		d, err := e.svc.SandboxAccessDetailsForReservation(ctx, tenantA, prop, &confirmed)
		if err != nil || d.DoorCode != "" || d.DoorCodeMode != "none" {
			t.Errorf("sandbox none = %+v, %v", d, err)
		}

		// phone_last4 with a usable phone.
		setMode("phone_last4")
		setPhone("+1 (555) 010-1234")
		pc = assemble()
		if pc.DoorCode != "1234" || pc.DoorCodeMissingPhone {
			t.Errorf("phone_last4 door = %q missing=%v, want 1234/false (stored 9876 must not surface)", pc.DoorCode, pc.DoorCodeMissingPhone)
		}
		d, err = e.svc.SandboxAccessDetailsForReservation(ctx, tenantA, prop, &confirmed)
		if err != nil || d.DoorCode != "1234" {
			t.Errorf("sandbox phone_last4 = %+v, %v, want 1234", d, err)
		}
		// Outside the window the code is withheld.
		early, err := e.svc.AssembleContext(ctx, tenantA, prop, &confirmed, checkIn.Add(-48*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if early.AccessEligible || early.DoorCode != "" {
			t.Errorf("outside window door = %q eligible %v, want empty/false", early.DoorCode, early.AccessEligible)
		}
		// No usable phone: no code plus the missing-phone flag.
		setPhone("12")
		pc = assemble()
		if !pc.AccessEligible || pc.DoorCode != "" || !pc.DoorCodeMissingPhone {
			t.Errorf("unusable phone pc = eligible %v door %q missing %v", pc.AccessEligible, pc.DoorCode, pc.DoorCodeMissingPhone)
		}

		// Archived: context is empty and sandbox refuses.
		setMode("fixed")
		execOwner(t, e, tenantA, `UPDATE properties SET archived_at = now() WHERE tenant_id = $1 AND id = $2`, tenantA, prop)
		pc = assemble()
		if !pc.Archived || pc.DoorCode != "" || len(pc.Knowledge.Items) != 0 || pc.PropertyAddress != "" {
			t.Errorf("archived pc = %+v", pc)
		}
		if _, err := e.svc.SandboxAccessDetailsForReservation(ctx, tenantA, prop, &confirmed); !errors.Is(err, knowledge.ErrPropertyArchived) {
			t.Errorf("sandbox archived err = %v, want ErrPropertyArchived", err)
		}
	})
}

func TestAssembleContextIncludesHoldTopics(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenant(t, e, tenantA, "a")
		prop := seedProperty(t, e, tenantA)
		execOwner(t, e, tenantA, `UPDATE properties SET hold_topics = ARRAY['early_late', 'pets']::text[] WHERE tenant_id = $1 AND id = $2`, tenantA, prop)
		pc, err := e.svc.AssembleContext(e.ctx, tenantA, prop, nil, time.Now().UTC())
		if err != nil {
			t.Fatalf("AssembleContext: %v", err)
		}
		if len(pc.HoldTopics) != 2 || pc.HoldTopics[0] != "early_late" || pc.HoldTopics[1] != "pets" {
			t.Fatalf("HoldTopics = %v, want [early_late pets]", pc.HoldTopics)
		}
	})
}
