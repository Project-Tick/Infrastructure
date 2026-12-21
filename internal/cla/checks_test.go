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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
)

func TestStatusCheckEditionFallback(t *testing.T) {
	for _, ee := range []bool{true, false} {
		name := "CE"
		if ee {
			name = "EE"
		}
		t.Run(name, func(t *testing.T) {
			var posted bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v4/projects/49/merge_requests/7/status_checks":
					if ee {
						w.Write([]byte(`[{"id":9,"name":"Foreman CLA"}]`))
					} else {
						http.NotFound(w, r)
					}
				case "/api/v4/projects/49/merge_requests/7/status_check_responses":
					if !ee {
						t.Error("EE endpoint used on CE")
					}
					var input map[string]any
					json.NewDecoder(r.Body).Decode(&input)
					if input["status"] != "failed" || input["external_status_check_id"] != float64(9) {
						t.Error("wrong EE response")
					}
					posted = true
					w.WriteHeader(201)
				case "/api/v4/projects/50/statuses/abc":
					if ee {
						t.Error("CE fallback used on EE")
					}
					var input map[string]any
					json.NewDecoder(r.Body).Decode(&input)
					if input["state"] != "failed" || input["name"] != "Foreman CLA" {
						t.Error("wrong CE status")
					}
					posted = true
					w.WriteHeader(201)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			var cfg config.Config
			cfg.GitLab.BaseURL = server.URL
			cfg.GitLab.AdminToken = "test"
			cfg.HTTP.BaseURL = "https://builds.example.test"
			checks := Checks{cfg: cfg, http: server.Client()}
			mode, err := checks.publish(context.Background(), "/projects/49/merge_requests/7", 49, mergeRequest{SHA: "abc", SourceProjectID: 50, SourceBranch: "feature"}, config.CLAPolicy{}, 1)
			if err != nil || !posted {
				t.Fatalf("status publication failed: %v", err)
			}
			if ee && mode != "external_status_check" || !ee && mode != "commit_status" {
				t.Fatal("wrong edition mode")
			}
		})
	}
}

func TestScopedTokenForkNoteFallback(t *testing.T) {
	var posted bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "group-token" {
			t.Error("expected group-scoped API token")
		}
		switch r.URL.Path {
		case "/api/v4/projects/49/merge_requests/7/status_checks":
			http.NotFound(w, r)
		case "/api/v4/projects/50/statuses/abc":
			w.WriteHeader(http.StatusForbidden)
		case "/api/v4/projects/49/merge_requests/7/notes":
			if r.Method == http.MethodGet {
				w.Write([]byte("[]"))
			} else {
				var input map[string]string
				json.NewDecoder(r.Body).Decode(&input)
				if !strings.Contains(input["body"], "require CLA verification") {
					t.Error("missing CLA guidance")
				}
				posted = true
				w.WriteHeader(http.StatusCreated)
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	var cfg config.Config
	cfg.GitLab.BaseURL = server.URL
	cfg.GitLab.APIToken = "group-token"
	cfg.HTTP.BaseURL = "https://foreman.example.test"
	checks := Checks{cfg: cfg, http: server.Client()}
	mode, err := checks.publish(context.Background(), "/projects/49/merge_requests/7", 49, mergeRequest{SHA: "abc", SourceProjectID: 50}, config.CLAPolicy{}, 1)
	if err != nil || !posted || mode != "merge_request_note" {
		t.Fatalf("fork fallback failed: mode=%q posted=%v err=%v", mode, posted, err)
	}
}
