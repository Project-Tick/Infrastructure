package execution

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"

	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
)

// PayloadCipher encrypts coordinator credentials and job data before storage.
// The execution ID is authenticated as associated data to prevent swapping rows.
type PayloadCipher struct {
	aead cipher.AEAD
}

func NewPayloadCipher(encodedKey string) (*PayloadCipher, error) {
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("invalid execution payload key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &PayloadCipher{aead: aead}, nil
}

type storedPayload struct {
	*spec.Job
	// The upstream Inputs type contains an evaluator and has no JSON
	// marshaler. Jobs with inputs are rejected before execution.
	Inputs      []spec.JobInput `json:"inputs"`
	Run         string          `json:"run,omitempty"`
	ScopedToken string          `json:"manager_scoped_token"`
}

func (c *PayloadCipher) Seal(id string, job *spec.Job) ([]byte, error) {
	var run string
	if len(job.Run) > 0 {
		encoded, err := json.Marshal(job.Run)
		if err != nil {
			return nil, fmt.Errorf("could not encode job")
		}
		run = string(encoded)
	}
	body, err := json.Marshal(storedPayload{Job: job, Run: run, ScopedToken: job.JobScopedRunnerToken})
	if err != nil {
		return nil, fmt.Errorf("could not encode job")
	}
	return c.aead.Seal(nil, nil, body, []byte(id)), nil
}

func (c *PayloadCipher) Open(id string, encrypted []byte) (*spec.Job, error) {
	body, err := c.aead.Open(nil, nil, encrypted, []byte(id))
	if err != nil {
		return nil, fmt.Errorf("execution payload authentication failed")
	}
	var payload storedPayload
	if err := json.Unmarshal(body, &payload); err != nil || payload.Job == nil {
		return nil, fmt.Errorf("invalid execution payload")
	}
	payload.Job.JobScopedRunnerToken = payload.ScopedToken
	// The embedded job's Run is shadowed by the string field above.
	if payload.Run != "" {
		encoded, err := json.Marshal(payload.Run)
		if err != nil || json.Unmarshal(encoded, &payload.Job.Run) != nil {
			return nil, fmt.Errorf("invalid execution run steps")
		}
	}
	return payload.Job, nil
}

func NewID() string {
	var value [24]byte
	rand.Read(value[:])
	return base64.RawURLEncoding.EncodeToString(value[:])
}

func (c *PayloadCipher) SealTrace(id string, data []byte) []byte {
	return c.aead.Seal(nil, nil, data, []byte(id+"/trace"))
}

func (c *PayloadCipher) OpenTrace(id string, data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	return c.aead.Open(nil, nil, data, []byte(id+"/trace"))
}
