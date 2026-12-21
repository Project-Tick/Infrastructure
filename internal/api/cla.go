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
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/auth/oauth"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/cla"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
)

func claRoutes(r chi.Router, pool *pgxpool.Pool, auth *oauth.GitLab, cfg config.Config) {
	q := database.New(pool)
	service := cla.New(pool, cfg)
	r.Route("/api/v1/cla", func(r chi.Router) {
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
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/agreements", func(w http.ResponseWriter, r *http.Request) {
			records, err := q.ListCLAAgreements(r.Context())
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			if records == nil {
				records = []database.ClaAgreement{}
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(records)
		})
		r.Get("/signatures", func(w http.ResponseWriter, r *http.Request) {
			user, err := auth.CurrentUser(r)
			if err != nil || user == nil {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			records, err := q.ListUserCLASignatures(r.Context(), user.GitlabID)
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			if records == nil {
				records = []database.ListUserCLASignaturesRow{}
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(records)
		})
		r.Get("/signatures/export", func(w http.ResponseWriter, r *http.Request) {
			user, err := auth.CurrentUser(r)
			if err != nil || user == nil {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			if !auth.IsAdmin(user) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			var after int64
			if cursor := r.URL.Query().Get("after_id"); cursor != "" {
				after, err = strconv.ParseInt(cursor, 10, 64)
				if err != nil || after < 0 {
					http.Error(w, "Invalid cursor", http.StatusBadRequest)
					return
				}
			}
			rows, err := q.ListAllCLASignatures(r.Context(), after)
			if err != nil {
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			if rows == nil {
				rows = []database.ListAllCLASignaturesRow{}
			}
			var next *int64
			if len(rows) == 1000 {
				value := rows[len(rows)-1].ID
				next = &value
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(struct {
				Signatures  []database.ListAllCLASignaturesRow `json:"signatures"`
				NextAfterID *int64                             `json:"next_after_id"`
			}{rows, next})
		})
		r.Post("/signatures", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Origin") != cfg.HTTP.BaseURL {
				http.Error(w, "Invalid request origin", http.StatusForbidden)
				return
			}
			user, err := auth.CurrentUser(r)
			if err != nil || user == nil {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			var confirmation cla.Confirmation
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&confirmation); err != nil {
				http.Error(w, "Invalid confirmation", http.StatusBadRequest)
				return
			}
			signature, err := service.Sign(r.Context(), *user, confirmation)
			switch {
			case errors.Is(err, cla.ErrInvalidSignature):
				http.Error(w, "Invalid confirmation", http.StatusUnprocessableEntity)
				return
			case errors.Is(err, cla.ErrAgreementChanged):
				http.Error(w, "Agreement changed. Reload before signing.", http.StatusConflict)
				return
			case err != nil:
				http.Error(w, "Unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(signature)
		})
	})
	r.Get("/api/v1/audit/events", func(w http.ResponseWriter, r *http.Request) {
		user, err := auth.CurrentUser(r)
		if err != nil || user == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if !auth.IsAdmin(user) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		rows, err := q.ListAuditEvents(r.Context())
		if err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		if rows == nil {
			rows = []database.AuditEvent{}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rows)
	})
}
