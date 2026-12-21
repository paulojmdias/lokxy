//go:build e2e

package e2e

import (
	"compress/gzip"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func TestHealthEndpoints(t *testing.T) {
	// They report on lokxy itself, so they must not depend on the backends.
	l := startLokxy(t, config(group("dead", deadURL, "none")))

	for _, path := range []string{"/healthy", "/ready"} {
		resp := l.get(t, path)
		require.Equal(t, http.StatusOK, resp.status)
		require.Equal(t, "OK", resp.body)
	}
}

// Grafana's data source test expects exactly one sample with value 2.
func TestGrafanaHealthCheck(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, d.config())

	got := decode[queryResponse](t, l.get(t, "/loki/api/v1/query", "query", "vector(1)+vector(1)", "time", "4000000000"))
	require.Equal(t, "vector", got.Data.ResultType)
	require.Len(t, got.Data.Result, 1)
	require.Equal(t, []any{4.0, "2"}, got.Data.Result[0].Value)
}

func TestBackendFailure(t *testing.T) {
	d := pushDataset(t)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	defer failing.Close()

	healthy := group("one", loki1, d.tenant)
	query := func(t *testing.T, l *lokxy) response {
		t.Helper()
		return l.get(t, "/loki/api/v1/query_range", d.span("query", allLogs)...)
	}
	requirePartial := func(t *testing.T, resp response) queryResponse {
		t.Helper()
		got := decode[queryResponse](t, resp)
		require.Len(t, got.Data.Result, 3, "want only the streams of loki1") // structured metadata splits "shared" in two
		return got
	}

	t.Run("required backend unreachable", func(t *testing.T) {
		resp := query(t, startLokxy(t, config(healthy, group("bad", deadURL, d.tenant))))
		require.Equal(t, http.StatusBadGateway, resp.status)
		require.Equal(t, "bad", resp.header.Get("Failed-Backend"))
	})

	t.Run("required backend error is forwarded", func(t *testing.T) {
		resp := query(t, startLokxy(t, config(healthy, group("bad", failing.URL, d.tenant))))
		require.Equal(t, http.StatusTooManyRequests, resp.status)
		require.Equal(t, "bad", resp.header.Get("Failed-Backend"))
		require.Contains(t, resp.body, "slow down")
	})

	t.Run("invalid query error is forwarded", func(t *testing.T) {
		l := startLokxy(t, d.config())
		resp := l.get(t, "/loki/api/v1/query_range", d.span("query", `{job="e2e"`)...)
		require.Equal(t, http.StatusBadRequest, resp.status)
		require.Contains(t, resp.body, "parse error")
	})

	t.Run("ignore_error", func(t *testing.T) {
		l := startLokxy(t, config(healthy, group("bad", failing.URL, d.tenant, "ignore_error: true")))
		require.Empty(t, requirePartial(t, query(t, l)).Warnings)
		requireMetric(t, l, 1, "lokxy_request_degraded_total", `server_group="bad"`, `outcome="ignored"`)
	})

	t.Run("downgrade_error", func(t *testing.T) {
		l := startLokxy(t, config(healthy, group("bad", failing.URL, d.tenant, "downgrade_error: true")))
		warnings := requirePartial(t, query(t, l)).Warnings
		require.Len(t, warnings, 1)
		require.Contains(t, warnings[0], `"bad"`)
		require.Contains(t, warnings[0], "slow down")
		requireMetric(t, l, 1, "lokxy_request_degraded_total", `server_group="bad"`, `outcome="downgraded"`)
	})

	t.Run("all optional backends fail", func(t *testing.T) {
		resp := query(t, startLokxy(t, config(
			group("bad", deadURL, d.tenant, "ignore_error: true"),
			group("worse", deadURL, d.tenant, "downgrade_error: true"),
		)))
		require.Equal(t, http.StatusBadGateway, resp.status)
	})
}

func requireMetric(t *testing.T, l *lokxy, want float64, name string, labels ...string) {
	t.Helper()
	got, found := l.metric(t, name, labels...)
	require.True(t, found, "no series %s %v", name, labels)
	require.InDelta(t, want, got, 0)
}

func TestRequestMetrics(t *testing.T) {
	d := pushDataset(t)
	l := startLokxy(t, config(group("one", loki1, d.tenant), group("bad", deadURL, d.tenant, "ignore_error: true")))
	require.Equal(t, http.StatusOK, l.get(t, "/loki/api/v1/labels").status)

	path := `path="/loki/api/v1/labels"`
	requireMetric(t, l, 1, "lokxy_request_count_total", path, `server_group="one"`)
	requireMetric(t, l, 1, "lokxy_request_count_total", path, `server_group="bad"`)
	requireMetric(t, l, 1, "lokxy_request_duration_seconds_count", path, `server_group="one"`)
	requireMetric(t, l, 1, "lokxy_request_failures_total", path, `server_group="bad"`)
	_, found := l.metric(t, "lokxy_request_failures_total", `server_group="one"`)
	require.False(t, found, "healthy backend reported a failure")
}

func TestPushReachesEveryBackend(t *testing.T) {
	d := dataset{tenant: newTenant(t), base: baseTime()}
	l := startLokxy(t, d.config())

	resp := request(t, http.MethodPost, l.url+"/loki/api/v1/push", nil, pushBody(t, labels("pushed"), entry{ts: d.base, line: "hello"}))
	require.Equal(t, http.StatusNoContent, resp.status, resp.body)

	for _, loki := range []string{loki1, loki2} {
		got := decode[queryResponse](t, d.direct(t, loki, "/loki/api/v1/query_range", d.span("query", allLogs)...))
		require.Len(t, got.Data.Result, 1)
		require.Equal(t, "hello", got.Data.Result[0].Values[0][1])
	}
}

func TestFallbackRouteGzip(t *testing.T) {
	want := strings.Repeat("build information ", 200)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		_, _ = io.WriteString(gz, want)
	}))
	defer upstream.Close()
	l := startLokxy(t, config(group("one", upstream.URL, "none")))

	// Go's client asks for gzip and decompresses, as browsers and Grafana do.
	resp, err := http.Get(l.url + "/loki/api/v1/status/buildinfo")
	require.NoError(t, err)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, want, string(got))
}

func dialTail(t *testing.T, l *lokxy) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(),
		"ws"+strings.TrimPrefix(l.url, "http")+"/loki/api/v1/tail?"+params("query", allLogs), nil)
	require.NoError(t, err)
	resp.Body.Close()
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestTail(t *testing.T) {
	tenant := newTenant(t)
	l := startLokxy(t, config(group("one", loki1, tenant), group("two", loki2, tenant)))
	conn := dialTail(t, l)

	apps := make(chan string, 100)
	go func() {
		defer close(apps)
		for {
			var msg struct {
				Streams []struct {
					Stream map[string]string `json:"stream"`
				} `json:"streams"`
			}
			if conn.ReadJSON(&msg) != nil {
				return
			}
			for _, s := range msg.Streams {
				apps <- s.Stream["app"]
			}
		}
	}()

	// Push until both tails are connected and have delivered a line.
	seen := map[string]bool{}
	timeout := time.After(30 * time.Second)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for !seen["one"] || !seen["two"] {
		select {
		case <-tick.C:
			push(t, loki1, tenant, labels("one"), entry{ts: time.Now(), line: "from one"})
			push(t, loki2, tenant, labels("two"), entry{ts: time.Now(), line: "from two"})
		case app, ok := <-apps:
			require.True(t, ok, "tail closed early, got lines from %v", seen)
			seen[app] = true
		case <-timeout:
			require.Fail(t, "tail is missing lines", "got lines from %v", seen)
		}
	}
}

func TestTailClientDisconnect(t *testing.T) {
	connected, closed := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		close(connected)
		_, _, _ = conn.ReadMessage() // returns when lokxy closes the connection
		close(closed)
	}))
	defer upstream.Close()
	l := startLokxy(t, config(group("one", upstream.URL, "none")))

	conn := dialTail(t, l)
	waitFor(t, connected, "lokxy did not connect to the backend")
	require.NoError(t, conn.Close())
	waitFor(t, closed, "lokxy kept the backend connection open after the client left")
}

func waitFor(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		require.Fail(t, msg)
	}
}

func TestReload(t *testing.T) {
	d := pushDataset(t)
	before := config(group("one", loki1, d.tenant))
	apps := func(t *testing.T, l *lokxy) []string {
		t.Helper()
		return decode[listResponse](t, l.get(t, "/loki/api/v1/label/app/values", d.span()...)).Data
	}

	for name, tc := range map[string]struct {
		flag    string
		trigger func(*testing.T, *lokxy)
	}{
		"endpoint": {"--enable-lifecycle", func(t *testing.T, l *lokxy) {
			resp := request(t, http.MethodPost, l.url+"/-/reload", nil, nil)
			require.Equal(t, http.StatusOK, resp.status, resp.body)
		}},
		"SIGHUP": {"", func(t *testing.T, l *lokxy) {
			require.NoError(t, l.cmd.Process.Signal(syscall.SIGHUP))
		}},
		"file watch": {"--config.watch", func(*testing.T, *lokxy) {}},
	} {
		t.Run(name, func(t *testing.T) {
			var args []string
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			l := startLokxy(t, before, args...)
			require.Equal(t, []string{"one", "shared"}, apps(t, l))
			if tc.flag == "--config.watch" {
				require.Eventually(t, func() bool {
					return strings.Contains(l.logs(t), "Watching configuration file")
				}, 5*time.Second, 50*time.Millisecond)
			}

			l.writeConfig(t, d.config())
			tc.trigger(t, l)
			require.Eventually(t, func() bool { return len(apps(t, l)) == 3 }, 10*time.Second, 100*time.Millisecond, "new configuration was not applied")
		})
	}

	t.Run("invalid configuration keeps the old one", func(t *testing.T) {
		l := startLokxy(t, before, "--enable-lifecycle")
		requireMetric(t, l, 1, "lokxy_config_last_reload_successful")

		l.writeConfig(t, "server_groups: []\n")
		require.Equal(t, http.StatusInternalServerError, request(t, http.MethodPost, l.url+"/-/reload", nil, nil).status)
		require.Equal(t, []string{"one", "shared"}, apps(t, l))
		requireMetric(t, l, 0, "lokxy_config_last_reload_successful")
	})

	t.Run("endpoint is off by default", func(t *testing.T) {
		l := startLokxy(t, before)
		require.Equal(t, http.StatusForbidden, request(t, http.MethodPost, l.url+"/-/reload", nil, nil).status)
	})

	t.Run("endpoint rejects GET", func(t *testing.T) {
		l := startLokxy(t, before, "--enable-lifecycle")
		require.Equal(t, http.StatusMethodNotAllowed, l.get(t, "/-/reload").status)
	})
}

func TestMutualTLS(t *testing.T) {
	d := pushDataset(t)
	target, err := url.Parse(loki1)
	require.NoError(t, err)
	srv := httptest.NewUnstartedServer(httputil.NewSingleHostReverseProxy(target))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()

	// The server certificate doubles as its own CA and as the client certificate.
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	keyDER, err := x509.MarshalPKCS8PrivateKey(srv.TLS.Certificates[0].PrivateKey)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	require.NoError(t, os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600))

	ca, client := "    ca_file: "+cert, []string{"    cert_file: " + cert, "    key_file: " + key}
	for name, tc := range map[string]struct {
		tls    []string
		status int
	}{
		"trusted CA and client certificate": {append([]string{ca}, client...), http.StatusOK},
		"unknown CA":                        {client, http.StatusBadGateway},
		"no client certificate":             {[]string{ca}, http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLokxy(t, config(group("one", srv.URL, d.tenant, append([]string{"http_client_config:", "  tls_config:"}, tc.tls...)...)))
			resp := l.get(t, "/loki/api/v1/label/app/values", d.span()...)
			require.Equal(t, tc.status, resp.status, resp.body)
			if tc.status == http.StatusOK {
				require.Equal(t, []string{"one", "shared"}, decode[listResponse](t, resp).Data)
			}
		})
	}
}

func TestShutdownFinishesInFlightRequests(t *testing.T) {
	received := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(received)
		time.Sleep(time.Second)
		_, _ = io.WriteString(w, `{"status":"success","data":["slow"]}`)
	}))
	defer upstream.Close()
	l := startLokxy(t, config(group("one", upstream.URL, "none")))

	status := make(chan int, 1)
	go func() {
		resp, err := http.Get(l.url + "/loki/api/v1/labels")
		if err != nil {
			status <- 0
			return
		}
		resp.Body.Close()
		status <- resp.StatusCode
	}()
	waitFor(t, received, "request did not reach the backend")
	require.NoError(t, l.cmd.Process.Signal(syscall.SIGTERM))

	require.Equal(t, http.StatusOK, <-status)
	waitFor(t, l.exited, "lokxy did not exit")
	require.Equal(t, 0, l.cmd.ProcessState.ExitCode())
}

func TestInvalidConfigFailsStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("server_groups: []\n"), 0o600))

	out, err := exec.Command(lokxyBin, "--config="+path, "--bind-addr=127.0.0.1:0", "--metrics-addr=127.0.0.1:0").CombinedOutput()
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Contains(t, string(out), "at least one server group must be configured")
}
