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
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
)

const maxPackageArchive int64 = 768 << 20
const maxBinarySize int64 = 128 << 20

func Fetch(ctx context.Context, cfg config.Config, destination string, lastJobPath string) (bool, error) {
	if !cfg.Update.Enabled {
		return false, nil
	}
	if cfg.Update.ProjectID <= 0 || cfg.Update.Ref == "" || cfg.Update.Job == "" {
		return false, fmt.Errorf("incomplete updater configuration")
	}
	client := &http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return errors.New("insecure artifact redirect")
		}
		if req.URL.Host != via[0].URL.Host {
			if req.URL.Scheme != "https" {
				return errors.New("insecure artifact redirect")
			}
			req.Header.Del("PRIVATE-TOKEN")
		}
		return nil
	}}
	base := cfg.GitLab.BaseURL + "/api/v4/projects/" + strconv.FormatInt(cfg.Update.ProjectID, 10)
	get := func(endpoint string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		if cfg.GitLab.APIToken != "" {
			req.Header.Set("PRIVATE-TOKEN", cfg.GitLab.APIToken)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("GitLab updater request failed")
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("GitLab updater HTTP %d", resp.StatusCode)
		}
		return resp, nil
	}
	decode := func(endpoint string, value any) error {
		resp, err := get(endpoint)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(value)
	}
	var branch struct {
		Protected bool `json:"protected"`
		Commit    struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := decode(base+"/repository/branches/"+url.PathEscape(cfg.Update.Ref), &branch); err != nil {
		return false, err
	}
	if !branch.Protected || branch.Commit.ID == "" {
		return false, fmt.Errorf("updates require a protected GitLab branch")
	}
	if branch.Commit.ID == cfg.Update.BaselineSHA {
		return false, nil
	}
	params := url.Values{"ref": {cfg.Update.Ref}, "sha": {branch.Commit.ID}, "source": {"push"}, "status": {"success"}, "per_page": {"1"}}
	var pipelines []struct {
		ID int64 `json:"id"`
	}
	if err := decode(base+"/pipelines?"+params.Encode(), &pipelines); err != nil {
		return false, err
	}
	if len(pipelines) == 0 {
		return false, nil
	}
	var jobs []struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	if err := decode(base+"/pipelines/"+strconv.FormatInt(pipelines[0].ID, 10)+"/jobs?scope[]=success&per_page=100", &jobs); err != nil {
		return false, err
	}
	var jobID int64
	for _, job := range jobs {
		if job.Name == cfg.Update.Job && job.Status == "success" {
			jobID = job.ID
			break
		}
	}
	if jobID <= 0 {
		return false, nil
	}
	if lastJobPath != "" {
		if data, err := os.ReadFile(lastJobPath); err == nil && strings.TrimSpace(string(data)) == strconv.FormatInt(jobID, 10) {
			return false, nil
		}
	}

	artifactPath := base + "/jobs/" + strconv.FormatInt(jobID, 10) + "/artifacts"
	if cfg.Update.Mode == "binary" {
		resp, err := get(artifactPath + "/bin/foreman-linux-amd64")
		if err != nil {
			return false, err
		}
		defer resp.Body.Close()
		if err := saveBinary(destination, resp.Body); err != nil {
			return false, err
		}
		// A newer push may have arrived while the binary was downloading.
		// Only activate the artifact while its protected branch is current.
		selectedSHA := branch.Commit.ID
		if err := decode(base+"/repository/branches/"+url.PathEscape(cfg.Update.Ref), &branch); err != nil {
			os.Remove(filepath.Join(destination, "foreman"))
			return false, err
		}
		if !branch.Protected || branch.Commit.ID != selectedSHA {
			os.Remove(filepath.Join(destination, "foreman"))
			return false, nil
		}
		if err := os.WriteFile(filepath.Join(destination, "job-id"), []byte(strconv.FormatInt(jobID, 10)+"\n"), 0600); err != nil {
			return false, err
		}
		return true, nil
	}
	resp, err := get(artifactPath)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	archive, err := os.CreateTemp(destination, ".job-artifacts-")
	if err != nil {
		return false, err
	}
	defer os.Remove(archive.Name())
	n, err := io.Copy(archive, io.LimitReader(resp.Body, maxPackageArchive+1))
	archive.Close()
	if err != nil || n > maxPackageArchive {
		return false, fmt.Errorf("invalid package artifact archive")
	}
	z, err := zip.OpenReader(archive.Name())
	if err != nil {
		return false, fmt.Errorf("invalid package artifact ZIP")
	}
	defer z.Close()
	var selected *zip.File
	for _, entry := range z.File {
		baseName := filepath.Base(entry.Name)
		if strings.HasPrefix(entry.Name, "bin/rpm/") && strings.HasPrefix(baseName, "foreman-") && strings.HasSuffix(baseName, ".x86_64.rpm") && entry.Mode().IsRegular() {
			if selected != nil {
				return false, fmt.Errorf("multiple Foreman RPM artifacts")
			}
			selected = entry
		}
	}
	if selected == nil || selected.UncompressedSize64 > uint64(maxPackageArchive) {
		return false, fmt.Errorf("Foreman RPM artifact not found")
	}
	source, err := selected.Open()
	if err != nil {
		return false, err
	}
	defer source.Close()
	output, err := os.OpenFile(filepath.Join(destination, "foreman.rpm"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false, err
	}
	copied, err := io.Copy(output, io.LimitReader(source, maxPackageArchive+1))
	closeErr := output.Close()
	if err != nil || closeErr != nil || copied > maxPackageArchive || uint64(copied) != selected.UncompressedSize64 {
		return false, fmt.Errorf("could not save RPM")
	}
	if err := os.WriteFile(filepath.Join(destination, "job-id"), []byte(strconv.FormatInt(jobID, 10)+"\n"), 0600); err != nil {
		return false, err
	}
	return true, nil
}

// Download the exact binary artifact from the verified successful push job.
// Reject malformed or unexpected architecture files before handing them to
// the privileged installer.
func saveBinary(destination string, source io.Reader) error {
	path := filepath.Join(destination, "foreman")
	output, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(output, io.LimitReader(source, maxBinarySize+1))
	closeErr := output.Close()
	if err != nil || closeErr != nil || n > maxBinarySize {
		os.Remove(path)
		return fmt.Errorf("could not save Foreman binary")
	}
	binary, err := elf.Open(path)
	if err != nil {
		os.Remove(path)
		return fmt.Errorf("invalid Foreman executable")
	}
	defer binary.Close()
	if binary.Machine != elf.EM_X86_64 || binary.Class != elf.ELFCLASS64 || (binary.Type != elf.ET_EXEC && binary.Type != elf.ET_DYN) {
		os.Remove(path)
		return fmt.Errorf("unsupported Foreman executable")
	}
	return nil
}
