package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/store"
)

// Job is a claimed job handed to a Handler.
type Job struct {
	ID       int64
	TenantID uuid.UUID
	Kind     string
	Payload  json.RawMessage
	Attempts int32
	// MaxAttempts is the claiming consumer's attempt limit (0 when the job
	// was constructed outside a consumer).
	MaxAttempts int32
	token       uuid.UUID
}

// Token returns the claim fencing token.
func (j Job) Token() uuid.UUID { return j.token }

// Handler runs inside a savepoint of a tenant-scoped transaction holding the
// job row lock. Writes commit with completion or roll back on error.
type Handler func(ctx context.Context, tx pgx.Tx, job Job) error

// Snooze requeues after d (clamped [1ms,1h]) with the attempt refunded.
func Snooze(d time.Duration) error { return &snoozeError{d: min(max(d, time.Millisecond), time.Hour)} }

type snoozeError struct{ d time.Duration }

func (e *snoozeError) Error() string { return fmt.Sprintf("queue: snoozed for %s", e.d) }

func asSnooze(err error) (*snoozeError, bool) {
	var s *snoozeError
	if errors.As(err, &s) {
		return s, true
	}
	return nil, false
}

// Permanent dead-letters on this attempt instead of retrying.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

func IsPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return "queue: permanent failure: " + e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// ErrLeaseLost means the claim was superseded before the handler ran.
var ErrLeaseLost = errors.New("queue: lease lost")

// Enqueue inserts a job in tx (must be WithTenant for tenantID). Empty dedupeKey
// never dedupes. inserted=false when the tenant already used dedupeKey.
func Enqueue(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, kind string, payload json.RawMessage, dedupeKey string, runAt time.Time) (int64, bool, error) {
	if kind == "" {
		return 0, false, errors.New("queue: empty kind")
	}
	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO jobs (tenant_id, kind, payload, dedupe_key, run_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5)
		ON CONFLICT (tenant_id, dedupe_key) DO NOTHING
		RETURNING id`, tenantID, kind, payload, dedupeKey, runAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("queue: enqueue %s: %w", kind, err)
	}
	return id, true, nil
}

// RequeueDead resets a dead-lettered job for dedupeKey back to queued with a
// fresh attempt budget. Returns false when no dead job matches.
func RequeueDead(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, dedupeKey string) (bool, error) {
	if dedupeKey == "" {
		return false, nil
	}
	ct, err := tx.Exec(ctx, `
		UPDATE jobs SET status = 'queued', run_at = now(), attempts = 0, last_error = '',
		  locked_by = NULL, locked_at = NULL, lease_until = NULL, claim_token = NULL
		WHERE tenant_id = $1 AND dedupe_key = $2 AND status = 'dead'`, tenantID, dedupeKey)
	if err != nil {
		return false, fmt.Errorf("queue: requeue dead job: %w", err)
	}
	return ct.RowsAffected() > 0, nil
}

type Config struct {
	Worker      string
	BatchSize   int
	Lease       time.Duration
	Poll        time.Duration
	Timeout     time.Duration
	MaxAttempts int32
	Backoff     func(attempt int32) time.Duration
	Logger      *slog.Logger
}

const (
	MinLease     = 300 * time.Millisecond
	MaxBatchSize = 1000
	MaxTimeout   = 24 * time.Hour
	// DefaultMaxAttempts is the attempt limit when Config.MaxAttempts is unset.
	DefaultMaxAttempts int32 = 5
)

const (
	claimTimeout        = 3 * time.Second
	lockTimeout         = 5 * time.Second
	bookkeepingTimeout  = 30 * time.Second
	maxClaimBackoff     = 30 * time.Second
	heartbeatSafetyCoef = 3
)

// DraftRetryBackoff spaces draft-generation retries over minutes so a
// short AI provider outage does not dead-letter the draft before the
// provider recovers (1m-ish total was ~15s with the fast default).
func DraftRetryBackoff(attempt int32) time.Duration {
	switch {
	case attempt <= 1:
		return 30 * time.Second
	case attempt == 2:
		return time.Minute
	case attempt == 3:
		return 2 * time.Minute
	case attempt == 4:
		return 4 * time.Minute
	default:
		return 5 * time.Minute
	}
}

func (c Config) withDefaults() Config {
	if c.BatchSize <= 0 {
		c.BatchSize = 1
	}
	if c.Lease <= 0 {
		c.Lease = 30 * time.Second
	}
	if c.Poll <= 0 {
		c.Poll = 200 * time.Millisecond
	}
	if c.Timeout <= 0 {
		c.Timeout = 5 * time.Minute
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = DefaultMaxAttempts
	}
	if c.Backoff == nil {
		c.Backoff = func(attempt int32) time.Duration {
			d := time.Second << max(0, min(attempt-1, 9))
			return min(d, 5*time.Minute)
		}
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	return c
}

// Consumer claims and processes jobs. Handlers run synchronously; ctx
// cancellation reaches the handler context.
type Consumer struct {
	pool     *pgxpool.Pool
	cfg      Config
	inflight strayCount
}

type strayCount struct {
	mu      sync.Mutex
	n       int
	waiters []chan struct{}
}

func (s *strayCount) add() { s.mu.Lock(); s.n++; s.mu.Unlock() }
func (s *strayCount) done() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n--
	if s.n == 0 {
		for _, w := range s.waiters {
			close(w)
		}
		s.waiters = nil
	}
}
func (s *strayCount) wait(ctx context.Context) error {
	s.mu.Lock()
	if s.n == 0 {
		s.mu.Unlock()
		return nil
	}
	w := make(chan struct{})
	s.waiters = append(s.waiters, w)
	s.mu.Unlock()
	select {
	case <-w:
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.n == 0 {
			return nil
		}
		for i, x := range s.waiters {
			if x == w {
				s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
				break
			}
		}
		return ctx.Err()
	}
}

// Wait blocks until in-flight handlers have committed or rolled back their outcome.
func (c *Consumer) Wait(ctx context.Context) error { return c.inflight.wait(ctx) }

// Abandoned is always 0 in this compact consumer (handlers are not abandoned).
func (c *Consumer) Abandoned() int64 { return 0 }

func NewConsumer(pool *pgxpool.Pool, cfg Config) (*Consumer, error) {
	if cfg.Worker == "" {
		return nil, errors.New("queue: Config.Worker is required")
	}
	cfg = cfg.withDefaults()
	if cfg.Lease < MinLease {
		return nil, fmt.Errorf("queue: Config.Lease %s is below MinLease %s", cfg.Lease, MinLease)
	}
	if cfg.BatchSize > MaxBatchSize {
		return nil, fmt.Errorf("queue: Config.BatchSize %d exceeds MaxBatchSize %d", cfg.BatchSize, MaxBatchSize)
	}
	if cfg.Timeout+cfg.Lease > MaxTimeout {
		return nil, fmt.Errorf("queue: Config.Timeout+Lease %s exceeds MaxTimeout %s", cfg.Timeout+cfg.Lease, MaxTimeout)
	}
	if pool.Config().MaxConns < 2 {
		return nil, fmt.Errorf("queue: pool MaxConns %d leaves no connection for heartbeats (need >= 2)", pool.Config().MaxConns)
	}
	return &Consumer{pool: pool, cfg: cfg}, nil
}

// Consume processes jobs of kind until ctx is cancelled.
func (c *Consumer) Consume(ctx context.Context, kind string, h Handler) error {
	failures := 0
	for {
		n, err := c.RunOnce(ctx, kind, h)
		if ctx.Err() != nil {
			return nil
		}
		var wait time.Duration
		switch {
		case err != nil:
			failures++
			wait = min(c.cfg.Poll<<min(failures, 8), max(maxClaimBackoff, c.cfg.Poll))
			c.cfg.Logger.Error("queue: claim failed", "kind", kind, "worker", c.cfg.Worker, "err", err, "retry_in", wait)
		case n == 0:
			failures = 0
			wait = c.cfg.Poll
		default:
			failures = 0
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wait):
			}
		}
	}
}

// RunOnce claims one batch and processes it in order.
func (c *Consumer) RunOnce(ctx context.Context, kind string, h Handler) (int, error) {
	if ctx.Err() != nil {
		return 0, nil
	}
	jobs, err := c.claim(ctx, kind)
	if err != nil || len(jobs) == 0 {
		return 0, err
	}
	hb := c.startHeartbeat(jobs)
	defer hb.stop()
	for i, j := range jobs {
		if ctx.Err() != nil {
			hb.take(jobs[i:])
			c.release(jobs[i:])
			break
		}
		hb.take([]Job{j})
		c.process(ctx, j, h)
	}
	return len(jobs), nil
}

func (c *Consumer) claim(ctx context.Context, kind string) ([]Job, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	rows, err := c.pool.Query(ctx, `SELECT job_id, job_tenant_id, job_attempts, job_claim_token FROM desk_claim_jobs($1, $2, $3, $4)`,
		kind, c.cfg.Worker, c.cfg.BatchSize, interval(c.cfg.Lease))
	if err != nil {
		return nil, fmt.Errorf("queue: claim: %w", err)
	}
	jobs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Job, error) {
		j := Job{Kind: kind, MaxAttempts: c.cfg.MaxAttempts}
		return j, r.Scan(&j.ID, &j.TenantID, &j.Attempts, &j.token)
	})
	if err != nil {
		return nil, fmt.Errorf("queue: claim: %w", err)
	}
	return jobs, nil
}

func (c *Consumer) process(ctx context.Context, j Job, h Handler) {
	log := c.cfg.Logger.With("job_id", j.ID, "tenant_id", j.TenantID, "kind", j.Kind, "attempt", j.Attempts, "worker", c.cfg.Worker)
	if j.Attempts > c.cfg.MaxAttempts {
		c.settle(j, log, errors.New("attempts exhausted by crashed consumers"))
		return
	}
	// Extend lease to cover the run: claim lease + handler timeout + bookkeeping.
	if err := c.extendLease(j, c.cfg.Timeout+c.cfg.Lease+bookkeepingTimeout); err != nil {
		log.Warn("queue: could not extend lease", "err", err)
	}
	herr, err := c.run(ctx, j, h)
	if err == nil {
		return
	}
	if errors.Is(err, ErrLeaseLost) {
		log.Warn("queue: claim superseded; nothing was committed under it")
		return
	}
	log.Warn("queue: recording outcome in a fresh transaction", "err", err)
	cause := err
	if herr != nil {
		cause = herr
	}
	c.settle(j, log, cause)
}

// run executes the handler in a row-locked savepoint and writes the outcome in
// the same transaction. Returns (handlerErr, writeErr).
func (c *Consumer) run(ctx context.Context, j Job, h Handler) (error, error) {
	conn, err := c.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire: %w", err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	rollback := func() {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rctx)
	}
	if err := store.WithTenantLockTimeout(ctx, tx, j.TenantID, lockTimeout); err != nil {
		rollback()
		return nil, err
	}
	var payload json.RawMessage
	err = tx.QueryRow(ctx, `SELECT payload FROM jobs WHERE tenant_id=$1 AND id=$2 AND claim_token=$3 AND status='running' FOR UPDATE`,
		j.TenantID, j.ID, j.token).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		rollback()
		return nil, ErrLeaseLost
	}
	if err != nil {
		rollback()
		return nil, err
	}
	j.Payload = payload
	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout TO DEFAULT"); err != nil {
		rollback()
		return nil, err
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		rollback()
		return nil, err
	}
	var herr error
	accounting := false
	if ctx.Err() != nil {
		herr = fmt.Errorf("shutdown before the handler ran: %w", ctx.Err())
	} else {
		hctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
		c.inflight.add()
		accounting = true
		herr = callHandler(hctx, sp, j, h)
		cancel()
	}
	if err := c.finish(ctx, tx, sp, j, herr); err != nil {
		rollback()
		if accounting {
			c.inflight.done()
		}
		return herr, err
	}
	if accounting {
		c.inflight.done()
	}
	return herr, nil
}

func callHandler(ctx context.Context, tx pgx.Tx, j Job, h Handler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("queue: handler panic: %v", r)
		}
	}()
	return h(ctx, tx, j)
}

// finish writes the outcome. On handler error the savepoint is rolled back first.
func (c *Consumer) finish(consumerCtx context.Context, tx, sp pgx.Tx, j Job, herr error) error {
	ctx := context.WithoutCancel(consumerCtx)
	if herr == nil {
		if err := sp.Commit(ctx); err != nil {
			return err
		}
		n, err := completeIn(ctx, tx, j)
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrLeaseLost
		}
		return tx.Commit(ctx)
	}
	if err := sp.Rollback(ctx); err != nil {
		return err
	}
	if consumerCtx.Err() != nil {
		if err := releaseIn(ctx, tx, j); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if s, ok := asSnooze(herr); ok {
		if err := snoozeIn(ctx, tx, j, s.d); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	status, err := c.recordFailure(ctx, tx, j, herr)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	logFailure(c.cfg.Logger.With("job_id", j.ID, "tenant_id", j.TenantID, "kind", j.Kind), status, herr)
	return nil
}

func completeIn(ctx context.Context, tx pgx.Tx, j Job) (int64, error) {
	ct, err := tx.Exec(ctx, `UPDATE jobs SET status='done', locked_by=NULL, locked_at=NULL, lease_until=NULL, claim_token=NULL
		WHERE tenant_id=$1 AND id=$2 AND claim_token=$3 AND status='running'`, j.TenantID, j.ID, j.token)
	if err != nil {
		return 0, err
	}
	return ct.RowsAffected(), nil
}

func releaseIn(ctx context.Context, tx pgx.Tx, j Job) error {
	_, err := tx.Exec(ctx, `UPDATE jobs SET status='queued', attempts=GREATEST(attempts-1,0), run_at=now(),
		locked_by=NULL, locked_at=NULL, lease_until=NULL, claim_token=NULL
		WHERE tenant_id=$1 AND id=$2 AND claim_token=$3 AND status='running'`, j.TenantID, j.ID, j.token)
	return err
}

func snoozeIn(ctx context.Context, tx pgx.Tx, j Job, d time.Duration) error {
	ct, err := tx.Exec(ctx, `UPDATE jobs SET status='queued', attempts=GREATEST(attempts-1,0),
		run_at=now() + $4::interval, locked_by=NULL, locked_at=NULL, lease_until=NULL, claim_token=NULL
		WHERE tenant_id=$1 AND id=$2 AND claim_token=$3 AND status='running'`, j.TenantID, j.ID, j.token, interval(d))
	if err == nil && ct.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return err
}

func (c *Consumer) recordFailure(ctx context.Context, tx pgx.Tx, j Job, cause error) (string, error) {
	maxAttempts := c.cfg.MaxAttempts
	if IsPermanent(cause) {
		maxAttempts = 1
	}
	var status string
	backoff := interval(c.cfg.Backoff(j.Attempts))
	err := tx.QueryRow(ctx, `
		UPDATE jobs SET
		  status = CASE WHEN attempts >= $4 THEN 'dead' ELSE 'queued' END,
		  run_at = CASE WHEN attempts >= $4 THEN run_at ELSE now() + $5::interval END,
		  locked_by=NULL, locked_at=NULL, lease_until=NULL, claim_token=NULL, last_error=$6
		WHERE tenant_id=$1 AND id=$2 AND claim_token=$3 AND status='running'
		RETURNING status`, j.TenantID, j.ID, j.token, maxAttempts, backoff, truncateErr(cause)).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrLeaseLost
	}
	if err != nil {
		return "", err
	}
	return status, nil
}

func truncateErr(err error) string {
	s := err.Error()
	if len(s) > 2000 {
		return s[:2000]
	}
	return s
}

func logFailure(log *slog.Logger, status string, cause error) {
	if status == "dead" {
		log.Error("queue: job dead-lettered", "err", cause)
	} else {
		log.Warn("queue: job failed; retrying", "err", cause)
	}
}

// settle records an outcome in a fresh token-fenced transaction.
func (c *Consumer) settle(j Job, log *slog.Logger, cause error) {
	ctx, cancel := context.WithTimeout(context.Background(), bookkeepingTimeout)
	defer cancel()
	err := c.tenantTx(ctx, j.TenantID, func(tx pgx.Tx) error {
		// A superseded claim simply matches nothing; that is fine.
		if s, ok := asSnooze(cause); ok {
			_ = snoozeIn(ctx, tx, j, s.d)
			return nil
		}
		status, err := c.recordFailure(ctx, tx, j, cause)
		if err != nil {
			return err
		}
		logFailure(log, status, cause)
		return nil
	})
	if err != nil && !errors.Is(err, ErrLeaseLost) {
		log.Warn("queue: could not record outcome; claim will expire", "err", err, "cause", cause)
	}
}

func (c *Consumer) tenantTx(ctx context.Context, tenant uuid.UUID, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, c.pool, func(tx pgx.Tx) error {
		if err := store.WithTenantLockTimeout(ctx, tx, tenant, lockTimeout); err != nil {
			return err
		}
		return fn(tx)
	})
}

func (c *Consumer) extendLease(j Job, d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), bookkeepingTimeout)
	defer cancel()
	return c.tenantTx(ctx, j.TenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE jobs SET lease_until=now() + $4::interval
			WHERE tenant_id=$1 AND id=$2 AND claim_token=$3 AND status='running'`,
			j.TenantID, j.ID, j.token, interval(d))
		return err
	})
}

func (c *Consumer) release(jobs []Job) {
	ctx, cancel := context.WithTimeout(context.Background(), bookkeepingTimeout)
	defer cancel()
	for _, j := range jobs {
		_ = c.tenantTx(ctx, j.TenantID, func(tx pgx.Tx) error { return releaseIn(ctx, tx, j) })
	}
}

type beat struct {
	mu      sync.Mutex
	pending map[int64]Job
	cancel  context.CancelFunc
	stopped chan struct{}
}

func (b *beat) take(jobs []Job) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, j := range jobs {
		delete(b.pending, j.ID)
	}
}
func (b *beat) snapshot() []Job {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]Job, 0, len(b.pending))
	for _, j := range b.pending {
		out = append(out, j)
	}
	return out
}
func (b *beat) stop() { b.cancel(); <-b.stopped }

func (c *Consumer) startHeartbeat(jobs []Job) *beat {
	ctx, cancel := context.WithCancel(context.Background())
	b := &beat{pending: map[int64]Job{}, cancel: cancel, stopped: make(chan struct{})}
	if len(jobs) < 2 {
		close(b.stopped)
		return b
	}
	for _, j := range jobs {
		b.pending[j.ID] = j
	}
	go func() {
		defer close(b.stopped)
		t := time.NewTicker(c.cfg.Lease / heartbeatSafetyCoef)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				for _, j := range b.snapshot() {
					_ = c.extendLease(j, c.cfg.Lease)
				}
			}
		}
	}()
	return b
}

func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Valid: true}
}
