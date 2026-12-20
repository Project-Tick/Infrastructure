package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/api"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/auth/oauth"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/auth/oidc"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/cla"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/github"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/runner/manager"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/runner/upstream"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/scheduler"
	"gitlab.projecttick.org/pt/infrastructure/foreman/migrations"
)

func main() {
	if err := run(); err != nil {
		slog.Error("Foreman stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", "/etc/foreman/config.yaml", "YAML configuration file")
	flag.Parse()
	if flag.NArg() != 1 || (flag.Arg(0) != "serve" && flag.Arg(0) != "migrate" && flag.Arg(0) != "verify-runner" && flag.Arg(0) != "sync-cla") {
		return fmt.Errorf("usage: foreman [-config path] serve|migrate|verify-runner|sync-cla")
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	poolConfig, err := pgxpool.ParseConfig(cfg.Database.URL)
	if err != nil {
		return fmt.Errorf("invalid database configuration")
	}
	if cfg.Runner.Enabled {
		poolConfig.MaxConns = max(poolConfig.MaxConns, int32(2*cfg.Runner.MaxConcurrent+8))
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("invalid database configuration")
	}
	defer pool.Close()
	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = pool.Ping(connectCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("database unavailable")
	}

	if flag.Arg(0) == "migrate" {
		if err := migrations.Apply(ctx, pool); err != nil {
			return err
		}
		return scheduler.Migrate(ctx, pool)
	}
	if flag.Arg(0) == "sync-cla" {
		return cla.New(pool, cfg).Sync(ctx)
	}
	upstream.SetVersion()
	if flag.Arg(0) == "verify-runner" {
		if err := cfg.ValidateRunnerIdentity(); err != nil {
			return err
		}
		coordinator := upstream.New(cfg.GitLab.BaseURL, cfg.GitLab.RunnerToken, cfg.Runner.SystemID, cfg.GitLab.APIToken)
		id, err := coordinator.Verify(ctx)
		if err != nil {
			return err
		}
		if err := database.New(pool).UpsertRunnerManager(ctx, database.UpsertRunnerManagerParams{SystemID: cfg.Runner.SystemID, GitlabRunnerID: id}); err != nil {
			return err
		}
		slog.Info("GitLab runner verified", "runner_id", id, "system_id", cfg.Runner.SystemID)
		return nil
	}
	listener, err := net.Listen("tcp", cfg.HTTP.Address)
	if err != nil {
		return err
	}
	defer listener.Close()
	var workerAPI *api.ExecutionAPI
	if cfg.Runner.Enabled {
		startupCtx, cancelStartup := context.WithTimeout(ctx, 90*time.Second)
		defer cancelStartup()
		dispatcher, err := github.New(cfg)
		if err != nil {
			return err
		}
		if err := dispatcher.Verify(startupCtx); err != nil {
			return err
		}
		verifier, err := oidc.New(startupCtx, cfg)
		if err != nil {
			return err
		}
		coordinator := upstream.New(cfg.GitLab.BaseURL, cfg.GitLab.RunnerToken, cfg.Runner.SystemID, cfg.GitLab.APIToken)
		runner, err := manager.New(pool, cfg, coordinator, dispatcher)
		if err != nil {
			return err
		}
		workerAPI, err = api.NewExecutionAPI(pool, cfg, verifier, coordinator)
		if err != nil {
			return err
		}
		if err := runner.Start(ctx); err != nil {
			return err
		}
		pollCtx, stopPoll := context.WithCancel(ctx)
		pollDone := make(chan struct{})
		go func() { defer close(pollDone); runner.Run(pollCtx) }()
		defer func() {
			stopPoll()
			<-pollDone
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			if err := runner.Stop(shutdownCtx); err != nil {
				slog.Warn("Runner shutdown incomplete")
			}
		}()
	}

	server := &http.Server{
		Addr:              cfg.HTTP.Address,
		Handler:           api.Router(pool, oauth.New(cfg, pool), workerAPI, cfg),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      100 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	done := make(chan error, 1)
	go func() {
		slog.Info("Foreman listening", "address", cfg.HTTP.Address)
		done <- server.Serve(listener)
	}()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	}
}
