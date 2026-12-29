package cli

import (
	"flag"
	"fmt"
	"io"

	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/analyze"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/report"
	"github.com/sunilmehta-si/k8s-gpu-cost-scanner/internal/trend"
)

// runTrend lines up several JSON reports of the same fleet in time.
func runTrend(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("trend", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: gpucost trend [flags] REPORT.json REPORT.json...\n\n"+
			"Lines up two or more reports written by gpucost scan -o json, in any order: how the fleet's waste\n"+
			"moved from one to the next, by rule, and how long each finding of the latest has stood.\n\n")
		fs.PrintDefaults()
	}
	output := fs.String("o", "table", "output format: table, markdown, json or csv")
	outFile := fs.String("out", "", "write the trend to `FILE` instead of standard output")
	failOverShare := fs.Float64("fail-over-share", 0, "exit 3 when the latest report wastes more than this share of the GPU-hours offered, such as 0.2")
	failOnRising := fs.Int("fail-on-rising", 0, "exit 3 when the waste a day rose in each of the last `N` reports")
	paths, err := parseReports(fs, args)
	if err != nil {
		return err
	}
	if len(paths) < 2 {
		return usagef("want two reports or more, got %d", len(paths))
	}
	var render func(io.Writer, *trend.Result) error
	switch *output {
	case "table", "text":
		render = report.TrendText
	case "markdown", "md":
		render = report.TrendMarkdown
	case "json":
		render = report.TrendJSON
	case "csv":
		render = report.TrendCSV
	default:
		return usagef("-o %q: want table, markdown, json or csv", *output)
	}
	if err := checkFinite(numFlag{"--fail-over-share", *failOverShare}); err != nil {
		return err
	}
	if *failOverShare < 0 || *failOverShare > 1 {
		return usagef("--fail-over-share %g: want a share between 0 and 1", *failOverShare)
	}
	if *failOnRising < 0 {
		return usagef("--fail-on-rising must not be negative")
	}
	stdin := 0
	for _, path := range paths {
		if path == "-" {
			stdin++
		}
	}
	if stdin > 1 {
		return usagef("standard input can be one report, not two")
	}
	var reports []*analyze.Report
	for _, path := range paths {
		r, err := readReport(path)
		if err != nil {
			return err
		}
		reports = append(reports, r)
	}
	t, err := trend.Build(reports)
	if err != nil {
		return err
	}
	if err := writeTo(*outFile, stdout, func(w io.Writer) error { return render(w, t) }); err != nil {
		return err
	}

	latest := t.Points[len(t.Points)-1]
	if given(fs, "fail-over-share") && over(latest.WasteShare, *failOverShare) {
		return exitErr{fmt.Errorf("budget gate: the latest report wastes %.1f%% of the GPU-hours offered, over the %.1f%% limit",
			latest.WasteShare*100, *failOverShare*100), exitGate}
	}
	if n := *failOnRising; n > 0 && len(t.Points) > n {
		rising := true
		for i := len(t.Points) - n; i < len(t.Points); i++ {
			rising = rising && over(t.Points[i].WastePerDay, t.Points[i-1].WastePerDay)
		}
		if rising {
			return exitErr{fmt.Errorf("budget gate: the waste a day rose in each of the last %d reports, from %.1f to %.1f GPU-hours",
				n, t.Points[len(t.Points)-n-1].WastePerDay, latest.WastePerDay), exitGate}
		}
	}
	if given(fs, "fail-over-share") && latest.OfferedGPUHours <= 0 && latest.WasteGPUHours > 0 {
		return exitErr{fmt.Errorf("--fail-over-share: the latest report wastes %.1f GPU-hours and has no GPU-hours offered to take a share of, so the limit cannot be "+
			"checked: scrape kube_node_status_allocatable", latest.WasteGPUHours), exitError}
	}
	return nil
}
