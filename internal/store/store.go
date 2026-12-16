package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/wari-sul/oryn-desk/migrations"
)

// AppRole runs every app query (NOLOGIN, NOBYPASSRLS). SystemRole owns the
// SECURITY DEFINER functions (NOLOGIN, BYPASSRLS).
const (
	AppRole    = "oryn_desk_app"
	SystemRole = "oryn_desk_system"
)

// NewPool opens a pool fenced to AppRole on every connection.
func NewPool(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	// Leave headroom for job handlers that hold a job tx and open nested txns.
	// The worker runs 4 concurrent draft consumers plus send and sync
	// consumers; each in-flight job holds its job tx plus one nested tx for
	// AI/sync work, and claims/heartbeats need connections too. 24 covers
	// 6 consumers * 2 conns with claim and bookkeeping headroom.
	const minPoolMaxConns = 24
	if cfg.MaxConns < minPoolMaxConns {
		cfg.MaxConns = minPoolMaxConns
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+AppRole)
		return err
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}

// WithTenant scopes tx to tenantID (transaction-local) and re-asserts AppRole.
func WithTenant(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	return withTenant(ctx, tx, tenantID, 0)
}

// WithTenantLockTimeout is WithTenant plus a transaction-local lock_timeout.
func WithTenantLockTimeout(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, lockTimeout time.Duration) error {
	if lockTimeout <= 0 {
		return errors.New("store: WithTenantLockTimeout: lock timeout must be positive")
	}
	return withTenant(ctx, tx, tenantID, lockTimeout)
}

// WithTenantTx runs fn in a tenant-scoped transaction from pool.
func WithTenantTx(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := WithTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		return fn(tx)
	})
}

func withTenant(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, lockTimeout time.Duration) error {
	if tenantID == uuid.Nil {
		return errors.New("store: WithTenant: nil tenant id")
	}
	if lockTimeout <= 0 {
		_, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true), set_config('role', $2, true)",
			tenantID.String(), AppRole)
		return err
	}
	ms := (lockTimeout + time.Millisecond - 1) / time.Millisecond
	_, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true), set_config('role', $2, true), set_config('lock_timeout', $3, true)",
		tenantID.String(), AppRole, fmt.Sprintf("%dms", ms))
	return err
}

// ScopeTenant sets only the tenant, keeping the session role (owner seed/migrate ops).
func ScopeTenant(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	if tenantID == uuid.Nil {
		return errors.New("store: nil tenant id")
	}
	_, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String())
	return err
}

// Migrate applies all pending migrations as the DSN user (owner). Idempotent.
func Migrate(ctx context.Context, databaseURL string) ([]*goose.MigrationResult, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	p, err := MigrationProvider(db)
	if err != nil {
		return nil, err
	}
	return p.Up(ctx)
}

func MigrationProvider(db *sql.DB) (*goose.Provider, error) {
	p, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		return nil, fmt.Errorf("goose provider: %w", err)
	}
	return p, nil
}
