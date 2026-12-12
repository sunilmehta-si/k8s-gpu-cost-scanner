package cli

import (
	"bytes"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/golden from this run")

// TestDemoGolden scans the synthetic fleet's recording and compares each output format with the committed one.
// Under hack/e2e.sh the recording is fresh from a real Prometheus, so this also checks that recording the same
// metrics again gives the same report.
func TestDemoGolden(t *testing.T) {
	snap := os.Getenv("GPUCOST_E2E_SNAPSHOT")
	if snap == "" {
		snap = filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	}
	prices := filepath.Join("..", "..", "testdata", "demo.prices.csv")
	for _, c := range []struct{ format, file string }{{"table", "demo.txt"}, {"markdown", "demo.md"}, {"json", "demo.json"}, {"csv", "demo.csv"}, {"html", "demo.html"}, {"prometheus", "demo.prom"}} {
		code, out, errOut := run("scan", "--snapshot", snap, "--prices", prices, "-o", c.format, "--verbose")
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", c.format, code, errOut)
		}
		got := normalize([]byte(out))
		path := filepath.Join("..", "..", "testdata", "golden", c.file)
		if *updateGolden {
			os.MkdirAll(filepath.Dir(path), 0o755)
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%v (run go test ./internal/cli -run TestDemoGolden -update-golden)", err)
		}
		if !sameReport(got, want) {
			t.Errorf("%s report differs from %s; if the change is intended, run go test ./internal/cli -run TestDemoGolden -update-golden\n%s", c.format, path, firstDifferences(got, want, 8))
		}
	}
}

// TestDemoGoldenDiff compares the demo fleet's report with the same fleet's a week on, as docs/running.md shows
// it, and checks the comparison against the committed one.
func TestDemoGoldenDiff(t *testing.T) {
	dir := t.TempDir()
	prices := filepath.Join("..", "..", "testdata", "demo.prices.csv")
	var reports []string
	for _, c := range []struct{ env, file string }{{"GPUCOST_E2E_SNAPSHOT", "demo.snapshot.json.gz"}, {"GPUCOST_E2E_LATER_SNAPSHOT", "demo-later.snapshot.json.gz"}} {
		snap := os.Getenv(c.env)
		if snap == "" {
			snap = filepath.Join("..", "..", "testdata", c.file)
		}
		out := filepath.Join(dir, c.file+".json")
		if code, _, errOut := run("scan", "--snapshot", snap, "--prices", prices, "-o", "json", "--out", out); code != 0 {
			t.Fatalf("scan %s: exit %d: %s", c.file, code, errOut)
		}
		reports = append(reports, out)
	}
	for _, c := range []struct{ cmd, format, file string }{
		{"diff", "table", "demo.diff.txt"}, {"diff", "markdown", "demo.diff.md"},
		{"trend", "table", "demo.trend.txt"}, {"trend", "markdown", "demo.trend.md"},
	} {
		code, out, errOut := run(c.cmd, "-o", c.format, reports[0], reports[1])
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", c.cmd, code, errOut)
		}
		got := normalize([]byte(out))
		path := filepath.Join("..", "..", "testdata", "golden", c.file)
		if *updateGolden {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%v (run go test ./internal/cli -run TestDemoGolden -update-golden)", err)
		}
		if !sameReport(got, want) {
			t.Errorf("%s comparison differs from %s; if the change is intended, run go test ./internal/cli -run TestDemoGolden -update-golden", c.format, path)
		}
	}
}

var volatile = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`"generated": "[^"]*"`), `"generated": "GENERATED"`},
	{regexp.MustCompile(`generated \d{4}-\d\d-\d\d \d\d:\d\d [A-Z]+`), `generated GENERATED`},
	{regexp.MustCompile(`http://127\.0\.0\.1:\d+`), `http://prometheus`},
	{regexp.MustCompile(`gpucost (dev|v[0-9][^ "<|]*)`), `gpucost VERSION`},
	{regexp.MustCompile(`gpucost_info\{version="[^"]*"\}`), `gpucost_info{version="VERSION"}`},
}

func normalize(b []byte) []byte {
	for _, v := range volatile {
		b = v.re.ReplaceAll(b, []byte(v.with))
	}
	return b
}

// firstDifferences names the first lines two outputs differ in, so that a failure on another machine can be read
// from its log.
func firstDifferences(got, want []byte, most int) string {
	g, w := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	var b strings.Builder
	for i := 0; i < len(g) || i < len(w); i++ {
		var gl, wl string
		if i < len(g) {
			gl = g[i]
		}
		if i < len(w) {
			wl = w[i]
		}
		if gl == wl {
			continue
		}
		if most--; most < 0 {
			b.WriteString("...\n")
			break
		}
		fmt.Fprintf(&b, "line %d:\n  got  %.300s\n  want %.300s\n", i+1, gl, wl)
	}
	return b.String()
}

// number matches a number as the reports write them in full: JSON and the Prometheus format.
var number = regexp.MustCompile(`-?\d+\.\d+(?:[eE][-+]?\d+)?`)

// sameReport says whether two outputs are the same but for the last digits of their floating-point numbers. Go
// fuses a multiplication and an addition into one instruction on arm64 and not on amd64, so a sum of products can
// differ in its sixteenth digit between a laptop and CI; anything larger, and any other difference, is a change.
func sameReport(got, want []byte) bool {
	if bytes.Equal(got, want) {
		return true
	}
	g, w := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	if len(g) != len(w) {
		return false
	}
	for i := range g {
		if g[i] == w[i] {
			continue
		}
		if number.ReplaceAllString(g[i], "N") != number.ReplaceAllString(w[i], "N") {
			return false
		}
		gn, wn := number.FindAllString(g[i], -1), number.FindAllString(w[i], -1)
		for j := range gn {
			a, _ := strconv.ParseFloat(gn[j], 64)
			b, _ := strconv.ParseFloat(wn[j], 64)
			if math.Abs(a-b) > 1e-12*math.Max(math.Abs(a), math.Abs(b)) {
				return false
			}
		}
	}
	return true
}

func TestSameReport(t *testing.T) {
	for _, c := range []struct {
		got, want string
		same      bool
	}{
		{`"activity": 0.0867833044982699,`, `"activity": 0.08678330449826992,`, true},
		{`gpucost_x{a="b"} 414300.00000000006`, `gpucost_x{a="b"} 414300`, false},
		{`"activity": 0.0867833044982699,`, `"activity": 0.0867833144982699,`, false},
		{`"activity": 0.0867833044982699,`, `"busy": 0.08678330449826992,`, false},
		{`"gpus": 4,`, `"gpus": 5,`, false},
		{"a\nb", "a", false},
		{`$727.41 · 226.3 GPU-hours`, `$727.42 · 226.3 GPU-hours`, false},
	} {
		if got := sameReport([]byte(c.got), []byte(c.want)); got != c.same {
			t.Errorf("sameReport(%q, %q) = %v", c.got, c.want, got)
		}
	}
}
