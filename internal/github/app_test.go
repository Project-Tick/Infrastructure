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
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAppDispatchUsesScopedInstallationToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	app := &App{appID: "1", installationID: "2", repository: "pt/project", repositoryID: 3, workflow: "execute.yml", ref: "main", key: key}
	app.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.Host != "api.github.com" || r.Header.Get("X-GitHub-Api-Version") != apiVersion {
			t.Error("unexpected GitHub API request")
		}
		status, body := http.StatusCreated, `{"token":"temporary-installation-token","expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`
		switch r.URL.Path {
		case "/app/installations/2/access_tokens":
			var input struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.RepositoryIDs) != 1 || input.RepositoryIDs[0] != 3 || input.Permissions["actions"] != "write" {
				t.Error("installation token was not scoped")
			}
			if strings.Count(r.Header.Get("Authorization"), ".") != 2 {
				t.Error("expected app JWT")
			}
		case "/repos/pt/project/actions/workflows/execute.yml/dispatches":
			var input struct {
				Ref    string            `json:"ref"`
				Inputs map[string]string `json:"inputs"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Ref != "main" || len(input.Inputs) != 5 || input.Inputs["execution_id"] != "execution-one" || input.Inputs["runner"] != "ubuntu-latest" {
				t.Error("incorrect workflow input")
			}
			if r.Header.Get("Authorization") != "Bearer temporary-installation-token" {
				t.Error("installation token not used")
			}
			status, body = http.StatusOK, `{"workflow_run_id":77}`
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	id, err := app.Dispatch(context.Background(), "execution-one", "ubuntu-latest", "docker")
	if err != nil || id != 77 || requests != 2 {
		t.Fatalf("dispatch failed: %v", err)
	}
	id, err = app.Dispatch(context.Background(), "execution-one", "ubuntu-latest", "docker")
	if err != nil || id != 77 || requests != 3 {
		t.Fatal("installation access token was not reused")
	}
}
