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
	"slices"
	"strings"
	"unicode/utf8"

	"gitlab.com/gitlab-org/gitlab-runner/common/spec"
)

func MaskedValues(job *spec.Job) []string {
	values := append(job.Variables.Masked(), job.Variables.Expand().Masked()...)
	values = append(values, job.Token, job.JobScopedRunnerToken)
	for _, service := range job.Services {
		values = append(values, service.Variables.Masked()...)
		values = append(values, service.Variables.ExpandWith(job.Variables.Expand()).Masked()...)
	}
	for _, credential := range job.Credentials {
		values = append(values, credential.Password)
	}
	for _, dependency := range job.Dependencies {
		values = append(values, dependency.Token)
	}
	// Preserve original full values and also mask individual lines of
	// multiline secrets, as output often formats them line by line.
	for _, value := range slices.Clone(values) {
		values = append(values, strings.Split(value, "\n")...)
	}
	values = slices.DeleteFunc(values, func(value string) bool { return value == "" })
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	return values
}

// MaskChunk retains unfinished lines and potential secret prefixes in an
// encrypted-at-rest suffix. Very long lines are streamed at rune boundaries.
func MaskChunk(pending, chunk []byte, values []string, final bool) (output, remainder []byte) {
	const maxLineBytes = 64 << 10
	all := append(append([]byte(nil), pending...), chunk...)
	pos := 0
	emittedRaw, emittedOutput := 0, 0
scan:
	for pos < len(all) {
		matched := false
		for _, value := range values {
			if value == "" {
				continue
			}
			if bytes.HasPrefix(all[pos:], []byte(value)) {
				output = append(output, "[MASKED]"...)
				pos += len(value)
				matched = true
				break
			}
			if !final && len(all)-pos < len(value) && bytes.HasPrefix([]byte(value), all[pos:]) {
				break scan
			}
		}
		if !matched {
			if !final && !utf8.FullRune(all[pos:]) {
				break
			}
			_, size := utf8.DecodeRune(all[pos:])
			output = append(output, all[pos:pos+size]...)
			pos += size
		}
		// Keep normal lines together on both consoles. Limit buffering for
		// large lines or output without newline characters.
		if output[len(output)-1] == '\n' || pos-emittedRaw >= maxLineBytes || len(output)-emittedOutput >= maxLineBytes {
			emittedRaw, emittedOutput = pos, len(output)
		}
	}
	if final {
		return output, all[pos:]
	}
	return output[:emittedOutput], all[emittedRaw:]
}
