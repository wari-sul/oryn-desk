// Package storetest provides throwaway, fully migrated databases for tests.
// An unreachable database is a FAILURE, never a skip.
package storetest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
)

// DefaultURL mirrors .env.example / docker-compose.local.yml.
const DefaultURL = "postgres://oryn_desk:oryn_desk@localhost:15439/oryn_desk?sslmode=disable"

// Owner selects who owns (and migrates) a test database.
type Owner string

const (
	SuperuserOwner    Owner = "superuser-owner"
	NonSuperuserOwner Owner = "nonsuperuser-owner"
)

func Owners() []Owner { return []Owner{SuperuserOwner, NonSuperuserOwner} }

const (
	testOwnerRole     = "oryn_desk_test_owner"
	testOwnerPassword = "oryn_desk_test_owner"
)

// DB is a migrated throwaway database.
type DB struct {
	Owner     Owner
	OwnerUser string
	OwnerURL  string
	AdminURL  string
}

func AdminURL() string {
	if u := os.Getenv("DATABASE_URL"); u != "" {
		return u
	}
	return DefaultURL
}

func NewDB(t testing.TB, owner Owner) DB {
	t.Helper()
	return newDB(t, owner, -1)
}

func NewDBAt(t testing.TB, owner Owner, version int64) DB {
	t.Helper()
	return newDB(t, owner, version)
}

func newDB(t testing.TB, owner Owner, version int64) DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, AdminURL())
	if err != nil {
		t.Fatalf("storetest: cannot reach Postgres at DATABASE_URL (run `make up`): %v", err)
	}
	defer admin.Close(ctx)

	base, err := url.Parse(AdminURL())
	if err != nil {
		t.Fatalf("storetest: parse DATABASE_URL: %v", err)
	}
	ownerUser := base.User.Username()
	createSQL := ""
	switch owner {
	case SuperuserOwner:
	case NonSuperuserOwner:
		provisionTestOwner(t, ctx, admin)
		ownerUser = testOwnerRole
		createSQL = " OWNER " + testOwnerRole
	default:
		t.Fatalf("storetest: unknown owner model %q", owner)
	}

	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "oryn_t_" + hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+createSQL); err != nil {
		t.Fatalf("storetest: create database (DATABASE_URL user needs CREATEDB): %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c, err := pgx.Connect(ctx, AdminURL())
		if err != nil {
			t.Errorf("storetest: drop %s: %v", name, err)
			return
		}
		defer c.Close(ctx)
		if _, err := c.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("storetest: drop %s: %v", name, err)
		}
	})

	adminDB := *base
	adminDB.Path = "/" + name
	ownerDB := adminDB
	if owner == NonSuperuserOwner {
		ownerDB.User = url.UserPassword(testOwnerRole, testOwnerPassword)
	}
	db := DB{Owner: owner, OwnerUser: ownerUser, OwnerURL: ownerDB.String(), AdminURL: adminDB.String()}
	if version < 0 {
		_, err = store.Migrate(ctx, db.OwnerURL)
	} else {
		err = MigrateTo(ctx, db.OwnerURL, version)
	}
	if err != nil {
		t.Fatalf("storetest: migrate as %s: %v", ownerUser, err)
	}
	return db
}

func provisionTestOwner(t testing.TB, ctx context.Context, admin *pgx.Conn) {
	t.Helper()
	_, err := admin.Exec(ctx, `
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '`+testOwnerRole+`') THEN
        BEGIN
            CREATE ROLE `+testOwnerRole+` LOGIN PASSWORD '`+testOwnerPassword+`'
                NOSUPERUSER NOBYPASSRLS NOCREATEROLE CREATEDB;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '`+store.AppRole+`') THEN
        BEGIN
            CREATE ROLE `+store.AppRole+` NOLOGIN NOSUPERUSER NOBYPASSRLS;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF NOT pg_has_role('`+testOwnerRole+`', '`+store.AppRole+`', 'SET') THEN
        BEGIN
            GRANT `+store.AppRole+` TO `+testOwnerRole+`;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '`+store.SystemRole+`') THEN
        BEGIN
            CREATE ROLE `+store.SystemRole+` NOLOGIN NOSUPERUSER BYPASSRLS;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
    IF NOT pg_has_role('`+testOwnerRole+`', '`+store.SystemRole+`', 'SET') THEN
        BEGIN
            GRANT `+store.SystemRole+` TO `+testOwnerRole+`;
        EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
        END;
    END IF;
END
$$`)
	if err != nil {
		t.Fatalf("storetest: provision non-superuser owner (DATABASE_URL user needs CREATEROLE): %v", err)
	}
}

// MigrateTo moves the schema of databaseURL up or down to version, as owner.
func MigrateTo(ctx context.Context, databaseURL string, version int64) error {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	p, err := store.MigrationProvider(db)
	if err != nil {
		return err
	}
	current, err := p.GetDBVersion(ctx)
	if err != nil {
		return err
	}
	switch {
	case version == current:
		return nil
	case version > current:
		_, err = p.UpTo(ctx, version)
	default:
		_, err = p.DownTo(ctx, version)
	}
	return err
}
