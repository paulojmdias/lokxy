//go:build e2e_k8s

// Package k8s installs the Helm chart on a kind cluster and checks that lokxy
// works there. It expects the cluster to exist and to have the lokxy:e2e image.
//
// Run with:
//
//	make e2e-k8s-test
package k8s

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	// The tests refuse any other kubeconfig, so they cannot change a real cluster.
	kubeconfig = "/tmp/kube-config-lokxy-e2e-testing"
	chart      = "../../../deployment/helm/lokxy"
)

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), name, args...).CombinedOutput()
	require.NoError(t, err, "%s %s\n%s", name, strings.Join(args, " "), out)
	return string(out)
}

// forward opens a port-forward to a service and returns its local base URL.
func forward(t *testing.T, service string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "kubectl", "port-forward", "svc/"+service, ":3100")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())

	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	addr := regexp.MustCompile(`127\.0\.0\.1:\d+`).FindString(line)
	require.NotEmpty(t, addr, line)
	return "http://" + addr
}

func push(t *testing.T, loki, app string) {
	t.Helper()
	body := fmt.Sprintf(`{"streams":[{"stream":{"app":%q},"values":[["%d","hello"]]}]}`, app, time.Now().UnixNano())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, loki+"/loki/api/v1/push", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Scope-OrgID", "e2e")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

// apps returns the values of the app label as seen through lokxy.
func apps(t *testing.T, lokxy string) []string {
	t.Helper()
	resp, err := http.Get(lokxy + "/loki/api/v1/label/app/values")
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	var got struct {
		Data []string `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &got))
	return got.Data
}

func TestHelmChart(t *testing.T) {
	require.Equal(t, kubeconfig, os.Getenv("KUBECONFIG"), "refusing to run against another cluster, use make e2e-k8s-test")
	t.Cleanup(func() {
		if t.Failed() {
			for _, args := range [][]string{{"get", "pods", "-o", "wide"}, {"logs", "deployment/lokxy", "--tail=100"}} {
				out, _ := exec.Command("kubectl", args...).CombinedOutput()
				t.Logf("kubectl %s\n%s", strings.Join(args, " "), out)
			}
		}
	})

	run(t, "kubectl", "create", "configmap", "loki-config", "--from-file=config.yaml=../testdata/loki.yaml")
	run(t, "kubectl", "apply", "-f", "testdata/loki.yaml")
	for _, loki := range []string{"loki1", "loki2"} {
		run(t, "kubectl", "rollout", "status", "deployment/"+loki, "--timeout=5m")
		push(t, forward(t, loki), loki)
	}

	deploy := func(config string) {
		run(t, "helm", "upgrade", "--install", "lokxy", chart, "-f", "testdata/values.yaml", "--set-file", "config="+config, "--wait", "--timeout=3m")
	}
	pods := func() string {
		return run(t, "kubectl", "get", "pods", "-l", "app.kubernetes.io/name=lokxy",
			"-o", "jsonpath={range .items[*]}{.metadata.name} restarts={.status.containerStatuses[0].restartCount}{end}")
	}

	deploy("testdata/two-backends.yaml")
	lokxy := forward(t, "lokxy")
	require.Equal(t, []string{"loki1", "loki2"}, apps(t, lokxy))

	// The kubelet replaces the mounted file through a symlink swap and can take over a minute to do it.
	before := pods()
	require.Contains(t, before, "restarts=0")
	deploy("testdata/one-backend.yaml")
	require.Eventually(t, func() bool { return len(apps(t, lokxy)) == 1 }, 3*time.Minute, time.Second, "ConfigMap change was not applied")
	require.Equal(t, []string{"loki1"}, apps(t, lokxy))
	require.Equal(t, before, pods(), "the pod was replaced or restarted")
}
