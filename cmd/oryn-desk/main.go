package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
	syncsvc "github.com/wari-sul/oryn-desk/internal/sync"
	"github.com/wari-sul/oryn-desk/internal/web"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: oryn-desk <serve|worker|migrate|seed|healthcheck>")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "serve":
		err = runServe(ctx)
	case "worker":
		err = runWorker(ctx)
	case "migrate":
		err = runMigrate(ctx)
	case "seed":
		err = runSeed(ctx)
	case "healthcheck":
		err = runHealthcheck()
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		os.Exit(2)
	}
	if err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func loadConfig() (config.Config, error) { return config.Load() }

func runServe(ctx context.Context) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if cfg.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	pool, err := store.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc, err := buildServices(pool, cfg)
	if err != nil {
		return err
	}
	registry := events.DefaultRegistry()
	deps := svc.Deps
	deps.Registry = registry
	srv, err := web.NewServer(deps)
	if err != nil {
		return err
	}
	metrics := srv.MetricsServer(cfg.MetricsAddr)
	go func() {
		if err := metrics.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("metrics server", "err", err)
		}
	}()
	defer metrics.Close()
	return srv.Serve(ctx, cfg.HTTPAddr)
}

func runWorker(ctx context.Context) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if cfg.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	pool, err := store.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc, err := buildServices(pool, cfg)
	if err != nil {
		return err
	}
	registry := events.DefaultRegistry()
	deps := svc.Deps
	deps.Registry = registry
	srv, err := web.NewServer(deps)
	if err != nil {
		return err
	}
	metrics := srv.MetricsServer(cfg.MetricsAddr)
	go func() {
		if err := metrics.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("metrics server", "err", err)
		}
	}()
	defer metrics.Close()
	return runWorkerLoop(ctx, pool, cfg, svc)
}

const draftWorkerConcurrency = 4

const cleanupInterval = 24 * time.Hour

// workerCountFor is the number of concurrent consumers per job kind.
// Draft generation runs concurrently so one slow AI call (up to three
// provider rounds) does not block drafts for every other tenant.
func workerCountFor(kind string) int {
	if kind == events.JobGenerateDraft {
		return draftWorkerConcurrency
	}
	return 1
}

func runWorkerLoop(ctx context.Context, pool *pgxpool.Pool, cfg config.Config, svc appServices) error {
	consumer, err := queue.NewConsumer(pool, queue.Config{Worker: cfg.WorkerID})
	if err != nil {
		return err
	}
	draftConsumer, err := queue.NewConsumer(pool, queue.Config{
		Worker: cfg.WorkerID + "-draft", Backoff: queue.DraftRetryBackoff,
	})
	if err != nil {
		return err
	}
	handlers := map[string]queue.Handler{
		events.JobSyncIntegration: svc.Messaging.HandleSyncIntegrationJob,
		events.JobGenerateDraft:   svc.Messaging.HandleGenerateDraftJob,
		events.JobSendMessage:     svc.Messaging.HandleSendMessageJob,
	}
	totalWorkers := 0
	for _, kind := range events.JobKinds {
		totalWorkers += workerCountFor(kind)
	}
	errCh := make(chan error, totalWorkers)
	for _, kind := range events.JobKinds {
		k := kind
		handler := handlers[k]
		if handler == nil {
			handler = func(_ context.Context, _ pgx.Tx, job queue.Job) error {
				return queue.Permanent(fmt.Errorf("job kind %s not implemented", job.Kind))
			}
		}
		c := consumer
		if k == events.JobGenerateDraft {
			c = draftConsumer
		}
		for i := 0; i < workerCountFor(k); i++ {
			go func(h queue.Handler) { errCh <- c.Consume(ctx, k, h) }(handler)
		}
	}
	pollCtx, pollCancel := context.WithCancel(ctx)
	defer pollCancel()
	var pollWG sync.WaitGroup
	if cfg.SyncPollInterval > 0 && svc.Sync != nil {
		pollWG.Add(1)
		go func() {
			defer pollWG.Done()
			runSyncPoll(pollCtx, svc.Sync, cfg.SyncPollInterval)
		}()
	}
	pollWG.Add(1)
	go func() {
		defer pollWG.Done()
		runCleanupLoop(pollCtx, pool, cleanupInterval)
	}()
	var first error
	for i := 0; i < totalWorkers; i++ {
		if err := <-errCh; err != nil && first == nil {
			first = err
		}
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = consumer.Wait(waitCtx)
	_ = draftConsumer.Wait(waitCtx)
	pollCancel()
	pollWG.Wait()
	return first
}

// runCleanupLoop sweeps expired sessions and old done jobs daily (and once
// at startup). Failures are logged and retried next tick, never fatal.
func runCleanupLoop(ctx context.Context, pool *pgxpool.Pool, interval time.Duration) {
	runOnce := func() {
		sessions, jobs, err := store.CleanupExpired(ctx, pool)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("cleanup sweep failed", "err", err)
			}
			return
		}
		if sessions > 0 || jobs > 0 {
			slog.Info("cleanup sweep complete", "sessions_deleted", sessions, "jobs_deleted", jobs)
		}
	}
	runOnce()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runOnce()
		}
	}
}

func runSyncPoll(ctx context.Context, syncSvc interface {
	ReconcileAll(context.Context) ([]syncsvc.SyncReport, error)
}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reports, err := syncSvc.ReconcileAll(ctx)
			if err != nil && ctx.Err() == nil {
				slog.Warn("sync poll failed", "err", err)
				continue
			}
			if len(reports) > 0 {
				slog.Info("sync poll complete", "integrations", len(reports))
			}
		}
	}
}

func runMigrate(ctx context.Context) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if cfg.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	results, err := store.Migrate(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	slog.Info("migrations applied", "count", len(results))
	return nil
}

func runSeed(ctx context.Context) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if cfg.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	conn, err := pgx.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	return store.Seed(ctx, conn, store.SeedOptions{
		OwnerEmail: cfg.DemoOwnerEmail, OwnerPassword: cfg.DemoOwnerPassword,
	})
}

func runHealthcheck() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	url := strings.TrimSpace(os.Getenv("HEALTHCHECK_URL"))
	if url == "" {
		addr := cfg.HTTPAddr
		port := "8080"
		if strings.HasPrefix(addr, ":") {
			port = strings.TrimPrefix(addr, ":")
		} else if i := strings.LastIndex(addr, ":"); i >= 0 {
			port = addr[i+1:]
		}
		url = "http://127.0.0.1:" + port + "/healthz"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck status %d", resp.StatusCode)
	}
	return nil
}
