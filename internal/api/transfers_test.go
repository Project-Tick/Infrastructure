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
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArtifactDownloadSizeLimit(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "artifact"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	limited := &limitedFile{File: file, limit: 4}
	// Hide strings.Reader's WriterTo so io.Copy would use a promoted
	// os.File.ReadFrom if the wrapper exposed it.
	reader := struct{ io.Reader }{strings.NewReader("12345")}
	if _, err := io.Copy(limited, reader); err == nil {
		t.Fatal("streaming copy exceeded the artifact limit")
	}
	if _, err := limited.WriteAt([]byte("12"), 3); err == nil {
		t.Fatal("range write exceeded the artifact limit")
	}
	if err := limited.Truncate(5); err == nil {
		t.Fatal("truncate exceeded the artifact limit")
	}
	if err := limited.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if _, err := limited.Write([]byte("1234")); err != nil {
		t.Fatal(err)
	}
}
