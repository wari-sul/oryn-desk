package properties_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/pms"
	"github.com/wari-sul/oryn-desk/internal/properties"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
	syncsvc "github.com/wari-sul/oryn-desk/internal/sync"
)

var (
	tenantA = uuid.MustParse("a1111111-1111-4111-8111-111111111111")
	tenantB = uuid.MustParse("b2222222-2222-4222-8222-222222222222")
	actorID = uuid.MustParse("a3333333-3333-4333-8333-333333333333")
)

type env struct {
	ctx   context.Context
	owner *pgx.Conn
	pool  *pgxpool.Pool
	svc   *properties.PGService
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
			fn(t, env{ctx: ctx, owner: owner, pool: pool, svc: properties.NewService(pool)})
		})
	}
}

func ownerScoped(t *testing.T, e env, tenant uuid.UUID, fn func(pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(e.ctx, e.owner, func(tx pgx.Tx) error {
		if err := store.ScopeTenant(e.ctx, tx, tenant); err != nil {
			return err
		}
		return fn(tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func seedTenantAndActor(t *testing.T, e env, tenant uuid.UUID, slug string) {
	t.Helper()
	ownerScoped(t, e, tenant, func(tx pgx.Tx) error {
		if _, err := tx.Exec(e.ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			tenant, "Tenant "+slug, slug); err != nil {
			return err
		}
		if _, err := tx.Exec(e.ctx, `INSERT INTO users (id, email, name, password_hash) VALUES ($1, $2, 'Actor', 'x') ON CONFLICT DO NOTHING`,
			actorID, "actor-"+slug+"@example.com"); err != nil {
			return err
		}
		_, err := tx.Exec(e.ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'owner') ON CONFLICT DO NOTHING`,
			tenant, actorID)
		return err
	})
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
func intPtr(i int) *int       { return &i }

func TestCreateValidationAndDefaults(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenantAndActor(t, e, tenantA, "ta")
		ctx := e.ctx
		prop, err := e.svc.CreateProperty(ctx, tenantA, actorID, properties.CreateInput{
			Name: "Demo Loft", Address: "1 Demo Street", Timezone: "Europe/Berlin",
			PreCheckinWindowHours: 12,
		})
		if err != nil {
			t.Fatalf("CreateProperty: %v", err)
		}
		if prop.IntegrationID != nil || prop.ExternalID != nil {
			t.Errorf("manual property has integration/external: %+v", prop)
		}
		if prop.CheckInTime != "15:00" || prop.CheckOutTime != "11:00" {
			t.Errorf("default times = %s/%s, want 15:00/11:00", prop.CheckInTime, prop.CheckOutTime)
		}
		if prop.DoorCodeMode != "fixed" || !prop.AIRepliesEnabled || prop.ArchivedAt != nil {
			t.Errorf("defaults mode=%q ai=%v archived=%v", prop.DoorCodeMode, prop.AIRepliesEnabled, prop.ArchivedAt)
		}
		for name, in := range map[string]properties.CreateInput{
			"empty name":      {Name: "  "},
			"bad timezone":    {Name: "X", Timezone: "Mars/Olympus"},
			"bad check-in":    {Name: "X", CheckInTime: "9am"},
			"bad window":      {Name: "X", PreCheckinWindowHours: 721},
			"negative window": {Name: "X", PreCheckinWindowHours: -1},
			"long name":       {Name: strings.Repeat("n", 201)},
		} {
			if _, err := e.svc.CreateProperty(ctx, tenantA, actorID, in); !errors.Is(err, properties.ErrValidation) {
				t.Errorf("%s: err = %v, want ErrValidation", name, err)
			}
		}
	})
}

func TestUpdateAndArchiveAndAudit(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenantAndActor(t, e, tenantA, "ta")
		seedTenantAndActor(t, e, tenantB, "tb")
		ctx := e.ctx
		prop, err := e.svc.CreateProperty(ctx, tenantA, actorID, properties.CreateInput{
			Name: "Demo Loft", Timezone: "UTC", PreCheckinWindowHours: 24,
		})
		if err != nil {
			t.Fatal(err)
		}
		updated, err := e.svc.UpdateBasics(ctx, tenantA, prop.ID, actorID, properties.UpdateBasicsInput{
			Name: strPtr("Renamed Loft"), Timezone: strPtr("America/New_York"),
			CheckInTime: strPtr("16:00"), PreCheckinWindowHours: intPtr(48),
		})
		if err != nil {
			t.Fatalf("UpdateBasics: %v", err)
		}
		if updated.Name != "Renamed Loft" || updated.Timezone != "America/New_York" || updated.CheckInTime != "16:00" || updated.PreCheckinWindowHours != 48 {
			t.Errorf("updated = %+v", updated)
		}
		if _, err := e.svc.UpdateBasics(ctx, tenantA, prop.ID, actorID, properties.UpdateBasicsInput{
			Timezone: strPtr("Nope/Zone"),
		}); !errors.Is(err, properties.ErrValidation) {
			t.Errorf("bad timezone update err = %v, want ErrValidation", err)
		}
		settings, err := e.svc.UpdateReplySettings(ctx, tenantA, prop.ID, actorID, properties.ReplySettingsInput{
			AIRepliesEnabled: boolPtr(false), AutopilotEnabled: boolPtr(true),
			HostTone: strPtr("concise_friendly"), ReplyInstructions: strPtr("Be brief."),
			DoorCodeMode: strPtr("phone_last4"),
		})
		if err != nil {
			t.Fatalf("UpdateReplySettings: %v", err)
		}
		if settings.AIRepliesEnabled || !settings.AutopilotEnabled || settings.HostTone != "concise_friendly" ||
			settings.ReplyInstructions != "Be brief." || settings.DoorCodeMode != "phone_last4" {
			t.Errorf("settings = %+v", settings)
		}
		if _, err := e.svc.UpdateReplySettings(ctx, tenantA, prop.ID, actorID, properties.ReplySettingsInput{
			DoorCodeMode: strPtr("sideways"),
		}); !errors.Is(err, properties.ErrValidation) {
			t.Errorf("bad mode err = %v, want ErrValidation", err)
		}
		// Audit rows for each write.
		for _, action := range []string{"property.created", "property.updated", "property.reply_settings_updated"} {
			var n int
			err := store.WithTenantTx(ctx, e.pool, tenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = $1 AND target = $2`, action, prop.ID.String()).Scan(&n)
			})
			if err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Errorf("audit %s count = %d, want 1", action, n)
			}
		}
		// Tenant isolation.
		if _, err := e.svc.GetProperty(ctx, tenantB, prop.ID); !errors.Is(err, properties.ErrNotFound) {
			t.Errorf("tenant B get err = %v, want ErrNotFound", err)
		}
		if _, err := e.svc.UpdateBasics(ctx, tenantB, prop.ID, actorID, properties.UpdateBasicsInput{Name: strPtr("Hijack")}); !errors.Is(err, properties.ErrNotFound) {
			t.Errorf("tenant B update err = %v, want ErrNotFound", err)
		}
		if err := e.svc.ArchiveProperty(ctx, tenantB, prop.ID, actorID); !errors.Is(err, properties.ErrNotFound) {
			t.Errorf("tenant B archive err = %v, want ErrNotFound", err)
		}
		// Archive hides from lists but GetProperty still returns it.
		if err := e.svc.ArchiveProperty(ctx, tenantA, prop.ID, actorID); err != nil {
			t.Fatalf("ArchiveProperty: %v", err)
		}
		list, err := e.svc.ListProperties(ctx, tenantA)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Errorf("list after archive = %d, want 0", len(list))
		}
		storeList, err := store.ListProperties(ctx, e.pool, tenantA)
		if err != nil {
			t.Fatal(err)
		}
		if len(storeList) != 0 {
			t.Errorf("store.ListProperties after archive = %d, want 0", len(storeList))
		}
		got, err := e.svc.GetProperty(ctx, tenantA, prop.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.ArchivedAt == nil {
			t.Error("archived_at is nil after archive")
		}
		// Second archive is an idempotent no-op.
		if err := e.svc.ArchiveProperty(ctx, tenantA, prop.ID, actorID); err != nil {
			t.Errorf("second archive: %v", err)
		}
	})
}

func TestSyncDoesNotUnarchive(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenantAndActor(t, e, tenantA, "ta")
		ctx := e.ctx
		integrationID := uuid.New()
		propertyID := uuid.New()
		ownerScoped(t, e, tenantA, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO integrations (id, tenant_id, provider, external_account_id) VALUES ($1, $2, 'mock', 'mock-account')`,
				integrationID, tenantA); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO properties (id, tenant_id, integration_id, external_id, name)
				VALUES ($1, $2, $3, 'prop-1', 'Old Name')`, propertyID, tenantA, integrationID)
			return err
		})
		if err := e.svc.ArchiveProperty(ctx, tenantA, propertyID, actorID); err != nil {
			t.Fatal(err)
		}
		syncSvc := syncsvc.NewService(e.pool, pms.NewRegistry(pms.NewMockAdapter()), knowledge.NewService(e.pool))
		if _, err := syncSvc.SyncIntegration(ctx, tenantA, integrationID); err != nil {
			t.Fatalf("SyncIntegration: %v", err)
		}
		got, err := e.svc.GetProperty(ctx, tenantA, propertyID)
		if err != nil {
			t.Fatal(err)
		}
		if got.ArchivedAt == nil {
			t.Error("sync unarchived the property")
		}
		if got.Name != "Sunny Loft" {
			t.Errorf("name after sync = %q, want mock name (sync still updates)", got.Name)
		}
	})
}

func TestHoldTopicsSettingsValidationAuditAndIsolation(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenantAndActor(t, e, tenantA, "ta")
		seedTenantAndActor(t, e, tenantB, "tb")
		ctx := e.ctx

		prop, err := e.svc.CreateProperty(ctx, tenantA, actorID, properties.CreateInput{Name: "Hold Loft"})
		if err != nil {
			t.Fatal(err)
		}
		if len(prop.HoldTopics) != 0 {
			t.Fatalf("default HoldTopics = %v, want empty", prop.HoldTopics)
		}

		// Canonical order, trim/case normalization, and deduplication.
		topics := []string{" Pets ", "early_late", "PETS", "cancellation"}
		updated, err := e.svc.UpdateReplySettings(ctx, tenantA, prop.ID, actorID, properties.ReplySettingsInput{
			HoldTopics: &topics,
		})
		if err != nil {
			t.Fatalf("UpdateReplySettings hold_topics: %v", err)
		}
		want := []string{"early_late", "pets", "cancellation"}
		if !reflect.DeepEqual(updated.HoldTopics, want) {
			t.Fatalf("HoldTopics = %v, want %v", updated.HoldTopics, want)
		}

		// Partial update with nil HoldTopics preserves existing hold topics.
		toneOnly, err := e.svc.UpdateReplySettings(ctx, tenantA, prop.ID, actorID, properties.ReplySettingsInput{
			HostTone: strPtr("concise_friendly"),
		})
		if err != nil {
			t.Fatalf("UpdateReplySettings tone only: %v", err)
		}
		if !reflect.DeepEqual(toneOnly.HoldTopics, want) {
			t.Fatalf("HoldTopics after tone-only update = %v, want %v", toneOnly.HoldTopics, want)
		}

		// Invalid hold topics fail validation without changing stored state.
		for _, bad := range [][]string{{"unknown"}, {"early_late", ""}, {"refund"}} {
			b := bad
			if _, err := e.svc.UpdateReplySettings(ctx, tenantA, prop.ID, actorID, properties.ReplySettingsInput{
				HoldTopics: &b,
			}); !errors.Is(err, properties.ErrValidation) {
				t.Errorf("HoldTopics %v err = %v, want ErrValidation", bad, err)
			}
		}
		afterBad, err := e.svc.GetProperty(ctx, tenantA, prop.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(afterBad.HoldTopics, want) {
			t.Fatalf("HoldTopics after validation failure = %v, want %v", afterBad.HoldTopics, want)
		}

		// Tenant isolation: tenant B cannot update tenant A's hold topics.
		clear := []string{}
		if _, err := e.svc.UpdateReplySettings(ctx, tenantB, prop.ID, actorID, properties.ReplySettingsInput{
			HoldTopics: &clear,
		}); !errors.Is(err, properties.ErrNotFound) {
			t.Errorf("tenant B UpdateReplySettings err = %v, want ErrNotFound", err)
		}

		// Explicit empty slice clears hold topics.
		cleared, err := e.svc.UpdateReplySettings(ctx, tenantA, prop.ID, actorID, properties.ReplySettingsInput{
			HoldTopics: &clear,
		})
		if err != nil {
			t.Fatalf("clear HoldTopics: %v", err)
		}
		if len(cleared.HoldTopics) != 0 {
			t.Fatalf("cleared HoldTopics = %v, want empty", cleared.HoldTopics)
		}

		// Audit entry records changed_fields including hold_topics.
		var metaRaw []byte
		err = store.WithTenantTx(ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				SELECT metadata FROM audit_log
				WHERE tenant_id = $1 AND action = 'property.reply_settings_updated' AND target = $2
				ORDER BY created_at ASC LIMIT 1`, tenantA, prop.ID.String()).Scan(&metaRaw)
		})
		if err != nil {
			t.Fatalf("query audit: %v", err)
		}
		var meta map[string]any
		if err := json.Unmarshal(metaRaw, &meta); err != nil {
			t.Fatal(err)
		}
		if _, ok := meta["hold_topics"]; !ok {
			t.Errorf("audit metadata missing hold_topics: %s", string(metaRaw))
		}
	})
}

func TestReplyLanguageSetting(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		seedTenantAndActor(t, e, tenantA, "ta")
		prop, err := e.svc.CreateProperty(e.ctx, tenantA, actorID, properties.CreateInput{Name: "Lang Loft"})
		if err != nil {
			t.Fatal(err)
		}
		if prop.ReplyLanguage != "guest" {
			t.Fatalf("default ReplyLanguage = %q, want guest", prop.ReplyLanguage)
		}
		set := func(v string) (string, error) {
			p, err := e.svc.UpdateReplySettings(e.ctx, tenantA, prop.ID, actorID, properties.ReplySettingsInput{ReplyLanguage: &v})
			return p.ReplyLanguage, err
		}
		if got, err := set("en"); err != nil || got != "en" {
			t.Fatalf("set en = %q, %v", got, err)
		}
		if _, err := set("de"); !errors.Is(err, properties.ErrValidation) {
			t.Fatalf("set de err = %v, want ErrValidation", err)
		}
	})
}
