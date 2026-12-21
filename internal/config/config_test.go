package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScopedRunnerProfiles(t *testing.T) {
	const source = `
http:
  address: "127.0.0.1:8080"
  base_url: "https://foreman.example.org"
database:
  url: "postgresql:///foreman"
gitlab:
  base_url: "https://gitlab.com"
runner:
  payload_key: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
runners:
  - enabled: true
    executor: docker
    token: docker-token
    system_id: s_docker
    default_label: ubuntu-latest
    allowed_labels: [ubuntu-latest]
    max_concurrent: 2
  - enabled: true
    executor: windows
    token: windows-token
    system_id: s_windows
    default_label: windows-latest
    allowed_labels: [windows-latest]
    max_concurrent: 1
`
	path := filepath.Join(t.TempDir(), "config.yaml")
	load := func(data string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	cfg, err := load(source)
	if err != nil {
		t.Fatal(err)
	}
	profiles := cfg.EnabledRunners()
	if len(profiles) != 2 || profiles[0].Tag != "foreman" || profiles[1].Tag != "foreman-win32" ||
		len(profiles[0].AllowedProjectIDs) != 0 || cfg.WithRunner(profiles[1]).GitLab.RunnerToken != "windows-token" ||
		cfg.GitHub.OIDCAudience != cfg.HTTP.BaseURL {
		t.Fatal("incorrect independent group runner configuration")
	}
	for _, invalid := range []string{
		strings.ReplaceAll(source, "windows-token", "docker-token"),
		strings.ReplaceAll(source, "windows-latest", "ubuntu-latest"),
		strings.ReplaceAll(source, "s_windows", "s_docker"),
	} {
		if _, err := load(invalid); err == nil {
			t.Fatal("invalid runner profile accepted")
		}
	}
}
