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

// An ingress that sends http to https, or to a login page, answers with a redirect. The HTTP client follows one for a
// PUT with a GET and no body, and the page it got was taken for a push that went through.
func TestMetricsRefusesARedirectThatDropsThem(t *testing.T) {
	var got []string
	password := "hunter" + "22"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		if r.URL.Path != "/login" {
			http.Redirect(w, r, "/login?token="+password, http.StatusFound)
		}
	}))
	defer srv.Close()
	client := srv.Client()
	err := Metrics(context.Background(), client, srv.URL, "gpucost", []byte("gpucost_nodes 4\n"))
	if err == nil || !strings.Contains(err.Error(), "302 Found: a redirect to ") || !strings.Contains(err.Error(), "/login") || strings.Contains(err.Error(), password) {
		t.Errorf("err = %v", err)
	}
	if len(got) != 1 || got[0] != "PUT /metrics/job/gpucost" {
		t.Errorf("requests = %v", got)
	}
	if client.CheckRedirect != nil {
		t.Error("the caller's client was changed")
	}

	// A 308, the redirect of ingress-nginx to https, repeats the PUT with its body: the push arrives.
	body := ""
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/there/") {
			http.Redirect(w, r, "/there"+r.URL.Path, http.StatusPermanentRedirect)
			return
		}
		b, _ := io.ReadAll(r.Body)
		body = r.Method + " " + string(b)
	}))
	defer moved.Close()
	if err := Metrics(context.Background(), moved.Client(), moved.URL, "gpucost", []byte("gpucost_nodes 4\n")); err != nil || body != "PUT gpucost_nodes 4\n" {
		t.Errorf("308: %v, received %q", err, body)
	}
}

// A Pushgateway behind basic authentication is named with the user and password in its URL, and they go in the
// request. They do not go in what is printed: a refused push is an error on the terminal and in the job's log.
func TestMetricsErrorsDoNotCarryThePassword(t *testing.T) {
	password := "hunter" + "22"
	status, user, sent := http.StatusUnauthorized, "", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, sent, _ = r.BasicAuth()
		w.WriteHeader(status)
		if status != http.StatusOK {
			io.WriteString(w, "no such user")
		}
	}))
	base := strings.Replace(srv.URL, "http://", "http://ci:"+password+"@", 1)
	err := Metrics(context.Background(), srv.Client(), base, "gpucost", nil)
	if err == nil || !strings.Contains(err.Error(), "401 Unauthorized: no such user") {
		t.Fatalf("401: %v", err)
	}
	if user != "ci" || sent != password {
		t.Errorf("the request carried %q and %q, want the URL's user and password", user, sent)
	}
	if strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), strings.TrimPrefix(srv.URL, "http://")+"/metrics/job/gpucost") {
		t.Errorf("the error carries the password, or does not name the Pushgateway: %v", err)
	}
	status = http.StatusBadGateway
	if err := Metrics(context.Background(), srv.Client(), base, "gpucost", nil); err == nil || strings.Contains(err.Error(), password) {
		t.Errorf("502: %v", err)
	}
	srv.Close()
	if err := Metrics(context.Background(), http.DefaultClient, base, "gpucost", nil); err == nil || strings.Contains(err.Error(), password) {
		t.Errorf("closed: %v", err)
	}
	// Nor in the refusal of a URL that cannot be one.
	for _, bad := range []string{"ci:" + password + "@pg:9091", "http://ci:" + password + "@pg:9091\n", "http://ci:" + password + "@pg:9091?x=1", "ftp://ci:" + password + "@pg"} {
		if got, err := URL(bad, "gpucost"); err == nil || strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), "pg") {
			t.Errorf("URL(%q) = %q, %v; want an error that names the URL without the password", bad, got, err)
		}
	}
}
