package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/events"
	"github.com/wari-sul/oryn-desk/internal/queue"
	"github.com/wari-sul/oryn-desk/internal/store"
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
	registry := events.DefaultRegistry()
	srv, err := web.NewServer(web.Deps{Config: cfg, Pool: pool, Registry: registry})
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
	registry := events.DefaultRegistry()
	srv, err := web.NewServer(web.Deps{Config: cfg, Pool: pool, Registry: registry})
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
	return runWorkerLoop(ctx, pool, cfg)
}

// runWorkerLoop consumes all frozen job kinds with stub handlers (L4-L6
// replace the handlers). Stub handlers return permanent errors so jobs
// dead-letter instead of looping until lanes land.
func runWorkerLoop(ctx context.Context, pool *pgxpool.Pool, cfg config.Config) error {
	consumer, err := queue.NewConsumer(pool, queue.Config{Worker: cfg.WorkerID})
	if err != nil {
		return err
	}
	handler := func(jobKind string) queue.Handler {
		return func(_ context.Context, _ pgx.Tx, _ queue.Job) error {
			return queue.Permanent(fmt.Errorf("job kind %s not implemented yet", jobKind))
		}
	}
	errCh := make(chan error, len(events.JobKinds))
	for _, kind := range events.JobKinds {
		k := kind
		go func() { errCh <- consumer.Consume(ctx, k, handler(k)) }()
	}
	var first error
	for range events.JobKinds {
		if err := <-errCh; err != nil && first == nil {
			first = err
		}
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = consumer.Wait(waitCtx)
	return first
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
