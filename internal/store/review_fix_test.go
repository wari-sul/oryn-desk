package store_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
)

// Review 13: migration 0003 adds conversation indexes for the inbox
// lookups on messages, drafts and action_items.
func TestConversationIndexesExist(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		want := map[string]bool{
			"messages_tenant_conversation_created_idx":     false,
			"drafts_tenant_conversation_created_idx":       false,
			"action_items_tenant_conversation_created_idx": false,
		}
		err := store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			rows, err := tx.Query(e.ctx, `SELECT indexname, indexdef FROM pg_indexes WHERE schemaname = 'public'`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var name, def string
				if err := rows.Scan(&name, &def); err != nil {
					return err
				}
				if _, ok := want[name]; ok {
					want[name] = true
					if def == "" {
						t.Errorf("index %s has empty definition", name)
					}
				}
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		for name, found := range want {
			if !found {
				t.Errorf("index %s not found after migrations", name)
			}
		}
	})
}

// Review 16: cleanup deletes expired sessions and old done jobs, and
// leaves live sessions, recent done jobs and dead jobs alone.
func TestCleanupExpiredSessionsAndDoneJobs(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		ctx := e.ctx
		expiredSession := uuid.New()
		liveSession := uuid.New()
		now := time.Now().UTC()
		err := pgx.BeginFunc(ctx, e.owner, func(tx pgx.Tx) error {
			if err := store.ScopeTenant(ctx, tx, tenantA); err != nil {
				return err
			}
			stmts := []struct {
				sql  string
				args []any
			}{
				{`INSERT INTO tenants (id, name, slug) VALUES ($1, 'Cleanup Tenant', 'cleanup-tenant') ON CONFLICT DO NOTHING`, []any{tenantA}},
				{`INSERT INTO users (id, email, name, password_hash) VALUES ($1, 'cleanup@example.com', 'Cleanup User', 'x') ON CONFLICT DO NOTHING`, []any{userA}},
				{`INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'owner') ON CONFLICT DO NOTHING`, []any{tenantA, userA}},
				{`INSERT INTO sessions (id, tenant_id, user_id, token_hash, expires_at) VALUES ($1, $2, $3, 'expired-token', $4)`, []any{expiredSession, tenantA, userA, now.Add(-time.Hour)}},
				{`INSERT INTO sessions (id, tenant_id, user_id, token_hash, expires_at) VALUES ($1, $2, $3, 'live-token', $4)`, []any{liveSession, tenantA, userA, now.Add(time.Hour)}},
				{`INSERT INTO jobs (tenant_id, kind, status, created_at) VALUES ($1, 'old.done', 'done', $2)`, []any{tenantA, now.AddDate(0, 0, -60)}},
				{`INSERT INTO jobs (tenant_id, kind, status, created_at) VALUES ($1, 'recent.done', 'done', $2)`, []any{tenantA, now.Add(-time.Hour)}},
				{`INSERT INTO jobs (tenant_id, kind, status, created_at) VALUES ($1, 'old.dead', 'dead', $2)`, []any{tenantA, now.AddDate(0, 0, -60)}},
				{`INSERT INTO jobs (tenant_id, kind, status, created_at) VALUES ($1, 'old.queued', 'queued', $2)`, []any{tenantA, now.AddDate(0, 0, -60)}},
			}
			for _, st := range stmts {
				if _, err := tx.Exec(ctx, st.sql, st.args...); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		sessionsDeleted, jobsDeleted, err := store.CleanupExpired(ctx, e.pool)
		if err != nil {
			t.Fatalf("CleanupExpired: %v", err)
		}
		if sessionsDeleted != 1 || jobsDeleted != 1 {
			t.Fatalf("deleted sessions=%d jobs=%d, want 1/1", sessionsDeleted, jobsDeleted)
		}
		scopedCount := func(q string, args ...any) int {
			t.Helper()
			n := -1
			err := store.WithTenantTx(ctx, e.pool, tenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, q, args...).Scan(&n)
			})
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		if n := scopedCount(`SELECT count(*) FROM sessions WHERE id = $1`, expiredSession); n != 0 {
			t.Errorf("expired sessions = %d, want 0", n)
		}
		if n := scopedCount(`SELECT count(*) FROM sessions WHERE id = $1`, liveSession); n != 1 {
			t.Errorf("live sessions = %d, want 1", n)
		}
		for kind, want := range map[string]int{"old.done": 0, "recent.done": 1, "old.dead": 1, "old.queued": 1} {
			if n := scopedCount(`SELECT count(*) FROM jobs WHERE kind = $1`, kind); n != want {
				t.Errorf("jobs kind %s = %d, want %d", kind, n, want)
			}
		}
	})
}
