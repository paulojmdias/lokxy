package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func loadString(t *testing.T, content string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return LoadConfig(path)
}

func TestLoadConfig_Strict(t *testing.T) {
	const group = "server_groups:\n  - name: a\n    url: http://a\n"

	tests := []struct {
		name    string
		config  string
		wantErr []string
	}{
		{"unknown top-level key", group + "loging: {}\n", []string{"line 4", "loging"}},
		{"unknown server group key", group + "    ignore_eror: true\n", []string{"line 4", "ignore_eror"}},
		{"unknown tls_config key", group + "    http_client_config:\n      tls_config:\n        ca: x\n", []string{"line 6", "field ca not found in type config.TLSConfig"}},
		{"duplicate name", group + "  - name: b\n    url: http://b\n  - name: a\n    url: http://c\n", []string{"server_groups[2]", `"a"`, "server_groups[0]"}},
		{"second document", group + "---\nlogging: {}\n", []string{"single document"}},
		{"empty file", "# nothing here\n", []string{"no documents"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadString(t, tt.config)
			require.Error(t, err)
			for _, want := range tt.wantErr {
				require.ErrorContains(t, err, want)
			}
		})
	}
}

func TestLoadConfig_Anchors(t *testing.T) {
	cfg, err := loadString(t, `server_groups:
  - &base
    name: a
    url: http://a
    timeout: 30
  - <<: *base
    name: b
    url: http://b
`)
	require.NoError(t, err)
	require.Len(t, cfg.ServerGroups, 2)
	require.Equal(t, "b", cfg.ServerGroups[1].Name)
	require.Equal(t, 30, cfg.ServerGroups[1].Timeout)
}

// The configurations people copy must load.
func TestLoadConfig_Examples(t *testing.T) {
	_, err := LoadConfig("../../mixin/play/lokxy/lokxy.yaml")
	require.NoError(t, err)

	pages, err := filepath.Glob("../../docs/*.md")
	require.NoError(t, err)
	block := regexp.MustCompile("(?s)```yaml\n(.*?)```")

	found := 0
	for _, page := range append(pages, "../../README.md") {
		text, err := os.ReadFile(page)
		require.NoError(t, err)
		for _, m := range block.FindAllStringSubmatch(strings.ReplaceAll(string(text), "\r\n", "\n"), -1) {
			if !regexp.MustCompile(`(?m)^server_groups:`).MatchString(m[1]) {
				continue
			}
			found++
			_, err := loadString(t, m[1])
			require.NoError(t, err, "%s:\n%s", page, m[1])
		}
	}
	require.NotZero(t, found)
}
