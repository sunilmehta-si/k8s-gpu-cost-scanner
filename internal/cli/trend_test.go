package cli

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/report"
)

// demoReports scans the recordings of the demo fleet and of the same fleet a week on into JSON.
func demoReports(t *testing.T) (first, later string) {
	t.Helper()
	dir := t.TempDir()
	first, later = filepath.Join(dir, "first.json"), filepath.Join(dir, "later.json")
	for path, snap := range map[string]string{first: "demo.snapshot.json.gz", later: "demo-later.snapshot.json.gz"} {
		code, _, errOut := run("scan", "--snapshot", filepath.Join("..", "..", "testdata", snap), "--prices", filepath.Join("..", "..", "testdata", "demo.prices.csv"), "-o", "json", "--out", path)
		if code != 0 {
			t.Fatalf("scan %s: exit %d: %s", snap, code, errOut)
		}
	}
	return first, later
}

// The demo fleet and the same fleet a week on: its owners fixed three findings and removed no node, so the waste
// a day is what it was and has moved to the GPUs no pod requests.
func TestTrend(t *testing.T) {
	first, later := demoReports(t)
	// In either order: the reports are lined up by their windows.
	for _, args := range [][]string{{"trend", first, later}, {"trend", later, first}} {
		code, out, errOut := run(args...)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errOut)
		}
		for _, want := range []string{
			"gpucost trend · 2 reports · 2026-11-01 to 2026-11-08 · ",
			"  Waste a day   ██  226.3 → 226.3 GPU-hours (0.0) · $727.41 → $727.41 ($0.00)\n",
			"  Wasted        44.8% → 44.8% of the GPU-hours offered\n",
			"  GPU004  GPUs no pod requested                    43.9   188.4   +144.5\n",
			"  GPU005  More replicas than the peak load needed  96.3   0.0     -96.3\n",
			"Standing findings (5 in the latest report, 4 of them in every report)\n",
			"  HIGH   GPU004 GPUs no pod requested · node/gpu-h100-b\n         2 reports, since 2026-11-01 · 164.3 GPU-hours now · 208.2 in all ($833.00)\n",
			"  HIGH   GPU004 GPUs no pod requested · node/gpu-l4-a\n         1 report, since 2026-11-08 · 24.1 GPU-hours now ($16.86)\n",
			"Resolved since the first report: 3 findings, 144.5 GPU-hours a day then.\n",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%v lacks %q\n%s", args[1:], want, out)
			}
		}
		if strings.Contains(out, "Notes") {
			t.Errorf("two reports of one fleet, one tool and one length, yet notes:\n%s", out)
		}
	}
}

func TestTrendFormatsAndOut(t *testing.T) {
	first, later := demoReports(t)
	code, out, _ := run("trend", "-o", "markdown", first, later)
	if code != 0 || !strings.Contains(out, "## gpucost trend") || !strings.Contains(out, "| Waste a day | 226.3 → 226.3 GPU-hours (0.0)") {
		t.Errorf("markdown: exit %d\n%s", code, out)
	}
	code, out, _ = run("trend", "-o", "csv", first, later)
	if lines := strings.Split(strings.TrimSpace(out), "\n"); code != 0 || len(lines) != 3 || !strings.HasPrefix(lines[1], "2026-11-01T00:00:00Z,24.0000,4,11,") {
		t.Errorf("csv: exit %d\n%s", code, out)
	}
	path := filepath.Join(t.TempDir(), "trend.json")
	code, out, errOut := run("trend", "-o", "json", "--out", path, first, later)
	if code != 0 || out != "" {
		t.Fatalf("json to a file: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Schema   string `json:"schema"`
		Resolved int    `json:"resolved"`
		Points   []struct {
			Findings int `json:"findings"`
		} `json:"points"`
	}
	if err := json.Unmarshal(data, &got); err != nil || got.Schema != "gpucost.trend/v1" || got.Resolved != 3 || len(got.Points) != 2 || got.Points[0].Findings != 7 {
		t.Errorf("json = %+v, %v", got, err)
	}
}

func TestTrendGates(t *testing.T) {
	first, later := demoReports(t)
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--fail-over-share", "0.4"}, exitGate, "the latest report wastes 44.8% of the GPU-hours offered, over the 40.0% limit"},
		{[]string{"--fail-over-share", "0.5"}, exitOK, ""},
		{[]string{"--fail-over-share", "0"}, exitGate, "over the 0.0% limit"},
		// The waste a day did not rise: it stayed.
		{[]string{"--fail-on-rising", "1"}, exitOK, ""},
		// More reports asked for than there are steps between them.
		{[]string{"--fail-on-rising", "2"}, exitOK, ""},
	} {
		code, out, errOut := run(append(append([]string{"trend"}, c.args...), first, later)...)
		if code != c.code || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d, stderr %q", c.args, code, errOut)
		}
		if !strings.Contains(out, "gpucost trend") {
			t.Errorf("%v: the trend is not printed before the gate", c.args)
		}
	}
	// Rising: the fixture judged strictly, then as it is. Its window is the same, so give the second a later one.
	before, after := reports(t)
	shifted := shiftWindow(t, after, 24)
	code, _, errOut := run("trend", "--fail-on-rising", "1", before, shifted)
	if code != exitGate || !strings.Contains(errOut, "the waste a day rose in each of the last 1 reports, from 30.0 to 60.0 GPU-hours") {
		t.Errorf("rising: exit %d, stderr %q", code, errOut)
	}
}

// The same waste in two windows of different steps or lengths differs in its last digits, and a rise of nothing is no
// rise: the gate failed the job over "from 24.0 to 24.0 GPU-hours".
func TestTrendRoundingIsNoRise(t *testing.T) {
	_, saved := reports(t)
	write := func(hours int, waste float64) string {
		return changeReport(t, shiftWindow(t, saved, hours), func(r *analyze.Report) { r.Summary.WasteGPUHours = waste })
	}
	a, b, c := write(0, 3.9999999999999907), write(24, 3.9999999999999996), write(48, 4)
	if code, _, errOut := run("trend", "--fail-on-rising", "2", a, b, c); code != exitOK {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
	if code, _, _ := run("trend", "--fail-on-rising", "2", a, b, write(72, 4.1)); code != exitOK {
		t.Errorf("one rise of the two asked for: exit %d", code)
	}
}

// Without kube_node_status_allocatable a report has the pods' waste and no GPU-hours offered: its share was 0, under
// any limit, and the gate passed on a fleet it knew nothing of.
func TestTrendShareOfNothingOfferedIsNoPass(t *testing.T) {
	before, after := reports(t)
	bare := func(waste float64) string {
		return changeReport(t, shiftWindow(t, after, 24), func(r *analyze.Report) {
			r.Summary.OfferedGPUHours, r.Summary.WasteGPUHours = 0, waste
		})
	}
	code, out, errOut := run("trend", "--fail-over-share", "0.2", before, bare(5))
	if code != exitError || !strings.Contains(errOut, "--fail-over-share: the latest report wastes 5.0 GPU-hours and has no GPU-hours offered") || !strings.Contains(out, "→ n/a of the GPU-hours offered") {
		t.Errorf("exit %d, stderr %q\n%s", code, errOut, out)
	}
	if code, _, errOut := run("trend", "--fail-over-share", "0.2", before, bare(0)); code != exitOK {
		t.Errorf("a report without waste: exit %d, stderr %q", code, errOut)
	}
}

// changeReport copies a JSON report with a change made to it.
func changeReport(t *testing.T, path string, change func(*analyze.Report)) string {
	t.Helper()
	r, err := readReport(path)
	if err != nil {
		t.Fatal(err)
	}
	change(r)
	out := filepath.Join(t.TempDir(), "changed.json")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := report.JSON(f, r); err != nil {
		t.Fatal(err)
	}
	return out
}

// shiftWindow copies a JSON report with its window moved later by the given hours.
func shiftWindow(t *testing.T, path string, hours int) string {
	t.Helper()
	return changeReport(t, path, func(r *analyze.Report) {
		r.Window.Start = r.Window.Start.Add(time.Duration(hours) * time.Hour)
		r.Window.End = r.Window.End.Add(time.Duration(hours) * time.Hour)
	})
}

func TestTrendUsage(t *testing.T) {
	first, later := demoReports(t)
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{first}, exitUsage, "want two reports or more, got 1"},
		{[]string{"-o", "html", first, later}, exitUsage, `-o "html": want table, markdown, json or csv`},
		{[]string{"--fail-over-share", "20", first, later}, exitUsage, "want a share between 0 and 1"},
		// NaN is neither below 0 nor above 1, nor above 0: it passed the check and switched the gate off.
		{[]string{"--fail-over-share", "NaN", first, later}, exitUsage, "--fail-over-share NaN: want a number"},
		{[]string{"--fail-on-rising", "-1", first, later}, exitUsage, "must not be negative"},
		{[]string{"-", "-"}, exitUsage, "standard input can be one report, not two"},
		{[]string{first, first}, exitError, "two reports have a window ending 2026-11-01 00:00 UTC"},
		{[]string{first, filepath.Join(t.TempDir(), "none.json")}, exitError, "no such file"},
	} {
		code, _, errOut := run(append([]string{"trend"}, c.args...)...)
		if code != c.code || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d, stderr %q", c.args, code, errOut)
		}
	}
	if code, out, _ := run("help"); code != 0 || !strings.Contains(out, "gpucost trend   REPORT.json...") {
		t.Errorf("help does not list trend:\n%s", out)
	}
}

// render takes its flags on either side of the report; diff and trend stopped reading them at the first report, and
// took what followed for reports: "trend a.json b.json -o csv" failed to open a file called -o.
func TestDiffAndTrendTakeFlagsOnEitherSide(t *testing.T) {
	first, later := demoReports(t)
	for cmd, format := range map[string]string{"diff": "json", "trend": "csv"} {
		_, want, _ := run(cmd, "-o", format, first, later)
		for _, args := range [][]string{{first, later, "-o", format}, {first, "-o", format, later}} {
			code, got, errOut := run(append([]string{cmd}, args...)...)
			if code != 0 || got != want {
				t.Errorf("%s %v: exit %d: %s\n%.100s", cmd, args, code, errOut, got)
			}
		}
		if code, _, errOut := run(cmd, first, later, "--no-such-flag"); code != exitUsage || !strings.Contains(errOut, "no-such-flag") {
			t.Errorf("%s: a bad flag after the reports: exit %d: %s", cmd, code, errOut)
		}
		// After "--" everything is a report, whatever it starts with.
		if code, _, errOut := run(cmd, "--", first, "-o"); code != exitError || !strings.Contains(errOut, "open -o") {
			t.Errorf("%s --: exit %d: %s", cmd, code, errOut)
		}
	}
	if code, _, errOut := run("trend", first, later, "--fail-over-share", "0.4"); code != exitGate {
		t.Errorf("a gate named after the reports: exit %d: %s", code, errOut)
	}
}

// A report that measured no GPU activity, the DCGM exporter down that week, was a point at an activity of 0.0%.
func TestTrendActivityNobodyMeasured(t *testing.T) {
	first, later := demoReports(t)
	later = changeReport(t, later, func(r *analyze.Report) { r.Summary.Activity, r.Summary.MeasuredGPUHours = 0, 0 })
	for format, want := range map[string]string{"table": "n/a", "markdown": "| n/a |"} {
		code, out, errOut := run("trend", "-o", format, first, later)
		if code != 0 || strings.Contains(out, " 0.0% ") || !strings.Contains(out, want) || !strings.Contains(out, "36.7%") {
			t.Errorf("%s: exit %d %s\n%s", format, code, errOut, out)
		}
	}
	_, out, _ := run("trend", "-o", "json", first, later)
	if strings.Count(out, `"activity_measured": true`) != 1 || strings.Count(out, `"activity_measured": false`) != 1 {
		t.Errorf("json does not say which report measured activity\n%s", out)
	}
	_, out, _ = run("trend", "-o", "csv", first, later)
	rows, err := csv.NewReader(strings.NewReader(out)).ReadAll()
	if err != nil || len(rows) != 3 || rows[0][6] != "activity" || rows[1][6] == "" || rows[2][6] != "" {
		t.Errorf("csv: %v\n%s", err, out)
	}
}
