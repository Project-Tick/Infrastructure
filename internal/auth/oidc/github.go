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

package oidc

import (
	"context"
	"fmt"
	"strconv"
	"time"

	coreoidc "github.com/coreos/go-oidc/v3/oidc"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
)

const issuer = "https://token.actions.githubusercontent.com"

type Claims struct {
	Repository        string `json:"repository"`
	RepositoryID      string `json:"repository_id"`
	WorkflowRef       string `json:"workflow_ref"`
	JobWorkflowRef    string `json:"job_workflow_ref"`
	Ref               string `json:"ref"`
	EventName         string `json:"event_name"`
	RunID             string `json:"run_id"`
	RunAttempt        string `json:"run_attempt"`
	RunnerEnvironment string `json:"runner_environment"`
	JTI               string `json:"jti"`
	IssuedAt          int64  `json:"iat"`
	NotBefore         int64  `json:"nbf"`
}

type GitHub struct {
	verifier     *coreoidc.IDTokenVerifier
	repository   string
	repositoryID string
	workflowRef  string
	ref          string
	audience     string
}

func New(ctx context.Context, cfg config.Config) (*GitHub, error) {
	if cfg.GitHub.OIDCAudience == "" || cfg.GitHub.ActionsRepositoryID == "" || cfg.GitHub.ActionsRepository == "" || cfg.GitHub.Ref == "" || cfg.GitHub.Workflow == "" {
		return nil, fmt.Errorf("GitHub OIDC configuration is incomplete")
	}
	provider, err := coreoidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("GitHub OIDC discovery failed")
	}
	ref := "refs/heads/" + cfg.GitHub.Ref
	return &GitHub{verifier: provider.Verifier(&coreoidc.Config{ClientID: cfg.GitHub.OIDCAudience}), repository: cfg.GitHub.ActionsRepository, repositoryID: cfg.GitHub.ActionsRepositoryID,
		workflowRef: cfg.GitHub.ActionsRepository + "/.github/workflows/" + cfg.GitHub.Workflow + "@" + ref, ref: ref, audience: cfg.GitHub.OIDCAudience}, nil
}

// Verify binds an OIDC token to the exact dispatched workflow run. A rerun
// must never reuse a GitLab execution's authorization.
func (g *GitHub) Verify(ctx context.Context, raw string, runID int64) (string, error) {
	token, err := g.verifier.Verify(ctx, raw)
	if err != nil {
		return "", fmt.Errorf("invalid GitHub OIDC token")
	}
	var claims Claims
	if err := token.Claims(&claims); err != nil {
		return "", fmt.Errorf("invalid GitHub OIDC claims")
	}
	if len(token.Audience) != 1 || token.Audience[0] != g.audience {
		return "", fmt.Errorf("invalid GitHub OIDC audience")
	}
	if err := g.validate(claims, runID, time.Now()); err != nil {
		return "", err
	}
	return claims.JTI, nil
}

func (g *GitHub) validate(c Claims, runID int64, now time.Time) error {
	if runID <= 0 || c.Repository != g.repository || c.RepositoryID != g.repositoryID ||
		c.WorkflowRef != g.workflowRef || (c.JobWorkflowRef != "" && c.JobWorkflowRef != g.workflowRef) ||
		c.Ref != g.ref || c.EventName != "workflow_dispatch" ||
		c.RunID != strconv.FormatInt(runID, 10) || c.RunAttempt != "1" || c.RunnerEnvironment != "github-hosted" ||
		c.JTI == "" || c.IssuedAt <= 0 || c.NotBefore <= 0 ||
		time.Unix(c.IssuedAt, 0).Before(now.Add(-10*time.Minute)) ||
		time.Unix(c.IssuedAt, 0).After(now.Add(30*time.Second)) ||
		time.Unix(c.NotBefore, 0).After(now.Add(30*time.Second)) {
		return fmt.Errorf("GitHub OIDC claims do not match this dispatch")
	}
	return nil
}
