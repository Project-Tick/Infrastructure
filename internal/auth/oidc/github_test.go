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
	"testing"
	"time"
)

func TestGitHubClaimsBinding(t *testing.T) {
	now := time.Now()
	verifier := GitHub{repository: "pt/runner", repositoryID: "123", workflowRef: "pt/runner/.github/workflows/execute.yml@refs/heads/main", ref: "refs/heads/main"}
	valid := Claims{Repository: "pt/runner", RepositoryID: "123", WorkflowRef: verifier.workflowRef, Ref: verifier.ref, EventName: "workflow_dispatch", RunID: "42", RunAttempt: "1", RunnerEnvironment: "github-hosted", JTI: "nonce", IssuedAt: now.Unix(), NotBefore: now.Unix()}
	if err := verifier.validate(valid, 42, now); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Claims){
		"other repository": func(c *Claims) { c.RepositoryID = "999" },
		"other workflow":   func(c *Claims) { c.WorkflowRef = "other" },
		"other run":        func(c *Claims) { c.RunID = "43" },
		"rerun":            func(c *Claims) { c.RunAttempt = "2" },
		"self hosted":      func(c *Claims) { c.RunnerEnvironment = "self-hosted" },
		"expired issuance": func(c *Claims) { c.IssuedAt = now.Add(-30 * time.Minute).Unix() },
	} {
		t.Run(name, func(t *testing.T) {
			bad := valid
			mutate(&bad)
			if verifier.validate(bad, 42, now) == nil {
				t.Fatal("invalid claims accepted")
			}
		})
	}
}
