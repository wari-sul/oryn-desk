package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
)

func TestMigration0004UpDownUp(t *testing.T) {
	for _, owner := range storetest.Owners() {
		t.Run(string(owner), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			d := storetest.NewDBAt(t, owner, 3)
			conn, err := pgx.Connect(ctx, d.OwnerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			tenantID := uuid.New()
			propertyID := uuid.New()
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, 'T', $2)`,
					tenantID, "t-"+tenantID.String()[:8]); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `INSERT INTO properties (id, tenant_id, name) VALUES ($1, $2, 'Loft')`,
					propertyID, tenantID)
				return err
			}); err != nil {
				t.Fatalf("seed at v3: %v", err)
			}
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 4); err != nil {
				t.Fatalf("migrate to 4: %v", err)
			}
			// Two sections for one property are allowed; a second legacy
			// form row is not.
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				for _, title := range []string{"Arrival", "Parking"} {
					if _, err := tx.Exec(ctx, `
						INSERT INTO property_knowledge (tenant_id, property_id, source, title, visibility, free_text)
						VALUES ($1, $2, 'section', $3, 'host', 'body')`, tenantID, propertyID, title); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO property_knowledge (tenant_id, property_id, source, title, fields)
					VALUES ($1, $2, 'form', 'F1', '{}')`, tenantID, propertyID); err != nil {
					return err
				}
				var mode string
				var aiEnabled bool
				if err := tx.QueryRow(ctx, `SELECT door_code_mode, ai_replies_enabled FROM properties WHERE id = $1`,
					propertyID).Scan(&mode, &aiEnabled); err != nil {
					return err
				}
				if mode != "fixed" || !aiEnabled {
					t.Errorf("property defaults mode=%q ai=%v, want fixed/true", mode, aiEnabled)
				}
				return nil
			}); err != nil {
				t.Fatalf("v4 section inserts: %v", err)
			}
			// A second legacy form row violates the partial unique index.
			err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `
					INSERT INTO property_knowledge (tenant_id, property_id, source, title, fields)
					VALUES ($1, $2, 'form', 'F2', '{}')`, tenantID, propertyID)
				return err
			})
			if err == nil {
				t.Error("second form row inserted at v4, want partial unique violation")
			}
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 3); err != nil {
				t.Fatalf("migrate down to 3: %v", err)
			}
			var sections int
			if err := conn.QueryRow(ctx, `SELECT count(*) FROM property_knowledge WHERE property_id = $1 AND source = 'section'`,
				propertyID).Scan(&sections); err != nil {
				t.Fatal(err)
			}
			if sections != 0 {
				t.Errorf("sections after down = %d, want 0 (down deletes them)", sections)
			}
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 4); err != nil {
				t.Fatalf("migrate up to 4 again: %v", err)
			}
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `
					INSERT INTO property_knowledge (tenant_id, property_id, source, title, visibility, free_text)
					VALUES ($1, $2, 'section', 'Again', 'guest', 'body')`, tenantID, propertyID)
				return err
			}); err != nil {
				t.Fatalf("insert section after re-up: %v", err)
			}
		})
	}
}
