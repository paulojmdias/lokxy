//go:build e2e

// Package e2e runs the real lokxy binary against real Loki containers and
// checks what a client receives. It needs Docker.
//
// Run with:
//
//	make e2e-test
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	// defaultLoki is the Loki version to test when E2E_LOKI is not set.
	defaultLoki = "3.7"
	// deadURL refuses connections.
	deadURL = "http://127.0.0.1:1"
)

var (
	lokxyBin string
	// Base URLs of the two Loki instances shared by all tests.
	loki1, loki2 string
)

func TestMain(m *testing.M) {
	code, err := runSuite(m)
	if err != nil {
		log.Fatal(err)
	}
	os.Exit(code)
}

// lokiImages returns the images of the two Lokis. E2E_LOKI names a version for
// both, or one for each: "3.6", "latest" or "3.5 3.7".
func lokiImages() ([2]string, error) {
	var images [2]string
	versions := strings.Fields(os.Getenv("E2E_LOKI"))
	switch len(versions) {
	case 0:
		versions = []string{defaultLoki, defaultLoki}
	case 1:
		versions = append(versions, versions[0])
	case 2:
	default:
		return images, fmt.Errorf("E2E_LOKI has %d versions, want one or two", len(versions))
	}
	for i, version := range versions {
		if version == "latest" {
			images[i] = "grafana/loki:latest"
			continue
		}
		// A Dockerfile per minor lets Dependabot update each pin on its own.
		pin, err := os.ReadFile(filepath.Join("loki", version, "Dockerfile"))
		if err != nil {
			return images, fmt.Errorf("no pinned image for Loki %q: %w", version, err)
		}
		images[i] = strings.TrimSpace(strings.TrimPrefix(string(pin), "FROM "))
	}
	return images, nil
}

func runSuite(m *testing.M) (int, error) {
	images, err := lokiImages()
	if err != nil {
		return 0, err
	}
	log.Printf("testing against %s and %s", images[0], images[1])

	dir, err := os.MkdirTemp("", "lokxy-e2e")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)

	lokxyBin = filepath.Join(dir, "lokxy")
	build := exec.Command("go", "build", "-o", lokxyBin, "./cmd")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		return 0, fmt.Errorf("build lokxy: %w\n%s", err, out)
	}

	ctx := context.Background()
	var (
		wg         sync.WaitGroup
		containers [2]testcontainers.Container
		errs       [2]error
	)
	for i := range containers {
		wg.Go(func() {
			c, err := testcontainers.Run(
				ctx, images[i],
				testcontainers.WithExposedPorts("3100/tcp"),
				testcontainers.WithFiles(testcontainers.ContainerFile{
					HostFilePath:      filepath.Join("testdata", "loki.yaml"),
					ContainerFilePath: "/etc/loki/config.yaml",
					FileMode:          0o644,
				}),
				testcontainers.WithCmd("-config.file=/etc/loki/config.yaml"),
				testcontainers.WithWaitStrategyAndDeadline(2*time.Minute, wait.ForHTTP("/ready").WithPort("3100/tcp")),
			)
			if c != nil {
				containers[i] = c
			}
			errs[i] = err
		})
	}
	wg.Wait()
	defer func() {
		for _, c := range containers {
			if c != nil {
				_ = testcontainers.TerminateContainer(c)
			}
		}
	}()
	urls := [2]*string{&loki1, &loki2}
	for i, c := range containers {
		if errs[i] != nil {
			return 0, fmt.Errorf("start loki %d: %w", i+1, errs[i])
		}
		if *urls[i], err = c.PortEndpoint(ctx, "3100/tcp", "http"); err != nil {
			return 0, err
		}
	}

	return m.Run(), nil
}

// newTenant returns a Loki tenant unique to this test run, which isolates its data.
func newTenant(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("%s-%d", strings.NewReplacer("/", "-", " ", "-").Replace(t.Name()), time.Now().UnixNano())
}

// baseTime is a recent whole minute that pushed log lines are placed relative to.
func baseTime() time.Time {
	return time.Now().Truncate(time.Minute).Add(-10 * time.Minute)
}

type entry struct {
	ts       time.Time
	line     string
	metadata map[string]string
}

// push writes log lines straight to one Loki, bypassing lokxy.
func push(t *testing.T, loki, tenant string, stream map[string]string, entries ...entry) {
	t.Helper()
	resp := request(t, http.MethodPost, loki+"/loki/api/v1/push", http.Header{"X-Scope-OrgID": {tenant}}, pushBody(t, stream, entries...))
	require.Equal(t, http.StatusNoContent, resp.status, resp.body)
}

func pushBody(t *testing.T, stream map[string]string, entries ...entry) []byte {
	t.Helper()
	values := make([][]any, 0, len(entries))
	for _, e := range entries {
		v := []any{strconv.FormatInt(e.ts.UnixNano(), 10), e.line}
		if e.metadata != nil {
			v = append(v, e.metadata)
		}
		values = append(values, v)
	}
	body, err := json.Marshal(map[string]any{"streams": []any{map[string]any{"stream": stream, "values": values}}})
	require.NoError(t, err)
	return body
}

type response struct {
	status int
	header http.Header
	body   string
}

func request(t *testing.T, method, target string, header http.Header, body []byte) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(body))
	require.NoError(t, err)
	for k, v := range header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return response{status: resp.StatusCode, header: resp.Header, body: string(got)}
}

// params builds a query string from key-value pairs.
func params(kv ...string) string {
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v.Encode()
}

func nanos(ts time.Time) string { return strconv.FormatInt(ts.UnixNano(), 10) }

// group renders one server_groups entry. extra holds additional YAML lines,
// indented relative to the entry.
func group(name, target, tenant string, extra ...string) string {
	s := fmt.Sprintf("  - name: %s\n    url: %s\n    timeout: 10\n    headers:\n      X-Scope-OrgID: %s\n", name, target, tenant)
	if len(extra) > 0 {
		s += "    " + strings.Join(extra, "\n    ") + "\n"
	}
	return s
}

func config(groups ...string) string {
	return "server_groups:\n" + strings.Join(groups, "") + "logging:\n  level: info\n  format: logfmt\n"
}

type lokxy struct {
	url, metricsURL string
	configPath      string
	logPath         string
	cmd             *exec.Cmd
	exited          chan struct{} // closed once cmd has exited
}

// startLokxy runs the lokxy binary with the given configuration until the test ends.
func startLokxy(t *testing.T, cfg string, args ...string) *lokxy {
	t.Helper()
	dir := t.TempDir()
	addr, metricsAddr := freeAddr(t), freeAddr(t)
	l := &lokxy{
		url:        "http://" + addr,
		metricsURL: "http://" + metricsAddr + "/metrics",
		configPath: filepath.Join(dir, "config.yaml"),
		logPath:    filepath.Join(dir, "lokxy.log"),
		exited:     make(chan struct{}),
	}
	l.writeConfig(t, cfg)

	logFile, err := os.Create(l.logPath)
	require.NoError(t, err)
	defer logFile.Close()

	l.cmd = exec.Command(lokxyBin, append([]string{"--config=" + l.configPath, "--bind-addr=" + addr, "--metrics-addr=" + metricsAddr}, args...)...)
	l.cmd.Env = append(os.Environ(), "OTEL_TRACES_EXPORTER=none")
	l.cmd.Stdout, l.cmd.Stderr = logFile, logFile
	require.NoError(t, l.cmd.Start())
	go func() {
		_ = l.cmd.Wait()
		close(l.exited)
	}()
	t.Cleanup(func() {
		_ = l.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-l.exited:
		case <-time.After(20 * time.Second):
			_ = l.cmd.Process.Kill()
			t.Error("lokxy did not exit within 20 seconds of SIGTERM")
		}
		if t.Failed() {
			t.Logf("lokxy logs:\n%s", l.logs(t))
		}
	})

	require.Eventually(t, func() bool {
		resp, err := http.Get(l.url + "/ready")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 15*time.Second, 50*time.Millisecond, "lokxy did not become ready")
	return l
}

func (l *lokxy) writeConfig(t *testing.T, cfg string) {
	t.Helper()
	require.NoError(t, os.WriteFile(l.configPath, []byte(cfg), 0o600))
}

func (l *lokxy) logs(t *testing.T) string {
	t.Helper()
	out, err := os.ReadFile(l.logPath)
	require.NoError(t, err)
	return string(out)
}

func (l *lokxy) get(t *testing.T, path string, kv ...string) response {
	t.Helper()
	return request(t, http.MethodGet, l.url+path+"?"+params(kv...), nil, nil)
}

// metric returns the summed value of every series of name that has all the
// given `label="value"` pairs, and false if there is none.
func (l *lokxy) metric(t *testing.T, name string, labels ...string) (float64, bool) {
	t.Helper()
	var sum float64
	var found bool
next:
	for line := range strings.Lines(request(t, http.MethodGet, l.metricsURL, nil, nil).body) {
		if !strings.HasPrefix(line, name+"{") && !strings.HasPrefix(line, name+" ") {
			continue
		}
		for _, label := range labels {
			if !strings.Contains(line, label) {
				continue next
			}
		}
		fields := strings.Fields(line)
		v, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		require.NoError(t, err)
		sum += v
		found = true
	}
	return sum, found
}

func decode[T any](t *testing.T, resp response) T {
	t.Helper()
	require.Equal(t, http.StatusOK, resp.status, resp.body)
	var v T
	require.NoError(t, json.Unmarshal([]byte(resp.body), &v), resp.body)
	return v
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	return ln.Addr().String()
}
