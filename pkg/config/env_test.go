package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func loadEnvConfig(t *testing.T, content string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return LoadConfig(path)
}

func TestLoadConfig_ExpandsEnv(t *testing.T) {
	t.Setenv("LOKXY_TEST_A", "secret-a")
	t.Setenv("LOKXY_TEST_B", "${LOKXY_TEST_A}: [x]\nurl: other")
	t.Setenv("LOKXY_TEST_EMPTY", "")

	for value, want := range map[string]string{
		"${LOKXY_TEST_A}":                         "secret-a",
		"Bearer ${LOKXY_TEST_A}":                  "Bearer secret-a",
		"${LOKXY_TEST_A}-${LOKXY_TEST_A}":         "secret-a-secret-a",
		"x${LOKXY_TEST_EMPTY}y":                   "xy",
		"$${LOKXY_TEST_A}":                        "${LOKXY_TEST_A}",
		"$LOKXY_TEST_A costs $5 $$ }{":            "$LOKXY_TEST_A costs $5 $$ }{",
		"${LOKXY_TEST_B}":                         "${LOKXY_TEST_A}: [x]\nurl: other", // stays one value, expanded once
		"$${LOKXY_TEST_MISSING}${LOKXY_TEST_A}$$": "${LOKXY_TEST_MISSING}secret-a$$",
	} {
		t.Run(value, func(t *testing.T) {
			config, err := loadEnvConfig(t, "server_groups: [{name: a, url: http://a, headers: {X-Test: '"+value+"'}}]")
			require.NoError(t, err)
			require.Equal(t, map[string]string{"X-Test": want}, config.ServerGroups[0].Headers)
			require.Equal(t, "http://a", config.ServerGroups[0].URL)
		})
	}
}

func TestLoadConfig_ExpandsEnvInEveryTextSetting(t *testing.T) {
	t.Setenv("LOKXY_TEST_A", "v")
	config, err := loadEnvConfig(t, `
server_groups:
  - name: name-${LOKXY_TEST_A}
    url: url-${LOKXY_TEST_A}
    http_client_config:
      transport: {force_attempt_http2: true}
      tls_config:
        ca_file: ca-${LOKXY_TEST_A}
        cert_file: cert-${LOKXY_TEST_A}
        key_file: key-${LOKXY_TEST_A}
logging:
  level: level-${LOKXY_TEST_A}
  format: format-${LOKXY_TEST_A}
`)
	require.NoError(t, err)
	sg := config.ServerGroups[0]
	tls := sg.HTTPClientConfig.TLSConfig
	require.Equal(t,
		[]string{"name-v", "url-v", "ca-v", "cert-v", "key-v", "level-v", "format-v"},
		[]string{sg.Name, sg.URL, tls.CAFile, tls.CertFile, tls.KeyFile, config.Logging.Level, config.Logging.Format})
}

func TestLoadConfig_EnvErrors(t *testing.T) {
	t.Setenv("LOKXY_TEST_A", "secret-a")
	t.Setenv("LOKXY_TEST_EMPTY", "")
	const invalid = "server_groups[0].headers.X-Test: invalid environment variable reference"

	for value, want := range map[string]string{
		"${LOKXY_TEST_A} ${LOKXY_TEST_MISSING}": "server_groups[0].headers.X-Test: environment variable LOKXY_TEST_MISSING is not set",
		"${LOKXY_TEST_MISSING:-default}":        invalid,
		"${LOKXY-TEST}":                         invalid,
		"${1A}":                                 invalid,
		"${}":                                   invalid,
		"${LOKXY_TEST_A} pass${word":            invalid,
	} {
		t.Run(value, func(t *testing.T) {
			_, err := loadEnvConfig(t, "server_groups: [{name: a, url: http://a, headers: {X-Test: '"+value+"'}}]")
			require.ErrorContains(t, err, want)
			require.NotContains(t, err.Error(), "secret-a")
			require.NotContains(t, err.Error(), "word")
		})
	}

	_, err := loadEnvConfig(t, "server_groups: [{name: a, url: '${LOKXY_TEST_EMPTY}'}]")
	require.ErrorContains(t, err, "url is required")
}
