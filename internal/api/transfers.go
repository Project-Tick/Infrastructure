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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"gitlab.com/gitlab-org/gitlab-runner/common"
	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/execution"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/runner/upstream"
)

type TransferCoordinator interface {
	UploadArtifact(*spec.Job, upstream.ArtifactPlan, string, string) (common.UploadState, error)
	DownloadArtifact(spec.Dependency, io.WriteCloser, *bool) common.DownloadState
}

func (a *ExecutionAPI) transferRoutes(r chi.Router) {
	r.Post("/artifacts/{index}/api/v4/jobs/{jobID}/artifacts", a.uploadArtifact)
	r.Get("/dependencies/api/v4/jobs/{jobID}/artifacts", a.downloadArtifact)
	r.Get("/cache/{index}/{alternate}", a.getCache)
	r.Put("/cache/{index}/{alternate}", a.putCache)
}

func (a *ExecutionAPI) helper(w http.ResponseWriter, r *http.Request) (database.Execution, bool) {
	token := r.Header.Get("JOB-TOKEN")
	if token == "" {
		token = bearer(r)
	}
	if len(token) != 32 {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return database.Execution{}, false
	}
	rec, err := a.queries.GetHelperExecution(r.Context(), database.GetHelperExecutionParams{ID: chi.URLParam(r, "id"), HelperTokenHash: digest([]byte(token))})
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return database.Execution{}, false
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(10 * time.Minute))
	_ = controller.SetWriteDeadline(time.Now().Add(11 * time.Minute))
	return rec, true
}

func (runtime runnerRuntime) spoolDirectory() string {
	if runtime.artifactDir != "" {
		return runtime.artifactDir
	}
	return os.TempDir()
}

func spool(dir string, reader io.Reader, max int64) (*os.File, string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, "", err
	}
	file, err := os.CreateTemp(dir, ".incoming-")
	if err != nil {
		return nil, "", err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(reader, max+1))
	if err != nil || n > max {
		file.Close()
		os.Remove(file.Name())
		if err == nil {
			err = fmt.Errorf("transfer exceeds limit")
		}
		return nil, "", err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		os.Remove(file.Name())
		return nil, "", err
	}
	return file, hex.EncodeToString(hash.Sum(nil)), nil
}

func (a *ExecutionAPI) uploadArtifact(w http.ResponseWriter, r *http.Request) {
	rec, ok := a.helper(w, r)
	if !ok {
		return
	}
	runtime, ok := a.runtime(w, rec)
	if !ok {
		return
	}
	if runtime.transfers == nil {
		http.Error(w, "Transfer unavailable", http.StatusServiceUnavailable)
		return
	}
	job, ok := a.job(w, rec)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "jobID"), 10, 64)
	index, indexErr := strconv.Atoi(chi.URLParam(r, "index"))
	plans, planErr := upstream.ArtifactPlansFor(job, upstream.Workspace(rec.Executor, rec.ID), rec.Executor)
	if err != nil || id != job.ID || indexErr != nil || index < 0 || index >= len(plans) || planErr != nil {
		http.Error(w, "Invalid artifact", http.StatusBadRequest)
		return
	}
	plan := plans[index]
	if format := r.URL.Query().Get("artifact_format"); format != "" && format != plan.Format {
		http.Error(w, "Invalid artifact format", http.StatusBadRequest)
		return
	}
	if kind := r.URL.Query().Get("artifact_type"); kind != "" && kind != plan.Type {
		http.Error(w, "Invalid artifact type", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, runtime.maxTransfer+(1<<20))
	reader, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "Invalid artifact body", http.StatusBadRequest)
		return
	}
	part, err := reader.NextPart()
	if err != nil || part.FormName() != "file" || part.FileName() == "" {
		http.Error(w, "Artifact file required", http.StatusBadRequest)
		return
	}
	name := part.FileName()
	if strings.ContainsAny(name, "\r\n\x00") || name == "." || name == ".." || len(name) > 255 {
		http.Error(w, "Invalid artifact name", http.StatusBadRequest)
		return
	}
	file, hash, err := spool(runtime.spoolDirectory(), part, runtime.maxTransfer)
	part.Close()
	if err != nil {
		http.Error(w, "Artifact could not be staged", http.StatusRequestEntityTooLarge)
		return
	}
	defer os.Remove(file.Name())
	file.Close()
	if _, err := reader.NextPart(); err != io.EOF {
		http.Error(w, "Unexpected multipart data", http.StatusBadRequest)
		return
	}
	lock, err := execution.Lock(r.Context(), a.pool, rec.ID)
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	defer lock.Rollback(context.WithoutCancel(r.Context()))
	if _, ok := a.helper(w, r); !ok {
		return
	}
	q := a.queries.WithTx(lock)
	receipt, err := q.GetArtifactReceipt(r.Context(), database.GetArtifactReceiptParams{ExecutionID: rec.ID, ArtifactIndex: int32(index)})
	if err == nil {
		if receipt == hash {
			w.WriteHeader(http.StatusCreated)
		} else {
			http.Error(w, "A different artifact is already uploaded", http.StatusConflict)
		}
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	state, err := runtime.transfers.UploadArtifact(job, plan, name, file.Name())
	if err != nil {
		http.Error(w, "GitLab artifact upload unavailable", http.StatusServiceUnavailable)
		return
	}
	switch state {
	case common.UploadSucceeded:
		if err := q.RecordArtifactReceipt(r.Context(), database.RecordArtifactReceiptParams{ExecutionID: rec.ID, ArtifactIndex: int32(index), Sha256: hash}); err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := lock.Commit(r.Context()); err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
	case common.UploadTooLarge:
		http.Error(w, "GitLab artifact size limit", http.StatusRequestEntityTooLarge)
	case common.UploadForbidden:
		http.Error(w, "GitLab denied artifact", http.StatusForbidden)
	case common.UploadConflict:
		http.Error(w, "GitLab artifact conflict", http.StatusConflict)
	default:
		http.Error(w, "GitLab artifact upload unavailable", http.StatusServiceUnavailable)
	}
}

type limitedFile struct {
	File    *os.File
	limit   int64
	written int64
}

func (f *limitedFile) Write(b []byte) (int, error) {
	if int64(len(b)) > f.limit-f.written {
		return 0, fmt.Errorf("artifact size limit")
	}
	n, err := f.File.Write(b)
	f.written += int64(n)
	return n, err
}

// The upstream client can write artifacts using parallel ranges. Enforce
// the same size limit on random-access writes and on truncation; embedding
// os.File would also allow io.Copy to bypass Write through ReadFrom.
func (f *limitedFile) WriteAt(b []byte, offset int64) (int, error) {
	if offset < 0 || offset > f.limit || int64(len(b)) > f.limit-offset {
		return 0, fmt.Errorf("artifact size limit")
	}
	return f.File.WriteAt(b, offset)
}

func (f *limitedFile) Truncate(size int64) error {
	if size < 0 || size > f.limit {
		return fmt.Errorf("artifact size limit")
	}
	if err := f.File.Truncate(size); err != nil {
		return err
	}
	if size == 0 {
		f.written = 0
		_, err := f.File.Seek(0, io.SeekStart)
		return err
	}
	return nil
}

func (f *limitedFile) Close() error { return f.File.Close() }
func (a *ExecutionAPI) downloadArtifact(w http.ResponseWriter, r *http.Request) {
	rec, ok := a.helper(w, r)
	if !ok {
		return
	}
	runtime, ok := a.runtime(w, rec)
	if !ok {
		return
	}
	if runtime.transfers == nil {
		http.Error(w, "Transfer unavailable", http.StatusServiceUnavailable)
		return
	}
	job, ok := a.job(w, rec)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "jobID"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid dependency", http.StatusBadRequest)
		return
	}
	var dependency *spec.Dependency
	for i := range job.Dependencies {
		d := &job.Dependencies[i]
		if d.ID == id && d.ArtifactsFile.Filename != "" {
			dependency = d
			break
		}
	}
	if dependency == nil {
		http.Error(w, "Dependency unavailable", http.StatusNotFound)
		return
	}
	dir := runtime.spoolDirectory()
	if err := os.MkdirAll(dir, 0700); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	file, err := os.CreateTemp(dir, ".download-")
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()
	var directDownload *bool
	if !upstream.ArtifactDirectDownload(job, upstream.Workspace(rec.Executor, rec.ID), rec.Executor) || r.URL.Query().Get("direct_download") == "false" {
		direct := false
		directDownload = &direct
	} else if r.URL.Query().Get("direct_download") == "true" {
		direct := true
		directDownload = &direct
	}
	state := runtime.transfers.DownloadArtifact(*dependency, &limitedFile{File: file, limit: runtime.maxTransfer}, directDownload)
	if state == common.DownloadNotFound {
		http.Error(w, "Dependency artifact not found", http.StatusNotFound)
		return
	}
	if state != common.DownloadSucceeded {
		http.Error(w, "Dependency unavailable", http.StatusServiceUnavailable)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	info, err := file.Stat()
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "artifacts.zip", info.ModTime(), file)
}

func (a *ExecutionAPI) cachePath(w http.ResponseWriter, r *http.Request, upload bool) (string, runnerRuntime, bool) {
	rec, ok := a.helper(w, r)
	if !ok {
		return "", runnerRuntime{}, false
	}
	runtime, ok := a.runtime(w, rec)
	if !ok {
		return "", runnerRuntime{}, false
	}
	job, ok := a.job(w, rec)
	if !ok {
		return "", runnerRuntime{}, false
	}
	index, err := strconv.Atoi(chi.URLParam(r, "index"))
	alternate, altErr := strconv.Atoi(chi.URLParam(r, "alternate"))
	plans, planErr := upstream.CachePlansFor(job, upstream.Workspace(rec.Executor, rec.ID), rec.Executor)
	if err != nil || altErr != nil || planErr != nil || index < 0 || index >= len(plans) {
		http.Error(w, "Invalid cache", http.StatusBadRequest)
		return "", runnerRuntime{}, false
	}
	plan := plans[index]
	key, ok := plan.StorageKey(alternate)
	if !ok || (!upload && !plan.Pull) || (upload && (!plan.Push || alternate != 0)) {
		http.Error(w, "Cache operation denied", http.StatusForbidden)
		return "", runnerRuntime{}, false
	}
	deadline := time.Now().Add(time.Duration(upstream.CacheRequestTimeout(job, upstream.Workspace(rec.Executor, rec.ID), rec.Executor)) * time.Minute)
	if rec.DeadlineAt.Valid && rec.DeadlineAt.Time.Before(deadline) {
		deadline = rec.DeadlineAt.Time
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline)
	dir := runtime.cacheDir
	if dir == "" {
		dir = "/var/lib/foreman/cache"
	}
	return filepath.Join(dir, key+".zip"), runtime, true
}
func (a *ExecutionAPI) getCache(w http.ResponseWriter, r *http.Request) {
	name, _, ok := a.cachePath(w, r, false)
	if !ok {
		return
	}
	file, err := os.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Cache unavailable", http.StatusServiceUnavailable)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		http.Error(w, "Cache unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "cache.zip", info.ModTime(), file)
}
func (a *ExecutionAPI) putCache(w http.ResponseWriter, r *http.Request) {
	name, runtime, ok := a.cachePath(w, r, true)
	if !ok {
		return
	}
	dir := filepath.Dir(name)
	r.Body = http.MaxBytesReader(w, r.Body, runtime.maxTransfer)
	file, _, err := spool(dir, r.Body, runtime.maxTransfer)
	if err != nil {
		http.Error(w, "Cache exceeds limit or storage unavailable", http.StatusRequestEntityTooLarge)
		return
	}
	defer os.Remove(file.Name())
	file.Close()
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	defer tx.Rollback(context.WithoutCancel(r.Context()))
	if _, err := tx.Exec(r.Context(), "SELECT pg_advisory_xact_lock(31003005)"); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".zip") || entry.Name() == filepath.Base(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			http.Error(w, "Unavailable", http.StatusServiceUnavailable)
			return
		}
		total += info.Size()
	}
	info, err := os.Stat(file.Name())
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	if total+info.Size() > runtime.maxCache {
		http.Error(w, "Cache storage quota exceeded", http.StatusInsufficientStorage)
		return
	}
	if err := os.Rename(file.Name(), name); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// Compile-time contract with the official coordinator adapter.
var _ TransferCoordinator = (*upstream.Coordinator)(nil)
