package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
)

// reports scans the fixture twice into JSON: before judges no pod (it asks for 100 hours on GPUs), so only the
// node's unrequested GPU is found; after also finds the idle pod.
func reports(t *testing.T) (before, after string) {
	t.Helper()
	dir := t.TempDir()
	before, after = filepath.Join(dir, "before.json"), filepath.Join(dir, "after.json")
	for path, extra := range map[string][]string{before: {"--min-hours", "100"}, after: nil} {
		args := append([]string{"scan", "--snapshot", fixture(t), "--price", "l4=0.70", "-o", "json", "--out", path}, extra...)
		if code, _, errOut := run(args...); code != 0 {
			t.Fatalf("scan: exit %d: %s", code, errOut)
		}
	}
	return before, after
}

func TestDiff(t *testing.T) {
	before, after := reports(t)
	code, out, errOut := run("diff", before, after)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{
		"gpucost diff · 4h window ending 2026-11-12 04:00 UTC → 4h window ending 2026-11-12 04:00 UTC",
		"Recoverable waste  $3.50 → $7.00 (+$3.50) · 5.0 → 10.0 GPU-hours (+5.0)",
		"New (1)\n  MEDIUM GPU001 GPUs held but never used",
		"1 finding unchanged.",
		"different thresholds",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q\n%s", want, out)
		}
	}

	// The other way round the idle pod is resolved.
	_, out, _ = run("diff", after, before)
	if !strings.Contains(out, "Resolved (1)\n  MEDIUM GPU001") || !strings.Contains(out, "(-$3.50)") {
		t.Errorf("reversed diff:\n%s", out)
	}

	// A report compared with itself changed nothing.
	_, out, _ = run("diff", after, after)
	if !strings.Contains(out, "The same 2 findings in both reports, none changed.") || strings.Contains(out, "Notes") {
		t.Errorf("self diff:\n%s", out)
	}
}

func TestDiffFormats(t *testing.T) {
	before, after := reports(t)
	code, out, _ := run("diff", "-o", "markdown", before, after)
	if code != 0 || !strings.Contains(out, "## gpucost diff") || !strings.Contains(out, "| Findings | 1 new · 0 resolved · 0 changed · 1 unchanged |") {
		t.Errorf("markdown, exit %d:\n%s", code, out)
	}

	path := filepath.Join(t.TempDir(), "diff.json")
	code, out, errOut := run("diff", "-o", "json", "--out", path, before, after)
	if code != 0 || out != "" {
		t.Fatalf("exit %d, stdout %q: %s", code, out, errOut)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Schema string
		New    []struct{ Rule, Target string }
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != "gpucost.diff/v1" || len(got.New) != 1 || got.New[0].Rule != "GPU001" {
		t.Errorf("json = %+v", got)
	}
}

func TestDiffGate(t *testing.T) {
	before, after := reports(t)
	for _, c := range []struct {
		args []string
		code int
		why  string
	}{
		{[]string{"--fail-on-new", "high"}, 0, ""},
		{[]string{"--fail-on-new", "medium"}, exitGate, "1 new finding of severity medium or above"},
		{[]string{"--fail-over-increase", "4.5"}, exitGate, "recoverable waste grew by 5.0 GPU-hours, over the 4.5 limit"},
		{[]string{"--fail-over-increase", "5"}, 0, ""},
		// The strictest gate, no growth at all, was read as no gate.
		{[]string{"--fail-over-increase", "0"}, exitGate, "recoverable waste grew by 5.0 GPU-hours, over the 0.0 limit"},
		{[]string{"--fail-on-new", "critical"}, exitUsage, "want high, medium or low"},
		{[]string{"--fail-on-new", ""}, exitUsage, "want high, medium or low"},
		{[]string{"--min-change", "-1"}, exitUsage, "must not be negative"},
		// NaN compared false with every move, so every finding was "changed"; a NaN limit is not above zero, so the
		// gate was off; an infinite one could never trip.
		{[]string{"--min-change", "NaN"}, exitUsage, "--min-change NaN: want a number"},
		{[]string{"--fail-over-increase", "NaN"}, exitUsage, "--fail-over-increase NaN: want a number"},
		{[]string{"--fail-over-increase", "Inf"}, exitUsage, "--fail-over-increase +Inf: want a number"},
		{[]string{"-o", "csv"}, exitUsage, "want table, markdown or json"},
	} {
		code, out, errOut := run(append(append([]string{"diff"}, c.args...), before, after)...)
		if code != c.code || !strings.Contains(errOut, c.why) {
			t.Errorf("%v: exit %d, want %d; stderr %q", c.args, code, c.code, errOut)
		}
		if code == exitGate && !strings.Contains(out, "New (1)") {
			t.Errorf("%v: the comparison must still print", c.args)
		}
	}
	// A gate on new findings does not trip on waste that was fixed.
	if code, _, errOut := run("diff", "--fail-on-new", "low", "--fail-over-increase", "1", after, before); code != 0 {
		t.Errorf("reversed: exit %d: %s", code, errOut)
	}
	// Nor does a limit of 0 on a report compared with itself, or on waste that differs by the rounding of its sum.
	for _, later := range []string{after, moved(t, after, 1e-12)} {
		if code, _, errOut := run("diff", "--fail-over-increase", "0", after, later); code != 0 {
			t.Errorf("no growth: exit %d: %s", code, errOut)
		}
	}
}

func TestDiffRefusesWhatIsNotAReport(t *testing.T) {
	before, after := reports(t)
	snap := fixture(t)
	for _, c := range []struct {
		args []string
		code int
		why  string
	}{
		{[]string{before}, exitUsage, "want two reports"},
		{[]string{before, after, after}, exitUsage, "want two reports"},
		// Standard input was read to its end for the first and was empty for the second: "not a gpucost JSON report: EOF".
		{[]string{"-", "-"}, exitUsage, "standard input can be one report, not two"},
		{[]string{before, filepath.Join(t.TempDir(), "missing.json")}, exitError, "no such file"},
		{[]string{snap, after}, exitError, "not a gpucost JSON report"},
	} {
		code, _, errOut := run(append([]string{"diff"}, c.args...)...)
		if code != c.code || !strings.Contains(errOut, c.why) {
			t.Errorf("%v: exit %d, want %d; stderr %q", c.args, code, c.code, errOut)
		}
	}
}

// moved writes a copy of a JSON report whose first finding's waste, and so the total, moved by delta GPU-hours.
func moved(t *testing.T, path string, delta float64) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	f := r["findings"].([]any)[0].(map[string]any)
	f["waste_gpu_hours"] = f["waste_gpu_hours"].(float64) + delta
	sum := r["summary"].(map[string]any)
	sum["waste_gpu_hours"] = sum["waste_gpu_hours"].(float64) + delta
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "moved.json")
	if err := os.WriteFile(p, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// --min-change 0 asks for every change to be listed. The comparison took a zero as "not set" and used 0.1, so a
// finding that moved by 0.05 GPU-hours was counted unchanged.
func TestDiffMinChangeZeroListsEveryChange(t *testing.T) {
	_, after := reports(t)
	later := moved(t, after, 0.05)
	_, out, errOut := run("diff", "--min-change", "0", after, later)
	if !strings.Contains(out, "Changed (1)") {
		t.Errorf("--min-change 0 left a 0.05 GPU-hour move out:\n%s%s", out, errOut)
	}
	// By default it is under the threshold.
	_, out, _ = run("diff", after, later)
	if strings.Contains(out, "Changed (1)") {
		t.Errorf("default --min-change listed a 0.05 GPU-hour move:\n%s", out)
	}
	// And with no move at all, nothing changed at 0 either.
	_, out, _ = run("diff", "--min-change", "0", after, after)
	if !strings.Contains(out, "none changed") {
		t.Errorf("self diff at --min-change 0:\n%s", out)
	}
}

// A report made while the DCGM exporter was down measured no activity, which is not an activity of 0: the comparison
// read "36.7% → 0.0% (-36.7 points)", a fleet that stopped working.
func TestDiffDoesNotCompareAnActivityNobodyMeasured(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	measured := filepath.Join(t.TempDir(), "measured.json")
	if code, _, errOut := run("scan", "--snapshot", demo, "-o", "json", "--out", measured); code != 0 {
		t.Fatalf("scan: exit %d: %s", code, errOut)
	}
	not := changeReport(t, measured, func(r *analyze.Report) { r.Summary.Activity, r.Summary.MeasuredGPUHours = 0, 0 })
	// One that was measured, at no activity at all, is compared.
	still := changeReport(t, measured, func(r *analyze.Report) { r.Summary.Activity = 0 })
	const note = "only one of the reports has GPU activity"
	for _, c := range []struct {
		before, after string
		row, noted    bool
	}{{measured, not, false, true}, {not, measured, false, true}, {not, not, false, false}, {measured, still, true, false}} {
		for _, format := range []string{"table", "markdown"} {
			_, out, _ := run("diff", "-o", format, c.before, c.after)
			if row := strings.Contains(out, "GPU activity  ") || strings.Contains(out, "| GPU activity |"); row != c.row {
				t.Errorf("%s: activity row %v, want %v\n%s", format, row, c.row, out)
			}
			if noted := strings.Contains(out, note); noted != c.noted {
				t.Errorf("%s: noted %v, want %v\n%s", format, noted, c.noted, out)
			}
		}
		_, out, _ := run("diff", "-o", "json", c.before, c.after)
		if want := fmt.Sprintf(`"activity_measured": %v`, c.row); !strings.Contains(out, want) {
			t.Errorf("json lacks %s", want)
		}
	}
}

// A rule turned off for one of the reports had its findings listed as resolved, and its waste as saved, with nothing
// said: reports made with other thresholds have a note, and this moves more.
func TestDiffAndTrendNoteARuleTurnedOff(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	dir := t.TempDir()
	scan := func(name string, args ...string) string {
		path := filepath.Join(dir, name)
		if code, _, errOut := run(append([]string{"scan", "--snapshot", demo, "-o", "json", "--out", path}, args...)...); code != 0 {
			t.Fatalf("scan %v: exit %d: %s", args, code, errOut)
		}
		return path
	}
	all := scan("all.json")
	off := shiftWindow(t, scan("off.json", "--skip-rule", "GPU004", "--skip-rule", "GPU007"), 24)
	other := shiftWindow(t, scan("other.json", "--skip-rule", "GPU007"), 48)
	joined := func(out string) string { return strings.Join(strings.Fields(out), " ") }
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"diff", all, off}, "GPU004 and GPU007 were turned off for only one of the reports"},
		{[]string{"diff", off, other}, "GPU004 was turned off for only one of the reports"},
		{[]string{"trend", all, off, other}, "GPU004 and GPU007 were turned off for some of the reports and not for others"},
		{[]string{"trend", off, other}, "GPU004 was turned off for some of the reports and not for others"},
	} {
		if _, out, _ := run(c.args...); !strings.Contains(joined(out), c.want) {
			t.Errorf("%s lacks %q\n%s", c.args[0], c.want, out)
		}
	}
	for _, args := range [][]string{{"diff", off, shiftWindow(t, off, 24)}, {"trend", off, shiftWindow(t, off, 24)}} {
		if _, out, _ := run(args...); strings.Contains(out, "turned off") {
			t.Errorf("%s: the same rules off in both reports is noted\n%s", args[0], out)
		}
	}
}

// scan --currency eur prints EUR, as --currency EUR does, and the two reports were refused as priced in two currencies.
func TestDiffAndTrendReadACurrencyInAnyCase(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	var paths []string
	for i, currency := range []string{"eur", "EUR", "usd"} {
		path := filepath.Join(t.TempDir(), currency+".json")
		if code, _, errOut := run("scan", "--snapshot", demo, "--price", "*=2", "--currency", currency, "-o", "json", "--out", path); code != 0 {
			t.Fatalf("scan: exit %d: %s", code, errOut)
		}
		paths = append(paths, shiftWindow(t, path, 24*i))
	}
	for _, cmd := range []string{"diff", "trend"} {
		if code, out, errOut := run(cmd, paths[0], paths[1]); code != 0 || !strings.Contains(out, "EUR") {
			t.Errorf("%s of eur and EUR: exit %d: %s", cmd, code, errOut)
		}
		if code, _, errOut := run(cmd, paths[0], paths[2]); code == 0 || !strings.Contains(errOut, "priced in") {
			t.Errorf("%s of eur and usd: exit %d: %s", cmd, code, errOut)
		}
	}
}

// A namespace whose pods all sit on nodes without a price, in a fleet where another node has one: the scan prices the
// waste of that node, and diff and trend of two such scans left every cost out as if neither had a price.
func TestDiffAndTrendShowThePriceOfWasteNoPodInScopeHas(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	scan := func(name string, args ...string) string {
		path := filepath.Join(t.TempDir(), name)
		if code, _, errOut := run(append([]string{"scan", "--snapshot", demo, "--namespace", "rl", "-o", "json", "--out", path}, args...)...); code != 0 {
			t.Fatalf("scan: exit %d: %s", code, errOut)
		}
		return path
	}
	a := scan("a.json", "--price", "h100-80gb=4")
	b := shiftWindow(t, scan("b.json", "--price", "h100-80gb=5"), 24)
	for _, c := range []struct{ args, want []string }{
		{[]string{"diff", a, b}, []string{"$175.67 → $219.58 (+$43.92)"}},
		{[]string{"diff", "-o", "markdown", a, b}, []string{"$175.67 → $219.58 (+$43.92)"}},
		{[]string{"diff", "-o", "json", a, b}, []string{`"priced": true`, `"cost_priced": false`}},
		{[]string{"trend", a, b}, []string{"$175.67", "$219.58"}},
		{[]string{"trend", "-o", "markdown", a, b}, []string{"$175.67", "$219.58"}},
		{[]string{"trend", "-o", "json", a, b}, []string{`"priced": true`, `"cost_priced": false`}},
		// An empty cell is left out of a chart; a 0 is drawn.
		{[]string{"trend", "-o", "csv", a, b}, []string{",0.1505,,60.7500,175.6667,USD,true,"}},
	} {
		code, out, errOut := run(c.args...)
		if code != 0 {
			t.Fatalf("%v: exit %d: %s", c.args, code, errOut)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%v lacks %q\n%s", c.args[:len(c.args)-2], w, out)
			}
		}
		// The requested GPUs have no price: their cost of 0 is not what they cost.
		if strings.Contains(out, "$0.00") || strings.Contains(out, "have prices") || strings.Contains(out, "has prices") {
			t.Errorf("%v: says the GPUs were free, or that there is no price\n%s", c.args[:len(c.args)-2], out)
		}
	}

	// Priced in two currencies, they cannot be compared either.
	euro := shiftWindow(t, scan("c.json", "--price", "h100-80gb=4", "--currency", "EUR"), 24)
	if code, out, errOut := run("diff", a, euro); code != exitError || !strings.Contains(errOut, "priced in USD and EUR") {
		t.Errorf("USD against EUR: exit %d: %s\n%s", code, errOut, out)
	}
}
