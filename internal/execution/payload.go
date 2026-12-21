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
	// The upstream evaluator has no JSON marshaler. Inputs are resolved by
	// the manager before persistence, so only the expanded job is stored.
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
