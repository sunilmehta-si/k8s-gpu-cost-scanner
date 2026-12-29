// Package push sends gpucost's metrics to a Prometheus Pushgateway.
package push

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/prom"
)

// URL is where a job's metrics go on a Pushgateway: BASE/metrics/job/JOB. A job name with a slash in it cannot be
// a path segment, so it goes base64-encoded, as the Pushgateway reads job@base64.
func URL(base, job string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		// net/url's error quotes the URL whole, password and all.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("%q: %w", prom.Redact(base), err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q is not an http or https URL", prom.Redact(base))
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q: a Pushgateway URL has no query or fragment", prom.Redact(base))
	}
	if job == "" {
		return "", fmt.Errorf("the job name is empty")
	}
	segment := url.PathEscape(job)
	label := "job"
	if strings.Contains(job, "/") {
		label, segment = "job@base64", base64.RawURLEncoding.EncodeToString([]byte(job))
	}
	return strings.TrimRight(u.String(), "/") + "/metrics/" + label + "/" + segment, nil
}

// Metrics replaces the job's metrics on the Pushgateway with body, which is in the Prometheus text format. It uses
// PUT, so a finding that is gone from this report is gone from the Pushgateway too.
func Metrics(ctx context.Context, client *http.Client, base, job string, body []byte) error {
	target, err := URL(base, job)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	// A 307 or 308 is followed with the same PUT. For a 301, 302 or 303 the client would send a GET without the metrics,
	// and the answer to that, a login page's 200 for one, says nothing of a push.
	putting := *client
	putting.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.Method != http.MethodPut {
			return http.ErrUseLastResponse
		}
		if client.CheckRedirect != nil {
			return client.CheckRedirect(next, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	resp, err := putting.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if to, lerr := resp.Location(); lerr == nil && resp.StatusCode/100 == 3 {
		return fmt.Errorf("%s answered %s: a redirect to %s, and nothing was pushed: give the Pushgateway's own URL",
			prom.Redact(target), resp.Status, prom.Redact(to.String()))
	}
	// 200 is a push taken; 202 one queued, by a Pushgateway run without its consistency check.
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted {
		return nil
	}
	// The Pushgateway explains a refusal in the body: a metric that collides with another group's, most often.
	// The URL is named without the password of a Pushgateway behind basic authentication.
	why, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if msg := strings.TrimSpace(string(why)); msg != "" {
		return fmt.Errorf("%s answered %s: %s", prom.Redact(target), resp.Status, msg)
	}
	return fmt.Errorf("%s answered %s", prom.Redact(target), resp.Status)
}
