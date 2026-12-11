package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A saved report rendered later is the report the scan would have written in that format: nothing is lost on the
// way through JSON.
func TestRenderMatchesScan(t *testing.T) {
	for _, fleet := range []string{"demo", "servers", "faults"} {
		snap := filepath.Join("..", "..", "testdata", fleet+".snapshot.json.gz")
		args := []string{"--prices", filepath.Join("..", "..", "testdata", "demo.prices.csv"), "--accept", filepath.Join("..", "..", "examples", "accepted.txt"),
			"--carbon-intensity", "385", "--energy-price", "0.12", "--skip-rule", "GPU007"}
		saved := filepath.Join(t.TempDir(), "report.json")
		if code, _, errOut := run(append([]string{"scan", "--snapshot", snap, "-o", "json", "--out", saved}, args...)...); code != 0 {
			t.Fatalf("%s: scan: exit %d: %s", fleet, code, errOut)
		}
		for _, format := range []string{"table", "markdown", "csv", "html", "prometheus", "json"} {
			for _, verbose := range [][]string{nil, {"--verbose"}} {
				_, want, _ := run(append(append([]string{"scan", "--snapshot", snap, "-o", format}, args...), verbose...)...)
				code, got, errOut := run(append([]string{"render", "-o", format}, append(verbose, saved)...)...)
				if code != 0 {
					t.Fatalf("%s: render -o %s: exit %d: %s", fleet, format, code, errOut)
				}
				if string(normalize([]byte(got))) != string(normalize([]byte(want))) {
					t.Errorf("%s: render -o %s %v differs from the scan's own", fleet, format, verbose)
				}
			}
		}
	}
}

func TestRenderErrors(t *testing.T) {
	dir := t.TempDir()
	notReport := filepath.Join(dir, "x.json")
	os.WriteFile(notReport, []byte(`{"findings": []}`), 0o644)
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"render"}, 2, "want one report"},
		{[]string{"render", "a.json", "b.json"}, 2, "want one report"},
		{[]string{"render", "-o", "pdf", notReport}, 2, "want table, json, markdown, csv, html or prometheus"},
		{[]string{"render", filepath.Join(dir, "missing.json")}, 1, "missing.json"},
		{[]string{"render", notReport}, 1, "not a gpucost JSON report"},
	} {
		code, out, errOut := run(c.args...)
		if code != c.code || out != "" || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d, out %q, err %q", c.args, code, out, errOut)
		}
	}
	// --out writes the file and nothing to standard output.
	saved := filepath.Join(dir, "report.json")
	run("scan", "--snapshot", filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz"), "-o", "json", "--out", saved)
	page := filepath.Join(dir, "report.html")
	if code, out, errOut := run("render", "-o", "html", "--out", page, saved); code != 0 || out != "" {
		t.Fatalf("exit %d, out %q: %s", code, out, errOut)
	}
	if b, _ := os.ReadFile(page); !strings.HasPrefix(string(b), "<!DOCTYPE html>") {
		t.Errorf("page = %.80s", b)
	}
}
