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

package cla

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
	"gitlab.projecttick.org/pt/infrastructure/foreman/migrations"
)

func TestVersionedAgreementSignatures(t *testing.T) {
	dsn := os.Getenv("FOREMAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set FOREMAN_TEST_DATABASE_URL to an isolated PostgreSQL database")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var text atomic.Value
	text.Store("Synthetic agreement version 1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "test-api-token" || r.URL.Query().Get("ref") != "main" {
			t.Error("invalid legal document request")
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(text.Load().(string)))
	}))
	defer server.Close()
	var cfg config.Config
	cfg.GitLab.BaseURL = server.URL
	cfg.GitLab.LegalRepositoryURL = server.URL + "/pt/legal"
	cfg.GitLab.APIToken = "test-api-token"
	cfg.CLA.Agreements = []config.AgreementSource{{Kind: "icla", Version: "v1", Ref: "main", Path: "agreement.txt"}}
	service := New(pool, cfg)
	q := database.New(pool)
	user := database.GetSessionUserRow{GitlabID: 11, Username: "test-user", DisplayName: "Test User"}
	if err := q.UpsertUser(ctx, database.UpsertUserParams{GitlabID: user.GitlabID, Username: user.Username, DisplayName: user.DisplayName}); err != nil {
		t.Fatal(err)
	}
	if err := service.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	docs, err := q.ListCLAAgreements(ctx)
	if err != nil || len(docs) != 1 {
		t.Fatal("agreement missing")
	}
	first := docs[0]
	sign := Confirmation{AgreementID: first.ID, SHA256: first.TextSha256, Consent: true}
	record, err := service.Sign(ctx, user, sign)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := service.Sign(ctx, user, sign)
	if err != nil || duplicate.ID != record.ID {
		t.Fatal("duplicate signature")
	}
	text.Store("Synthetic agreement version 1 revised")
	if err := service.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	docs, err = q.ListCLAAgreements(ctx)
	if err != nil || len(docs) != 1 || docs[0].ID == first.ID {
		t.Fatal("agreement version did not change")
	}
	if _, err := service.Sign(ctx, user, sign); !errors.Is(err, ErrAgreementChanged) {
		t.Fatal("inactive agreement accepted")
	}
	history, err := q.ListUserCLASignatures(ctx, user.GitlabID)
	if err != nil || len(history) != 1 || history[0].Active {
		t.Fatal("historical agreement signature was not preserved")
	}
}
