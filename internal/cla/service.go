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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
)

var ErrInvalidSignature = errors.New("invalid signature confirmation")
var ErrAgreementChanged = errors.New("agreement no longer active or content changed")

type Service struct {
	pool    *pgxpool.Pool
	queries *database.Queries
	cfg     config.Config
	client  *http.Client
}

func New(pool *pgxpool.Pool, cfg config.Config) *Service {
	return &Service{pool: pool, queries: database.New(pool), cfg: cfg, client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (s *Service) Sync(ctx context.Context) error {
	if len(s.cfg.CLA.Agreements) == 0 {
		return fmt.Errorf("no CLA agreement sources configured")
	}
	legal, err := url.Parse(s.cfg.GitLab.LegalRepositoryURL)
	base, baseErr := url.Parse(s.cfg.GitLab.BaseURL)
	if err != nil || baseErr != nil || legal.Scheme != base.Scheme || !strings.EqualFold(legal.Host, base.Host) || legal.User != nil || legal.RawQuery != "" || legal.Fragment != "" || strings.Trim(legal.Path, "/") == "" {
		return fmt.Errorf("legal repository must be on the configured GitLab instance")
	}
	project := strings.Trim(legal.Path, "/")
	var documents []database.UpsertCLAAgreementParams
	seen := map[string]bool{}
	for _, source := range s.cfg.CLA.Agreements {
		if (source.Kind != "icla" && source.Kind != "ccla") || seen[source.Kind] || source.Version == "" || len(source.Version) > 64 || source.Ref == "" || source.Path == "" {
			return fmt.Errorf("invalid CLA agreement source")
		}
		seen[source.Kind] = true
		endpoint := s.cfg.GitLab.BaseURL + "/api/v4/projects/" + url.PathEscape(project) + "/repository/files/" + url.PathEscape(source.Path) + "/raw?" + url.Values{"ref": {source.Ref}}.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return fmt.Errorf("invalid CLA source path")
		}
		if s.cfg.GitLab.APIToken != "" {
			req.Header.Set("PRIVATE-TOKEN", s.cfg.GitLab.APIToken)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			return fmt.Errorf("CLA document could not be fetched")
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || readErr != nil || len(body) > 1<<20 || !utf8.Valid(body) || strings.TrimSpace(string(body)) == "" || strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
			return fmt.Errorf("invalid CLA document response")
		}
		hash := sha256.Sum256(body)
		documents = append(documents, database.UpsertCLAAgreementParams{Kind: source.Kind, Version: source.Version, TextBody: string(body), TextSha256: hex.EncodeToString(hash[:]), SourceUrl: endpoint})
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(31003004)"); err != nil {
		return err
	}
	q := s.queries.WithTx(tx)
	for _, doc := range documents {
		id, err := q.UpsertCLAAgreement(ctx, doc)
		if err != nil {
			return err
		}
		if err := q.DeactivateCLAAgreements(ctx, database.DeactivateCLAAgreementsParams{Kind: doc.Kind, ID: id}); err != nil {
			return err
		}
		if err := q.ActivateCLAAgreement(ctx, id); err != nil {
			return err
		}
		details, _ := json.Marshal(map[string]string{"kind": doc.Kind, "version": doc.Version, "sha256": doc.TextSha256})
		if err := q.CreateAuditEvent(ctx, database.CreateAuditEventParams{EventType: "cla.agreement_synced", Subject: strconv.FormatInt(id, 10), Details: details}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

type Confirmation struct {
	AgreementID        int64  `json:"agreement_id"`
	SHA256             string `json:"sha256"`
	Consent            bool   `json:"consent"`
	Organization       string `json:"organization"`
	AuthorityConfirmed bool   `json:"authority_confirmed"`
}

func (s *Service) Sign(ctx context.Context, user database.GetSessionUserRow, confirmation Confirmation) (database.ClaSignature, error) {
	org := strings.TrimSpace(confirmation.Organization)
	if user.GitlabID <= 0 || !confirmation.Consent || confirmation.AgreementID <= 0 || len(confirmation.SHA256) != 64 || len(org) > 256 {
		return database.ClaSignature{}, ErrInvalidSignature
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return database.ClaSignature{}, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	q := s.queries.WithTx(tx)
	agreement, err := q.GetCLAAgreementForSignature(ctx, confirmation.AgreementID)
	if errors.Is(err, pgx.ErrNoRows) {
		return database.ClaSignature{}, ErrAgreementChanged
	}
	if err != nil {
		return database.ClaSignature{}, err
	}
	if agreement.TextSha256 != confirmation.SHA256 {
		return database.ClaSignature{}, ErrAgreementChanged
	}
	if (agreement.Kind == "icla" && (org != "" || confirmation.AuthorityConfirmed)) || (agreement.Kind == "ccla" && (org == "" || !confirmation.AuthorityConfirmed)) {
		return database.ClaSignature{}, ErrInvalidSignature
	}
	record, err := q.CreateCLASignature(ctx, database.CreateCLASignatureParams{AgreementID: agreement.ID, GitlabUserID: user.GitlabID, SignerUsername: user.Username, Organization: org, AuthorityConfirmed: confirmation.AuthorityConfirmed})
	if errors.Is(err, pgx.ErrNoRows) {
		record, err = q.GetCLASignature(ctx, database.GetCLASignatureParams{AgreementID: agreement.ID, GitlabUserID: user.GitlabID, Organization: org})
		if err != nil {
			return database.ClaSignature{}, err
		}
		return record, tx.Commit(ctx)
	}
	if err != nil {
		return database.ClaSignature{}, err
	}
	details, _ := json.Marshal(map[string]any{"agreement_id": agreement.ID, "sha256": agreement.TextSha256, "kind": agreement.Kind, "organization": org})
	if err := q.CreateAuditEvent(ctx, database.CreateAuditEventParams{ActorGitlabID: pgtype.Int8{Int64: user.GitlabID, Valid: true}, EventType: "cla.signed", Subject: strconv.FormatInt(record.ID, 10), Details: details}); err != nil {
		return database.ClaSignature{}, err
	}
	return record, tx.Commit(ctx)
}
