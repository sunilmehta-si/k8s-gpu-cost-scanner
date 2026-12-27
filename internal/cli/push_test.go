package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanPushesMetrics(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	var paths, bodies []string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		paths, bodies = append(paths, r.Method+" "+r.URL.Path), append(bodies, string(b))
		w.WriteHeader(status)
		if status != http.StatusOK {
			io.WriteString(w, "pushed metrics are inconsistent")
		}
	}))
	defer srv.Close()

	// The report still goes where it was going; the metrics go to the Pushgateway as well.
	code, out, errOut := run("scan", "--snapshot", demo, "--pushgateway", srv.URL, "--verbose")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "GPU fleet\n") || !strings.Contains(errOut, `pushed the metrics to `+srv.URL+` as job "gpucost"`) {
		t.Errorf("out:\n%.300s\nerr:\n%s", out, errOut)
	}
	if len(paths) != 1 || paths[0] != "PUT /metrics/job/gpucost" || !strings.Contains(bodies[0], "gpucost_nodes 4\n") ||
		!strings.Contains(bodies[0], "gpucost_waste_gpu_seconds ") || !strings.HasSuffix(bodies[0], "\n") {
		t.Errorf("pushed %v:\n%.400s", paths, bodies)
	}
	// What is pushed is what -o prometheus writes.
	_, metrics, _ := run("scan", "--snapshot", demo, "-o", "prometheus")
	if bodies[0] != metrics {
		t.Errorf("the push differs from -o prometheus")
	}
	if code, _, _ := run("scan", "--snapshot", demo, "--pushgateway", srv.URL, "--pushgateway-job", "prod/gpucost"); code != 0 || paths[1] != "PUT /metrics/job@base64/cHJvZC9ncHVjb3N0" {
		t.Errorf("job with a slash: exit %d, %v", code, paths)
	}

	// A Pushgateway behind basic authentication has its password in the URL: it is not printed.
	withPassword := strings.Replace(srv.URL, "http://", "http://ci:"+"hunter"+"22@", 1)
	if code, _, errOut := run("scan", "--snapshot", demo, "--pushgateway", withPassword, "--verbose"); code != 0 ||
		!strings.Contains(errOut, "pushed the metrics to http://redacted@") || strings.Contains(errOut, "hunter"+"22") {
		t.Errorf("a URL with a password: exit %d: %s", code, errOut)
	}

	// A refused push fails the scan, after the report is written, with the Pushgateway's reason.
	status = http.StatusBadRequest
	code, out, errOut = run("scan", "--snapshot", demo, "--pushgateway", srv.URL)
	if code != 1 || !strings.Contains(out, "GPU fleet\n") || !strings.Contains(errOut, "pushgateway: ") || !strings.Contains(errOut, "400 Bad Request: pushed metrics are inconsistent") {
		t.Errorf("refused push: exit %d\n%s", code, errOut)
	}
	// A URL that cannot be one is a usage error, found before any work.
	before := len(paths)
	if code, out, errOut := run("scan", "--snapshot", demo, "--pushgateway", "pushgateway:9091"); code != 2 || out != "" || !strings.Contains(errOut, "--pushgateway: ") || len(paths) != before {
		t.Errorf("bad URL: exit %d: %s", code, errOut)
	}
}

// --pushgateway-job names the job the metrics are pushed under. Without --pushgateway nothing was pushed, and the
// scan said nothing of it.
func TestPushgatewayJobNeedsAPushgateway(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	for _, args := range [][]string{{"--pushgateway-job", "prod"}, {"--pushgateway", "", "--pushgateway-job", "prod"}} {
		code, out, errOut := run(append([]string{"scan", "--snapshot", demo}, args...)...)
		if code != exitUsage || out != "" || !strings.Contains(errOut, "--pushgateway-job needs --pushgateway: there is nowhere to push to") {
			t.Errorf("%q: exit %d, want %d: %s", args, code, exitUsage, errOut)
		}
	}
}
