package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBudgetGate(t *testing.T) {
	snap := fixture(t)
	// The fixture wastes 5 GPU-hours on an idle pod and 5 on the node's unrequested GPU: 10 GPU-hours, $7.
	cases := []struct {
		args []string
		code int
	}{
		{[]string{"--fail-over-cost", "100"}, 0},
		{[]string{"--fail-over-cost", "5"}, exitGate},
		{[]string{"--fail-over-gpu-hours", "9.5"}, exitGate},
		{[]string{"--fail-over-gpu-hours", "10"}, 0},
		// "Exit 3 when waste is more than this": more than nothing, for a limit of 0, which was read as no limit.
		{[]string{"--fail-over-cost", "0"}, exitGate},
		{[]string{"--fail-over-gpu-hours", "0"}, exitGate},
		{[]string{"--fail-over-gpu-hours", "0", "--skip-rule", "GPU001", "--skip-rule", "GPU004"}, 0},
		{[]string{"--fail-on", "high"}, 0},
		{[]string{"--fail-on", "medium"}, exitGate},
		{[]string{"--fail-on", "critical"}, exitUsage},
		// An unset variable in "--fail-on $SEVERITY": no severity was read as no gate, and the job passed.
		{[]string{"--fail-on", ""}, exitUsage},
		// NaN is not above zero, so a NaN limit switched the gate off and the job passed; an infinite one could
		// never trip.
		{[]string{"--fail-over-cost", "NaN"}, exitUsage},
		{[]string{"--fail-over-gpu-hours", "NaN"}, exitUsage},
		{[]string{"--fail-over-cost", "Inf"}, exitUsage},
		{[]string{"--fail-over-gpu-hours", "+Inf"}, exitUsage},
	}
	for _, c := range cases {
		args := append([]string{"scan", "--snapshot", snap, "--price", "l4=0.70"}, c.args...)
		code, out, errOut := run(args...)
		if code != c.code {
			t.Errorf("%v: exit %d, want %d\n%s", c.args, code, c.code, errOut)
		}
		if code == exitGate && (!strings.Contains(errOut, "budget gate") || !strings.Contains(out, "GPU001")) {
			t.Errorf("%v: the report must still print, and the reason too: %q", c.args, errOut)
		}
	}
}

func TestStepSummary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summary.md")
	os.WriteFile(path, []byte("earlier step\n"), 0o644)
	if code, _, errOut := run("scan", "--snapshot", fixture(t), "--step-summary", path); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), "earlier step\n## GPU cost report") {
		t.Errorf("summary file = %q", b)
	}
}

// A name no namespace can have matches no pod: the report was of an empty scope, and a gate on it passed. An unset
// variable in a CI job gives one, and so do two namespaces in one flag.
func TestScopeThatCanMatchNothingIsRefused(t *testing.T) {
	snap := fixture(t)
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--namespace", ""}, exitUsage, `--namespace "" is not a namespace`},
		{[]string{"--namespace", "lab,ml"}, exitUsage, `--namespace "lab,ml" is not a namespace: repeat the flag for each`},
		{[]string{"--namespace", "lab "}, exitUsage, `--namespace "lab " is not a namespace`},
		{[]string{"--exclude-namespace", "lab,ml"}, exitUsage, `--exclude-namespace "lab,ml" is not a namespace: repeat the flag for each`},
		{[]string{"--namespace", "lab"}, exitGate, "budget gate"},
		// A namespace with no GPU pods is one, and nothing left out is what an empty exclusion asks for.
		{[]string{"--namespace", "lab", "--namespace", "team-2"}, exitGate, "budget gate"},
		{[]string{"--exclude-namespace", ""}, exitGate, "budget gate"},
	} {
		code, _, errOut := run(append([]string{"scan", "--snapshot", snap, "--fail-over-gpu-hours", "7"}, c.args...)...)
		if code != c.code || !strings.Contains(errOut, c.want) {
			t.Errorf("%q: exit %d, want %d: %s", c.args, code, c.code, errOut)
		}
	}
}

// A budget in money cannot be checked on a fleet nothing prices: the waste cost 0.00 and was under every budget, so
// a job whose OpenCost had gone away, or whose --prices was dropped, passed for good.
func TestCostGateNeedsPrices(t *testing.T) {
	snap := fixture(t)
	code, out, errOut := run("scan", "--snapshot", snap, "--fail-over-cost", "5")
	if code != exitError || !strings.Contains(errOut, "--fail-over-cost: recoverable waste is 10.0 GPU-hours and none of it has a price") || !strings.Contains(out, "GPU001") {
		t.Errorf("exit %d, want %d after the report: %s", code, exitError, errOut)
	}
	// Another gate that trips says so, with its own exit code.
	if code, _, errOut := run("scan", "--snapshot", snap, "--fail-over-cost", "5", "--fail-on", "medium"); code != exitGate || !strings.Contains(errOut, "budget gate") {
		t.Errorf("exit %d, want %d: %s", code, exitGate, errOut)
	}
	// No waste costs nothing at any price, and a GPU given the price of 0 has one.
	for _, args := range [][]string{{"--skip-rule", "GPU001", "--skip-rule", "GPU004"}, {"--price", "l4=0"}} {
		if code, _, errOut := run(append([]string{"scan", "--snapshot", snap, "--fail-over-cost", "5"}, args...)...); code != 0 {
			t.Errorf("%v: exit %d: %s", args, code, errOut)
		}
	}
}

// A namespace whose pods all sit on nodes without a price, in a fleet where another node has one: the stranded GPUs of
// that node cost money, and --fail-over-cost trips on it, under a report that said "No prices" and gave no cost.
func TestWasteWithAPriceIsShownWhenNoPodInScopeHasOne(t *testing.T) {
	demo := filepath.Join("..", "..", "testdata", "demo.snapshot.json.gz")
	scan := func(args ...string) (int, string, string) {
		return run(append([]string{"scan", "--snapshot", demo, "--namespace", "rl", "--price", "h100-80gb=4"}, args...)...)
	}
	code, out, errOut := scan("--fail-over-cost", "5")
	if code != exitGate || !strings.Contains(errOut, "recoverable waste 175.67 USD") {
		t.Fatalf("exit %d: %s\n%s", code, errOut, out)
	}
	for format, want := range map[string][]string{
		"table":      {"no pod of the report is on a node with a price", "Recoverable waste $175.67"},
		"markdown":   {"| Cost of requested GPUs | no price |", "| **Recoverable waste** | **$175.67"},
		"html":       {"$175.67", "no price"},
		"prometheus": {"gpucost_priced_ratio 0\n", "\ngpucost_offered_cost{", "\ngpucost_waste_cost{"},
	} {
		_, out, _ := scan("-o", format)
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s lacks %q\n%s", format, w, out)
			}
		}
		if strings.Contains(out, "No prices") || strings.Contains(out, "$0.00") || strings.Contains(out, "gpucost_requested_cost") {
			t.Errorf("%s: says there is no price, or that the GPUs were free\n%s", format, out)
		}
	}
}
