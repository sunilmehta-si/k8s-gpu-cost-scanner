package cli

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/report"
)

// exitGate is the exit code when a budget gate trips, apart from errors (1) and usage (2) so CI can tell them
// apart.
const exitGate = 3

// gate is the --fail-* flags: limits that turn a finished report into a failed job.
type gate struct {
	overCost     float64
	overGPUHours float64
	onSeverity   string
	// costGiven and gpuHoursGiven tell a limit of 0, which any waste is over, from no limit.
	costGiven, gpuHoursGiven bool
	// severityGiven tells an empty severity, an unset variable's as a rule, from no gate.
	severityGiven bool
}

func (g gate) set() bool { return g.costGiven || g.gpuHoursGiven || g.onSeverity != "" }

// over reports whether a figure is over a limit by more than what adding it up step by step may have lost.
func over(v, limit float64) bool { return v > limit+1e-9 }

// given reports whether the flag was on the command line, whatever its value.
func given(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) { found = found || f.Name == name })
	return found
}

func (g gate) validate() error {
	// NaN is not above zero, so a NaN limit switched the gate off without a word; an infinite one could never trip.
	if err := checkFinite(numFlag{"--fail-over-cost", g.overCost}, numFlag{"--fail-over-gpu-hours", g.overGPUHours}); err != nil {
		return err
	}
	if g.overCost < 0 || g.overGPUHours < 0 {
		return usagef("--fail-over-cost and --fail-over-gpu-hours must not be negative")
	}
	return checkSeverity("--fail-on", g.onSeverity, g.severityGiven)
}

// checkSeverity refuses a severity no finding is gated on. An empty one is no gate when the flag was left out; given,
// it is a gate that was asked for and would pass whatever the report says.
func checkSeverity(name, severity string, given bool) error {
	switch severity {
	case "high", "medium", "low":
		return nil
	case "":
		if !given {
			return nil
		}
	}
	return usagef("%s %q: want high, medium or low", name, severity)
}

// check returns why the gate trips, or nil.
func (g gate) check(r *analyze.Report) error {
	var why []string
	s := r.Summary
	if g.costGiven && over(s.WasteCost, g.overCost) {
		why = append(why, fmt.Sprintf("recoverable waste %.2f %s is over the %.2f limit", s.WasteCost, r.Currency, g.overCost))
	}
	if g.gpuHoursGiven && over(s.WasteGPUHours, g.overGPUHours) {
		why = append(why, fmt.Sprintf("recoverable waste %.1f GPU-hours is over the %.1f limit", s.WasteGPUHours, g.overGPUHours))
	}
	if g.onSeverity != "" {
		n := 0
		for sev, c := range s.Findings {
			if sev.AtLeast(analyze.Severity(g.onSeverity)) {
				n += c
			}
		}
		if n > 0 {
			why = append(why, fmt.Sprintf("%s of severity %s or above", count(n, "finding"), g.onSeverity))
		}
	}
	if len(why) == 0 {
		if g.costGiven && !wastePriced(r) {
			return exitErr{fmt.Errorf("--fail-over-cost: recoverable waste is %.1f GPU-hours and none of it has a price, so the budget cannot be checked: "+
				"give prices with --prices or --price, or limit the GPU-hours with --fail-over-gpu-hours", s.WasteGPUHours), exitError}
		}
		return nil
	}
	return exitErr{fmt.Errorf("budget gate: %s", strings.Join(why, "; ")), exitGate}
}

// wastePriced reports whether any of the report's waste has a price. A report with no waste needs none.
func wastePriced(r *analyze.Report) bool {
	waste := false
	for _, f := range r.Findings {
		if f.WasteGPUHours > 0 {
			waste = true
			if f.Priced || f.WasteCost > 0 {
				return true
			}
		}
	}
	return !waste
}

// appendSummary appends the Markdown report to a file, such as GitHub Actions' $GITHUB_STEP_SUMMARY.
func appendSummary(path string, r *analyze.Report) (err error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	return report.Markdown(f, r)
}
