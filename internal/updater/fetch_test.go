package updater

import (
	"archive/zip"
	"bytes"
	"context"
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
