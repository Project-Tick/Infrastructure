// Copyright (C) 2026 Project Tick.
// All Rights Reserved.
//
// Unless explicitly acquired and licensed from Licensor under another
// license, the contents of this file are subject to the Reciprocal Public
// License ("RPL") Version 1.5, or subsequent versions as allowed by the RPL,
// and You may not copy or use this file in either source code or executable
// form, except in compliance with the terms and conditions of the RPL.
//
// All software distributed under the RPL is provided strictly on an "AS
// IS" basis, WITHOUT WARRANTY OF ANY KIND, EITHER EXPRESS OR IMPLIED, AND
// LICENSOR HEREBY DISCLAIMS ALL SUCH WARRANTIES, INCLUDING WITHOUT
// LIMITATION, ANY WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR
// PURPOSE, QUIET ENJOYMENT, OR NON-INFRINGEMENT. See the RPL for specific
// language governing rights and limitations under the RPL.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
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
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/updater"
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
	updateLastJob := flag.String("update-last-job", "", "path to the last processed update job marker")
	updateOutput := flag.String("update-output", "", "directory for the downloaded update artifact")
	localPreview := flag.Bool("local-preview", false, "enable a loopback-only development login")
	flag.Parse()
	if flag.NArg() != 1 || (flag.Arg(0) != "serve" && flag.Arg(0) != "migrate" && flag.Arg(0) != "verify-runner" && flag.Arg(0) != "sync-cla" && flag.Arg(0) != "fetch-update") {
		return fmt.Errorf("usage: foreman [-config path] serve|migrate|verify-runner|sync-cla|fetch-update")
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}

	if *localPreview {
		address, _, err := net.SplitHostPort(cfg.HTTP.Address)
		base, _ := url.Parse(cfg.HTTP.BaseURL)
		if err != nil || net.ParseIP(address) == nil || !net.ParseIP(address).IsLoopback() || base.Scheme != "http" || net.ParseIP(base.Hostname()) == nil || !net.ParseIP(base.Hostname()).IsLoopback() || len(cfg.EnabledRunners()) > 0 || cfg.GitLab.OAuthClientID != "" || len(cfg.CLA.Policies) > 0 || cfg.Update.Enabled {
			return fmt.Errorf("local preview requires loopback HTTP and disabled external integrations")
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if flag.Arg(0) == "fetch-update" {
		if *updateOutput == "" {
			return fmt.Errorf("-update-output is required")
		}
		_, err := updater.Fetch(ctx, cfg, *updateOutput, *updateLastJob)
		return err
	}
	poolConfig, err := pgxpool.ParseConfig(cfg.Database.URL)
	if err != nil {
		return fmt.Errorf("invalid database configuration")
	}
	totalConcurrency := 0
	for _, profile := range cfg.EnabledRunners() {
		totalConcurrency += profile.MaxConcurrent
	}
	if totalConcurrency > 0 {
		poolConfig.MaxConns = max(poolConfig.MaxConns, int32(2*totalConcurrency+8))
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
		verified := 0
		for _, profile := range cfg.RunnerProfiles() {
			profileCfg := cfg.WithRunner(profile)
			if profileCfg.GitLab.RunnerToken == "" {
				continue
			}
			if err := profileCfg.ValidateRunnerIdentity(); err != nil {
				return err
			}
			coordinator := upstream.NewForExecutor(cfg.GitLab.BaseURL, profileCfg.GitLab.RunnerToken, profile.SystemID, cfg.GitLab.APIToken, profile.Kind())
			id, err := coordinator.Verify(ctx)
			if err != nil {
				return err
			}
			if err := database.New(pool).UpsertRunnerManager(ctx, database.UpsertRunnerManagerParams{SystemID: profile.SystemID, GitlabRunnerID: id, Executor: profile.Kind(), Tag: profile.RequiredTag()}); err != nil {
				return err
			}
			slog.Info("GitLab runner verified", "runner_id", id, "system_id", profile.SystemID, "executor", profile.Kind())
			verified++
		}
		if verified == 0 {
			return fmt.Errorf("no runner authentication tokens configured")
		}
		return nil
	}
	listener, err := net.Listen("tcp", cfg.HTTP.Address)
	if err != nil {
		return err
	}
	defer listener.Close()
	var workerAPI *api.ExecutionAPI
	if profiles := cfg.EnabledRunners(); len(profiles) > 0 {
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
		for _, profile := range profiles {
			profileCfg := cfg.WithRunner(profile)
			coordinator := upstream.NewForExecutor(cfg.GitLab.BaseURL, profileCfg.GitLab.RunnerToken, profile.SystemID, cfg.GitLab.APIToken, profile.Kind())
			runner, err := manager.New(pool, profileCfg, coordinator, dispatcher)
			if err != nil {
				return err
			}
			if workerAPI == nil {
				workerAPI, err = api.NewExecutionAPI(pool, profileCfg, verifier, coordinator)
			} else {
				err = workerAPI.AddRunner(profile, coordinator)
			}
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
	}

	checks, err := cla.NewChecks(pool, cfg)
	if err != nil {
		return err
	}
	if checks != nil {
		if err := checks.Start(ctx); err != nil {
			return err
		}
		defer func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := checks.Stop(stopCtx); err != nil {
				slog.Warn("CLA queue shutdown incomplete")
			}
		}()
	}
	auth := oauth.New(cfg, pool)
	if *localPreview {
		auth.EnableLocalPreview()
	}
	server := &http.Server{
		Addr:              cfg.HTTP.Address,
		Handler:           api.Router(pool, auth, workerAPI, cfg, checks),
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
