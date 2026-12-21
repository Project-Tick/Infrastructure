package execution

import (
	"bytes"
	"slices"
	"strings"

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

// MaskChunk retains an encrypted-at-rest suffix until the next input arrives.
// A literal secret split over two chunks cannot reach the GitLab trace.
func MaskChunk(pending, chunk []byte, values []string, final bool) (output, remainder []byte) {
	all := append(append([]byte(nil), pending...), chunk...)
	longest := 0
	for _, value := range values {
		longest = max(longest, len(value))
	}
	limit := len(all)
	if !final {
		limit = max(0, len(all)-max(0, longest-1))
	}
	pos := 0
	for pos < limit {
		matched := false
		for _, value := range values {
			if value != "" && bytes.HasPrefix(all[pos:], []byte(value)) {
				output = append(output, "[MASKED]"...)
				pos += len(value)
				matched = true
				break
			}
		}
		if !matched {
			output = append(output, all[pos])
			pos++
		}
	}
	return output, all[pos:]
}
