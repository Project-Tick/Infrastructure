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

package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
)

const apiVersion = "2026-03-10"

type App struct {
	baseURL        string
	audience       string
	appID          string
	installationID string
	repository     string
	repositoryID   int64
	workflow       string
	ref            string
	key            *rsa.PrivateKey
	http           *http.Client
	mu             sync.Mutex
	token          string
	expires        time.Time
}

func New(cfg config.Config) (*App, error) {
	g := cfg.GitHub
	id, err := strconv.ParseInt(g.ActionsRepositoryID, 10, 64)
	if err != nil || id <= 0 {
		return nil, fmt.Errorf("github.actions_repository_id must be a positive integer")
	}
	for _, value := range []string{g.AppID, g.InstallationID} {
		number, err := strconv.ParseInt(value, 10, 64)
		if err != nil || number <= 0 {
			return nil, fmt.Errorf("GitHub App and installation IDs must be positive integers")
		}
	}
	owner, repo, ok := strings.Cut(g.ActionsRepository, "/")
	if !ok || owner == "" || repo == "" || strings.ContainsAny(g.ActionsRepository, "?#%\\") || strings.Contains(repo, "/") || g.Workflow == "" || strings.ContainsAny(g.Workflow, "/\\?#%") || g.Ref == "" {
		return nil, fmt.Errorf("invalid GitHub workflow configuration")
	}
	data, err := os.ReadFile(g.PrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("unable to read GitHub App private key")
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("invalid GitHub App private key")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		parsed, parseErr := x509.ParsePKCS8PrivateKey(block.Bytes)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid GitHub App private key")
		}
		var ok bool
		key, ok = parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("GitHub App key must be RSA")
		}
	}
	return &App{baseURL: cfg.HTTP.BaseURL, audience: g.OIDCAudience, appID: g.AppID, installationID: g.InstallationID, repository: url.PathEscape(owner) + "/" + url.PathEscape(repo), repositoryID: id, workflow: url.PathEscape(g.Workflow), ref: g.Ref, key: key,
		http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (a *App) jwt() (string, error) {
	now := time.Now()
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": a.appID})
	if err != nil {
		return "", err
	}
	encoder := base64.RawURLEncoding
	data := encoder.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encoder.EncodeToString(claims)
	sum := sha256.Sum256([]byte(data))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return data + "." + encoder.EncodeToString(sig), nil
}

type APIError struct {
	Status int
}

func (e *APIError) Error() string { return fmt.Sprintf("GitHub API returned HTTP %d", e.Status) }

func (a *App) request(ctx context.Context, method, path, token string, input, output any, expected int) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, body)
	if err != nil {
		return fmt.Errorf("invalid GitHub request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != expected {
		return &APIError{Status: resp.StatusCode}
	}
	if output != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(output); err != nil {
			return fmt.Errorf("invalid GitHub response")
		}
	}
	return nil
}

func (a *App) installationToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && time.Until(a.expires) > time.Minute {
		return a.token, nil
	}
	jwt, err := a.jwt()
	if err != nil {
		return "", err
	}
	var result struct {
		Token   string    `json:"token"`
		Expires time.Time `json:"expires_at"`
	}
	input := map[string]any{"repository_ids": []int64{a.repositoryID}, "permissions": map[string]string{"actions": "write"}}
	if err := a.request(ctx, http.MethodPost, "/app/installations/"+a.installationID+"/access_tokens", jwt, input, &result, http.StatusCreated); err != nil {
		return "", err
	}
	if result.Token == "" || time.Until(result.Expires) <= 0 {
		return "", fmt.Errorf("invalid GitHub installation token")
	}
	a.token, a.expires = result.Token, result.Expires
	return a.token, nil
}

func (a *App) workflowPath() string {
	return "/repos/" + a.repository + "/actions/workflows/" + a.workflow
}

func (a *App) Verify(ctx context.Context) error {
	token, err := a.installationToken(ctx)
	if err != nil {
		return err
	}
	var workflow struct {
		State string `json:"state"`
	}
	if err := a.request(ctx, http.MethodGet, a.workflowPath(), token, nil, &workflow, http.StatusOK); err != nil {
		return err
	}
	if workflow.State != "active" {
		return fmt.Errorf("GitHub execution workflow is not active")
	}
	return nil
}

// Dispatch sends only an opaque execution ID and an allowlisted runner label.
func (a *App) Dispatch(ctx context.Context, id, label, executor string) (int64, error) {
	token, err := a.installationToken(ctx)
	if err != nil {
		return 0, err
	}
	input := map[string]any{"ref": a.ref, "inputs": map[string]string{"execution_id": id, "runner": label, "executor": executor, "foreman_url": a.baseURL, "oidc_audience": a.audience}}
	var result struct {
		ID int64 `json:"workflow_run_id"`
	}
	if err := a.request(ctx, http.MethodPost, a.workflowPath()+"/dispatches", token, input, &result, http.StatusOK); err != nil {
		return 0, err
	}
	if result.ID <= 0 {
		return 0, fmt.Errorf("GitHub dispatch returned no run ID")
	}
	return result.ID, nil
}

type Run struct {
	ID         int64  `json:"id"`
	Title      string `json:"display_title"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Attempt    int    `json:"run_attempt"`
}

func (a *App) FindRun(ctx context.Context, id string, since time.Time) (int64, error) {
	token, err := a.installationToken(ctx)
	if err != nil {
		return 0, err
	}
	for page := 1; ; page++ {
		params := url.Values{"event": {"workflow_dispatch"}, "created": {">=" + since.UTC().Format(time.RFC3339)}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		var result struct {
			Runs []Run `json:"workflow_runs"`
		}
		if err := a.request(ctx, http.MethodGet, a.workflowPath()+"/runs?"+params.Encode(), token, nil, &result, http.StatusOK); err != nil {
			return 0, err
		}
		for _, run := range result.Runs {
			if run.Title == "Foreman "+id && run.ID > 0 {
				return run.ID, nil
			}
		}
		if len(result.Runs) < 100 {
			return 0, nil
		}
	}
}

func (a *App) Run(ctx context.Context, id int64) (Run, error) {
	token, err := a.installationToken(ctx)
	if err != nil {
		return Run{}, err
	}
	var run Run
	err = a.request(ctx, http.MethodGet, "/repos/"+a.repository+"/actions/runs/"+strconv.FormatInt(id, 10), token, nil, &run, http.StatusOK)
	return run, err
}

func (a *App) Cancel(ctx context.Context, id int64) error {
	token, err := a.installationToken(ctx)
	if err != nil {
		return err
	}
	return a.request(ctx, http.MethodPost, "/repos/"+a.repository+"/actions/runs/"+strconv.FormatInt(id, 10)+"/cancel", token, nil, nil, http.StatusAccepted)
}
