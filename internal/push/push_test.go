package push

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestURL(t *testing.T) {
	for _, c := range []struct{ base, job, want string }{
		{"http://pushgateway.monitoring:9091", "gpucost", "http://pushgateway.monitoring:9091/metrics/job/gpucost"},
		{"http://pushgateway.monitoring:9091/", "gpucost", "http://pushgateway.monitoring:9091/metrics/job/gpucost"},
		{"https://example.test/push/", "gpu cost", "https://example.test/push/metrics/job/gpu%20cost"},
		// A slash cannot be in a path segment: base64, URL alphabet, no padding.
		{"http://pg:9091", "prod/gpucost", "http://pg:9091/metrics/job@base64/cHJvZC9ncHVjb3N0"},
	} {
		got, err := URL(c.base, c.job)
		if err != nil || got != c.want {
			t.Errorf("URL(%q, %q) = %q, %v; want %q", c.base, c.job, got, err, c.want)
		}
	}
	for _, c := range []struct{ base, job string }{
		{"pushgateway:9091", "gpucost"}, {"ftp://pg", "gpucost"}, {"http://", "gpucost"}, {"http://pg:9091?x=1", "gpucost"}, {"http://pg:9091", ""},
	} {
		if got, err := URL(c.base, c.job); err == nil {
			t.Errorf("URL(%q, %q) = %q, want an error", c.base, c.job, got)
		}
	}
}

func TestMetrics(t *testing.T) {
	var method, path, contentType, body string
	status, answer := http.StatusOK, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, contentType, body = r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(b)
		// Nothing gpucost was given for Prometheus goes to the Pushgateway.
		if r.Header.Get("Authorization") != "" {
			t.Errorf("an Authorization header was sent")
		}
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	defer srv.Close()

	metrics := "# TYPE gpucost_nodes gauge\ngpucost_nodes 4\n"
	if err := Metrics(context.Background(), srv.Client(), srv.URL, "gpucost", []byte(metrics)); err != nil {
		t.Fatal(err)
	}
	if method != "PUT" || path != "/metrics/job/gpucost" || !strings.HasPrefix(contentType, "text/plain") || body != metrics {
		t.Errorf("request: %s %s %q %q", method, path, contentType, body)
	}
	status = http.StatusAccepted
	if err := Metrics(context.Background(), srv.Client(), srv.URL, "gpucost", []byte(metrics)); err != nil {
		t.Errorf("202: %v", err)
	}
	// A refusal carries the Pushgateway's own explanation.
	status, answer = http.StatusBadRequest, "pushed metrics are invalid or inconsistent with existing metrics\n"
	err := Metrics(context.Background(), srv.Client(), srv.URL, "gpucost", []byte(metrics))
	if err == nil || !strings.Contains(err.Error(), "400 Bad Request: pushed metrics are invalid") {
		t.Errorf("400: %v", err)
	}
	status, answer = http.StatusBadGateway, ""
	if err := Metrics(context.Background(), srv.Client(), srv.URL, "gpucost", []byte(metrics)); err == nil || !strings.HasSuffix(err.Error(), "answered 502 Bad Gateway") {
		t.Errorf("502: %v", err)
	}
	srv.Close()
	if err := Metrics(context.Background(), http.DefaultClient, srv.URL, "gpucost", []byte(metrics)); err == nil {
		t.Error("a closed Pushgateway is no error")
	}
}
