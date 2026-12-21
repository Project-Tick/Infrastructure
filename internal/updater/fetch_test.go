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

package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
)

func TestFetchProtectedSuccessfulPackage(t *testing.T) {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	file, err := writer.Create("bin/rpm/foreman-3.0.0-0.1.el10.x86_64.rpm")
	if err != nil {
		t.Fatal(err)
	}
	file.Write([]byte("test RPM"))
	writer.Close()
	downloads := 0
	protected := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/projects/49/repository/branches/main":
			if protected {
				w.Write([]byte(`{"protected":true,"commit":{"id":"abc"}}`))
			} else {
				w.Write([]byte(`{"protected":false,"commit":{"id":"abc"}}`))
			}
		case "/api/v4/projects/49/pipelines":
			if r.URL.Query().Get("sha") != "abc" || r.URL.Query().Get("status") != "success" || r.URL.Query().Get("source") != "push" {
				t.Error("wrong pipeline filter")
			}
			w.Write([]byte(`[{"id":12}]`))
		case "/api/v4/projects/49/pipelines/12/jobs":
			w.Write([]byte(`[{"id":20,"name":"package","status":"success"}]`))
		case "/api/v4/projects/49/jobs/20/artifacts":
			downloads++
			w.Write(archive.Bytes())
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	var cfg config.Config
	cfg.GitLab.BaseURL = server.URL
	cfg.Update.Enabled = true
	cfg.Update.ProjectID = 49
	cfg.Update.Ref = "main"
	cfg.Update.Job = "package"
	dir := t.TempDir()
	found, err := Fetch(context.Background(), cfg, dir, "")
	if err != nil || !found {
		t.Fatalf("fetch failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "foreman.rpm"))
	if err != nil || string(data) != "test RPM" {
		t.Fatal("package content mismatch")
	}
	found, err = Fetch(context.Background(), cfg, t.TempDir(), filepath.Join(dir, "job-id"))
	if err != nil || found || downloads != 1 {
		t.Fatal("already installed job downloaded again")
	}
	protected = false
	if _, err := Fetch(context.Background(), cfg, t.TempDir(), ""); err == nil {
		t.Fatal("unprotected branch permitted")
	}
}

func TestFetchProtectedBinary(t *testing.T) {
	// Minimal ELF64 executable header for the exact artifact download path.
	executable := make([]byte, 64)
	copy(executable, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	binary.LittleEndian.PutUint16(executable[16:], 2)
	binary.LittleEndian.PutUint16(executable[18:], 62)
	binary.LittleEndian.PutUint32(executable[20:], 1)
	binary.LittleEndian.PutUint16(executable[52:], 64)
	binary.LittleEndian.PutUint16(executable[54:], 56)
	binary.LittleEndian.PutUint16(executable[58:], 64)
	downloads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/projects/49/repository/branches/main":
			w.Write([]byte(`{"protected":true,"commit":{"id":"new-sha"}}`))
		case "/api/v4/projects/49/pipelines":
			if r.URL.Query().Get("sha") != "new-sha" || r.URL.Query().Get("source") != "push" || r.URL.Query().Get("status") != "success" {
				t.Error("incorrect pipeline filter")
			}
			w.Write([]byte(`[{"id":12}]`))
		case "/api/v4/projects/49/pipelines/12/jobs":
			w.Write([]byte(`[{"id":20,"name":"build","status":"success"}]`))
		case "/api/v4/projects/49/jobs/20/artifacts/bin/foreman-linux-amd64":
			downloads++
			w.Write(executable)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	var cfg config.Config
	cfg.GitLab.BaseURL = server.URL
	cfg.Update.Enabled = true
	cfg.Update.Mode = "binary"
	cfg.Update.ProjectID = 49
	cfg.Update.Ref = "main"
	cfg.Update.Job = "build"
	cfg.Update.BaselineSHA = "new-sha"
	if found, err := Fetch(context.Background(), cfg, t.TempDir(), ""); err != nil || found || downloads != 0 {
		t.Fatalf("baseline was downloaded: found=%v err=%v downloads=%d", found, err, downloads)
	}
	cfg.Update.BaselineSHA = "old-sha"
	dir := t.TempDir()
	found, err := Fetch(context.Background(), cfg, dir, "")
	if err != nil || !found {
		t.Fatalf("binary fetch: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "foreman"))
	if err != nil || !bytes.Equal(data, executable) {
		t.Fatal("binary content mismatch")
	}
	if found, err := Fetch(context.Background(), cfg, t.TempDir(), filepath.Join(dir, "job-id")); err != nil || found || downloads != 1 {
		t.Fatal("already processed binary downloaded again")
	}
	if err := saveBinary(t.TempDir(), bytes.NewReader([]byte("not ELF"))); err == nil {
		t.Fatal("invalid artifact accepted as executable")
	}
}
