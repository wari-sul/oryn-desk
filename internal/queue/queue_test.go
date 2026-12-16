package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
)

var (
	tenantA = uuid.MustParse("a1111111-1111-4111-8111-111111111111")
	tenantB = uuid.MustParse("b2222222-2222-4222-8222-222222222222")
)

type env struct {
	ctx   context.Context
	dsn   string
	pool  *pgxpool.Pool
	owner *pgxpool.Pool
}

func setup(t *testing.T, e *env, owner storetest.Owner) {
	t.Helper()
	e.ctx = context.Background()
	d := storetest.NewDB(t, owner)
	e.dsn = d.OwnerURL
	pool, err := store.NewPool(e.ctx, d.OwnerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e.pool = pool
	ownerPool, err := pgxpool.New(e.ctx, d.OwnerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ownerPool.Close)
	e.owner = ownerPool
	for _, tenant := range []uuid.UUID{tenantA, tenantB} {
		err := pgx.BeginFunc(e.ctx, ownerPool, func(tx pgx.Tx) error {
			if err := store.ScopeTenant(e.ctx, tx, tenant); err != nil {
				return err
			}
			_, err := tx.Exec(e.ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
				tenant, "T "+tenant.String()[:4], "t-"+tenant.String()[:4])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func eachEnv(t *testing.T, fn func(t *testing.T, e env)) {
	t.Helper()
	for _, o := range storetest.Owners() {
		t.Run(string(o), func(t *testing.T) {
			var e env
			setup(t, &e, o)
			fn(t, e)
		})
	}
}

func enqueue(t *testing.T, e env, tenant uuid.UUID, kind, dedupe string) (int64, bool) {
	t.Helper()
	var id int64
	var inserted bool
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		var err error
		id, inserted, err = queue.Enqueue(e.ctx, tx, tenant, kind, json.RawMessage(`{"x":1}`), dedupe, time.Time{})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id, inserted
}

func jobState(t *testing.T, e env, tenant uuid.UUID, id int64) (string, int32) {
	t.Helper()
	var status string
	var attempts int32
	err := store.WithTenantTx(e.ctx, e.pool, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT status, attempts FROM jobs WHERE id=$1`, id).Scan(&status, &attempts)
	})
	if err != nil {
		t.Fatalf("job state: %v", err)
	}
	return status, attempts
}

func newConsumer(t *testing.T, e env, mutate func(*queue.Config)) *queue.Consumer {
	t.Helper()
	cfg := queue.Config{Worker: "test-worker", Lease: 300 * time.Millisecond, Poll: 5 * time.Millisecond, Timeout: 5 * time.Second, MaxAttempts: 5,
		Backoff: func(int32) time.Duration { return time.Millisecond }}
	if mutate != nil {
		mutate(&cfg)
	}
	c, err := queue.NewConsumer(e.pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func runUntil(t *testing.T, e env, c *queue.Consumer, kind string, h queue.Handler, tenant uuid.UUID, id int64, want string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if _, err := c.RunOnce(e.ctx, kind, h); err != nil {
			t.Fatal(err)
		}
		if status, _ := jobState(t, e, tenant, id); status == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	status, _ := jobState(t, e, tenant, id)
	t.Fatalf("job %d status = %q, want %q", id, status, want)
}

func TestDedupePerTenant(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		_, ins1 := enqueue(t, e, tenantA, "sync.integration", "k1")
		_, ins2 := enqueue(t, e, tenantA, "sync.integration", "k1")
		_, ins3 := enqueue(t, e, tenantB, "sync.integration", "k1")
		if !ins1 || ins2 || !ins3 {
			t.Fatalf("inserted = %v %v %v, want true false true", ins1, ins2, ins3)
		}
		// Empty dedupe never dedupes.
		_, a := enqueue(t, e, tenantA, "sync.integration", "")
		_, b := enqueue(t, e, tenantA, "sync.integration", "")
		if !a || !b {
			t.Fatal("empty dedupe should always insert")
		}
	})
}

func TestHandlerCommitsAndCompletes(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		id, _ := enqueue(t, e, tenantA, "sync.integration", "done-1")
		c := newConsumer(t, e, nil)
		ran := 0
		runUntil(t, e, c, "sync.integration", func(ctx context.Context, tx pgx.Tx, job queue.Job) error {
			ran++
			if job.ID != id || !json.Valid(job.Payload) || !strings.Contains(string(job.Payload), `"x"`) {
				return fmt.Errorf("unexpected job %+v payload %s", job, job.Payload)
			}
			_, err := tx.Exec(ctx, `INSERT INTO audit_log (tenant_id, action) VALUES ($1, 'queue-test')`, job.TenantID)
			return err
		}, tenantA, id, "done")
		if ran != 1 {
			t.Fatalf("handler ran %d times, want 1", ran)
		}
		if _, attempts := jobState(t, e, tenantA, id); attempts != 1 {
			t.Fatalf("attempts = %d, want 1", attempts)
		}
		// Handler write committed with completion.
		var n int
		_ = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(e.ctx, `SELECT count(*) FROM audit_log WHERE action='queue-test'`).Scan(&n)
		})
		if n != 1 {
			t.Fatalf("audit rows = %d, want 1", n)
		}
	})
}

func TestRetryBackoffThenSuccess(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		id, _ := enqueue(t, e, tenantA, "sync.integration", "retry-1")
		c := newConsumer(t, e, func(cfg *queue.Config) {
			cfg.Backoff = func(attempt int32) time.Duration { return 10 * time.Millisecond }
		})
		calls := 0
		runUntil(t, e, c, "sync.integration", func(context.Context, pgx.Tx, queue.Job) error {
			calls++
			if calls < 3 {
				return errors.New("boom")
			}
			return nil
		}, tenantA, id, "done")
		if calls != 3 {
			t.Fatalf("calls = %d, want 3", calls)
		}
	})

}

func TestSnoozeRefundsAttempt(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		id, _ := enqueue(t, e, tenantA, "sync.integration", "snooze-1")
		c := newConsumer(t, e, nil)
		calls := 0
		h := func(context.Context, pgx.Tx, queue.Job) error {
			calls++
			if calls == 1 {
				return queue.Snooze(15 * time.Millisecond)
			}
			return nil
		}
		// First run snoozes: queued again with attempt refunded.
		if _, err := c.RunOnce(e.ctx, "sync.integration", h); err != nil {
			t.Fatal(err)
		}
		status, attempts := jobState(t, e, tenantA, id)
		if status != "queued" || attempts != 0 {
			t.Fatalf("after snooze status=%q attempts=%d, want queued/0", status, attempts)
		}
		runUntil(t, e, c, "sync.integration", h, tenantA, id, "done")
		if _, attempts := jobState(t, e, tenantA, id); attempts != 1 {
			t.Fatalf("final attempts = %d, want 1", attempts)
		}
	})
}

func TestPermanentDeadLetters(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		id, _ := enqueue(t, e, tenantA, "sync.integration", "perm-1")
		c := newConsumer(t, e, nil)
		calls := 0
		runUntil(t, e, c, "sync.integration", func(context.Context, pgx.Tx, queue.Job) error {
			calls++
			return queue.Permanent(errors.New("nope"))
		}, tenantA, id, "dead")
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})
}

func TestDeadAfterMaxAttempts(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		id, _ := enqueue(t, e, tenantA, "sync.integration", "dead-1")
		c := newConsumer(t, e, func(cfg *queue.Config) { cfg.MaxAttempts = 2 })
		calls := 0
		runUntil(t, e, c, "sync.integration", func(context.Context, pgx.Tx, queue.Job) error {
			calls++
			return errors.New("always")
		}, tenantA, id, "dead")
		if calls != 2 {
			t.Fatalf("calls = %d, want 2", calls)
		}
	})
}

func TestConcurrentClaimsExactlyOnce(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		const n = 20
		for i := range n {
			enqueue(t, e, tenantA, "sync.integration", fmt.Sprintf("conc-%d", i))
		}
		c := newConsumer(t, e, func(cfg *queue.Config) { cfg.BatchSize = 5 })
		var mu sync.Mutex
		seen := map[int64]int{}
		h := func(ctx context.Context, _ pgx.Tx, job queue.Job) error {
			time.Sleep(2 * time.Millisecond)
			mu.Lock()
			seen[job.ID]++
			mu.Unlock()
			return nil
		}
		var wg sync.WaitGroup
		for w := range 4 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				cc, err := queue.NewConsumer(e.pool, queue.Config{Worker: fmt.Sprintf("conc-%d", worker), BatchSize: 5, Lease: time.Second, Poll: 5 * time.Millisecond, Timeout: 5 * time.Second})
				if err != nil {
					t.Error(err)
					return
				}
				_ = c
				for {
					claimed, err := cc.RunOnce(e.ctx, "sync.integration", h)
					if err != nil {
						t.Error(err)
						return
					}
					if claimed == 0 {
						return
					}
				}
			}(w)
		}
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(seen) != n {
			t.Fatalf("unique jobs handled = %d, want %d (%v)", len(seen), n, seen)
		}
		for id, count := range seen {
			if count != 1 {
				t.Fatalf("job %d handled %d times", id, count)
			}
		}
	})
}

func TestCrossTenantIsolation(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		idA, _ := enqueue(t, e, tenantA, "sync.integration", "iso-a")
		idB, _ := enqueue(t, e, tenantB, "sync.integration", "iso-b")
		c := newConsumer(t, e, nil)
		var violations int
		var mu sync.Mutex
		h := func(ctx context.Context, tx pgx.Tx, job queue.Job) error {
			var foreign int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE tenant_id <> $1`, job.TenantID).Scan(&foreign); err != nil {
				return err
			}
			var mine int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE tenant_id = $1`, job.TenantID).Scan(&mine); err != nil {
				return err
			}
			mu.Lock()
			if foreign != 0 || mine != 1 {
				violations++
			}
			mu.Unlock()
			return nil
		}
		runUntil(t, e, c, "sync.integration", h, tenantA, idA, "done")
		runUntil(t, e, c, "sync.integration", h, tenantB, idB, "done")
		if violations != 0 {
			t.Fatalf("cross-tenant visibility violations = %d", violations)
		}
	})
}

func TestConsumeGracefulShutdown(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		enqueue(t, e, tenantA, "sync.integration", "shutdown-1")
		c := newConsumer(t, e, nil)
		ctx, cancel := context.WithCancel(e.ctx)
		done := make(chan error, 1)
		go func() {
			done <- c.Consume(ctx, "sync.integration", func(context.Context, pgx.Tx, queue.Job) error { return nil })
		}()
		time.Sleep(50 * time.Millisecond)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Consume: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Consume did not stop")
		}
		if err := c.Wait(e.ctx); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNewConsumerValidation(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		if _, err := queue.NewConsumer(e.pool, queue.Config{}); err == nil {
			t.Error("empty worker accepted")
		}
		if _, err := queue.NewConsumer(e.pool, queue.Config{Worker: "w", Lease: time.Millisecond}); err == nil {
			t.Error("lease below minimum accepted")
		}
	})
}

func TestWaitCoversOutcomeCommit(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		if _, err := e.owner.Exec(e.ctx, `
CREATE OR REPLACE FUNCTION queue_test_slow_done() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.status = 'done' THEN
    PERFORM pg_sleep(0.3);
  END IF;
  RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS queue_test_slow_done ON jobs;
CREATE TRIGGER queue_test_slow_done BEFORE UPDATE OF status ON jobs
  FOR EACH ROW EXECUTE FUNCTION queue_test_slow_done();
GRANT EXECUTE ON FUNCTION queue_test_slow_done() TO oryn_desk_app;`); err != nil {
			t.Fatal(err)
		}
		id, _ := enqueue(t, e, tenantA, "sync.integration", "wait-commit")
		c := newConsumer(t, e, nil)
		handlerDone := make(chan struct{})
		runDone := make(chan error, 1)
		go func() {
			_, err := c.RunOnce(e.ctx, "sync.integration", func(context.Context, pgx.Tx, queue.Job) error {
				close(handlerDone)
				return nil
			})
			runDone <- err
		}()
		select {
		case <-handlerDone:
		case <-time.After(5 * time.Second):
			t.Fatal("handler did not run")
		}
		waitCtx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
		defer cancel()
		if err := c.Wait(waitCtx); err != nil {
			t.Fatal(err)
		}
		if status, _ := jobState(t, e, tenantA, id); status != "done" {
			t.Fatalf("Wait returned before completion committed: status=%q, want done", status)
		}
		if err := <-runDone; err != nil {
			t.Fatal(err)
		}
	})
}

func TestPoolMaxConnsFloorSupportsNestedWorkerTx(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		sep := "?"
		if strings.Contains(e.dsn, "?") {
			sep = "&"
		}
		pool, err := store.NewPool(e.ctx, e.dsn+sep+"pool_max_conns=2")
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		if got := pool.Config().MaxConns; got < 24 {
			t.Fatalf("pool MaxConns = %d, want floor >= 24 (concurrent draft workers)", got)
		}
		ctx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
		defer cancel()
		const workers = 3
		var wg sync.WaitGroup
		errCh := make(chan error, workers)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errCh <- store.WithTenantTx(ctx, pool, tenantA, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `SELECT pg_sleep(0.05)`); err != nil {
						return err
					}
					return store.WithTenantTx(ctx, pool, tenantA, func(tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `SELECT 1`)
						return err
					})
				})
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				t.Fatalf("nested worker transaction failed: %v", err)
			}
		}
	})
}

func TestRequeueDead(t *testing.T) {
	eachEnv(t, func(t *testing.T, e env) {
		id, _ := enqueue(t, e, tenantA, "sync.integration", "requeue-1")
		c := newConsumer(t, e, nil)
		runUntil(t, e, c, "sync.integration", func(context.Context, pgx.Tx, queue.Job) error {
			return queue.Permanent(errors.New("nope"))
		}, tenantA, id, "dead")

		var requeued bool
		err := store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			var err error
			requeued, err = queue.RequeueDead(e.ctx, tx, tenantA, "requeue-1")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if !requeued {
			t.Fatal("RequeueDead = false, want true for a dead job")
		}
		if status, attempts := jobState(t, e, tenantA, id); status != "queued" || attempts != 0 {
			t.Fatalf("after requeue status=%q attempts=%d, want queued/0", status, attempts)
		}
		runUntil(t, e, c, "sync.integration", func(context.Context, pgx.Tx, queue.Job) error {
			return nil
		}, tenantA, id, "done")

		err = store.WithTenantTx(e.ctx, e.pool, tenantA, func(tx pgx.Tx) error {
			var err error
			requeued, err = queue.RequeueDead(e.ctx, tx, tenantA, "requeue-1")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if requeued {
			t.Fatal("RequeueDead = true for a completed job, want false")
		}
	})
}

// Review 3: draft jobs retry over minutes, not seconds, so a short AI
// outage does not dead-letter the draft before the provider recovers.
func TestDraftRetryBackoffIsLong(t *testing.T) {
	got := []time.Duration{
		queue.DraftRetryBackoff(1),
		queue.DraftRetryBackoff(2),
		queue.DraftRetryBackoff(3),
		queue.DraftRetryBackoff(4),
	}
	for i, d := range got {
		if d < 30*time.Second {
			t.Errorf("DraftRetryBackoff(%d) = %s, want at least 30s", i+1, d)
		}
		if i > 0 && d <= got[i-1] {
			t.Errorf("DraftRetryBackoff not increasing: %v", got)
		}
	}
	var total time.Duration
	for _, d := range got {
		total += d
	}
	if total < 3*time.Minute {
		t.Errorf("total draft backoff before last attempt = %s, want at least 3m", total)
	}
}
