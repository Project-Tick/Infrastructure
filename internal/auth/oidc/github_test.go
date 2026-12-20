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
