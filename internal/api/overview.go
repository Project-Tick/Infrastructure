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

package api

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/auth/oauth"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
)

func overviewRoutes(r chi.Router, pool *pgxpool.Pool, auth *oauth.GitLab, cfg config.Config) {
	q := database.New(pool)
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				user, err := auth.CurrentUser(r)
				if err != nil {
					http.Error(w, "Session unavailable", http.StatusServiceUnavailable)
					return
				}
				if user == nil {
					http.Error(w, "Unauthorized", http.StatusUnauthorized)
					return
				}
				if !auth.IsAdmin(user) {
					http.Error(w, "Forbidden", http.StatusForbidden)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/api/v1/overview", func(w http.ResponseWriter, r *http.Request) {
			counts, err := q.OverviewCounts(r.Context())
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			observed, err := q.ListObservedProjectIDs(r.Context())
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(struct {
				Projects         int   `json:"projects"`
				Runners          int64 `json:"runners"`
				ActiveExecutions int64 `json:"active_executions"`
				TotalExecutions  int64 `json:"total_executions"`
				PollingEnabled   bool  `json:"polling_enabled"`
			}{projectCount(cfg, observed), counts.Runners, counts.ActiveExecutions, counts.TotalExecutions, len(cfg.EnabledRunners()) > 0})
		})
		r.Get("/api/v1/executions", func(w http.ResponseWriter, r *http.Request) {
			rows, err := q.ListExecutionSummaries(r.Context())
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			if rows == nil {
				rows = []database.ListExecutionSummariesRow{}
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(rows)
		})
		r.Get("/api/v1/runners", func(w http.ResponseWriter, r *http.Request) {
			rows, err := q.ListRunnerManagers(r.Context())
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			if rows == nil {
				rows = []database.RunnerManager{}
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(rows)
		})
	})
}

func projectCount(cfg config.Config, observed []int64) int {
	ids := map[int64]bool{}
	for _, id := range observed {
		ids[id] = true
	}
	for _, profile := range cfg.RunnerProfiles() {
		for _, id := range profile.AllowedProjectIDs {
			ids[id] = true
		}
	}
	return len(ids)
}
