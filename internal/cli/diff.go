package cli

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/diff"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/report"
)

// runDiff compares two JSON reports of the same fleet, the earlier first.
func runDiff(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: gpucost diff [flags] BEFORE.json AFTER.json\n\n"+
			"Compares two reports written by gpucost scan -o json, the earlier first: the waste that is new,\n"+
			"the waste that was fixed, and how each model's cost moved.\n\n")
		fs.PrintDefaults()
	}
	output := fs.String("o", "table", "output format: table, markdown or json")
	outFile := fs.String("out", "", "write the comparison to `FILE` instead of standard output")
	minDelta := fs.Float64("min-change", 0.1, "a finding whose GPU-hours moved by less than this is unchanged")
	failOnNew := fs.String("fail-on-new", "", "exit 3 when a new finding is this severe or worse: high, medium or low")
	failOverIncrease := fs.Float64("fail-over-increase", 0, "exit 3 when recoverable waste grew by more than this many GPU-hours")
	paths, err := parseReports(fs, args)
	if err != nil {
		return err
	}
	if len(paths) != 2 {
		return usagef("want two reports, BEFORE.json and AFTER.json, got %d arguments", len(paths))
	}
	if paths[0] == "-" && paths[1] == "-" {
		return usagef("standard input can be one report, not two")
	}
	var render func(io.Writer, *diff.Result) error
	switch *output {
	case "table", "text":
		render = report.DiffText
	case "markdown", "md":
		render = report.DiffMarkdown
	case "json":
		render = report.DiffJSON
	default:
		return usagef("-o %q: want table, markdown or json", *output)
	}
	switch *failOnNew {
	case "", "high", "medium", "low":
	default:
		return usagef("--fail-on-new %q: want high, medium or low", *failOnNew)
	}
	if err := checkFinite(numFlag{"--min-change", *minDelta}, numFlag{"--fail-over-increase", *failOverIncrease}); err != nil {
		return err
	}
	if *minDelta < 0 || *failOverIncrease < 0 {
		return usagef("--min-change and --fail-over-increase must not be negative")
	}

	before, err := readReport(paths[0])
	if err != nil {
		return err
	}
	after, err := readReport(paths[1])
	if err != nil {
		return err
	}
	// diff.Options takes a zero MinDelta as unset, and 0.1; --min-change 0 asks for every change, which is any
	// move above the smallest float.
	md := *minDelta
	if md == 0 {
		md = math.SmallestNonzeroFloat64
	}
	d, err := diff.Compare(before, after, diff.Options{MinDelta: md})
	if err != nil {
		return err
	}
	if err := writeTo(*outFile, stdout, func(w io.Writer) error { return render(w, d) }); err != nil {
		return err
	}

	var why []string
	if *failOnNew != "" {
		n := 0
		for _, f := range d.New {
			if f.Severity.AtLeast(analyze.Severity(*failOnNew)) {
				n++
			}
		}
		if n > 0 {
			noun := "findings"
			if n == 1 {
				noun = "finding"
			}
			why = append(why, fmt.Sprintf("%d new %s of severity %s or above", n, noun, *failOnNew))
		}
	}
	if given(fs, "fail-over-increase") && over(d.WasteGPUHours.Delta, *failOverIncrease) {
		why = append(why, fmt.Sprintf("recoverable waste grew by %.1f GPU-hours, over the %.1f limit", d.WasteGPUHours.Delta, *failOverIncrease))
	}
	if len(why) > 0 {
		return exitErr{fmt.Errorf("budget gate: %s", strings.Join(why, "; ")), exitGate}
	}
	return nil
}

// readReport reads a JSON report from a file, or from standard input for "-".
func readReport(path string) (*analyze.Report, error) {
	if path == "-" {
		r, err := report.ReadJSON(os.Stdin)
		if err != nil {
			return nil, fmt.Errorf("standard input: %w", err)
		}
		return r, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := report.ReadJSON(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}
