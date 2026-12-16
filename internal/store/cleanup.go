package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DoneJobRetention is how long finished jobs are kept before the worker
// cleanup sweep deletes them. Dead jobs are never swept (see migration
// 0003): their dedupe keys guard re-enqueues.
const DoneJobRetention = 30 * 24 * time.Hour

// CleanupExpired deletes expired sessions and done jobs older than
// DoneJobRetention via the desk_cleanup_expired definer function. It runs
// cross-tenant by design, so it must not be tenant-scoped.
func CleanupExpired(ctx context.Context, pool *pgxpool.Pool) (sessionsDeleted, jobsDeleted int64, err error) {
	retention := pgtype.Interval{Microseconds: DoneJobRetention.Microseconds(), Valid: true}
	err = pool.QueryRow(ctx, `SELECT sessions_deleted, jobs_deleted FROM desk_cleanup_expired($1)`, retention).
		Scan(&sessionsDeleted, &jobsDeleted)
	if err != nil {
		return 0, 0, fmt.Errorf("store: cleanup expired: %w", err)
	}
	return sessionsDeleted, jobsDeleted, nil
}
