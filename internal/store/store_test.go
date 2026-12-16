package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
)

var tenantTables = []string{
	"tenants", "memberships", "sessions", "integrations", "properties",
	"property_knowledge", "guests", "reservations", "conversations", "messages",
	"drafts", "action_items", "ai_turns", "audit_log", "jobs", "test_chat_links",
}

func tenantCol(table string) string {
	if table == "tenants" {
		return "id"
	}
	return "tenant_id"
}

var (
	tenantA = uuid.MustParse("a1111111-1111-4111-8111-111111111111")
	tenantB = uuid.MustParse("b2222222-2222-4222-8222-222222222222")
	userA   = uuid.MustParse("a3333333-3333-4333-8333-333333333333")
	userB   = uuid.MustParse("b4444444-4444-4444-8444-444444444444")
)

type env struct {
	ctx   context.Context
	db    storetest.DB
	owner *pgx.Conn
	pool  *pgxpool.Pool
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
			fn(t, env{ctx: ctx, db: d, owner: owner, pool: pool})
		})
	}
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func count(t *testing.T, ctx context.Context, q querier, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := q.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func scoped(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenant uuid.UUID, fn func(pgx.Tx) error) {
	t.Helper()
	err := store.WithTenantTx(ctx, pool, tenant, fn)
	if err != nil {
		t.Fatal(err)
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

// insertGraph creates one row in every tenant table for tenant.
func insertGraph(t *testing.T, ctx context.Context, owner *pgx.Conn, tenantID, uid uuid.UUID, tag string) map[string]uuid.UUID {
	t.Helper()
	ids := map[string]uuid.UUID{
		"integration":  uuid.New(),
		"property":     uuid.New(),
		"knowledge":    uuid.New(),
		"guest":        uuid.New(),
		"reservation":  uuid.New(),
		"conversation": uuid.New(),
		"message":      uuid.New(),
		"draft":        uuid.New(),
		"action_item":  uuid.New(),
		"ai_turn":      uuid.New(),
		"audit":        uuid.New(),
		"session":      uuid.New(),
		"test_link":    uuid.New(),
	}
	ownerScoped(t, ctx, owner, tenantID, func(tx pgx.Tx) error {
		stmts := []string{
			fmt.Sprintf(`INSERT INTO tenants (id, name, slug) VALUES ('%s', 'T%s', 't-%s') ON CONFLICT DO NOTHING`, tenantID, tag, tag),
			fmt.Sprintf(`INSERT INTO users (id, email, name, password_hash) VALUES ('%s', 'u%s@example.com', 'U%s', 'x') ON CONFLICT DO NOTHING`, uid, tag, tag),
			fmt.Sprintf(`INSERT INTO memberships (tenant_id, user_id, role) VALUES ('%s', '%s', 'owner')`, tenantID, uid),
			fmt.Sprintf(`INSERT INTO sessions (id, tenant_id, user_id, token_hash, csrf_token, expires_at) VALUES ('%s', '%s', '%s', 'tok-%s', 'csrf', now() + interval '1 hour')`, ids["session"], tenantID, uid, tag),
			fmt.Sprintf(`INSERT INTO integrations (id, tenant_id, provider, external_account_id) VALUES ('%s', '%s', 'mock', 'acct-%s')`, ids["integration"], tenantID, tag),
			fmt.Sprintf(`INSERT INTO properties (id, tenant_id, integration_id, external_id, name) VALUES ('%s', '%s', '%s', 'prop-%s', 'P%s')`, ids["property"], tenantID, ids["integration"], tag, tag),
			fmt.Sprintf(`INSERT INTO property_knowledge (id, tenant_id, property_id, source, title) VALUES ('%s', '%s', '%s', 'form', 'Notes')`, ids["knowledge"], tenantID, ids["property"]),
			fmt.Sprintf(`INSERT INTO guests (id, tenant_id, external_id, name) VALUES ('%s', '%s', 'guest-%s', 'G%s')`, ids["guest"], tenantID, tag, tag),
			fmt.Sprintf(`INSERT INTO reservations (id, tenant_id, property_id, guest_id, external_id, status) VALUES ('%s', '%s', '%s', '%s', 'res-%s', 'confirmed')`, ids["reservation"], tenantID, ids["property"], ids["guest"], tag),
			fmt.Sprintf(`INSERT INTO conversations (id, tenant_id, property_id, guest_id, reservation_id, integration_id, external_thread_id) VALUES ('%s', '%s', '%s', '%s', '%s', '%s', 'thread-%s')`, ids["conversation"], tenantID, ids["property"], ids["guest"], ids["reservation"], ids["integration"], tag),
			fmt.Sprintf(`INSERT INTO messages (id, tenant_id, conversation_id, external_id, direction, author, body) VALUES ('%s', '%s', '%s', 'ext-%s', 'inbound', 'guest', 'hi')`, ids["message"], tenantID, ids["conversation"], tag),
			fmt.Sprintf(`INSERT INTO drafts (id, tenant_id, conversation_id, trigger_message_id, body) VALUES ('%s', '%s', '%s', '%s', 'draft')`, ids["draft"], tenantID, ids["conversation"], ids["message"]),
			fmt.Sprintf(`INSERT INTO action_items (id, tenant_id, conversation_id, reservation_id, property_id, kind, title) VALUES ('%s', '%s', '%s', '%s', '%s', 'check', 'Check')`, ids["action_item"], tenantID, ids["conversation"], ids["reservation"], ids["property"]),
			fmt.Sprintf(`INSERT INTO ai_turns (id, tenant_id, conversation_id, trigger_message_id, model) VALUES ('%s', '%s', '%s', '%s', 'fake')`, ids["ai_turn"], tenantID, ids["conversation"], ids["message"]),
			fmt.Sprintf(`INSERT INTO audit_log (id, tenant_id, actor_user_id, action) VALUES ('%s', '%s', '%s', 'seed')`, ids["audit"], tenantID, uid),
			fmt.Sprintf(`INSERT INTO jobs (tenant_id, kind, payload) VALUES ('%s', 'sync.integration', '{}')`, tenantID),
			fmt.Sprintf(`INSERT INTO test_chat_links (id, tenant_id, property_id, guest_id, reservation_id, conversation_id, token_hash, expires_at, created_by_user_id) VALUES ('%s', '%s', '%s', '%s', '%s', '%s', 'hash-%s', now() + interval '1 hour', '%s')`, ids["test_link"], tenantID, ids["property"], ids["guest"], ids["reservation"], ids["conversation"], tag, uid),
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s); err != nil {
				return fmt.Errorf("%s: %w", s[:60], err)
			}
		}
		return nil
	})
	return ids
}

func populate(t *testing.T, e env) map[string]uuid.UUID {
	t.Helper()
	a := insertGraph(t, e.ctx, e.owner, tenantA, userA, "a")
	insertGraph(t, e.ctx, e.owner, tenantB, userB, "b")
	return a
}

func TestMigrateIsIdempotent(t *testing.T) {
	for _, o := range storetest.Owners() {
		t.Run(string(o), func(t *testing.T) {
			ctx := context.Background()
			d := storetest.NewDB(t, o)
			results, err := store.Migrate(ctx, d.OwnerURL)
			if err != nil {
				t.Fatalf("second migrate: %v", err)
			}
			if len(results) != 0 {
				t.Fatalf("second migrate applied %d, want 0", len(results))
			}
		})
	}
}

func TestMigration0002HostToneAndKnowledgeDedupe(t *testing.T) {
	for _, o := range storetest.Owners() {
		t.Run(string(o), func(t *testing.T) {
			ctx := context.Background()
			d := storetest.NewDBAt(t, o, 1)
			owner, err := pgx.Connect(ctx, d.OwnerURL)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close(ctx)

			tenant := uuid.New()
			inheritProp, overrideProp := uuid.New(), uuid.New()
			keepKnowledge, extraKnowledge, otherSource := uuid.New(), uuid.New(), uuid.New()
			err = pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenant); err != nil {
					return err
				}
				stmts := []struct {
					sql  string
					args []any
				}{
					{`INSERT INTO tenants (id, name, slug) VALUES ($1, 'Tone Tenant', $2)`, []any{tenant, "tone-" + tenant.String()[:8]}},
					{`INSERT INTO properties (id, tenant_id, name) VALUES ($1, $2, 'Inherit')`, []any{inheritProp, tenant}},
					{`INSERT INTO properties (id, tenant_id, name, host_tone) VALUES ($1, $2, 'Override', 'luxury_concierge')`, []any{overrideProp, tenant}},
					{`INSERT INTO property_knowledge (id, tenant_id, property_id, source, created_at) VALUES ($1, $2, $3, 'form', now() - interval '2 hours')`, []any{keepKnowledge, tenant, inheritProp}},
					{`INSERT INTO property_knowledge (id, tenant_id, property_id, source, created_at) VALUES ($1, $2, $3, 'form', now() - interval '1 hour')`, []any{extraKnowledge, tenant, inheritProp}},
					{`INSERT INTO property_knowledge (id, tenant_id, property_id, source, created_at) VALUES ($1, $2, $3, 'free_text', now())`, []any{otherSource, tenant, inheritProp}},
				}
				for _, st := range stmts {
					if _, err := tx.Exec(ctx, st.sql, st.args...); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("prepare v1 data: %v", err)
			}

			if err := storetest.MigrateTo(ctx, d.OwnerURL, 2); err != nil {
				t.Fatalf("migrate up: %v", err)
			}
			ownerScoped(t, ctx, owner, tenant, func(tx pgx.Tx) error {
				if n := count(t, ctx, tx, `SELECT count(*) FROM property_knowledge WHERE property_id = $1 AND source = 'form'`, inheritProp); n != 1 {
					t.Errorf("form rows = %d, want 1 after dedupe", n)
				}
				var kept uuid.UUID
				if err := tx.QueryRow(ctx, `SELECT id FROM property_knowledge WHERE property_id = $1 AND source = 'form'`, inheritProp).Scan(&kept); err != nil {
					return err
				}
				if kept != keepKnowledge {
					t.Errorf("kept knowledge = %s, want oldest %s", kept, keepKnowledge)
				}
				if n := count(t, ctx, tx, `SELECT count(*) FROM property_knowledge`); n != 2 {
					t.Errorf("knowledge rows = %d, want 2 (form kept + free_text)", n)
				}
				var inherited, override string
				if err := tx.QueryRow(ctx, `SELECT host_tone FROM properties WHERE id = $1`, inheritProp).Scan(&inherited); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, `SELECT host_tone FROM properties WHERE id = $1`, overrideProp).Scan(&override); err != nil {
					return err
				}
				if inherited != "" {
					t.Errorf("legacy default host_tone = %q, want empty (inherit)", inherited)
				}
				if override != "luxury_concierge" {
					t.Errorf("explicit host_tone = %q, want luxury_concierge", override)
				}
				fresh := uuid.New()
				if _, err := tx.Exec(ctx, `INSERT INTO properties (id, tenant_id, name) VALUES ($1, $2, 'Fresh')`, fresh, tenant); err != nil {
					return err
				}
				var freshTone string
				if err := tx.QueryRow(ctx, `SELECT host_tone FROM properties WHERE id = $1`, fresh).Scan(&freshTone); err != nil {
					return err
				}
				if freshTone != "" {
					t.Errorf("new property host_tone = %q, want empty (inherit)", freshTone)
				}
				return nil
			})

			// The unique constraint rejects a duplicate row.
			err = pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error {
				if err := store.ScopeTenant(ctx, tx, tenant); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `INSERT INTO property_knowledge (tenant_id, property_id, source) VALUES ($1, $2, 'form')`, tenant, inheritProp)
				return err
			})
			if err == nil || !strings.Contains(err.Error(), "property_knowledge_tenant_property_source_key") {
				t.Fatalf("duplicate insert err = %v, want unique violation", err)
			}

			// Down restores the old default and drops the constraint.
			if err := storetest.MigrateTo(ctx, d.OwnerURL, 1); err != nil {
				t.Fatalf("migrate down: %v", err)
			}
			ownerScoped(t, ctx, owner, tenant, func(tx pgx.Tx) error {
				fresh := uuid.New()
				if _, err := tx.Exec(ctx, `INSERT INTO properties (id, tenant_id, name) VALUES ($1, $2, 'Down')`, fresh, tenant); err != nil {
					return err
				}
				var tone string
				if err := tx.QueryRow(ctx, `SELECT host_tone FROM properties WHERE id = $1`, fresh).Scan(&tone); err != nil {
					return err
				}
				if tone != "warm_professional" {
					t.Errorf("down default host_tone = %q, want warm_professional", tone)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO property_knowledge (tenant_id, property_id, source) VALUES ($1, $2, 'form')`, tenant, inheritProp); err != nil {
					t.Errorf("duplicate insert after down: %v, want allowed", err)
				}
				return nil
			})

			// Up again dedupes the row inserted after the down migration.
			if _, err := store.Migrate(ctx, d.OwnerURL); err != nil {
				t.Fatalf("migrate up again: %v", err)
			}
			ownerScoped(t, ctx, owner, tenant, func(tx pgx.Tx) error {
				if n := count(t, ctx, tx, `SELECT count(*) FROM property_knowledge WHERE property_id = $1 AND source = 'form'`, inheritProp); n != 1 {
					t.Errorf("form rows after re-up = %d, want 1", n)
				}
				return nil
			})
		})
	}
}

func TestConcurrentFirstMigrations(t *testing.T) {
	for _, o := range storetest.Owners() {
		for i := range 4 {
			t.Run(fmt.Sprintf("%s/%d", o, i), func(t *testing.T) {
				t.Parallel()
				storetest.NewDB(t, o)
			})
		}
	}
}

func TestAppPoolIsFenced(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		var current, session string
		var super, bypass, login bool
		err := e.pool.QueryRow(e.ctx, `SELECT current_user, session_user, r.rolsuper, r.rolbypassrls, r.rolcanlogin
			FROM pg_roles r WHERE r.rolname = current_user`).Scan(&current, &session, &super, &bypass, &login)
		if err != nil {
			t.Fatal(err)
		}
		if current != store.AppRole || super || bypass || login {
			t.Fatalf("app pool = %q super=%v bypass=%v login=%v, want %s/false/false/false", current, super, bypass, login, store.AppRole)
		}
		if session != e.db.OwnerUser {
			t.Fatalf("session_user = %q, want %q", session, e.db.OwnerUser)
		}
	})
}

func TestEveryTableIsUnderRLS(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		rows, err := e.owner.Query(e.ctx, `
			SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity
			FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r','p')
			  AND c.relname <> 'goose_db_version' ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		var rlsTables []string
		for rows.Next() {
			var name string
			var rls, force bool
			if err := rows.Scan(&name, &rls, &force); err != nil {
				t.Fatal(err)
			}
			if name == "users" {
				if rls || force {
					t.Errorf("users must have no RLS, got rls=%v force=%v", rls, force)
				}
				continue
			}
			rlsTables = append(rlsTables, name)
			if !rls || !force {
				t.Errorf("%s: rls=%v force=%v, want both true", name, rls, force)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		want := slices.Sorted(slices.Values(tenantTables))
		if !slices.Equal(rlsTables, want) {
			t.Fatalf("RLS tables = %v\nwant %v", rlsTables, want)
		}
		// Exactly one tenant_isolation policy per tenant table; tenant col NOT NULL.
		for _, table := range tenantTables {
			n := count(t, e.ctx, e.owner, `SELECT count(*) FROM pg_policies WHERE schemaname='public' AND tablename=$1 AND policyname='tenant_isolation'`, table)
			if n != 1 {
				t.Errorf("%s: %d tenant_isolation policies, want 1", table, n)
			}
			var typ, nullable string
			col := tenantCol(table)
			if err := e.owner.QueryRow(e.ctx, `SELECT data_type, is_nullable FROM information_schema.columns
				WHERE table_schema='public' AND table_name=$1 AND column_name=$2`, table, col).Scan(&typ, &nullable); err != nil {
				t.Errorf("%s: column %s: %v", table, col, err)
			} else if typ != "uuid" || nullable != "NO" {
				t.Errorf("%s.%s = %s nullable=%s, want uuid NOT NULL", table, col, typ, nullable)
			}
		}
		// Zero direct grants to the app role on users and goose_db_version.
		for _, rel := range []string{"users", "goose_db_version"} {
			var has bool
			if err := e.owner.QueryRow(e.ctx, `SELECT has_table_privilege('oryn_desk_app', 'public.`+rel+`', 'SELECT,INSERT,UPDATE,DELETE')`).Scan(&has); err != nil {
				t.Fatal(err)
			}
			if has {
				t.Errorf("oryn_desk_app must have zero privileges on %s", rel)
			}
		}
	})
}

func TestRLSFailsClosedWithoutTenant(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		populate(t, e)
		for _, table := range tenantTables {
			if n := count(t, e.ctx, e.pool, "SELECT count(*) FROM "+table); n != 0 {
				t.Errorf("%s: app sees %d rows with no tenant, want 0", table, n)
			}
		}
		_, err := e.pool.Exec(e.ctx, `INSERT INTO properties (tenant_id, name) VALUES ($1, 'x')`, tenantA)
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Errorf("insert without tenant: err=%v, want RLS violation", err)
		}
		// Transaction-local: gone after commit on the same connection.
		conn, err := e.pool.Acquire(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		tx, err := conn.Begin(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.WithTenant(e.ctx, tx, tenantA); err != nil {
			t.Fatal(err)
		}
		if n := count(t, e.ctx, tx, "SELECT count(*) FROM properties"); n != 1 {
			t.Fatalf("tenant A sees %d properties in tx, want 1", n)
		}
		if err := tx.Commit(e.ctx); err != nil {
			t.Fatal(err)
		}
		if n := count(t, e.ctx, conn, "SELECT count(*) FROM properties"); n != 0 {
			t.Fatalf("after commit sees %d, want 0", n)
		}
	})
}

func TestTenantIsolationPerTable(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		populate(t, e)
		for _, table := range tenantTables {
			col := tenantCol(table)
			for _, tc := range []struct {
				tenant uuid.UUID
				other  uuid.UUID
			}{{tenantA, tenantB}, {tenantB, tenantA}} {
				scoped(t, e.ctx, e.pool, tc.tenant, func(tx pgx.Tx) error {
					if n := count(t, e.ctx, tx, "SELECT count(*) FROM "+table); n != 1 {
						t.Errorf("%s as %s: sees %d rows, want 1", table, tc.tenant, n)
					}
					if n := count(t, e.ctx, tx, fmt.Sprintf("SELECT count(*) FROM %s WHERE %s <> $1", table, col), tc.tenant); n != 0 {
						t.Errorf("%s as %s: sees %d foreign rows", table, tc.tenant, n)
					}
					return nil
				})
			}
		}
	})
}

func TestCompositeFKBlocksCrossTenantLinks(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		a := populate(t, e)
		b := insertGraphIDs(t, e, tenantB)
		_ = b
		// Under tenant A, point a conversation at tenant B's property.
		scoped(t, e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			for _, stmt := range []struct {
				sql  string
				args []any
				desc string
			}{
				{`INSERT INTO conversations (tenant_id, property_id) VALUES ($1, $2)`, []any{tenantA, b["property"]}, "cross-tenant composite FK insert succeeded, want violation"},
				{`INSERT INTO properties (tenant_id, integration_id, name) VALUES ($1, $2, 'x')`, []any{tenantA, b["integration"]}, "cross-tenant integration FK insert succeeded, want violation"},
			} {
				sp, err := tx.Begin(e.ctx)
				if err != nil {
					return err
				}
				if _, err := sp.Exec(e.ctx, stmt.sql, stmt.args...); err == nil {
					t.Error(stmt.desc)
				}
				_ = sp.Rollback(e.ctx)
			}
			_ = a
			return nil
		})
	})
}

func insertGraphIDs(t *testing.T, e env, tenant uuid.UUID) map[string]uuid.UUID {
	t.Helper()
	// populate already inserted B; fetch B's ids via owner scoped reads.
	ids := map[string]uuid.UUID{}
	ownerScoped(t, e.ctx, e.owner, tenant, func(tx pgx.Tx) error {
		var prop, integ uuid.UUID
		if err := tx.QueryRow(e.ctx, `SELECT id FROM properties WHERE tenant_id=$1`, tenant).Scan(&prop); err != nil {
			return err
		}
		ids["property"] = prop
		if err := tx.QueryRow(e.ctx, `SELECT id FROM integrations WHERE tenant_id=$1`, tenant).Scan(&integ); err != nil {
			return err
		}
		ids["integration"] = integ
		return nil
	})
	return ids
}

func TestAppendOnlyTables(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		a := populate(t, e)
		for _, table := range []string{"ai_turns", "audit_log"} {
			for _, priv := range []string{"SELECT", "INSERT"} {
				var has bool
				if err := e.owner.QueryRow(e.ctx, `SELECT has_table_privilege('oryn_desk_app', 'public.`+table+`', $1)`, priv).Scan(&has); err != nil {
					t.Fatal(err)
				}
				if !has {
					t.Errorf("%s: app missing %s", table, priv)
				}
			}
			for _, priv := range []string{"UPDATE", "DELETE"} {
				var has bool
				if err := e.owner.QueryRow(e.ctx, `SELECT has_table_privilege('oryn_desk_app', 'public.`+table+`', $1)`, priv).Scan(&has); err != nil {
					t.Fatal(err)
				}
				if has {
					t.Errorf("%s: app must not have %s (append-only)", table, priv)
				}
			}
		}
		scoped(t, e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			for _, stmt := range []struct {
				sql  string
				args []any
				desc string
			}{
				{`UPDATE ai_turns SET model='x' WHERE id=$1`, []any{a["ai_turn"]}, "app UPDATE ai_turns succeeded, want permission denied"},
				{`DELETE FROM audit_log WHERE id=$1`, []any{a["audit"]}, "app DELETE audit_log succeeded, want permission denied"},
			} {
				sp, err := tx.Begin(e.ctx)
				if err != nil {
					return err
				}
				if _, err := sp.Exec(e.ctx, stmt.sql, stmt.args...); err == nil {
					t.Error(stmt.desc)
				}
				_ = sp.Rollback(e.ctx)
			}
			return nil
		})
	})
}

func TestSecurityDefinerFunctions(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		populate(t, e)
		type fn struct {
			name  string
			owner string
			def   bool
		}
		rows, err := e.owner.Query(e.ctx, `
			SELECT p.proname, r.rolname, p.prosecdef FROM pg_proc p JOIN pg_roles r ON r.oid = p.proowner
			WHERE p.pronamespace = 'public'::regnamespace AND p.proname LIKE 'desk\_%' ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		var fns []fn
		for rows.Next() {
			var f fn
			if err := rows.Scan(&f.name, &f.owner, &f.def); err != nil {
				t.Fatal(err)
			}
			fns = append(fns, f)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		want := []string{"desk_auth_list_memberships", "desk_auth_lookup_session", "desk_auth_lookup_user", "desk_claim_jobs", "desk_cleanup_expired", "desk_list_active_integrations", "desk_list_tenant_members", "desk_resolve_integration", "desk_testchat_lookup"}
		var names []string
		for _, f := range fns {
			names = append(names, f.name)
			if f.owner != store.SystemRole || !f.def {
				t.Errorf("%s owner=%s definer=%v, want %s/true", f.name, f.owner, f.def, store.SystemRole)
			}
			var cfg *string
			if err := e.owner.QueryRow(e.ctx, `SELECT array_to_string(p.proconfig, ',') FROM pg_proc p WHERE proname=$1`, f.name).Scan(&cfg); err != nil {
				t.Fatal(err)
			}
			if cfg == nil || !strings.Contains(*cfg, "search_path=pg_catalog, pg_temp") {
				t.Errorf("%s search_path = %v, want pg_catalog, pg_temp", f.name, cfg)
			}
		}
		if !slices.Equal(names, want) {
			t.Fatalf("definer functions = %v, want %v", names, want)
		}
		// PUBLIC must not execute them.
		var pub bool
		if err := e.owner.QueryRow(e.ctx, `SELECT has_function_privilege('public', 'desk_auth_lookup_user(text)', 'EXECUTE')`).Scan(&pub); err != nil {
			t.Fatal(err)
		}
		if pub {
			t.Error("PUBLIC can execute desk_auth_lookup_user")
		}

		// Behavior through the app pool.
		var email, name string
		var isAdmin bool
		err = e.pool.QueryRow(e.ctx, `SELECT email, name, is_platform_admin FROM desk_auth_lookup_user('UA@EXAMPLE.COM')`).Scan(&email, &name, &isAdmin)
		if err != nil {
			t.Fatalf("lookup_user: %v", err)
		}
		if email != "ua@example.com" {
			t.Fatalf("lookup_user email = %q", email)
		}
		// Session lookup enforces expiry and returns Principal-ready fields.
		var sessID, sessTenant, sessUser uuid.UUID
		var tenantName, tenantSlug, userEmail, userName, role, csrf string
		var exp time.Time
		err = e.pool.QueryRow(e.ctx, `SELECT session_id, tenant_id, tenant_name, tenant_slug, user_id, user_email, user_name, role, is_platform_admin, csrf_token, expires_at FROM desk_auth_lookup_session('tok-a')`).
			Scan(&sessID, &sessTenant, &tenantName, &tenantSlug, &sessUser, &userEmail, &userName, &role, &isAdmin, &csrf, &exp)
		if err != nil {
			t.Fatalf("lookup_session: %v", err)
		}
		if role != "owner" || sessTenant != tenantA || sessUser != userA {
			t.Fatalf("session = role %q tenant %s user %s, want owner/%s/%s", role, sessTenant, sessUser, tenantA, userA)
		}
		if tenantName == "" || tenantSlug == "" || userEmail != "ua@example.com" || userName == "" || csrf != "csrf" || isAdmin {
			t.Fatalf("session fields tenant=%q/%q email=%q name=%q csrf=%q admin=%v", tenantName, tenantSlug, userEmail, userName, csrf, isAdmin)
		}
		if err := e.pool.QueryRow(e.ctx, `SELECT role FROM desk_auth_lookup_session('nope')`).Scan(&role); err == nil {
			t.Error("unknown session token resolved rows, want none")
		}
		// Memberships + integration resolution.
		n := 0
		rows2, err := e.pool.Query(e.ctx, `SELECT tenant_id FROM desk_auth_list_memberships($1)`, userA)
		if err != nil {
			t.Fatal(err)
		}
		for rows2.Next() {
			n++
		}
		rows2.Close()
		if n != 1 {
			t.Errorf("list_memberships(userA) = %d rows, want 1", n)
		}
		var tid uuid.UUID
		if err := e.pool.QueryRow(e.ctx, `SELECT tenant_id FROM desk_resolve_integration('mock', 'acct-a')`).Scan(&tid); err != nil {
			t.Fatalf("resolve_integration: %v", err)
		}
		if tid != tenantA {
			t.Fatalf("resolve_integration tenant = %s, want %s", tid, tenantA)
		}
		// Active integrations list spans tenants (definer) and includes both.
		arows, err := e.pool.Query(e.ctx, `SELECT tenant_id, external_account_id, status FROM desk_list_active_integrations('mock')`)
		if err != nil {
			t.Fatalf("list_active_integrations: %v", err)
		}
		activeTenants := map[uuid.UUID]bool{}
		activeCount := 0
		for arows.Next() {
			var at uuid.UUID
			var acct, st string
			if err := arows.Scan(&at, &acct, &st); err != nil {
				t.Fatal(err)
			}
			activeTenants[at] = true
			activeCount++
			if st != "active" || acct == "" {
				t.Errorf("active integration = %q/%q, want active with account", acct, st)
			}
		}
		arows.Close()
		if err := arows.Err(); err != nil {
			t.Fatal(err)
		}
		if activeCount != 2 || !activeTenants[tenantA] || !activeTenants[tenantB] {
			t.Fatalf("list_active_integrations('mock') = %d rows tenants=%v, want 2 rows for A and B", activeCount, activeTenants)
		}
		// Tenant members sees only the current tenant.
		scoped(t, e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			mrows, err := tx.Query(e.ctx, `SELECT email FROM desk_list_tenant_members()`)
			if err != nil {
				return err
			}
			defer mrows.Close()
			c := 0
			for mrows.Next() {
				c++
				var em string
				if err := mrows.Scan(&em); err != nil {
					return err
				}
				if em == "ub@example.com" {
					t.Error("tenant A members include tenant B user")
				}
			}
			if c != 1 {
				t.Errorf("tenant members = %d, want 1", c)
			}
			return mrows.Err()
		})
	})
}

func TestSeedIsIdempotent(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		opts := store.SeedOptions{OwnerEmail: "owner@demo.oryn.local", OwnerPassword: "demo-password"}
		for i := 0; i < 2; i++ {
			if err := store.Seed(e.ctx, e.owner, opts); err != nil {
				t.Fatalf("seed run %d: %v", i, err)
			}
		}
		// Under FORCE RLS the owner sees tenants only in their own scope.
		tenants := 0
		for _, tenant := range []uuid.UUID{store.SeedTenantA, store.SeedTenantB} {
			tt := tenant
			scoped(t, e.ctx, e.pool, tt, func(tx pgx.Tx) error {
				tenants += count(t, e.ctx, tx, "SELECT count(*) FROM tenants")
				return nil
			})
		}
		if tenants != 2 {
			t.Errorf("tenants = %d, want 2", tenants)
		}
		if n := count(t, e.ctx, e.owner, "SELECT count(*) FROM users"); n != 3 {
			t.Errorf("users = %d, want 3", n)
		}
		scoped(t, e.ctx, e.pool, store.SeedTenantA, func(tx pgx.Tx) error {
			for table, want := range map[string]int{
				"memberships": 3, "properties": 2, "guests": 2, "reservations": 3,
				"conversations": 2, "messages": 2, "integrations": 1,
				"property_knowledge": 3, "action_items": 1,
			} {
				if n := count(t, e.ctx, tx, "SELECT count(*) FROM "+table); n != want {
					t.Errorf("seed A %s = %d, want %d", table, n, want)
				}
			}
			if n := count(t, e.ctx, tx, "SELECT count(*) FROM tenants WHERE id=$1 AND name='Harborlight Stays' AND slug='harborlight-stays'", store.SeedTenantA); n != 1 {
				t.Errorf("tenant A identity rows = %d, want 1", n)
			}
			if n := count(t, e.ctx, tx, "SELECT count(*) FROM action_items WHERE kind='checkin_prep' AND status='open'"); n != 1 {
				t.Errorf("checkin_prep action items = %d, want 1", n)
			}
			for _, source := range []string{"form", "free_text", "pms_import"} {
				if n := count(t, e.ctx, tx, "SELECT count(*) FROM property_knowledge WHERE property_id=$1 AND source=$2", store.SeedPropertyID, source); n != 1 {
					t.Errorf("knowledge %s = %d, want 1", source, n)
				}
			}
			if n := count(t, e.ctx, tx, "SELECT count(*) FROM reservations WHERE status='inquiry'"); n != 1 {
				t.Errorf("inquiry reservations = %d, want 1", n)
			}
			var body, lang string
			if err := tx.QueryRow(e.ctx, "SELECT body, language FROM messages WHERE id=$1", store.SeedMessageID).Scan(&body, &lang); err != nil {
				t.Fatal(err)
			}
			if body != "Hi! What time is check-in and where do we park?" || lang != "en" {
				t.Errorf("thread-1 message = %q/%q", body, lang)
			}
			if err := tx.QueryRow(e.ctx, "SELECT body, language FROM messages WHERE id=$1", store.SeedMessage2ID).Scan(&body, &lang); err != nil {
				t.Fatal(err)
			}
			if body != "Hola, cual es el codigo de la puerta?" || lang != "es" {
				t.Errorf("thread-2 message = %q/%q", body, lang)
			}
			now := time.Now()
			var checkIn time.Time
			if err := tx.QueryRow(e.ctx, "SELECT check_in FROM reservations WHERE id=$1", store.SeedReservationID).Scan(&checkIn); err != nil {
				t.Fatal(err)
			}
			if !checkIn.After(now) || checkIn.After(now.Add(24*time.Hour)) {
				t.Errorf("res-1 check_in = %v, want within 24h", checkIn)
			}
			if err := tx.QueryRow(e.ctx, "SELECT check_in FROM reservations WHERE id=$1", store.SeedReservation2ID).Scan(&checkIn); err != nil {
				t.Fatal(err)
			}
			if !checkIn.After(now.Add(24 * time.Hour)) {
				t.Errorf("res-2 check_in = %v, want after 24h window", checkIn)
			}
			return nil
		})
		scoped(t, e.ctx, e.pool, store.SeedTenantB, func(tx pgx.Tx) error {
			for table, want := range map[string]int{
				"memberships": 1, "properties": 1, "guests": 1, "reservations": 1,
				"conversations": 1, "messages": 1, "integrations": 1,
			} {
				if n := count(t, e.ctx, tx, "SELECT count(*) FROM "+table); n != want {
					t.Errorf("seed B %s = %d, want %d", table, n, want)
				}
			}
			if n := count(t, e.ctx, tx, "SELECT count(*) FROM tenants WHERE id=$1 AND name='Alpine Ridge Rentals' AND slug='alpine-ridge'", store.SeedTenantB); n != 1 {
				t.Errorf("tenant B identity rows = %d, want 1", n)
			}
			return nil
		})
		p1, err := store.GetProperty(e.ctx, e.pool, store.SeedTenantA, store.SeedPropertyID)
		if err != nil {
			t.Fatal(err)
		}
		if p1.ExternalID == nil || *p1.ExternalID != "prop-1" || p1.Name != "Sunny Loft" ||
			p1.Address != "120 Harbor Walk, Apt 4B" || p1.CheckInTime != "15:00" || p1.CheckOutTime != "11:00" ||
			p1.PreCheckinWindowHours != 24 || p1.AutopilotEnabled || p1.HostTone != "" ||
			p1.WifiName != "Harborlight-4B" || p1.WifiPassword != "surf-wave-94" || p1.DoorCode != "4829#" ||
			p1.AccessInstructions != "Enter 4829# on the Schlage keypad to the right of door 4B." {
			t.Errorf("property 1 = %+v", p1)
		}
		p2, err := store.GetProperty(e.ctx, e.pool, store.SeedTenantA, store.SeedProperty2ID)
		if err != nil {
			t.Fatal(err)
		}
		if !p2.AutopilotEnabled || p2.DoorCode != "7710#" || p2.WifiName != "Marina-PH" || p2.WifiPassword != "anchor-2026" {
			t.Errorf("property 2 = %+v", p2)
		}
	})
}

func TestSeedRefusesInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	for _, opts := range []store.SeedOptions{
		{},
		{OwnerEmail: "owner@example.com", OwnerPassword: "not-a-demo-password"},
	} {
		if err := store.Seed(context.Background(), nil, opts); err == nil {
			t.Fatalf("Seed in production with %+v succeeded, want error", opts)
		}
	}
}

func TestStoreQueryHelpers(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		opts := store.SeedOptions{OwnerEmail: "owner@demo.oryn.local", OwnerPassword: "demo-password"}
		if err := store.Seed(e.ctx, e.owner, opts); err != nil {
			t.Fatal(err)
		}
		props, err := store.ListProperties(e.ctx, e.pool, store.SeedTenantA)
		if err != nil {
			t.Fatal(err)
		}
		if len(props) != 2 || props[0].Name != "Marina Penthouse" || props[1].Name != "Sunny Loft" {
			t.Fatalf("ListProperties A = %+v", props)
		}
		propsB, err := store.ListProperties(e.ctx, e.pool, store.SeedTenantB)
		if err != nil {
			t.Fatal(err)
		}
		if len(propsB) != 1 || propsB[0].ID != store.SeedTenantBPropertyID {
			t.Fatalf("ListProperties B = %+v", propsB)
		}
		if _, err := store.GetProperty(e.ctx, e.pool, store.SeedTenantA, store.SeedTenantBPropertyID); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetProperty A with B property: err = %v, want ErrNoRows", err)
		}
		if _, err := store.GetProperty(e.ctx, e.pool, store.SeedTenantB, store.SeedPropertyID); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetProperty B with A property: err = %v, want ErrNoRows", err)
		}
		integrations, err := store.ListIntegrations(e.ctx, e.pool, store.SeedTenantA)
		if err != nil {
			t.Fatal(err)
		}
		if len(integrations) != 1 || integrations[0].Provider != "mock" || integrations[0].ExternalAccountID != "mock-account" || integrations[0].Status != "active" {
			t.Fatalf("ListIntegrations A = %+v", integrations)
		}
		integrationsB, err := store.ListIntegrations(e.ctx, e.pool, store.SeedTenantB)
		if err != nil {
			t.Fatal(err)
		}
		if len(integrationsB) != 1 || integrationsB[0].ExternalAccountID != "alpine-mock-account" {
			t.Fatalf("ListIntegrations B = %+v", integrationsB)
		}
		tenant, err := store.GetTenantSettings(e.ctx, e.pool, store.SeedTenantA)
		if err != nil {
			t.Fatal(err)
		}
		var settings map[string]any
		if err := json.Unmarshal(tenant.Settings, &settings); err != nil {
			t.Fatal(err)
		}
		if tenant.Slug != "harborlight-stays" || settings["host_tone"] != "warm_professional" {
			t.Fatalf("GetTenantSettings A = %+v settings=%v", tenant, settings)
		}
		if err := store.UpdateTenantHostTone(e.ctx, e.pool, store.SeedTenantA, "concise_professional"); err != nil {
			t.Fatal(err)
		}
		tenant, err = store.GetTenantSettings(e.ctx, e.pool, store.SeedTenantA)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(tenant.Settings, &settings); err != nil {
			t.Fatal(err)
		}
		if settings["host_tone"] != "concise_professional" {
			t.Errorf("updated host_tone = %v, want concise_professional", settings["host_tone"])
		}
		tenantB, err := store.GetTenantSettings(e.ctx, e.pool, store.SeedTenantB)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(tenantB.Settings, &settings); err != nil {
			t.Fatal(err)
		}
		if settings["host_tone"] != "warm_professional" {
			t.Errorf("tenant B host_tone changed to %v, want warm_professional", settings["host_tone"])
		}
		if err := store.UpdateTenantHostTone(e.ctx, e.pool, store.SeedTenantA, "  "); err == nil {
			t.Error("UpdateTenantHostTone with empty tone succeeded")
		}
		if _, err := store.GetTenantSettings(e.ctx, e.pool, uuid.New()); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetTenantSettings unknown tenant: err = %v, want ErrNoRows", err)
		}
		if err := store.UpdateTenantHostTone(e.ctx, e.pool, uuid.New(), "concise_professional"); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("UpdateTenantHostTone unknown tenant: err = %v, want ErrNoRows", err)
		}
		if err := store.UpdatePropertyAccess(e.ctx, e.pool, store.SeedTenantA, store.SeedPropertyID,
			"16:00", "10:00", 12, "NewWifi", "new-pass-1", "9999#", "New instructions."); err != nil {
			t.Fatal(err)
		}
		updated, err := store.GetProperty(e.ctx, e.pool, store.SeedTenantA, store.SeedPropertyID)
		if err != nil {
			t.Fatal(err)
		}
		if updated.CheckInTime != "16:00" || updated.CheckOutTime != "10:00" || updated.PreCheckinWindowHours != 12 ||
			updated.WifiName != "NewWifi" || updated.WifiPassword != "new-pass-1" || updated.DoorCode != "9999#" ||
			updated.AccessInstructions != "New instructions." {
			t.Errorf("updated property = %+v", updated)
		}
		if err := store.UpdatePropertyAccess(e.ctx, e.pool, store.SeedTenantA, store.SeedTenantBPropertyID,
			"16:00", "10:00", 12, "NewWifi", "new-pass-1", "9999#", "New instructions."); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("cross-tenant UpdatePropertyAccess: err = %v, want ErrNoRows", err)
		}
		propB, err := store.GetProperty(e.ctx, e.pool, store.SeedTenantB, store.SeedTenantBPropertyID)
		if err != nil {
			t.Fatal(err)
		}
		if propB.DoorCode != "2846#" || propB.WifiName != "AlpineRidge" {
			t.Errorf("tenant B property changed: %+v", propB)
		}
		if err := store.UpdatePropertyAccess(e.ctx, e.pool, store.SeedTenantA, store.SeedPropertyID,
			"16:00", "10:00", -1, "NewWifi", "new-pass-1", "9999#", "New instructions."); err == nil {
			t.Error("UpdatePropertyAccess with negative window succeeded")
		}
	})
}

func TestWithTenantRejectsNilTenant(t *testing.T) {
	eachOwner(t, func(t *testing.T, e env) {
		scopedErr := store.WithTenantTx(e.ctx, e.pool, uuid.Nil, func(pgx.Tx) error { return nil })
		if scopedErr == nil {
			t.Error("WithTenantTx with nil tenant succeeded")
		}
	})
}
