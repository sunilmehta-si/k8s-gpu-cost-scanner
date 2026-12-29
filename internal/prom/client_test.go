package prom

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func server(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c, err := New(ts.URL+"/prom", WithRetries(2, time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestQueryVector(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/prom/api/v1/query" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if got := r.PostForm.Get("query"); got != `up{job="x"}` {
			t.Errorf("query = %q", got)
		}
		if got := r.PostForm.Get("time"); got != "1700000000.5" {
			t.Errorf("time = %q", got)
		}
		w.Write([]byte(`{"status":"success","warnings":["w1"],"data":{"resultType":"vector","result":[
			{"metric":{"pod":"b"},"value":[1700000000.5,"2"]},
			{"metric":{"pod":"a"},"value":[1700000000.5,"NaN"]},
			{"metric":{},"value":[1700000000.5,"+Inf"]}]}}`))
	})
	got, warnings, err := c.Query(context.Background(), `up{job="x"}`, time.UnixMilli(1700000000500))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || warnings[0] != "w1" {
		t.Errorf("warnings = %v", warnings)
	}
	if len(got) != 3 {
		t.Fatalf("got %d samples", len(got))
	}
	// Sorted by label key: {pod="a"} < {pod="b"} < {}.
	if !math.IsNaN(got[0].Value) || got[1].Value != 2 || !math.IsInf(got[2].Value, 1) {
		t.Errorf("values = %v", got)
	}
	if got[1].Labels["pod"] != "b" || len(got[2].Labels) != 0 {
		t.Errorf("labels = %v", got)
	}
}

func TestQueryScalar(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"success","data":{"resultType":"scalar","result":[1700000000,"3.5"]}}`))
	})
	got, _, err := c.Query(context.Background(), "3.5", time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Value != 3.5 || len(got[0].Labels) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestQueryRange(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.URL.Path != "/prom/api/v1/query_range" {
			t.Errorf("path = %s", r.URL.Path)
		}
		for k, want := range map[string]string{"start": "1700000000", "end": "1700000600", "step": "300"} {
			if got := r.PostForm.Get(k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[
			{"metric":{"gpu":"1"},"values":[[1700000000,"0.5"],[1700000300,"0.25"]]},
			{"metric":{"gpu":"0"},"values":[[1700000000,"1"]]}]}}`))
	})
	got, _, err := c.QueryRange(context.Background(), "x", time.Unix(1700000000, 0), time.Unix(1700000600, 0), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Labels["gpu"] != "0" {
		t.Fatalf("got %v", got)
	}
	want := []Point{{T: 1700000000000, V: 0.5}, {T: 1700000300000, V: 0.25}}
	if len(got[1].Points) != 2 || got[1].Points[0] != want[0] || got[1].Points[1] != want[1] {
		t.Errorf("points = %v", got[1].Points)
	}
}

func TestQueryRangeArguments(t *testing.T) {
	c, _ := New("http://example.invalid")
	now := time.Now()
	if _, _, err := c.QueryRange(context.Background(), "x", now, now.Add(time.Hour), 0); err == nil {
		t.Error("zero step accepted")
	}
	if _, _, err := c.QueryRange(context.Background(), "x", now, now, time.Minute); err == nil {
		t.Error("empty range accepted")
	}
}

func TestAPIErrorIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"parse error at char 3"}`))
	})
	_, _, err := c.Query(context.Background(), "up{", time.Now())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Type != "bad_data" || !strings.Contains(err.Error(), "parse error") {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", calls.Load())
	}
}

func TestTransientErrorIsRetried(t *testing.T) {
	var calls atomic.Int32
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"status":"error","errorType":"unavailable","error":"busy"}`))
			return
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	})
	got, _, err := c.Query(context.Background(), "up", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 || calls.Load() != 3 {
		t.Errorf("got %v after %d calls", got, calls.Load())
	}
}

func TestNonJSONErrorKeepsStatus(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("forbidden by proxy"))
	})
	_, _, err := c.Query(context.Background(), "up", time.Now())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != 403 || !strings.Contains(apiErr.Message, "forbidden by proxy") {
		t.Fatalf("err = %v", err)
	}
}

// A gateway in front of Prometheus refuses in its own JSON, not the API's: Amazon Managed Prometheus and an API
// gateway answer {"message": "..."}. It parses, has no status and no error field, and the reason was dropped:
// the scan failed with "prometheus: HTTP 403: " and nothing after it.
func TestJSONErrorOfAnotherShapeKeepsItsReason(t *testing.T) {
	status, body := http.StatusForbidden, `{"message":"The security token included in the request is invalid"}`
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(body))
	})
	_, _, err := c.Query(context.Background(), "up", time.Unix(0, 0))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != 403 || !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "security token included in the request is invalid") {
		t.Errorf("403: %v", err)
	}
	// JSON that is no answer of the API at all, with a 200: said too, and not taken for an empty result.
	status, body = http.StatusOK, `{"ok":true}`
	if _, _, err := c.Query(context.Background(), "up", time.Unix(0, 0)); err == nil || !strings.Contains(err.Error(), `{"ok":true}`) {
		t.Errorf("200 with another JSON: %v", err)
	}
	// The API's own error is reported as before.
	status, body = http.StatusUnprocessableEntity, `{"status":"error","errorType":"execution","error":"query timed out"}`
	if _, _, err := c.Query(context.Background(), "up", time.Unix(0, 0)); err == nil || err.Error() != "prometheus: execution: query timed out" {
		t.Errorf("422: %v", err)
	}
}

func TestNewRejectsBadURLs(t *testing.T) {
	for _, u := range []string{"prometheus:9090", "ftp://x", "http://", ""} {
		if _, err := New(u); err == nil {
			t.Errorf("New(%q) accepted", u)
		}
	}
}

func TestRedact(t *testing.T) {
	if got := Redact("https://user:secret@prom.example/x"); strings.Contains(got, "secret") {
		t.Errorf("Redact kept the password: %s", got)
	}
	c, _ := New("https://user:secret@prom.example")
	if strings.Contains(c.URL(), "secret") {
		t.Errorf("URL() kept the password: %s", c.URL())
	}
}

// The query a server's URL carries goes with every request, and a gateway that wants a key there gets one: it is a
// credential like the password, and it stood in the report's source line, the snapshot and every error.
func TestRedactHidesAKeyInTheQuery(t *testing.T) {
	secret := "s3cr" + "et"
	for raw, want := range map[string]string{
		"https://prom.example/x?token=" + secret:                         "https://prom.example/x?token=redacted",
		"https://prom.example/x?dedup=true&api_key=" + secret + "&a=b#c": "https://prom.example/x?dedup=true&api_key=redacted&a=b#c",
		"https://prom.example/x?key=" + secret:                           "https://prom.example/x?key=redacted",
		"https://u:p@prom.example/x?X-Amz-Signature=" + secret:           "https://redacted@prom.example/x?X-Amz-Signature=redacted",
		"prom.example/x?access_token=" + secret:                          "prom.example/x?access_token=redacted",
		"https://prom.example/x?monkey=banana&dedup=true":                "https://prom.example/x?monkey=banana&dedup=true",
	} {
		if got := Redact(raw); got != want {
			t.Errorf("Redact(%q) = %q, want %q", raw, got, want)
		}
	}
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != secret {
			t.Errorf("the request lost the key: %s", r.URL)
		}
		panic(http.ErrAbortHandler)
	})
	c.base.RawQuery = "token=" + secret
	if _, _, err := c.LabelValues(context.Background(), "__name__", nil, time.Unix(0, 0), time.Unix(60, 0)); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("err = %v", err)
	}
	if strings.Contains(c.URL(), secret) {
		t.Errorf("URL() kept the key: %s", c.URL())
	}
}

// A URL that cannot be read is refused, and the refusal goes to the terminal and the job's log: it must not carry
// the password. One read from a secret often ends in a line feed, which net/url refuses with the whole URL in its
// error; one without its scheme is not read as a URL with a user at all.
func TestNewRefusesBadURLWithoutItsPassword(t *testing.T) {
	password := "hunter" + "22"
	for _, raw := range []string{
		"https://user:" + password + "@prom.example\n",
		"https://user:" + password + "@prom.example/%zz",
		" https://user:" + password + "@prom.example",
		"user:" + password + "@prom.example:9090",
		"ftp://user:" + password + "@prom.example",
		"https://user:" + password + "@",
	} {
		_, err := New(raw)
		if err == nil {
			t.Errorf("New(%q) accepted", raw)
			continue
		}
		if strings.Contains(err.Error(), password) {
			t.Errorf("New(%q): the error carries the password: %v", raw, err)
		}
		if !strings.Contains(err.Error(), "prom.example") && !strings.HasSuffix(raw, "@") {
			t.Errorf("New(%q): the error does not say which URL: %v", raw, err)
		}
		if got := Redact(raw); strings.Contains(got, password) {
			t.Errorf("Redact(%q) kept the password: %s", raw, got)
		}
	}
	// A URL with nobody's password in it is printed as it was given.
	for _, raw := range []string{"http://prom.example:9090/x?a=b@c", "prometheus:9090", "not a url", ""} {
		if got := Redact(raw); got != raw {
			t.Errorf("Redact(%q) = %q", raw, got)
		}
	}
}

func TestPointJSONRoundTrip(t *testing.T) {
	in := []Point{{T: 1, V: 0.5}, {T: 2, V: math.NaN()}, {T: 3, V: math.Inf(-1)}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `[[1,0.5],[2,"NaN"],[3,"-Inf"]]` {
		t.Errorf("json = %s", b)
	}
	var out []Point
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out[0] != in[0] || !math.IsNaN(out[1].V) || !math.IsInf(out[2].V, -1) {
		t.Errorf("round trip = %v", out)
	}
}

// An instant query answers NaN or an infinity too: avg_over_time over a window with one +Inf sample of OpenCost's
// price is +Inf. JSON has no such numbers, so a sample writes them as the strings a point does, and a snapshot
// that holds one can be saved and read back.
func TestSampleJSONRoundTrip(t *testing.T) {
	in := []Sample{{Labels: Labels{"node": "a"}, Value: 0.5}, {Labels: Labels{"node": "b"}, Value: math.Inf(1)}, {Labels: Labels{}, Value: math.NaN()}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("a sample of +Inf cannot be written: %v", err)
	}
	if string(b) != `[{"labels":{"node":"a"},"value":0.5},{"labels":{"node":"b"},"value":"+Inf"},{"labels":{},"value":"NaN"}]` {
		t.Errorf("json = %s", b)
	}
	var out []Sample
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[0].Value != 0.5 || out[0].Labels["node"] != "a" || !math.IsInf(out[1].Value, 1) || !math.IsNaN(out[2].Value) {
		t.Errorf("round trip = %v", out)
	}
	// What is no number is still refused.
	for _, bad := range []string{`{"labels":{},"value":"many"}`, `{"labels":{},"value":[1]}`, `{"labels":{},"value":true}`} {
		var s Sample
		if err := json.Unmarshal([]byte(bad), &s); err == nil {
			t.Errorf("%s: read as %v", bad, s.Value)
		}
	}
}

func TestLabelsKeyIsSorted(t *testing.T) {
	if got := (Labels{"b": "2", "a": "1"}).Key(); got != `{a="1",b="2"}` {
		t.Errorf("Key = %s", got)
	}
}

func TestLabelValues(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		// Prometheus answers a POST to the label API with 405 Method Not Allowed.
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path != "/prom/api/v1/label/__name__/values" {
			t.Errorf("path = %s", r.URL.Path)
		}
		q := r.URL.Query()
		if got := q["match[]"]; len(got) != 2 || got[0] != `{__name__=~"DCGM_.*"}` {
			t.Errorf("match[] = %v", got)
		}
		if q.Get("start") == "" || q.Get("end") == "" {
			t.Error("start or end missing")
		}
		w.Write([]byte(`{"status":"success","data":["vllm:num_requests_running","DCGM_FI_DEV_GPU_UTIL"]}`))
	})
	got, _, err := c.LabelValues(context.Background(), "__name__", []string{`{__name__=~"DCGM_.*"}`, `{__name__=~"vllm:.*"}`}, time.Unix(0, 0), time.Unix(3600, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "DCGM_FI_DEV_GPU_UTIL" {
		t.Errorf("got %v", got)
	}
}

// The server behind an ingress, reached through a port-forward or by its address, is found by the Host header. The
// HTTP client takes the host from the request and drops a header of that name without a word.
func TestHostHeaderIsSent(t *testing.T) {
	got := ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Host
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer ts.Close()
	c, err := New(ts.URL, WithHeader("host", "prometheus.example"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Query(context.Background(), "up", time.Now()); err != nil || got != "prometheus.example" {
		t.Errorf("Host = %q, err = %v", got, err)
	}
}
