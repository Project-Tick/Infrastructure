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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
)

type MRArgs struct {
	ProjectID int64  `json:"project_id"`
	IID       int64  `json:"iid"`
	SHA       string `json:"sha"`
}

func (MRArgs) Kind() string                 { return "cla_merge_request" }
func (MRArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{Queue: "cla"} }

type Checks struct {
	pool  *pgxpool.Pool
	cfg   config.Config
	http  *http.Client
	queue *river.Client[pgx.Tx]
}

func NewChecks(pool *pgxpool.Pool, cfg config.Config) (*Checks, error) {
	if len(cfg.CLA.Policies) == 0 {
		return nil, nil
	}
	if (cfg.GitLab.AdminToken == "" && cfg.GitLab.APIToken == "") || cfg.GitLab.WebhookSecret == "" {
		return nil, fmt.Errorf("CLA policies require a GitLab API token and webhook secret")
	}
	for _, policy := range cfg.CLA.Policies {
		if (policy.ProjectID > 0) == (strings.TrimSpace(policy.GroupPath) != "") {
			return nil, fmt.Errorf("each CLA policy must select a project or group")
		}
	}
	c := &Checks{pool: pool, cfg: cfg, http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	workers := river.NewWorkers()
	river.AddWorker(workers, &checkWorker{checks: c})
	queue, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Workers: workers, Queues: map[string]river.QueueConfig{"cla": {MaxWorkers: 2}}, JobTimeout: 5 * time.Minute})
	if err != nil {
		return nil, err
	}
	c.queue = queue
	return c, nil
}
func (c *Checks) Start(ctx context.Context) error { return c.queue.Start(ctx) }
func (c *Checks) Stop(ctx context.Context) error  { return c.queue.Stop(ctx) }
func (c *Checks) Enqueue(ctx context.Context, args MRArgs) error {
	_, err := c.queue.Insert(ctx, args, nil)
	return err
}

type checkWorker struct {
	river.WorkerDefaults[MRArgs]
	checks *Checks
}

func (w *checkWorker) Work(ctx context.Context, job *river.Job[MRArgs]) error {
	return w.checks.Check(ctx, job.Args)
}

func (c *Checks) request(ctx context.Context, method, endpoint string, input, output any) (int, string, error) {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return 0, "", err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.GitLab.BaseURL+"/api/v4"+endpoint, body)
	if err != nil {
		return 0, "", err
	}
	token := c.cfg.GitLab.APIToken
	if token == "" || strings.HasPrefix(endpoint, "/users") {
		token = c.cfg.GitLab.AdminToken
	}
	req.Header.Set("PRIVATE-TOKEN", token)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("GitLab CLA request unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && output != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(output); err != nil {
			return resp.StatusCode, "", fmt.Errorf("invalid GitLab CLA response")
		}
	}
	return resp.StatusCode, resp.Header.Get("X-Next-Page"), nil
}
func (c *Checks) get(ctx context.Context, path string, output any) error {
	status, _, err := c.request(ctx, http.MethodGet, path, nil, output)
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("GitLab CLA HTTP %d", status)
	}
	return nil
}

type mergeRequest struct {
	SHA             string `json:"sha"`
	State           string `json:"state"`
	SourceProjectID int64  `json:"source_project_id"`
	SourceBranch    string `json:"source_branch"`
}
type commit struct {
	AuthorEmail string `json:"author_email"`
	Message     string `json:"message"`
}

var noreply = regexp.MustCompile(`^([0-9]+)-[^@]+@[^@]+$`)
var coauthor = regexp.MustCompile(`(?im)^Co-authored-by:.*<([^<>\r\n]+)>[ \t]*$`)

func (c *Checks) policy(projectID int64, path string) *config.CLAPolicy {
	var group *config.CLAPolicy
	for i := range c.cfg.CLA.Policies {
		p := &c.cfg.CLA.Policies[i]
		if p.ProjectID == projectID {
			return p
		}
		prefix := strings.Trim(p.GroupPath, "/")
		if prefix != "" && strings.HasPrefix(path, prefix+"/") && (group == nil || len(prefix) > len(group.GroupPath)) {
			group = p
		}
	}
	return group
}

func (c *Checks) Check(ctx context.Context, args MRArgs) error {
	if args.ProjectID <= 0 || args.IID <= 0 {
		return fmt.Errorf("invalid CLA merge request")
	}
	projectPath := fmt.Sprintf("/projects/%d", args.ProjectID)
	var project struct {
		Path string `json:"path_with_namespace"`
	}
	if err := c.get(ctx, projectPath, &project); err != nil {
		return err
	}
	policy := c.policy(args.ProjectID, project.Path)
	if policy == nil {
		return nil
	}
	// Serialize checks for a merge request so an old response cannot race a
	// newer webhook or a subsequent signature-based recheck.
	lock, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer lock.Rollback(context.WithoutCancel(ctx))
	if _, err := lock.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,31003006))", fmt.Sprintf("%d/%d", args.ProjectID, args.IID)); err != nil {
		return err
	}
	q := database.New(lock)
	mrPath := projectPath + fmt.Sprintf("/merge_requests/%d", args.IID)
	var mr mergeRequest
	if err := c.get(ctx, mrPath, &mr); err != nil {
		return err
	}
	if mr.State != "opened" || mr.SHA == "" || (args.SHA != "" && args.SHA != mr.SHA) {
		return nil
	}
	emails := map[string]struct{}{}
	for page := 1; page <= 100; page++ {
		var commits []commit
		status, next, err := c.request(ctx, http.MethodGet, mrPath+"/commits?per_page=100&page="+strconv.Itoa(page), nil, &commits)
		if err != nil || status != 200 {
			return fmt.Errorf("GitLab commit authors unavailable")
		}
		for _, item := range commits {
			mail := strings.ToLower(strings.TrimSpace(item.AuthorEmail))
			emails[mail] = struct{}{}
			for _, match := range coauthor.FindAllStringSubmatch(item.Message, -1) {
				emails[strings.ToLower(strings.TrimSpace(match[1]))] = struct{}{}
			}
		}
		if next == "" {
			break
		}
		if page == 100 {
			return fmt.Errorf("merge request commit limit exceeded")
		}
	}
	missing := 0
	if len(emails) == 0 {
		missing = 1
	}
	for email := range emails {
		userID, err := c.resolveAuthor(ctx, email)
		if err != nil {
			return err
		}
		if userID <= 0 {
			missing++
			continue
		}
		if slices.Contains(policy.BypassUserIDs, userID) {
			continue
		}
		signed, err := q.HasActiveICLA(ctx, userID)
		if err != nil {
			return err
		}
		if !signed && policy.CorporateOrganization != "" && slices.Contains(policy.CorporateMemberIDs, userID) {
			signed, err = q.HasActiveCCLA(ctx, policy.CorporateOrganization)
			if err != nil {
				return err
			}
		}
		if !signed {
			missing++
		}
	}
	var latest mergeRequest
	if err := c.get(ctx, mrPath, &latest); err != nil {
		return err
	}
	if latest.SHA != mr.SHA || latest.State != "opened" {
		return nil
	}
	mode, err := c.publish(ctx, mrPath, args.ProjectID, mr, *policy, missing)
	if err != nil {
		return err
	}
	details, _ := json.Marshal(map[string]any{"sha": mr.SHA, "authors": len(emails), "missing": missing, "mode": mode, "passed": missing == 0})
	if err := q.CreateAuditEvent(ctx, database.CreateAuditEventParams{EventType: "cla.mr_checked", Subject: fmt.Sprintf("%d/%d", args.ProjectID, args.IID), Details: details}); err != nil {
		return err
	}
	return lock.Commit(ctx)
}

type gitlabUser struct {
	ID                 int64      `json:"id"`
	State              string     `json:"state"`
	Email              string     `json:"email"`
	PublicEmail        string     `json:"public_email"`
	PrivateCommitEmail string     `json:"private_commit_email"`
	ConfirmedAt        *time.Time `json:"confirmed_at"`
}
type gitlabEmail struct {
	Email       string     `json:"email"`
	ConfirmedAt *time.Time `json:"confirmed_at"`
}

func (c *Checks) resolveAuthor(ctx context.Context, email string) (int64, error) {
	if email == "" || !strings.Contains(email, "@") {
		return 0, nil
	}
	digest := sha256.Sum256([]byte(email))
	match, err := database.New(c.pool).ResolveVerifiedEmail(ctx, digest[:])
	if err != nil {
		return 0, err
	}
	if match.Matches == 1 {
		return match.GitlabID, nil
	}
	if match.Matches > 1 || c.cfg.GitLab.AdminToken == "" {
		return 0, nil
	}
	var candidates []gitlabUser
	// Admin search can find primary/public addresses. Noreply or secondary
	// addresses are accepted only when the actual account confirms them.
	if err := c.get(ctx, "/users?per_page=100&search="+url.QueryEscape(email), &candidates); err != nil {
		return 0, err
	}
	if len(candidates) == 0 {
		if match := noreply.FindStringSubmatch(email); len(match) > 0 {
			var candidate gitlabUser
			status, _, err := c.request(ctx, http.MethodGet, "/users/"+match[1], nil, &candidate)
			if err != nil {
				return 0, err
			}
			if status == 200 && candidate.State == "active" && candidate.PrivateCommitEmail != "" && strings.EqualFold(candidate.PrivateCommitEmail, email) {
				return candidate.ID, nil
			}
		}
	}
	if len(candidates) >= 100 {
		return 0, nil
	}
	var matches []int64
	for _, user := range candidates {
		if user.ID <= 0 || user.State != "active" {
			continue
		}
		if user.ConfirmedAt != nil && strings.EqualFold(user.Email, email) {
			matches = append(matches, user.ID)
			continue
		}
		if user.PrivateCommitEmail != "" && strings.EqualFold(user.PrivateCommitEmail, email) {
			matches = append(matches, user.ID)
			continue
		}
		var addresses []gitlabEmail
		if err := c.get(ctx, fmt.Sprintf("/users/%d/emails", user.ID), &addresses); err != nil {
			return 0, err
		}
		for _, address := range addresses {
			if address.ConfirmedAt != nil && strings.EqualFold(address.Email, email) {
				matches = append(matches, user.ID)
				break
			}
		}
	}
	if len(matches) != 1 {
		return 0, nil
	}
	return matches[0], nil
}

func (c *Checks) publish(ctx context.Context, mrPath string, projectID int64, mr mergeRequest, policy config.CLAPolicy, missing int) (string, error) {
	var checks []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	status, _, err := c.request(ctx, http.MethodGet, mrPath+"/status_checks", nil, &checks)
	if err != nil {
		return "", err
	}
	if status == 200 {
		for _, check := range checks {
			if (policy.ExternalStatusCheckID > 0 && check.ID == policy.ExternalStatusCheckID) || (policy.ExternalStatusCheckID == 0 && check.Name == "Foreman CLA") {
				state := "passed"
				if missing > 0 {
					state = "failed"
				}
				code, _, err := c.request(ctx, http.MethodPost, mrPath+"/status_check_responses", map[string]any{"sha": mr.SHA, "external_status_check_id": check.ID, "status": state}, nil)
				if err != nil || code < 200 || code >= 300 {
					return "", fmt.Errorf("GitLab external status update failed")
				}
				return "external_status_check", nil
			}
		}
	} else if status != 403 && status != 404 {
		return "", fmt.Errorf("GitLab status checks unavailable")
	}
	// Community Edition has no external status checks. Use the source
	// project's commit status, which also works for fork merge requests.
	source := mr.SourceProjectID
	if source <= 0 {
		source = projectID
	}
	state, description := "success", "All commit authors have an accepted CLA"
	if missing > 0 {
		state = "failed"
		description = fmt.Sprintf("%d commit author(s) require CLA verification", missing)
	}
	code, _, err := c.request(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/statuses/%s", source, url.PathEscape(mr.SHA)), map[string]any{"state": state, "name": "Foreman CLA", "description": description, "target_url": c.cfg.HTTP.BaseURL, "ref": mr.SourceBranch}, nil)
	if err != nil {
		return "", err
	}
	if code >= 200 && code < 300 {
		return "commit_status", nil
	}
	if code != 403 && code != 404 {
		return "", fmt.Errorf("GitLab commit status update failed")
	}
	// A target-group token may have no write access to a contributor's fork.
	// Publish an informational target MR note in that case.
	const marker = "<!-- foreman-cla -->"
	body := fmt.Sprintf("%s\n**Foreman CLA** — %s.\n\nCommit: `%s`\n\n[Review and sign the CLA](%s)", marker, description, mr.SHA, c.cfg.HTTP.BaseURL)
	for page := 1; page <= 100; page++ {
		var notes []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
		}
		status, next, err := c.request(ctx, http.MethodGet, mrPath+"/notes?per_page=100&page="+strconv.Itoa(page), nil, &notes)
		if err != nil || status != 200 {
			return "", fmt.Errorf("GitLab MR notes unavailable")
		}
		for _, note := range notes {
			if strings.HasPrefix(note.Body, marker) {
				status, _, err := c.request(ctx, http.MethodPut, mrPath+"/notes/"+strconv.FormatInt(note.ID, 10), map[string]string{"body": body}, nil)
				if err == nil && status >= 200 && status < 300 {
					return "merge_request_note", nil
				}
				// A different user can write the marker, but cannot prevent
				// the integration from publishing its own note.
				if err != nil || (status != 403 && status != 404) {
					return "", fmt.Errorf("GitLab MR note update failed")
				}
			}
		}
		if next == "" {
			break
		}
	}
	status, _, err = c.request(ctx, http.MethodPost, mrPath+"/notes", map[string]string{"body": body}, nil)
	if err != nil || status < 200 || status >= 300 {
		return "", fmt.Errorf("GitLab MR note creation failed")
	}
	return "merge_request_note", nil
}
