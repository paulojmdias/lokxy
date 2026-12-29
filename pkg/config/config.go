package config

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"go.yaml.in/yaml/v4"
)

var isReady atomic.Bool

// TransportConfig holds HTTP transport tuning parameters.
// All fields are optional; zero values are replaced with sensible defaults
// in the proxy layer.
type TransportConfig struct {
	DisableKeepAlives     bool          `yaml:"disable_keep_alives"`
	MaxIdleConns          int           `yaml:"max_idle_conns"`
	MaxIdleConnsPerHost   int           `yaml:"max_idle_conns_per_host"`
	IdleConnTimeout       time.Duration `yaml:"idle_conn_timeout"`
	ExpectContinueTimeout time.Duration `yaml:"expect_continue_timeout"`
	ResponseHeaderTimeout time.Duration `yaml:"response_header_timeout"`
	ForceAttemptHTTP2     *bool         `yaml:"force_attempt_http2"`
}

// TLSConfig holds the TLS settings of a backend connection.
type TLSConfig struct {
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify"`
	CAFile             string `yaml:"ca_file"`
	CertFile           string `yaml:"cert_file"`
	KeyFile            string `yaml:"key_file"`
}

// HTTPClientConfig holds the HTTP client settings such as timeouts and TLS configurations
type HTTPClientConfig struct {
	DialTimeout time.Duration   `yaml:"dial_timeout"`
	Transport   TransportConfig `yaml:"transport"`
	TLSConfig   TLSConfig       `yaml:"tls_config"`
}

// ServerGroup represents a single Loki instance configuration
type ServerGroup struct {
	Name             string            `yaml:"name"`
	URL              string            `yaml:"url"`
	Timeout          int               `yaml:"timeout"`
	Headers          map[string]string `yaml:"headers"`
	HTTPClientConfig HTTPClientConfig  `yaml:"http_client_config"` // Add HTTP config

	// MatchLabels lists the values that a label has in this backend. Queries
	// that select none of them are not sent to it.
	MatchLabels map[string][]string `yaml:"match_labels"`

	// IgnoreError makes this server group's response optional: if it fails but
	// other groups succeed, the overall query still succeeds with partial
	// results and no warning is surfaced.
	IgnoreError bool `yaml:"ignore_error"`

	// DowngradeError also makes this server group's response optional, but
	// converts its errors into warnings surfaced on the merged response instead
	// of failing the query. IgnoreError and DowngradeError are mutually
	// exclusive; setting both on the same server group is a configuration error.
	DowngradeError bool `yaml:"downgrade_error"`
}

// LoggerConfig contains the logger configuration details.
type LoggerConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// Config represents the overall proxy configuration
type Config struct {
	ServerGroups []ServerGroup `yaml:"server_groups"`
	Logging      LoggerConfig  `yaml:"logging"`
}

// LoadConfig loads and parses the YAML configuration file. Unknown keys are
// errors, so that a misspelled setting is not silently ignored.
func LoadConfig(configFile string) (*Config, error) {
	data, err := os.ReadFile(configFile)
	if err != nil {
		return nil, err
	}

	var config Config
	err = yaml.Load(data, &config, yaml.WithV3Defaults(), yaml.WithKnownFields())
	if err != nil {
		return nil, err
	}

	// Validate configuration
	if err := config.Validate(); err != nil {
		return nil, err
	}

	return &config, nil
}

// Validate checks if the configuration is valid
func (c *Config) Validate() error {
	if len(c.ServerGroups) == 0 {
		return fmt.Errorf("at least one server group must be configured")
	}

	seen := make(map[string]int, len(c.ServerGroups))
	for i, sg := range c.ServerGroups {
		if sg.Name == "" {
			return fmt.Errorf("server_groups[%d]: name is required", i)
		}
		if first, ok := seen[sg.Name]; ok {
			return fmt.Errorf("server_groups[%d]: name %q is already used by server_groups[%d]", i, sg.Name, first)
		}
		seen[sg.Name] = i
		if sg.URL == "" {
			return fmt.Errorf("server_groups[%d]: url is required", i)
		}
		if sg.IgnoreError && sg.DowngradeError {
			return fmt.Errorf("server_groups[%d]: ignore_error and downgrade_error are mutually exclusive", i)
		}
		if err := validateMatchLabels(sg.MatchLabels); err != nil {
			return fmt.Errorf("server_groups[%d]: %w", i, err)
		}
	}

	return nil
}

func SetReady(ready bool) {
	isReady.Store(ready)
}

func IsReady() bool {
	return isReady.Load()
}
