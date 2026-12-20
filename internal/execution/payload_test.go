package execution

import (
	"bytes"
	"encoding/base64"
	"testing"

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
