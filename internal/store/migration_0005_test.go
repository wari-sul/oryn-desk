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

func TestMigration0005InAppOnlyBackfillUpDownUp(t *testing.T) {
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
			guestID := uuid.New()
			reservationID := uuid.New()
			testConv := uuid.New()
			otherConv := uuid.New()
			linkID := uuid.New()
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, 'T', $2)`,
					tenantID, "t-"+tenantID.String()[:8]); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO properties (id, tenant_id, name) VALUES ($1, $2, 'Loft')`,
					propertyID, tenantID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO guests (id, tenant_id, name) VALUES ($1, $2, 'Guest')`,
					guestID, tenantID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO reservations (id, tenant_id, property_id, guest_id, status)
					VALUES ($1, $2, $3, $4, 'confirmed')`,
					reservationID, tenantID, propertyID, guestID); err != nil {
					return err
				}
				for _, cid := range []uuid.UUID{testConv, otherConv} {
					if _, err := tx.Exec(ctx, `
						INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, channel, status)
						VALUES ($1, $2, $3, $4, $5, 'testchat', 'open')`,
						cid, tenantID, propertyID, guestID, reservationID); err != nil {
						return err
					}
				}
				_, err := tx.Exec(ctx, `
					INSERT INTO test_chat_links (id, tenant_id, property_id, guest_id, reservation_id, conversation_id, token_hash, expires_at)
					VALUES ($1, $2, $3, $4, $5, $6, $7, now() + interval '1 hour')`,
					linkID, tenantID, propertyID, guestID, reservationID, testConv, "hash-"+linkID.String())
				return err
			}); err != nil {
				t.Fatalf("seed at v4: %v", err)
			}
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 5); err != nil {
				t.Fatalf("migrate to 5: %v", err)
			}
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				var testFlag, otherFlag bool
				if err := tx.QueryRow(ctx, `SELECT in_app_only FROM conversations WHERE id = $1`, testConv).Scan(&testFlag); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, `SELECT in_app_only FROM conversations WHERE id = $1`, otherConv).Scan(&otherFlag); err != nil {
					return err
				}
				if !testFlag || otherFlag {
					t.Errorf("in_app_only test=%v other=%v, want true/false", testFlag, otherFlag)
				}
				return nil
			}); err != nil {
				t.Fatalf("v5 read: %v", err)
			}
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 4); err != nil {
				t.Fatalf("migrate down to 4: %v", err)
			}
			var columns int
			if err := conn.QueryRow(ctx, `
				SELECT count(*) FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = 'conversations' AND column_name = 'in_app_only'`,
			).Scan(&columns); err != nil {
				t.Fatal(err)
			}
			if columns != 0 {
				t.Errorf("in_app_only columns after down = %d, want 0", columns)
			}
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 5); err != nil {
				t.Fatalf("migrate up to 5 again: %v", err)
			}
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenantID); err != nil {
					return err
				}
				var testFlag bool
				if err := tx.QueryRow(ctx, `SELECT in_app_only FROM conversations WHERE id = $1`, testConv).Scan(&testFlag); err != nil {
					return err
				}
				if !testFlag {
					t.Error("in_app_only after re-up = false, want true")
				}
				return nil
			}); err != nil {
				t.Fatalf("re-up read: %v", err)
			}
		})
	}
}
