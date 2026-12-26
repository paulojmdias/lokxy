package featuregates

import (
	"bytes"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-kit/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"

	"github.com/paulojmdias/lokxy/pkg/o11y/metrics"
)

func testRegistry() (registry *featuregate.Registry, alpha, beta, stable *featuregate.Gate) {
	registry = featuregate.NewRegistry()
	alpha = registry.MustRegister("test.alpha", featuregate.StageAlpha)
	beta = registry.MustRegister("test.beta", featuregate.StageBeta)
	stable = registry.MustRegister("test.stable", featuregate.StageStable, featuregate.WithRegisterToVersion("v1.0.0"))
	return registry, alpha, beta, stable
}

func TestRegisterFlag(t *testing.T) {
	for list, tt := range map[string]struct {
		alpha, beta bool
		err         string
	}{
		"":                          {beta: true},
		"test.alpha":                {alpha: true, beta: true},
		"+test.alpha":               {alpha: true, beta: true},
		"-test.beta":                {},
		"test.alpha,-test.beta":     {alpha: true},
		" test.alpha , -test.beta,": {alpha: true},
		",,":                        {beta: true},
		"test.stable":               {beta: true},
		"-test.stable":              {beta: true, err: "is stable"},
		"test.other":                {beta: true, err: "valid gates: [test.alpha test.beta test.stable]"},
		"-":                         {beta: true, err: "no such feature gate"},
	} {
		t.Run(list, func(t *testing.T) {
			registry, alpha, beta, stable := testRegistry()
			flags := flag.NewFlagSet("lokxy", flag.ContinueOnError)
			flags.SetOutput(io.Discard)
			RegisterFlag(flags, registry)
			err := flags.Parse([]string{"--feature-gates=" + list})
			if tt.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.err)
			}
			assert.Equal(t, tt.alpha, alpha.IsEnabled())
			assert.Equal(t, tt.beta, beta.IsEnabled())
			assert.True(t, stable.IsEnabled())
		})
	}
}

func TestReport(t *testing.T) {
	provider, err := metrics.Initialize(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(t.Context()) })

	registry, _, _, _ := testRegistry()
	require.NoError(t, set(registry, "test.alpha"))
	var logs bytes.Buffer
	Report(t.Context(), registry, log.NewLogfmtLogger(&logs))

	assert.Equal(t, 1, strings.Count(logs.String(), "\n"), "only the changed gate is logged")
	assert.Contains(t, logs.String(), "gate=test.alpha enabled=true")

	w := httptest.NewRecorder()
	metrics.NewServeMux().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, series := range []string{`gate="test.alpha"`, `stage="alpha"`, `gate="test.beta"`, `gate="test.stable"`} {
		assert.Contains(t, w.Body.String(), series)
	}
	assert.Contains(t, w.Body.String(), "lokxy_feature_gate_enabled{")
}
