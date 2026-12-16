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

func TestMigration0006UpDownUp(t *testing.T) {
	for _, owner := range storetest.Owners() {
		t.Run(string(owner), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			d := storetest.NewDBAt(t, owner, 4)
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
				t.Fatalf("seed at v4: %v", err)
			}
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 6); err != nil {
				t.Fatalf("migrate to 6: %v", err)
			}
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				var topics []string
				if err := tx.QueryRow(ctx, `SELECT hold_topics FROM properties WHERE id = $1`, propertyID).Scan(&topics); err != nil {
					return err
				}
				if len(topics) != 0 {
					t.Errorf("default hold_topics = %v, want empty", topics)
				}
				if _, err := tx.Exec(ctx, `UPDATE properties SET hold_topics = ARRAY['early_late', 'pets']::text[] WHERE id = $1`, propertyID); err != nil {
					return err
				}
				return nil
			}); err != nil {
				t.Fatalf("v6 update: %v", err)
			}
			// Invalid topic must fail CHECK constraint.
			err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `UPDATE properties SET hold_topics = ARRAY['bogus']::text[] WHERE id = $1`, propertyID)
				return err
			})
			if err == nil {
				t.Error("invalid hold_topics accepted, want CHECK violation")
			}
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 4); err != nil {
				t.Fatalf("migrate down to 4: %v", err)
			}
			if _, err := store.Migrate(ctx, d.OwnerURL); err != nil {
				t.Fatalf("migrate up again: %v", err)
			}
		})
	}
}
