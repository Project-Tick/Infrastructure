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

package execution

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf8"

	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
)

func TestEncryptedPayloadRoundTrip(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	cipher, err := NewPayloadCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	job := &spec.Job{ID: 42, Token: "private-job-token", JobScopedRunnerToken: "manager-only", Variables: spec.Variables{{Key: "SECRET", Value: "private-value", Masked: true}}}
	encrypted, err := cipher.Seal("one", job)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte("private")) {
		t.Fatal("plaintext job credential in ciphertext")
	}
	decoded, err := cipher.Open("one", encrypted)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.ID != job.ID || decoded.Token != job.Token || decoded.JobScopedRunnerToken != job.JobScopedRunnerToken || decoded.Variables[0].Value != "private-value" {
		t.Fatal("job fields not preserved")
	}
	if _, err := cipher.Open("two", encrypted); err == nil {
		t.Fatal("payload accepted for different execution")
	}
}

func TestMaskingAcrossChunks(t *testing.T) {
	values := []string{"secret-value", "secret"}
	var pending, all []byte
	for _, part := range []string{"log sec", "ret-va", "lue then sec", "ret end"} {
		masked, remainder := MaskChunk(pending, []byte(part), values, false)
		all = append(all, masked...)
		pending = remainder
	}
	masked, pending := MaskChunk(pending, nil, values, true)
	all = append(all, masked...)
	if string(all) != "log [MASKED] then [MASKED] end" || len(pending) != 0 {
		t.Fatalf("unexpected masked trace: %q", all)
	}
}

func TestTraceLineBuffering(t *testing.T) {
	values := []string{"secret-value", "secret"}
	steps := []struct {
		chunk string
		want  string
	}{
		{"first line\npar", "first line\n"},
		{"tial sec", ""},
		{"ret-value\r", ""},
		{"\nT\xc3", "partial [MASKED]\r\n"},
		{"\xbcrk\xc3\xa7e\nlast", "Türkçe\n"},
	}
	var pending []byte
	for _, step := range steps {
		var output []byte
		output, pending = MaskChunk(pending, []byte(step.chunk), values, false)
		if string(output) != step.want {
			t.Fatalf("chunk %q: got %q, want %q", step.chunk, output, step.want)
		}
	}
	output, remaining := MaskChunk(pending, nil, values, true)
	if string(output) != "last" || len(remaining) != 0 {
		t.Fatalf("unexpected final output: %q, pending: %q", output, remaining)
	}
}

func TestTraceLongLinePreservesUTF8(t *testing.T) {
	line := strings.Repeat("a", (64<<10)-1) + "€"
	output, pending := MaskChunk(nil, []byte(line[:64<<10]), nil, false)
	if len(output) != 0 {
		t.Fatal("incomplete UTF-8 character was emitted")
	}
	output, pending = MaskChunk(pending, []byte(line[64<<10:]), nil, false)
	if string(output) != line || !utf8.Valid(output) || len(pending) != 0 {
		t.Fatal("long line was not streamed at a complete character boundary")
	}
}

func TestTraceOutputLimit(t *testing.T) {
	chunk := []byte("ab€cd")
	output := LimitTrace(chunk, 0, 4, false)
	if !utf8.Valid(output) || !bytes.HasPrefix(output, []byte("ab\n")) || !bytes.Contains(output, []byte("Job execution will continue")) {
		t.Fatalf("unexpected truncated trace: %q", output)
	}
	if next := LimitTrace([]byte("more"), int64(len(output)), 4, false); len(next) != 0 {
		t.Fatalf("truncation repeated: %q", next)
	}
	footer := []byte("Job succeeded\n")
	if next := LimitTrace(footer, int64(len(output)), 4, true); !bytes.Equal(next, footer) {
		t.Fatalf("final trace lost: %q", next)
	}
}

func TestDockerAuthMasking(t *testing.T) {
	job := &spec.Job{Variables: spec.Variables{{Key: "DOCKER_AUTH_CONFIG", Value: `{"auths":{"registry.example.org":{"auth":"dXNlcjpwYXNzd29yZA==","identitytoken":"identity-secret"}}}`}}}
	output, _ := MaskChunk(nil, []byte("password dXNlcjpwYXNzd29yZA== identity-secret"), MaskedValues(job), true)
	if string(output) != "[MASKED] [MASKED] [MASKED]" {
		t.Fatal("Docker registry credentials leaked into trace")
	}
}
